// Copyright IBM Corp. 2015, 2026
// SPDX-License-Identifier: MPL-2.0

package executor

import (
	"testing"

	"github.com/hashicorp/nomad/ci"
	"github.com/shoenig/test/must"
)

func TestFDTableSlots(t *testing.T) {
	ci.Parallel(t)

	slots, err := fdTableSlots([]string{"PATH=/bin", "NOMAD_TASK_NAME=web"})
	must.NoError(t, err)
	must.Zero(t, slots)

	// The last assignment wins, as it does in the task's own environment.
	slots, err = fdTableSlots([]string{FDTableSlotsEnv + "=128", "PATH=/bin", FDTableSlotsEnv + "=256"})
	must.NoError(t, err)
	must.Eq(t, 256, slots)

	_, err = fdTableSlots([]string{FDTableSlotsEnv + "=lots"})
	must.Error(t, err)
}
