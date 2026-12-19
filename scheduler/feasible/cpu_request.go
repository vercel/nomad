// Copyright IBM Corp. 2015, 2026
// SPDX-License-Identifier: BUSL-1.1

package feasible

import (
	"math"
	"strconv"
	"strings"

	"github.com/hashicorp/nomad/nomad/structs"
)

const (
	// taskMetaCPURequest is the task meta key for a CPU request. Its value is
	// a positive whole number in the unit of resources.cpu, and states the
	// CPU that the task needs on a node that does not overcommit.
	taskMetaCPURequest = "scheduler.cpu_request"

	// nodeMetaCPURequestScale is the node meta key for the node's CPU request
	// scale. Its value is a decimal number from 1 to 1024: the units of the
	// node's advertised CPU that one unit of a CPU request costs. A node that
	// advertises four times its physical CPU publishes 4.
	nodeMetaCPURequestScale = "scheduler.cpu_request_scale"

	maxCPURequest      = math.MaxInt32
	maxCPURequestScale = 1024

	// cpuRequestScaleDigits is how many digits a scale can have after the
	// decimal point.
	cpuRequestScaleDigits = 6
)

// taskCPUShares returns the CPU that a task reserves on a node.
//
// A task reserves resources.cpu by default. A task that states a CPU request
// in its meta reserves the request times the scale of the node, rounded up,
// on every node that publishes a scale. A request then reserves the same
// physical CPU on nodes that advertise their CPU with different ratios.
//
// A task without a request, a node without a scale, and a value that is not
// in the accepted form all reserve resources.cpu. That is also what a server
// without this rule reserves, so resources.cpu must stay a value that is safe
// on its own.
//
// The product is computed with whole numbers, so that 100 times 1.1 is 110.
func taskCPUShares(task *structs.Task, node *structs.Node) int64 {
	shares := int64(task.Resources.CPU)

	request, ok := parseCPURequest(task.Meta[taskMetaCPURequest])
	if !ok {
		return shares
	}
	num, den, ok := parseCPURequestScale(node.Meta[nodeMetaCPURequestScale])
	if !ok {
		return shares
	}
	// request is below 2^31 and num is at most 1024 * 10^6, so the product
	// fits an int64.
	return (request*num + den - 1) / den
}

// TaskHasCPURequest reports whether a task states a CPU request.
func TaskHasCPURequest(task *structs.Task) bool {
	_, ok := parseCPURequest(task.Meta[taskMetaCPURequest])
	return ok
}

// parseCPURequest accepts plain decimal digits from 1 to 2^31-1.
func parseCPURequest(raw string) (int64, bool) {
	if !isDigits(raw) || len(raw) > 10 {
		return 0, false
	}
	request, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || request < 1 || request > maxCPURequest {
		return 0, false
	}
	return request, true
}

// parseCPURequestScale accepts plain decimal digits with an optional
// fraction, such as "4" or "4.5", from 1 to 1024. It returns the scale as
// the fraction num/den. A scale below 1 is not accepted, so that a wrong
// value cannot make a node reserve less than a task states.
func parseCPURequestScale(raw string) (num, den int64, ok bool) {
	whole, fraction, hasFraction := strings.Cut(raw, ".")
	if !isDigits(whole) || len(whole) > 4 {
		return 0, 0, false
	}
	if hasFraction && (!isDigits(fraction) || len(fraction) > cpuRequestScaleDigits) {
		return 0, 0, false
	}

	den = 1
	for range fraction {
		den *= 10
	}
	num, err := strconv.ParseInt(whole+fraction, 10, 64)
	if err != nil || num < den || num > maxCPURequestScale*den {
		return 0, 0, false
	}
	return num, den, true
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}
