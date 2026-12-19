// Copyright IBM Corp. 2015, 2026
// SPDX-License-Identifier: MPL-2.0

package executor

import (
	"strings"
	"time"

	"github.com/hashicorp/nomad/drivers/shared/fdtable"
)

// FDTableSlotsEnv is the task environment variable that asks for a file
// descriptor table of at least that many entries when the task starts. A
// task that opens more than 64 descriptors early sets it to skip the wait a
// multithreaded process pays to grow its table.
const FDTableSlotsEnv = "NOMAD_TASK_FD_TABLE_SLOTS"

// fdTableSlots returns the table size the task environment asks for, zero
// when it asks for none.
func fdTableSlots(env []string) (int, error) {
	value := ""
	for _, kv := range env {
		if v, ok := strings.CutPrefix(kv, FDTableSlotsEnv+"="); ok {
			value = v
		}
	}
	return fdtable.ParseSlots(value)
}

// reserveFDTableSlots holds a descriptor table reservation for the task
// about to fork and returns the function that drops it. A reservation that
// fails does not fail the task: it starts on the default table.
func (e *UniversalExecutor) reserveFDTableSlots(env []string) func() {
	slots, err := fdTableSlots(env)
	if err != nil {
		e.logger.Warn("ignoring fd table slots of task", "error", err)
		return func() {}
	}
	start := time.Now()
	reservation, err := fdtable.Reserve(slots)
	if err != nil {
		e.logger.Warn("failed to reserve fd table slots for task", "slots", slots, "error", err)
		return func() {}
	}
	if reservation == nil {
		return func() {}
	}
	e.logger.Debug("reserved fd table slots for task", "slots", slots, "duration", time.Since(start))
	return func() { _ = reservation.Close() }
}
