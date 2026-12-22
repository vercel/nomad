// Copyright IBM Corp. 2015, 2026
// SPDX-License-Identifier: MPL-2.0

package executor

import (
	"fmt"
	"os"
	"strconv"
	"strings"
)

// FDTableSlotsEnv is the task environment variable that asks for a file
// descriptor table of at least that many entries when the task starts. A
// task that opens more than 64 descriptors early sets it to skip the wait a
// multithreaded process pays to grow its table.
const FDTableSlotsEnv = "NOMAD_TASK_FD_TABLE_SLOTS"

const (
	// defaultFDTableSlots is the table size every process starts with.
	defaultFDTableSlots = 64

	// maxFDTableSlots bounds the table size a task can ask for.
	maxFDTableSlots = 1 << 16
)

// fdTableSlots returns the table size the task environment asks for, zero
// when it asks for none.
func fdTableSlots(env []string) (int, error) {
	value := ""
	for _, kv := range env {
		if v, ok := strings.CutPrefix(kv, FDTableSlotsEnv+"="); ok {
			value = v
		}
	}
	if value == "" {
		return 0, nil
	}
	slots, err := strconv.Atoi(value)
	if err != nil || slots < 0 || slots > maxFDTableSlots {
		return 0, fmt.Errorf("invalid fd table slots %q: want a number from 0 to %d", value, maxFDTableSlots)
	}
	return slots, nil
}

// growTaskFDTable makes the task start on the descriptor table its
// environment asks for, capped at the executor's descriptor limit. The
// forked child grows its own table before exec, while it is single-threaded
// and growth does not wait. An invalid request logs a warning and the task
// starts on the default table.
//
// The growth relies on where Go's fork child places its error pipe: one
// above the highest descriptor slot of the command, close-on-exec. The slots
// declared here are nil, so the child closes them and exec closes the pipe.
func (e *UniversalExecutor) growTaskFDTable(env []string) {
	slots, err := fdTableSlots(env)
	if err != nil {
		e.logger.Warn("ignoring fd table slots of task", "error", err)
		return
	}
	slots = min(slots, fdTableSlotsLimit())
	if slots <= defaultFDTableSlots {
		return
	}
	// Slots 0 to slots-3 put the error pipe at slots-1.
	e.childCmd.ExtraFiles = make([]*os.File, slots-5)
	e.logger.Debug("task starts with fd table slots", "slots", slots)
}
