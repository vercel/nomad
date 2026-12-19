// Copyright IBM Corp. 2015, 2026
// SPDX-License-Identifier: BUSL-1.1

package feasible

import (
	"testing"

	"github.com/hashicorp/nomad/ci"
	"github.com/hashicorp/nomad/nomad/structs"
	"github.com/hashicorp/nomad/scheduler/tests"
	"github.com/shoenig/test/must"
)

func TestTaskCPUShares(t *testing.T) {
	ci.Parallel(t)

	const cpu = 16000

	cases := []struct {
		name    string
		request string
		scale   string
		exp     int64
	}{
		{name: "no request and no scale", exp: cpu},
		{name: "request without a node scale", request: "1600", exp: cpu},
		{name: "node scale without a request", scale: "4", exp: cpu},
		{name: "request times scale", request: "1600", scale: "4", exp: 6400},
		{name: "fractional scale", request: "1600", scale: "4.5", exp: 7200},
		{name: "rounds up", request: "1001", scale: "4.5", exp: 4505},
		{name: "scale of one", request: "1600", scale: "1", exp: 1600},
		{name: "may exceed resources.cpu", request: "12800", scale: "4.5", exp: 57600},
		{name: "largest values", request: "2147483647", scale: "1024", exp: 2147483647 * 1024},

		{name: "request is not a number", request: "many", scale: "4", exp: cpu},
		{name: "request is not whole", request: "1600.5", scale: "4", exp: cpu},
		{name: "request of zero", request: "0", scale: "4", exp: cpu},
		{name: "negative request", request: "-1600", scale: "4", exp: cpu},
		{name: "request too large", request: "2147483648", scale: "4", exp: cpu},

		{name: "scale is not a number", request: "1600", scale: "four", exp: cpu},
		{name: "scale below one", request: "1600", scale: "0.5", exp: cpu},
		{name: "scale of zero", request: "1600", scale: "0", exp: cpu},
		{name: "negative scale", request: "1600", scale: "-4", exp: cpu},
		{name: "scale is NaN", request: "1600", scale: "NaN", exp: cpu},
		{name: "scale is infinite", request: "1600", scale: "+Inf", exp: cpu},
		{name: "scale too large", request: "1600", scale: "1025", exp: cpu},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			task := &structs.Task{
				Name:      "web",
				Resources: &structs.Resources{CPU: cpu},
			}
			if tc.request != "" {
				task.Meta = map[string]string{TaskMetaCPURequest: tc.request}
			}
			node := &structs.Node{}
			if tc.scale != "" {
				node.Meta = map[string]string{NodeMetaCPURequestScale: tc.scale}
			}

			must.Eq(t, tc.exp, taskCPUShares(task, node))
		})
	}
}

// TestBinPackIterator_CPURequest asserts that a task with a CPU request
// reserves the request times the scale of each node, that fit is checked
// against that value, and that a node without a scale keeps resources.cpu.
func TestBinPackIterator_CPURequest(t *testing.T) {
	ci.Parallel(t)

	node := func(compute int, scale string) *RankedNode {
		legacyCpu, processors := tests.CpuResources(compute)
		n := &structs.Node{
			NodeResources: &structs.NodeResources{
				Processors: processors,
				Cpu:        legacyCpu,
				Memory:     structs.NodeMemoryResources{MemoryMB: 4096},
			},
			ReservedResources: &structs.NodeReservedResources{},
		}
		if scale != "" {
			n.Meta = map[string]string{NodeMetaCPURequestScale: scale}
		}
		return &RankedNode{Node: n}
	}

	rank := func(t *testing.T, nodes []*RankedNode, cpu int, request string) []*RankedNode {
		_, ctx := MockContext(t)
		task := &structs.Task{
			Name:      "web",
			Resources: &structs.Resources{CPU: cpu, MemoryMB: 256},
		}
		if request != "" {
			task.Meta = map[string]string{TaskMetaCPURequest: request}
		}
		binp := NewBinPackIterator(ctx, NewStaticRankIterator(ctx, nodes), false, 0)
		binp.SetTaskGroup(&structs.TaskGroup{
			EphemeralDisk: &structs.EphemeralDisk{},
			Tasks:         []*structs.Task{task},
		})
		binp.SetSchedulerConfiguration(testSchedulerConfig)
		return collectRanked(binp)
	}

	t.Run("reserves the request times the scale of each node", func(t *testing.T) {
		// Both nodes have 1000 units of physical CPU. One advertises four
		// times that, the other four and a half times.
		nodes := []*RankedNode{node(4000, "4"), node(4500, "4.5")}

		out := rank(t, nodes, 2000, "500")
		must.Len(t, 2, out)
		must.Eq(t, 2000, out[0].TaskResources["web"].Cpu.CpuShares)
		must.Eq(t, 2250, out[1].TaskResources["web"].Cpu.CpuShares)
	})

	t.Run("a node without a scale reserves resources.cpu", func(t *testing.T) {
		nodes := []*RankedNode{node(4000, ""), node(4000, "4")}

		out := rank(t, nodes, 2000, "250")
		must.Len(t, 2, out)
		must.Eq(t, 2000, out[0].TaskResources["web"].Cpu.CpuShares)
		must.Eq(t, 1000, out[1].TaskResources["web"].Cpu.CpuShares)
	})

	t.Run("a task without a request reserves resources.cpu", func(t *testing.T) {
		nodes := []*RankedNode{node(4000, "4")}

		out := rank(t, nodes, 2000, "")
		must.Len(t, 1, out)
		must.Eq(t, 2000, out[0].TaskResources["web"].Cpu.CpuShares)
	})

	t.Run("a lower request fits where resources.cpu does not", func(t *testing.T) {
		nodes := []*RankedNode{node(4000, "4"), node(4000, "")}

		out := rank(t, nodes, 8000, "500")
		must.Len(t, 1, out)
		must.Eq(t, nodes[0], out[0])
		must.Eq(t, 2000, out[0].TaskResources["web"].Cpu.CpuShares)
	})

	t.Run("a higher request does not fit where resources.cpu does", func(t *testing.T) {
		nodes := []*RankedNode{node(4000, "4"), node(4000, "")}

		out := rank(t, nodes, 2000, "1200")
		must.Len(t, 1, out)
		must.Eq(t, nodes[1], out[0])
		must.Eq(t, 2000, out[0].TaskResources["web"].Cpu.CpuShares)
	})
}
