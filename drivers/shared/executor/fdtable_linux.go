// Copyright IBM Corp. 2015, 2026
// SPDX-License-Identifier: MPL-2.0

//go:build linux

package executor

import "golang.org/x/sys/unix"

// fdTableSlotsLimit returns the largest table a task can start on: the soft
// RLIMIT_NOFILE, the first descriptor number the forked child cannot open.
func fdTableSlotsLimit() int {
	var limit unix.Rlimit
	if err := unix.Getrlimit(unix.RLIMIT_NOFILE, &limit); err != nil {
		return 0
	}
	return int(min(limit.Cur, maxFDTableSlots))
}
