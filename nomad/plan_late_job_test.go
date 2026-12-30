// Copyright IBM Corp. 2015, 2026
// SPDX-License-Identifier: BUSL-1.1

package nomad

import (
	"fmt"
	"testing"
	"time"

	"github.com/hashicorp/nomad/nomad/mock"
	"github.com/hashicorp/nomad/nomad/structs"
	"github.com/hashicorp/nomad/testutil"
	"github.com/stretchr/testify/require"
)

func lateJobPlan(nodes ...*structs.Node) *structs.Plan {
	job := mock.MinJob()
	eval := mock.Eval()
	eval.JobID = job.ID
	p := eval.MakePlan(job)
	for _, n := range nodes {
		a := mock.MinAllocForJob(job)
		a.NodeID, a.EvalID = n.ID, eval.ID
		p.AppendAlloc(a, nil)
	}
	return p
}

// Pause a partial plan between snapshot creation and Raft dispatch.
type lateJobGate struct {
	NoopBadNodeTracker
	missing       string
	ready, resume chan struct{}
}

func (g *lateJobGate) Add(id string) bool {
	if id == g.missing {
		close(g.ready)
		<-g.resume
	}
	return false
}

func TestPlanApply_LateJob(t *testing.T) {
	srv, cleanup := TestServer(t, nil)
	defer cleanup()
	testutil.WaitForKeyring(t, srv.RPC, srv.Region())
	for _, depth := range []int{1, 2, 16} {
		t.Run(fmt.Sprintf("depth=%d", depth), func(t *testing.T) {
			testLateJob(t, srv, depth)
		})
	}
}

func testLateJob(t *testing.T, srv *Server, depth int) {
	warm, node, missing := mock.Node(), mock.Node(), mock.Node()
	testRegisterNode(t, srv, warm)
	testRegisterNode(t, srv, node)
	pl, err := newPlanner(srv)
	require.NoError(t, err)
	gate := &lateJobGate{missing: missing.ID, ready: make(chan struct{}), resume: make(chan struct{})}
	pl.badNodeTracker = gate
	pl.planQueue.SetEnabled(true)
	enqueue := func(p *structs.Plan) PlanFuture {
		eval := mock.Eval()
		eval.ID, eval.JobID, eval.Status = p.EvalID, p.Job.ID, structs.EvalStatusComplete
		_, idx, err := srv.raftApply(structs.JobRegisterRequestType, &structs.JobRegisterRequest{Job: p.Job, Eval: eval})
		require.NoError(t, err)
		p.SnapshotIndex = idx
		p.Job, err = srv.State().JobByID(nil, p.Job.Namespace, p.Job.ID)
		require.NoError(t, err)
		require.NotNil(t, p.Job)
		f, err := pl.planQueue.Enqueue(p)
		require.NoError(t, err)
		return f
	}
	seed := enqueue(lateJobPlan(warm, missing))
	done := make(chan struct{})
	go func() { defer close(done); pl.planApply(depth) }()
	defer func() { pl.planQueue.SetEnabled(false); <-done }()
	var first, second PlanFuture
	func() {
		defer close(gate.resume)
		select {
		case <-gate.ready:
		case <-time.After(5 * time.Second):
			t.Fatal("waiting for partial plan")
		}
		a, b := lateJobPlan(node), lateJobPlan(node)
		a.Priority, b.Priority = 60, 50
		for _, p := range []*structs.Plan{a, b} {
			alloc := p.NodeAllocation[node.ID][0]
			alloc.AllocatedResources.Tasks[p.Job.TaskGroups[0].Tasks[0].Name].Memory.MemoryMB = 5000
		}
		first, second = enqueue(a), enqueue(b)
	}()
	_, err = seed.Wait()
	require.NoError(t, err)
	a, err := first.Wait()
	require.NoError(t, err)
	b, err := second.Wait()
	require.NoError(t, err)
	live, err := srv.State().AllocsByNode(nil, node.ID)
	require.NoError(t, err)
	fit, reason, _, err := structs.AllocsFit(node, live, nil, true)
	require.NoError(t, err)
	t.Logf("indexes %d, %d; committed %d; fit=%t %s", a.AllocIndex, b.AllocIndex, len(live), fit, reason)
	require.True(t, fit, reason)
	require.Len(t, live, 1)
	require.Equal(t, a.AllocIndex, live[0].CreateIndex)
	require.True(t, b.IsNoOp())
	require.Equal(t, []string{node.ID}, b.RejectedNodes)
}

func TestPlanApply_OptimisticJobGuard(t *testing.T) {
	for _, stopped := range []bool{false, true} {
		store := testStateStore(t)
		node := mock.Node()
		p := lateJobPlan(node)
		if stopped {
			old := p.Job.Copy()
			old.Stop = true
			require.NoError(t, store.UpsertJob(structs.MsgTypeTestSetup, 100, nil, old))
		}
		snap, err := store.Snapshot()
		require.NoError(t, err)
		allocs := p.NodeAllocation[node.ID]
		req := structs.ApplyPlanResultsRequest{Job: p.Job, AllocsUpdated: allocs}
		require.NoError(t, snap.UpsertPlanResultsOptimistic(101, req))
		reserved, err := snap.AllocByID(nil, allocs[0].ID)
		require.NoError(t, err)
		require.NotNil(t, reserved)
		req.AllocsUpdated = []*structs.Allocation{allocs[0].Copy()}
		require.NoError(t, store.UpsertPlanResults(structs.ApplyPlanResultsRequestType, 101, &req))
		canonical, err := store.AllocByID(nil, allocs[0].ID)
		require.NoError(t, err)
		require.Nil(t, canonical)
	}
}
