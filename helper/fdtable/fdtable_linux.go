// Copyright IBM Corp. 2015, 2026
// SPDX-License-Identifier: BUSL-1.1

//go:build linux

package fdtable

import (
	"fmt"
	"os"

	"golang.org/x/sys/unix"
)

func reserve(slots int) (*os.File, error) {
	var limit unix.Rlimit
	if err := unix.Getrlimit(unix.RLIMIT_NOFILE, &limit); err != nil {
		return nil, fmt.Errorf("read descriptor limit: %w", err)
	}
	if uint64(slots) > limit.Cur {
		slots = int(limit.Cur)
	}
	if slots <= DefaultSlots {
		return nil, nil
	}

	src, err := unix.Open(os.DevNull, unix.O_RDONLY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", os.DevNull, err)
	}
	defer unix.Close(src)

	// F_DUPFD_CLOEXEC takes the lowest free descriptor at or above its
	// argument, so it replaces no open descriptor.
	fd, err := unix.FcntlInt(uintptr(src), unix.F_DUPFD_CLOEXEC, slots-1)
	if err != nil {
		return nil, fmt.Errorf("dup to descriptor %d: %w", slots-1, err)
	}
	return os.NewFile(uintptr(fd), "fdtable-reservation"), nil
}
