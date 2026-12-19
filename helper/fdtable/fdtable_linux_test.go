// Copyright IBM Corp. 2015, 2026
// SPDX-License-Identifier: BUSL-1.1

//go:build linux

package fdtable

import (
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"

	"github.com/shoenig/test/must"
	"golang.org/x/sys/unix"
)

const (
	childSlotsEnv = "NOMAD_TEST_FDTABLE_CHILD_SLOTS"
	childFDEnv    = "NOMAD_TEST_FDTABLE_RESERVED_FD"
)

func tableSize(t *testing.T) int {
	t.Helper()
	status, err := os.ReadFile("/proc/self/status")
	must.NoError(t, err)
	for _, line := range strings.Split(string(status), "\n") {
		if v, ok := strings.CutPrefix(line, "FDSize:"); ok {
			n, err := strconv.Atoi(strings.TrimSpace(v))
			must.NoError(t, err)
			return n
		}
	}
	t.Fatal("no FDSize in /proc/self/status")
	return 0
}

func TestReserve_Default(t *testing.T) {
	for _, slots := range []int{0, 1, DefaultSlots} {
		f, err := Reserve(slots)
		must.NoError(t, err)
		must.Nil(t, f)
	}
	_, err := Reserve(MaxSlots + 1)
	must.Error(t, err)
}

func TestReserve_ChildInherits(t *testing.T) {
	const slots = 256

	f, err := Reserve(slots)
	must.NoError(t, err)
	must.NotNil(t, f)
	defer f.Close()
	must.GreaterEq(t, slots-1, int(f.Fd()))

	flags, err := unix.FcntlInt(f.Fd(), unix.F_GETFD, 0)
	must.NoError(t, err)
	must.Eq(t, unix.FD_CLOEXEC, flags&unix.FD_CLOEXEC)

	cmd := exec.Command(os.Args[0], "-test.run=^TestReserve_ChildHelper$", "-test.v")
	cmd.Env = append(os.Environ(),
		childSlotsEnv+"="+strconv.Itoa(slots),
		childFDEnv+"="+strconv.Itoa(int(f.Fd())),
	)
	out, err := cmd.CombinedOutput()
	must.NoError(t, err, must.Sprintf("%s", out))
	must.StrContains(t, string(out), "--- PASS: TestReserve_ChildHelper")
}

func TestReserve_ChildHelper(t *testing.T) {
	slots, err := strconv.Atoi(os.Getenv(childSlotsEnv))
	if err != nil {
		t.Skip("subprocess helper")
	}
	must.GreaterEq(t, slots, tableSize(t))

	fd, err := strconv.Atoi(os.Getenv(childFDEnv))
	must.NoError(t, err)
	_, err = unix.FcntlInt(uintptr(fd), unix.F_GETFD, 0)
	must.ErrorIs(t, err, unix.EBADF)
}

func TestParseSlots(t *testing.T) {
	slots, err := ParseSlots("")
	must.NoError(t, err)
	must.Zero(t, slots)

	slots, err = ParseSlots("256")
	must.NoError(t, err)
	must.Eq(t, 256, slots)

	for _, s := range []string{"-1", "many", "65537", "256 "} {
		_, err := ParseSlots(s)
		must.Error(t, err, must.Sprintf("%q", s))
	}
}
