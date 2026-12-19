// Copyright IBM Corp. 2015, 2026
// SPDX-License-Identifier: BUSL-1.1

//go:build !linux

package fdtable

import "os"

func reserve(int) (*os.File, error) {
	return nil, nil
}
