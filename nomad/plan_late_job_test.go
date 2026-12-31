// Copyright IBM Corp. 2015, 2026
// SPDX-License-Identifier: BUSL-1.1

package nomad

import (
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/hashicorp/nomad/ci"
	"github.com/hashicorp/nomad/nomad/mock"
	"github.com/hashicorp/nomad/nomad/structs"
	"github.com/hashicorp/nomad/testutil"
	"github.com/stretchr/testify/require"
)

func lateJobPlan(nodes ...*structs.Node) *structs.Plan {
	return lateJobPlanFor(mock.MinJob(), nodes...)
}

func lateJobPlanFor(job *structs.Job, nodes ...*structs.Node) *structs.Plan {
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

func lateJobMemory(p *structs.Plan, n *structs.Node, mb int64) {
	a := p.NodeAllocation[n.ID][0]
	a.AllocatedResources.Tasks[p.Job.TaskGroups[0].Tasks[0].Name].Memory.MemoryMB = mb
}

// lateJobGate pauses a plan between snapshot creation and Raft dispatch when
// its placement on node is rejected, then reports the node as bad or not.
type lateJobGate struct {
	NoopBadNodeTracker
	node          string
	bad           bool
	ready, resume chan struct{}
	paused, open  sync.Once
}

func (g *lateJobGate) Add(id string) bool {
	if id != g.node {
		return false
	}
	g.paused.Do(func() { close(g.ready) })
	<-g.resume
	return g.bad
}

type lateJobTest struct {
	t    *testing.T
	srv  *Server
	pl   *planner
	gate *lateJobGate
}

// lateJobDepths runs fn against one server at each pipeline depth.
func lateJobDepths(t *testing.T, fn func(t *testing.T, srv *Server, depth int)) {
	ci.Parallel(t)
	srv, cleanup := TestServer(t, func(c *Config) { c.NumSchedulers = 0 })
	defer cleanup()
	testutil.WaitForKeyring(t, srv.RPC, srv.Region())
	for _, depth := range []int{1, 2, 16} {
		t.Run(fmt.Sprintf("depth=%d", depth), func(t *testing.T) { fn(t, srv, depth) })
	}
}

// newLateJobTest starts a plan applier gated on a rejected placement on node.
func newLateJobTest(t *testing.T, srv *Server, depth int, node *structs.Node, bad bool) *lateJobTest {
	pl, err := newPlanner(srv)
	require.NoError(t, err)
	gate := &lateJobGate{node: node.ID, bad: bad, ready: make(chan struct{}), resume: make(chan struct{})}
	pl.badNodeTracker = gate
	pl.planQueue.SetEnabled(true)
	done := make(chan struct{})
	go func() { defer close(done); pl.planApply(depth) }()
	lt := &lateJobTest{t: t, srv: srv, pl: pl, gate: gate}
	t.Cleanup(func() { lt.resume(); pl.planQueue.SetEnabled(false); <-done })
	return lt
}

// register writes the plan's job and evaluation through Raft.
func (lt *lateJobTest) register(p *structs.Plan) *structs.Plan {
	eval := mock.Eval()
	eval.ID, eval.JobID, eval.Status = p.EvalID, p.Job.ID, structs.EvalStatusComplete
	_, idx, err := lt.srv.raftApply(structs.JobRegisterRequestType, &structs.JobRegisterRequest{Job: p.Job, Eval: eval})
	require.NoError(lt.t, err)
	p.SnapshotIndex = idx
	p.Job, err = lt.srv.State().JobByID(nil, p.Job.Namespace, p.Job.ID)
	require.NoError(lt.t, err)
	require.NotNil(lt.t, p.Job)
	return p
}

func (lt *lateJobTest) enqueue(p *structs.Plan) PlanFuture {
	f, err := lt.pl.planQueue.Enqueue(p)
	require.NoError(lt.t, err)
	return f
}

func (lt *lateJobTest) submit(p *structs.Plan) PlanFuture {
	return lt.enqueue(lt.register(p))
}

// pause returns once the gated plan holds a snapshot.
func (lt *lateJobTest) pause() {
	select {
	case <-lt.gate.ready:
	case <-time.After(5 * time.Second):
		lt.t.Fatal("waiting for gated plan")
	}
}

func (lt *lateJobTest) resume() { lt.gate.open.Do(func() { close(lt.gate.resume) }) }

// wait requires the plan to be answered well within the applier's 10s
// snapshot timeout.
func (lt *lateJobTest) wait(f PlanFuture) *structs.PlanResult {
	start := time.Now()
	res, err := f.Wait()
	require.NoError(lt.t, err)
	require.Less(lt.t, time.Since(start), 5*time.Second)
	return res
}

// live returns the node's committed allocations after checking that they fit.
func (lt *lateJobTest) live(node *structs.Node) []*structs.Allocation {
	live, err := lt.srv.State().AllocsByNodeTerminal(nil, node.ID, false)
	require.NoError(lt.t, err)
	fit, reason, _, err := structs.AllocsFit(node, live, nil, true)
	require.NoError(lt.t, err)
	require.True(lt.t, fit, reason)
	return live
}

// A job registers and is scheduled while the applier holds an older snapshot.
func TestPlanApply_LateJob(t *testing.T) {
	lateJobDepths(t, func(t *testing.T, srv *Server, depth int) {
		warm, node, missing := mock.Node(), mock.Node(), mock.Node()
		testRegisterNode(t, srv, warm)
		testRegisterNode(t, srv, node)
		lt := newLateJobTest(t, srv, depth, missing, false)
		seed := lt.submit(lateJobPlan(warm, missing))
		lt.pause()

		a, b := lateJobPlan(node), lateJobPlan(node)
		a.Priority, b.Priority = 60, 50
		lateJobMemory(a, node, 5000)
		lateJobMemory(b, node, 5000)
		first, second := lt.submit(a), lt.submit(b)
		lt.resume()

		lt.wait(seed)
		ra, rb := lt.wait(first), lt.wait(second)
		live := lt.live(node)
		require.Len(t, live, 1)
		require.Equal(t, ra.AllocIndex, live[0].CreateIndex)
		require.True(t, rb.IsNoOp())
		require.Equal(t, []string{node.ID}, rb.RejectedNodes)
	})
}

// A dispatched plan fails to apply to the snapshot: its job gained a task group
// after the snapshot was taken, so the snapshot's job summary lacks the group.
func TestPlanApply_SnapshotRejectsPlan(t *testing.T) {
	lateJobDepths(t, func(t *testing.T, srv *Server, depth int) {
		warm, node, missing := mock.Node(), mock.Node(), mock.Node()
		testRegisterNode(t, srv, warm)
		testRegisterNode(t, srv, node)
		lt := newLateJobTest(t, srv, depth, missing, false)
		job := mock.MinJob()
		lt.wait(lt.submit(lateJobPlanFor(job)))
		seed := lt.submit(lateJobPlan(warm, missing))
		lt.pause()

		grown := job.Copy()
		group := grown.TaskGroups[0].Copy()
		group.Name = "late"
		grown.TaskGroups = append(grown.TaskGroups, group)
		a, b := lateJobPlanFor(grown, node), lateJobPlan(node)
		a.NodeAllocation[node.ID][0].TaskGroup = group.Name
		a.Priority, b.Priority = 60, 50
		lateJobMemory(a, node, 5000)
		lateJobMemory(b, node, 5000)
		first, second := lt.submit(a), lt.submit(b)
		lt.resume()

		// The submitter gets the snapshot's error for a plan that committed.
		lt.wait(seed)
		_, err := first.Wait()
		require.ErrorContains(t, err, "unable to find task group")
		rb := lt.wait(second)
		require.True(t, rb.IsNoOp())
		require.Equal(t, []string{node.ID}, rb.RejectedNodes)
		live := lt.live(node)
		require.Len(t, live, 1)
		require.Equal(t, a.NodeAllocation[node.ID][0].ID, live[0].ID)

		rc := lt.wait(lt.submit(lateJobPlan(node)))
		require.Len(t, rc.NodeAllocation[node.ID], 1)
	})
}

// The snapshot and the FSM both reject a plan that marks an unregistered node
// ineligible. The failed write publishes no index, and no other write follows
// it, so a later plan that waited for its index would time out.
func TestPlanApply_RejectedPlanDoesNotStall(t *testing.T) {
	lateJobDepths(t, func(t *testing.T, srv *Server, depth int) {
		node, missing := mock.Node(), mock.Node()
		testRegisterNode(t, srv, node)
		lt := newLateJobTest(t, srv, depth, missing, true)
		lt.resume()
		healthy := lt.register(lateJobPlan(node))

		_, err := lt.submit(lateJobPlan(missing)).Wait()
		require.ErrorContains(t, err, "node not found")

		res := lt.wait(lt.enqueue(healthy))
		require.Len(t, res.NodeAllocation[node.ID], 1)
		require.Len(t, lt.live(node), 1)
	})
}

// The FSM alone rejects a plan: the node it marks ineligible deregisters after
// the snapshot was taken. The snapshot then holds a stop that did not commit.
func TestPlanApply_FSMRejectsPlan(t *testing.T) {
	lateJobDepths(t, func(t *testing.T, srv *Server, depth int) {
		node, gone := mock.Node(), mock.Node()
		testRegisterNode(t, srv, node)
		testRegisterNode(t, srv, gone)
		lt := newLateJobTest(t, srv, depth, gone, true)
		running := lateJobPlan(node)
		lateJobMemory(running, node, 5000)
		lt.wait(lt.submit(running))
		alloc := running.NodeAllocation[node.ID][0]
		b := lt.register(lateJobPlan(node))
		lateJobMemory(b, node, 5000)

		a := lateJobPlanFor(running.Job, gone)
		lateJobMemory(a, gone, 1<<20)
		a.AppendStoppedAlloc(alloc, "replaced", "", "")
		first := lt.submit(a)
		lt.pause()
		_, _, err := srv.raftApply(structs.NodeBatchDeregisterRequestType, &structs.NodeBatchDeregisterRequest{
			NodeIDs:      []string{gone.ID},
			WriteRequest: structs.WriteRequest{Region: "global"},
		})
		require.NoError(t, err)
		lt.resume()
		_, err = first.Wait()
		require.ErrorContains(t, err, "node not found")

		// A plan the scheduler built on older state must not use the capacity
		// of the uncommitted stop.
		rb := lt.wait(lt.enqueue(b))
		require.True(t, rb.IsNoOp())
		require.Equal(t, []string{node.ID}, rb.RejectedNodes)
		live := lt.live(node)
		require.Len(t, live, 1)
		require.Equal(t, alloc.ID, live[0].ID)
	})
}

func TestPlanApply_OptimisticJobGuard(t *testing.T) {
	ci.Parallel(t)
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
