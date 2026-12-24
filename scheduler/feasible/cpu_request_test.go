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
		{name: "a decimal that is not a binary fraction", request: "100", scale: "1.1", exp: 110},
		{name: "another one", request: "1600", scale: "4.4", exp: 7040},
		{name: "six digits after the point", request: "1000000", scale: "1.000001", exp: 1000001},
		{name: "leading and trailing zeros", request: "0100", scale: "04.50", exp: 450},
		{name: "many leading zeros", request: "00000000000100", scale: "0000004.5", exp: 450},
		{name: "largest scale", request: "10", scale: "1024.000000", exp: 10240},
		{name: "scale of one", request: "1600", scale: "1", exp: 1600},
		{name: "may exceed resources.cpu", request: "12800", scale: "4.5", exp: 57600},
		{name: "largest values", request: "2147483647", scale: "1024", exp: 2147483647 * 1024},

		{name: "request is not a number", request: "many", scale: "4", exp: cpu},
		{name: "request is not whole", request: "1600.5", scale: "4", exp: cpu},
		{name: "request of zero", request: "0", scale: "4", exp: cpu},
		{name: "negative request", request: "-1600", scale: "4", exp: cpu},
		{name: "request too large", request: "2147483648", scale: "4", exp: cpu},
		{name: "request with a sign", request: "+1600", scale: "4", exp: cpu},
		{name: "request with an exponent", request: "16e2", scale: "4", exp: cpu},
		{name: "request with a space", request: " 1600", scale: "4", exp: cpu},
		{name: "request with a separator", request: "1_600", scale: "4", exp: cpu},

		{name: "scale is not a number", request: "1600", scale: "four", exp: cpu},
		{name: "scale below one", request: "1600", scale: "0.5", exp: cpu},
		{name: "scale of zero", request: "1600", scale: "0", exp: cpu},
		{name: "negative scale", request: "1600", scale: "-4", exp: cpu},
		{name: "scale is NaN", request: "1600", scale: "NaN", exp: cpu},
		{name: "scale is infinite", request: "1600", scale: "+Inf", exp: cpu},
		{name: "scale too large", request: "1600", scale: "1025", exp: cpu},
		{name: "scale just above the largest", request: "1600", scale: "1024.000001", exp: cpu},
		{name: "scale just below one", request: "1600", scale: "0.999999", exp: cpu},
		{name: "scale of zero with a fraction", request: "1600", scale: "0.5", exp: cpu},
		{name: "request of only zeros", request: "000", scale: "4", exp: cpu},
		{name: "scale with seven digits after the point", request: "1600", scale: "4.0000001", exp: cpu},
		{name: "scale with a sign", request: "1600", scale: "+4", exp: cpu},
		{name: "scale with an exponent", request: "1600", scale: "4e0", exp: cpu},
		{name: "scale in hexadecimal", request: "1600", scale: "0x1p2", exp: cpu},
		{name: "scale with a separator", request: "1600", scale: "4_5", exp: cpu},
		{name: "scale with a space", request: "1600", scale: "4 ", exp: cpu},
		{name: "scale without a whole part", request: "1600", scale: ".5", exp: cpu},
		{name: "scale without a fraction after the point", request: "1600", scale: "4.", exp: cpu},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			task := &structs.Task{
				Name:      "web",
				Resources: &structs.Resources{CPU: cpu},
			}
			if tc.request != "" {
				task.Meta = map[string]string{taskMetaCPURequest: tc.request}
			}
			node := &structs.Node{}
			if tc.scale != "" {
				node.Meta = map[string]string{nodeMetaCPURequestScale: tc.scale}
			}

			request, hasRequest := taskCPURequest(nil, &structs.TaskGroup{}, task)
			must.Eq(t, tc.exp, taskCPUShares(task, request, hasRequest, node))
		})
	}
}

// TestTaskCPURequest asserts that the request is read from the combined meta
// of the task: the task first, then its group, then the job.
func TestTaskCPURequest(t *testing.T) {
	ci.Parallel(t)

	meta := func(v string) map[string]string { return map[string]string{taskMetaCPURequest: v} }
	cases := []struct {
		name            string
		job, group, tsk map[string]string
		exp             int64
		ok              bool
	}{
		{name: "nowhere"},
		{name: "on the task", tsk: meta("300"), exp: 300, ok: true},
		{name: "on the group", group: meta("400"), exp: 400, ok: true},
		{name: "on the job", job: meta("500"), exp: 500, ok: true},
		{name: "the task wins", job: meta("500"), group: meta("400"), tsk: meta("300"), exp: 300, ok: true},
		{name: "the group wins over the job", job: meta("500"), group: meta("400"), exp: 400, ok: true},
		{name: "an invalid value on the task hides the group", group: meta("400"), tsk: meta("many")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			request, ok := taskCPURequest(tc.job, &structs.TaskGroup{Meta: tc.group}, &structs.Task{Meta: tc.tsk})
			must.Eq(t, tc.ok, ok)
			must.Eq(t, tc.exp, request)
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
			n.Meta = map[string]string{nodeMetaCPURequestScale: scale}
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
			task.Meta = map[string]string{taskMetaCPURequest: request}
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

	t.Run("a task that reserves cores is not affected", func(t *testing.T) {
		_, ctx := MockContext(t)
		task := &structs.Task{
			Name:      "web",
			Resources: &structs.Resources{Cores: 1, MemoryMB: 256},
			Meta:      map[string]string{taskMetaCPURequest: "300"},
		}
		nodes := []*RankedNode{node(4000, "4")}
		binp := NewBinPackIterator(ctx, NewStaticRankIterator(ctx, nodes), false, 0)
		binp.SetTaskGroup(&structs.TaskGroup{
			EphemeralDisk: &structs.EphemeralDisk{},
			Tasks:         []*structs.Task{task},
		})
		binp.SetSchedulerConfiguration(testSchedulerConfig)

		out := collectRanked(binp)
		must.Len(t, 1, out)
		must.Len(t, 1, out[0].TaskResources["web"].Cpu.ReservedCores)
		// The CPU of the reserved core, not 300 times 4.
		must.NotEq(t, 1200, out[0].TaskResources["web"].Cpu.CpuShares)
	})

	t.Run("a higher request does not fit where resources.cpu does", func(t *testing.T) {
		nodes := []*RankedNode{node(4000, "4"), node(4000, "")}

		out := rank(t, nodes, 2000, "1200")
		must.Len(t, 1, out)
		must.Eq(t, nodes[1], out[0])
		must.Eq(t, 2000, out[0].TaskResources["web"].Cpu.CpuShares)
	})
}
