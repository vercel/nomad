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
func taskCPUShares(task *structs.Task, request int64, hasRequest bool, node *structs.Node) int64 {
	shares := int64(task.Resources.CPU)
	if !hasRequest {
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

// taskCPURequest returns the CPU request of a task. The request is read from
// the meta of the task, of its group, or of the job, in that order, which is
// how the meta of a task is combined everywhere else. A change of the
// combined meta is never an in-place update, so an allocation that is
// updated in place has the request that it was placed with.
func taskCPURequest(jobMeta map[string]string, tg *structs.TaskGroup, task *structs.Task) (int64, bool) {
	for _, meta := range []map[string]string{task.Meta, tg.Meta, jobMeta} {
		if raw, ok := meta[taskMetaCPURequest]; ok {
			return parseCPURequest(raw)
		}
	}
	return 0, false
}

// taskCPUShares returns the CPU that a task reserves on a node, for a new
// placement and for an in-place update.
//
// An in-place update of a task with a CPU request keeps the CPU that the
// allocation reserved for the task when it was placed. That value came from
// the scale of the node at that time and from the server that placed it. The
// client does not resize a running task, and the plan applier does not check
// the fit of a plan that only updates allocations in place, so the update
// must neither change the value nor fail because a value computed again
// would not fit.
func (iter *BinPackIterator) taskCPUShares(task *structs.Task, node *structs.Node) int64 {
	request, hasRequest := taskCPURequest(iter.jobMeta, iter.taskGroup, task)
	if alloc := iter.inPlaceAlloc; hasRequest && alloc != nil && alloc.AllocatedResources != nil {
		if tr := alloc.AllocatedResources.Tasks[task.Name]; tr != nil {
			return tr.Cpu.CpuShares
		}
	}
	return taskCPUShares(task, request, hasRequest, node)
}

// parseCPURequest accepts plain decimal digits from 1 to 2^31-1.
func parseCPURequest(raw string) (int64, bool) {
	if !isDigits(raw) {
		return 0, false
	}
	// Leading zeros do not count toward the length that keeps ParseInt
	// inside an int64.
	raw = strings.TrimLeft(raw, "0")
	if raw == "" || len(raw) > 10 {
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
	if !isDigits(whole) {
		return 0, 0, false
	}
	if whole = strings.TrimLeft(whole, "0"); len(whole) > 4 {
		return 0, 0, false
	}
	if hasFraction && (!isDigits(fraction) || len(fraction) > cpuRequestScaleDigits) {
		return 0, 0, false
	}

	den = 1
	for range fraction {
		den *= 10
	}
	// whole can be empty here ("0.5"); the bounds below reject it.
	num, err := strconv.ParseInt("0"+whole+fraction, 10, 64)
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
