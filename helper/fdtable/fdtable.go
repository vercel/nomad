// Copyright IBM Corp. 2015, 2026
// SPDX-License-Identifier: BUSL-1.1

// Package fdtable sizes the file descriptor table of forked processes.
//
// Linux grows a process's table on demand. A multithreaded process that
// outgrows its table waits for an RCU grace period, which can take tens of
// milliseconds. A forked process starts with a table that covers the highest
// descriptor open in its parent at the fork, and keeps that size across exec.
// A parent that holds a high descriptor through the fork gives the child the
// larger table without that wait.
package fdtable

import (
	"fmt"
	"os"
	"strconv"
)

// DefaultSlots is the table size every process starts with.
const DefaultSlots = 64

// MaxSlots bounds the table size a caller can ask for.
const MaxSlots = 1 << 16

// Reserve opens one close-on-exec descriptor at slot slots-1 or above. A
// process forked while it is open starts with a table of at least slots
// entries, and exec closes the descriptor in it. Reserve returns nil when
// slots is within DefaultSlots or the platform has no such table. slots is
// capped at RLIMIT_NOFILE.
//
// The first Reserve above the current table size grows the caller's own
// table, which waits for one grace period in a multithreaded process.
func Reserve(slots int) (*os.File, error) {
	if slots <= DefaultSlots {
		return nil, nil
	}
	if slots > MaxSlots {
		return nil, fmt.Errorf("fd table slots %d above the maximum %d", slots, MaxSlots)
	}
	return reserve(slots)
}

// ParseSlots reads a table size from a configuration string. An empty string
// is zero.
func ParseSlots(s string) (int, error) {
	if s == "" {
		return 0, nil
	}
	slots, err := strconv.Atoi(s)
	if err != nil || slots < 0 || slots > MaxSlots {
		return 0, fmt.Errorf("invalid fd table slots %q: want a number from 0 to %d", s, MaxSlots)
	}
	return slots, nil
}
