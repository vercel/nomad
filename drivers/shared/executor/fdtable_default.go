// Copyright IBM Corp. 2015, 2026
// SPDX-License-Identifier: MPL-2.0

//go:build !linux

package executor

// fdTableSlotsLimit is zero: tasks start on the default descriptor table on
// this platform.
func fdTableSlotsLimit() int {
	return 0
}
