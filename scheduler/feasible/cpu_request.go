// Copyright IBM Corp. 2015, 2026
// SPDX-License-Identifier: BUSL-1.1

package feasible

import (
	"math"
	"strconv"

	"github.com/hashicorp/nomad/nomad/structs"
)

const (
	// TaskMetaCPURequest is the task meta key for a CPU request. Its value is
	// a positive whole number in the unit of resources.cpu, and states the
	// CPU that the task needs on a node that does not overcommit.
	TaskMetaCPURequest = "scheduler.cpu_request"

	// NodeMetaCPURequestScale is the node meta key for the node's CPU request
	// scale. Its value is a number of 1 or more: the units of the node's
	// advertised CPU that one unit of a CPU request costs. A node that
	// advertises four times its physical CPU publishes 4.
	NodeMetaCPURequestScale = "scheduler.cpu_request_scale"

	// maxCPURequest and maxCPURequestScale bound the two values so that
	// their product is exact in a float64 and fits an int64.
	maxCPURequest      = math.MaxInt32
	maxCPURequestScale = 1024
)

// taskCPUShares returns the CPU that a task reserves on a node.
//
// A task reserves resources.cpu by default. Operators who overcommit CPU do
// so by advertising more CPU than a node has (cpu_total_compute), so the same
// resources.cpu is a different share of the physical CPU on nodes with
// different ratios.
//
// A task that states a CPU request in its meta reserves the request times the
// scale of the node, rounded up, on every node that publishes a scale. The
// request then reserves the same physical CPU on each of those nodes, and
// nodes with different ratios can share a cluster.
//
// A task without a request, a node without a scale, and a value that does not
// parse all reserve resources.cpu. That is also what a server without this
// rule reserves, so resources.cpu must stay a value that is safe on its own.
//
// The result is stored in the allocation like any other reservation. A node
// must not change its scale while it runs allocations, because an update in
// place computes the reservation again.
func taskCPUShares(task *structs.Task, node *structs.Node) int64 {
	shares := int64(task.Resources.CPU)

	request, ok := parseCPURequest(task.Meta[TaskMetaCPURequest])
	if !ok {
		return shares
	}
	scale, ok := parseCPURequestScale(node.Meta[NodeMetaCPURequestScale])
	if !ok {
		return shares
	}
	return int64(math.Ceil(float64(request) * scale))
}

func parseCPURequest(raw string) (int64, bool) {
	if raw == "" {
		return 0, false
	}
	request, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || request < 1 || request > maxCPURequest {
		return 0, false
	}
	return request, true
}

func parseCPURequestScale(raw string) (float64, bool) {
	if raw == "" {
		return 0, false
	}
	scale, err := strconv.ParseFloat(raw, 64)
	// The comparison is written so that NaN fails it.
	if err != nil || !(scale >= 1 && scale <= maxCPURequestScale) {
		return 0, false
	}
	return scale, true
}
