// Copyright IBM Corp. 2015, 2026
// SPDX-License-Identifier: MPL-2.0

//go:build linux

package executor

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/hashicorp/nomad/ci"
	"github.com/hashicorp/nomad/helper/testlog"
	tu "github.com/hashicorp/nomad/testutil"
	"github.com/shoenig/test/must"
)

// taskFDTableSize launches a task that prints its own process status and
// returns the descriptor table size in it.
func taskFDTableSize(t *testing.T, env ...string) int {
	t.Helper()

	testExecCmd := testExecutorCommand(t)
	execCmd, allocDir := testExecCmd.command, testExecCmd.allocDir
	defer allocDir.Destroy()
	execCmd.Cmd = "/bin/cat"
	execCmd.Args = []string{"/proc/self/status"}
	execCmd.Env = append(execCmd.Env, env...)

	executor := NewExecutor(testlog.HCLogger(t), compute)
	defer executor.Shutdown("", 0)

	_, err := executor.Launch(execCmd)
	must.NoError(t, err)
	ps, err := executor.Wait(context.Background())
	must.NoError(t, err)
	must.Zero(t, ps.ExitCode)

	size := 0
	tu.WaitForResult(func() (bool, error) {
		for _, line := range strings.Split(testExecCmd.stdout.String(), "\n") {
			if v, ok := strings.CutPrefix(line, "FDSize:"); ok {
				size, err = strconv.Atoi(strings.TrimSpace(v))
				return err == nil, err
			}
		}
		return false, fmt.Errorf("no FDSize in the task's output")
	}, func(err error) {
		must.NoError(t, err)
	})
	return size
}

func TestUniversalExecutor_Launch_FDTableSlots(t *testing.T) {
	ci.Parallel(t)

	must.GreaterEq(t, 256, taskFDTableSize(t, FDTableSlotsEnv+"=256"))

	// A value that does not parse leaves the task on the default table.
	must.Positive(t, taskFDTableSize(t, FDTableSlotsEnv+"=lots"))
}
