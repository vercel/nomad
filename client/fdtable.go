// Copyright IBM Corp. 2015, 2026
// SPDX-License-Identifier: BUSL-1.1

package client

import (
	"os"
	"time"

	hclog "github.com/hashicorp/go-hclog"
	"github.com/hashicorp/nomad/drivers/shared/fdtable"
)

// FDTableSlotsEnv is the agent environment variable that sets the file
// descriptor table size executors are born with. It is at least the largest
// NOMAD_TASK_FD_TABLE_SLOTS a task on this client asks for, so an executor
// never grows its own table to serve one.
const FDTableSlotsEnv = "NOMAD_CLIENT_FD_TABLE_SLOTS"

func reserveFDTableSlots(logger hclog.Logger) (*os.File, error) {
	slots, err := fdtable.ParseSlots(os.Getenv(FDTableSlotsEnv))
	if err != nil {
		return nil, err
	}
	start := time.Now()
	reservation, err := fdtable.Reserve(slots)
	if err != nil || reservation == nil {
		return nil, err
	}
	logger.Info("reserved fd table slots for executors", "slots", slots, "duration", time.Since(start))
	return reservation, nil
}
