// Copyright IBM Corp. 2015, 2026
// SPDX-License-Identifier: MPL-2.0

//go:build linux

package executor

import (
	"context"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/hashicorp/nomad/helper/testlog"
	tu "github.com/hashicorp/nomad/testutil"
	"github.com/shoenig/test/must"
	"golang.org/x/sys/unix"
)

// runTask launches a task with slots in its environment, an empty slots
// leaving the variable out, and returns what the task printed.
func runTask(t *testing.T, slots string, cmd string, args ...string) string {
	t.Helper()

	testExecCmd := testExecutorCommand(t)
	execCmd, allocDir := testExecCmd.command, testExecCmd.allocDir
	defer allocDir.Destroy()
	execCmd.Cmd = cmd
	execCmd.Args = args
	if slots != "" {
		execCmd.Env = append(execCmd.Env, FDTableSlotsEnv+"="+slots)
	}

	executor := NewExecutor(testlog.HCLogger(t), compute)
	defer executor.Shutdown("", 0)

	_, err := executor.Launch(execCmd)
	must.NoError(t, err)
	ps, err := executor.Wait(context.Background())
	must.NoError(t, err)
	must.Zero(t, ps.ExitCode)

	out := ""
	tu.WaitForResult(func() (bool, error) {
		out = testExecCmd.stdout.String()
		return strings.HasSuffix(out, "\n"), nil
	}, func(error) {
		t.Fatal("no output from the task")
	})
	return out
}

// fdTableSize returns the descriptor table size in a process status.
func fdTableSize(t *testing.T, status string) int {
	t.Helper()
	for _, line := range strings.Split(status, "\n") {
		if v, ok := strings.CutPrefix(line, "FDSize:"); ok {
			size, err := strconv.Atoi(strings.TrimSpace(v))
			must.NoError(t, err)
			return size
		}
	}
	t.Fatalf("no FDSize in %q", status)
	return 0
}

func taskFDTableSize(t *testing.T, slots string) int {
	t.Helper()
	return fdTableSize(t, runTask(t, slots, "/bin/cat", "/proc/self/status"))
}

func ownFDTableSize(t *testing.T) int {
	t.Helper()
	status, err := os.ReadFile("/proc/self/status")
	must.NoError(t, err)
	return fdTableSize(t, string(status))
}

// taskInheritedFDs returns the descriptors a task starts with: what ls
// lists of itself, without the handle it holds on the listed directory.
func taskInheritedFDs(t *testing.T, slots string) []string {
	t.Helper()
	var fds []string
	for _, line := range strings.Split(runTask(t, slots, "/bin/ls", "-l", "/proc/self/fd"), "\n") {
		fd, target, ok := strings.Cut(line, " -> ")
		if !ok || strings.HasPrefix(target, "/proc/") && strings.HasSuffix(target, "/fd") {
			continue
		}
		fds = append(fds, fd[strings.LastIndex(fd, " ")+1:])
	}
	return fds
}

// The test reads the descriptor table of its own process, which holds the
// executor, so it does not run in parallel with other tests.
func TestUniversalExecutor_Launch_FDTableSlots(t *testing.T) {
	stdio := []string{"0", "1", "2"}

	// A task gets a table of twice the executor's, which stays as it is.
	own := ownFDTableSize(t)
	must.GreaterEq(t, 2*own, taskFDTableSize(t, strconv.Itoa(2*own)))
	must.Eq(t, own, ownFDTableSize(t))

	// The table is exactly the request while the executor holds no
	// descriptor above it.
	size := taskFDTableSize(t, "256")
	if own <= 256 {
		must.Eq(t, 256, size)
	} else {
		must.GreaterEq(t, 256, size)
	}
	must.Eq(t, stdio, taskInheritedFDs(t, "256"))
	must.Eq(t, own, ownFDTableSize(t))

	// A request above the executor's descriptor limit, which the forked
	// child cannot reach, is cut to the limit.
	func() {
		var limit unix.Rlimit
		must.NoError(t, unix.Getrlimit(unix.RLIMIT_NOFILE, &limit))
		lowered := unix.Rlimit{Cur: uint64(2 * own), Max: limit.Max}
		must.NoError(t, unix.Setrlimit(unix.RLIMIT_NOFILE, &lowered))
		defer unix.Setrlimit(unix.RLIMIT_NOFILE, &limit)
		must.GreaterEq(t, 2*own, taskFDTableSize(t, strconv.Itoa(4*own)))
	}()

	// A value that does not parse leaves the task on the default table.
	must.Positive(t, taskFDTableSize(t, "lots"))

	devNull, err := unix.Open(os.DevNull, unix.O_RDONLY|unix.O_CLOEXEC, 0)
	must.NoError(t, err)
	defer unix.Close(devNull)

	// One executor descriptor above the request: the table already covers
	// it.
	high, err := unix.FcntlInt(uintptr(devNull), unix.F_DUPFD_CLOEXEC, 1000)
	must.NoError(t, err)
	must.GreaterEq(t, 256, taskFDTableSize(t, "256"))
	must.Eq(t, stdio, taskInheritedFDs(t, "256"))
	must.NoError(t, unix.Close(high))

	// The executor's descriptors below the request taken: the task's
	// output and the fork's error pipe open above it.
	for fd := 0; fd < 128; {
		fd, err = unix.FcntlInt(uintptr(devNull), unix.F_DUPFD_CLOEXEC, 0)
		must.NoError(t, err)
		defer unix.Close(fd)
	}
	must.GreaterEq(t, 128, taskFDTableSize(t, "128"))
}
