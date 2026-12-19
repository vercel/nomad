// Copyright IBM Corp. 2015, 2026
// SPDX-License-Identifier: BUSL-1.1

package client

import (
	"runtime"
	"testing"

	"github.com/hashicorp/nomad/helper/testlog"
	"github.com/shoenig/test/must"
)

func TestReserveFDTableSlots(t *testing.T) {
	logger := testlog.HCLogger(t)

	t.Setenv(FDTableSlotsEnv, "")
	f, err := reserveFDTableSlots(logger)
	must.NoError(t, err)
	must.Nil(t, f)

	t.Setenv(FDTableSlotsEnv, "lots")
	f, err = reserveFDTableSlots(logger)
	must.Error(t, err)
	must.Nil(t, f)

	if runtime.GOOS != "linux" {
		return
	}
	t.Setenv(FDTableSlotsEnv, "256")
	f, err = reserveFDTableSlots(logger)
	must.NoError(t, err)
	must.NotNil(t, f)
	defer f.Close()
	must.GreaterEq(t, 255, int(f.Fd()))
}
