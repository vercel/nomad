// Copyright IBM Corp. 2015, 2026
// SPDX-License-Identifier: BUSL-1.1

package nomad

import (
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	memdb "github.com/hashicorp/go-memdb"
	"github.com/hashicorp/go-metrics"
	"github.com/hashicorp/nomad/ci"
	"github.com/hashicorp/nomad/helper/testlog"
	"github.com/hashicorp/nomad/helper/uuid"
	"github.com/hashicorp/nomad/nomad/mock"
	"github.com/hashicorp/nomad/nomad/structs"
	"github.com/hashicorp/nomad/scheduler/feasible"
	"github.com/hashicorp/nomad/testutil"
	"github.com/hashicorp/raft"
	"github.com/shoenig/test/must"
	"github.com/stretchr/testify/require"
)

const (
	// workerPoolSize is the size of the worker pool
	workerPoolSize = 2
)

// planWaitFuture is used to wait for the Raft future to complete
func planWaitFuture(future raft.ApplyFuture) (uint64, error) {
	if err := future.Error(); err != nil {
		return 0, err
	}
	return future.Index(), nil
}

func testRegisterNode(t *testing.T, s *Server, n *structs.Node) {
	// Create the register request
	req := &structs.NodeRegisterRequest{
		Node:         n,
		WriteRequest: structs.WriteRequest{Region: "global"},
	}

	// Fetch the response
	var resp structs.NodeUpdateResponse
	if err := s.RPC("Node.Register", req, &resp); err != nil {
		t.Fatalf("err: %v", err)
	}
	if resp.Index == 0 {
		t.Fatalf("bad index: %d", resp.Index)
	}
}

// COMPAT 0.11: Tests the older unoptimized code path for applyPlan
func TestPlanApply_applyPlan(t *testing.T) {
	ci.Parallel(t)

	s1, cleanupS1 := TestServer(t, nil)
	defer cleanupS1()
	testutil.WaitForKeyring(t, s1.RPC, s1.Region())

	// Register node
	node := mock.Node()
	testRegisterNode(t, s1, node)

	// Register a fake deployment
	oldDeployment := mock.Deployment()
	must.NoError(t, s1.State().UpsertDeployment(900, oldDeployment))

	// Create a deployment
	dnew := mock.Deployment()

	// Create a deployment update for the old deployment id
	desiredStatus, desiredStatusDescription := "foo", "bar"
	updates := []*structs.DeploymentStatusUpdate{
		{
			DeploymentID:      oldDeployment.ID,
			Status:            desiredStatus,
			StatusDescription: desiredStatusDescription,
		},
	}

	// Register alloc, deployment and deployment update
	alloc := mock.Alloc()
	must.NoError(t, s1.State().UpsertJobSummary(1000, mock.JobSummary(alloc.JobID)))
	must.NoError(t, s1.State().UpsertJob(structs.MsgTypeTestSetup, 1001, nil, alloc.Job))

	// Create an eval
	eval := mock.Eval()
	eval.JobID = alloc.JobID
	must.NoError(t, s1.State().UpsertEvals(structs.MsgTypeTestSetup, 1, []*structs.Evaluation{eval}))

	planRes := &structs.PlanResult{
		NodeAllocation: map[string][]*structs.Allocation{
			node.ID: {alloc},
		},
		Deployment:        dnew,
		DeploymentUpdates: updates,
	}

	// Snapshot the state
	snap, err := s1.State().Snapshot()
	must.NoError(t, err)

	// Create the plan with a deployment
	plan := &structs.Plan{
		Job: alloc.Job,
		JobInfo: &structs.PlanJobTuple{
			Namespace: alloc.Namespace,
			ID:        alloc.Job.ID,
		},
		Deployment:        dnew,
		DeploymentUpdates: updates,
		EvalID:            eval.ID,
	}

	// Apply the plan
	future, err := s1.applyPlan(plan, planRes, snap)
	must.NoError(t, err)

	// Verify our optimistic snapshot is updated
	ws := memdb.NewWatchSet()
	allocOut, err := snap.AllocByID(ws, alloc.ID)
	must.NoError(t, err)
	must.NotNil(t, allocOut)

	deploymentOut, err := snap.DeploymentByID(ws, plan.Deployment.ID)
	must.NoError(t, err)
	must.NotNil(t, deploymentOut)

	// Check plan does apply cleanly
	index, err := planWaitFuture(future)
	must.NoError(t, err)
	must.NotNil(t, index)

	// Lookup the allocation
	fsmState := s1.fsm.State()
	allocOut, err = fsmState.AllocByID(ws, alloc.ID)
	must.NoError(t, err)
	must.NotNil(t, allocOut)
	must.True(t, allocOut.CreateTime > 0)
	must.True(t, allocOut.ModifyTime > 0)
	must.Eq(t, allocOut.CreateTime, allocOut.ModifyTime)

	// Lookup the new deployment
	dout, err := fsmState.DeploymentByID(ws, plan.Deployment.ID)
	must.NoError(t, err)
	must.NotNil(t, dout)

	// Lookup the updated deployment
	dout2, err := fsmState.DeploymentByID(ws, oldDeployment.ID)
	must.NoError(t, err)
	must.NotNil(t, dout2)
	must.Eq(t, desiredStatus, dout2.Status)
	must.Eq(t, desiredStatusDescription, dout2.StatusDescription)

	// Lookup updated eval
	evalOut, err := fsmState.EvalByID(ws, eval.ID)
	must.NoError(t, err)
	must.NotNil(t, evalOut)
	must.Eq(t, index, evalOut.ModifyIndex)

	// Evict alloc, Register alloc2
	allocEvict := new(structs.Allocation)
	*allocEvict = *alloc
	allocEvict.DesiredStatus = structs.AllocDesiredStatusEvict
	job := allocEvict.Job
	allocEvict.Job = nil
	alloc2 := mock.Alloc()
	must.NoError(t, s1.State().UpsertJobSummary(1500, mock.JobSummary(alloc2.JobID)))
	must.NoError(t, s1.State().UpsertJob(structs.MsgTypeTestSetup, 1501, nil, alloc2.Job))
	planRes = &structs.PlanResult{
		NodeUpdate: map[string][]*structs.Allocation{
			node.ID: {allocEvict},
		},
		NodeAllocation: map[string][]*structs.Allocation{
			node.ID: {alloc2},
		},
	}

	// Snapshot the state
	snap, err = s1.State().Snapshot()
	must.NoError(t, err)

	// Apply the plan
	plan = &structs.Plan{
		Job: job,
		JobInfo: &structs.PlanJobTuple{
			Namespace: job.Namespace,
			ID:        job.ID,
		},
		EvalID: eval.ID,
	}
	future, err = s1.applyPlan(plan, planRes, snap)
	must.NoError(t, err)

	// Check that our optimistic view is updated
	out, _ := snap.AllocByID(ws, allocEvict.ID)
	if out.DesiredStatus != structs.AllocDesiredStatusEvict && out.DesiredStatus != structs.AllocDesiredStatusStop {
		must.Eq(t, structs.AllocDesiredStatusEvict, out.DesiredStatus)
	}

	// Verify plan applies cleanly
	index, err = planWaitFuture(future)
	must.NoError(t, err)
	must.NotEq(t, 0, index)

	// Lookup the allocation
	allocOut, err = s1.fsm.State().AllocByID(ws, alloc.ID)
	must.NoError(t, err)
	if allocOut.DesiredStatus != structs.AllocDesiredStatusEvict && allocOut.DesiredStatus != structs.AllocDesiredStatusStop {
		must.Eq(t, structs.AllocDesiredStatusEvict, allocOut.DesiredStatus)
	}

	must.NotNil(t, allocOut.Job)
	must.True(t, allocOut.ModifyTime > 0)

	// Lookup the allocation
	allocOut, err = s1.fsm.State().AllocByID(ws, alloc2.ID)
	must.NoError(t, err)
	must.NotNil(t, allocOut)
	must.NotNil(t, allocOut.Job)
	must.Eq(t, alloc2.Job.ID, allocOut.Job.ID)
	must.Eq(t, alloc2.Job.Namespace, allocOut.Job.Namespace)

	// Lookup updated eval
	evalOut, err = fsmState.EvalByID(ws, eval.ID)
	must.NoError(t, err)
	must.NotNil(t, evalOut)
	must.Eq(t, index, evalOut.ModifyIndex)
}

func TestPlanApply_applyPlan_RequiresEmbeddedJob(t *testing.T) {
	ci.Parallel(t)

	srv, cleanup := TestServer(t, nil)
	defer cleanup()
	testutil.WaitForKeyring(t, srv.RPC, srv.Region())

	plan := &structs.Plan{
		JobInfo: &structs.PlanJobTuple{
			Namespace: "default",
			ID:        "example",
		},
		EvalID: uuid.Generate(),
	}
	planRes := &structs.PlanResult{}
	snap, err := srv.State().Snapshot()
	must.NoError(t, err)

	_, err = srv.applyPlan(plan, planRes, snap)
	must.EqError(t, err, "plan missing embedded job")
}

// Verifies that applyPlan properly updates the constituent objects in MemDB,
// when the plan contains normalized allocs.
func TestPlanApply_applyPlanWithNormalizedAllocs(t *testing.T) {
	ci.Parallel(t)

	s1, cleanupS1 := TestServer(t, func(c *Config) {
		c.Build = "1.4.0"
	})
	defer cleanupS1()
	testutil.WaitForKeyring(t, s1.RPC, s1.Region())

	// Register node
	node := mock.Node()
	testRegisterNode(t, s1, node)

	// Register a fake deployment
	oldDeployment := mock.Deployment()
	if err := s1.State().UpsertDeployment(900, oldDeployment); err != nil {
		t.Fatalf("UpsertDeployment failed: %v", err)
	}

	// Create a deployment
	dnew := mock.Deployment()

	// Create a deployment update for the old deployment id
	desiredStatus, desiredStatusDescription := "foo", "bar"
	updates := []*structs.DeploymentStatusUpdate{
		{
			DeploymentID:      oldDeployment.ID,
			Status:            desiredStatus,
			StatusDescription: desiredStatusDescription,
		},
	}

	// Register allocs, deployment and deployment update
	alloc := mock.Alloc()
	stoppedAlloc := mock.Alloc()
	stoppedAllocDiff := &structs.Allocation{
		ID:                 stoppedAlloc.ID,
		DesiredDescription: "Desired Description",
		ClientStatus:       structs.AllocClientStatusLost,
	}
	preemptedAlloc := mock.Alloc()
	preemptedAllocDiff := &structs.Allocation{
		ID:                    preemptedAlloc.ID,
		PreemptedByAllocation: alloc.ID,
	}
	must.NoError(t, s1.State().UpsertJobSummary(1000, mock.JobSummary(alloc.JobID)))
	must.NoError(t, s1.State().UpsertJob(structs.MsgTypeTestSetup, 1001, nil, alloc.Job))
	must.NoError(t, s1.State().UpsertJob(structs.MsgTypeTestSetup, 1002, nil, stoppedAlloc.Job))
	must.NoError(t, s1.State().UpsertJob(structs.MsgTypeTestSetup, 1003, nil, preemptedAlloc.Job))
	must.NoError(t, s1.State().UpsertAllocs(structs.MsgTypeTestSetup, 1100, []*structs.Allocation{stoppedAlloc, preemptedAlloc}))

	// Create an eval
	eval := mock.Eval()
	eval.JobID = alloc.JobID
	if err := s1.State().UpsertEvals(structs.MsgTypeTestSetup, 1, []*structs.Evaluation{eval}); err != nil {
		t.Fatalf("err: %v", err)
	}

	timestampBeforeCommit := time.Now().UnixNano()
	planRes := &structs.PlanResult{
		NodeAllocation: map[string][]*structs.Allocation{
			node.ID: {alloc},
		},
		NodeUpdate: map[string][]*structs.Allocation{
			stoppedAlloc.NodeID: {stoppedAllocDiff},
		},
		NodePreemptions: map[string][]*structs.Allocation{
			preemptedAlloc.NodeID: {preemptedAllocDiff},
		},
		Deployment:        dnew,
		DeploymentUpdates: updates,
	}

	// Snapshot the state
	snap, err := s1.State().Snapshot()
	must.NoError(t, err)

	// Create the plan with a deployment
	plan := &structs.Plan{
		Job: alloc.Job,
		JobInfo: &structs.PlanJobTuple{
			Namespace: alloc.Job.Namespace,
			ID:        alloc.Job.ID,
		},
		Deployment:        dnew,
		DeploymentUpdates: updates,
		EvalID:            eval.ID,
	}
	must.NoError(t, s1.State().UpsertJob(structs.MsgTypeTestSetup, 1000, nil, alloc.Job))

	// Apply the plan
	future, err := s1.applyPlan(plan, planRes, snap)
	must.NoError(t, err)

	// Verify our optimistic snapshot is updated
	ws := memdb.NewWatchSet()
	allocOut, err := snap.AllocByID(ws, alloc.ID)
	must.NoError(t, err)
	must.NotNil(t, allocOut)

	deploymentOut, err := snap.DeploymentByID(ws, plan.Deployment.ID)
	must.NoError(t, err)
	must.NotNil(t, deploymentOut)

	// Check plan does apply cleanly
	index, err := planWaitFuture(future)
	must.NoError(t, err)
	must.NotEq(t, 0, index)

	// Lookup the allocation
	fsmState := s1.fsm.State()
	allocOut, err = fsmState.AllocByID(ws, alloc.ID)
	must.NoError(t, err)
	must.NotNil(t, allocOut)
	must.NotNil(t, allocOut.Job)
	must.Eq(t, alloc.Job.ID, allocOut.Job.ID)
	must.Eq(t, alloc.Job.Namespace, allocOut.Job.Namespace)
	must.True(t, allocOut.CreateTime > 0)
	must.True(t, allocOut.ModifyTime > 0)
	must.Eq(t, allocOut.CreateTime, allocOut.ModifyTime)

	// Verify stopped alloc diff applied cleanly
	updatedStoppedAlloc, err := fsmState.AllocByID(ws, stoppedAlloc.ID)
	must.NoError(t, err)
	must.NotNil(t, updatedStoppedAlloc)
	must.True(t, updatedStoppedAlloc.ModifyTime > timestampBeforeCommit)
	must.Eq(t, updatedStoppedAlloc.DesiredDescription, stoppedAllocDiff.DesiredDescription)
	must.Eq(t, updatedStoppedAlloc.ClientStatus, stoppedAllocDiff.ClientStatus)
	must.Eq(t, updatedStoppedAlloc.DesiredStatus, structs.AllocDesiredStatusStop)

	// Verify preempted alloc diff applied cleanly
	updatedPreemptedAlloc, err := fsmState.AllocByID(ws, preemptedAlloc.ID)
	must.NoError(t, err)
	must.NotNil(t, updatedPreemptedAlloc)
	must.True(t, updatedPreemptedAlloc.ModifyTime > timestampBeforeCommit)
	must.Eq(t, updatedPreemptedAlloc.DesiredDescription,
		"Preempted by alloc ID "+preemptedAllocDiff.PreemptedByAllocation)
	must.Eq(t, updatedPreemptedAlloc.DesiredStatus, structs.AllocDesiredStatusEvict)

	// Lookup the new deployment
	dout, err := fsmState.DeploymentByID(ws, plan.Deployment.ID)
	must.NoError(t, err)
	must.NotNil(t, dout)

	// Lookup the updated deployment
	dout2, err := fsmState.DeploymentByID(ws, oldDeployment.ID)
	must.NoError(t, err)
	must.NotNil(t, dout2)
	must.Eq(t, desiredStatus, dout2.Status)
	must.Eq(t, desiredStatusDescription, dout2.StatusDescription)

	// Lookup updated eval
	evalOut, err := fsmState.EvalByID(ws, eval.ID)
	must.NoError(t, err)
	must.NotNil(t, evalOut)
	must.Eq(t, index, evalOut.ModifyIndex)
}

func TestPlanApply_signAllocIdentities(t *testing.T) {
	// note: this is mutated by the method under test
	alloc := mockAlloc()

	signErr := errors.New("could not sign the thing")

	cases := []struct {
		name             string
		signer           *mockSigner
		expectErr        error
		callNum          int
		alloc            *structs.Allocation
		ns               *structs.Namespace
		expectedToken    string
		expectedKeyID    string
		additionalChecks func(*testing.T, *structs.IdentityClaims)
	}{
		{
			name: "signer error",
			signer: &mockSigner{
				nextErr: signErr,
			},
			expectErr: signErr,
			callNum:   1,
			alloc:     alloc,
			ns:        mock.Namespace(),
		},
		{
			name: "first signing",
			signer: &mockSigner{
				nextToken: "first-token",
				nextKeyID: "first-key",
			},
			callNum:       1,
			alloc:         alloc,
			ns:            mock.Namespace(),
			expectedToken: "first-token",
			expectedKeyID: "first-key",
		},
		{
			name: "second signing",
			signer: &mockSigner{
				nextToken: "dont-sign-token",
				nextKeyID: "dont-sign-key",
			},
			callNum:       0,
			alloc:         alloc,
			ns:            mock.Namespace(),
			expectedToken: "first-token",
			expectedKeyID: "first-key",
		},
		{
			name: "signing with additional claims",
			signer: &mockSigner{
				nextToken: "signed-this-token",
				nextKeyID: "signed-this-key",
			},
			callNum: 1,
			alloc: func() *structs.Allocation {
				alloc := mockAlloc()
				job := alloc.Job
				job.Meta = map[string]string{"customer": "important"}
				job.TaskGroups[0].Tasks[0].Identity = &structs.WorkloadIdentity{
					Name: structs.WorkloadIdentityDefaultName,
					ExtraClaims: []string{
						"customer_claim",
					},
				}
				return alloc
			}(),
			ns: &structs.Namespace{
				Name: "default",
				RequiredExtraClaims: map[string]string{
					"required_claim": "${job.namespace}",
				},
				OptionalExtraClaims: map[string]string{
					"customer_claim": "acct-${job.meta.customer}",
				},
			},
			expectedToken: "signed-this-token",
			expectedKeyID: "signed-this-key",
			expectErr:     nil,
			additionalChecks: func(t *testing.T, idClaims *structs.IdentityClaims) {
				must.Eq(t, "default", idClaims.ExtraClaims["required_claim"])
				must.Eq(t, "acct-important", idClaims.ExtraClaims["customer_claim"])
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {

			job := tc.alloc.Job
			taskName := job.TaskGroups[0].Tasks[0].Name

			err := signAllocIdentities(tc.signer, job, []*structs.Allocation{tc.alloc}, tc.ns, time.Now())

			if tc.expectErr != nil {
				must.Error(t, err)
				must.ErrorIs(t, err, tc.expectErr)
			} else {
				must.NoError(t, err)
				// assert mutations happened
				must.MapLen(t, 1, tc.alloc.SignedIdentities)
				// we should always keep the first signing
				must.Eq(t, tc.expectedToken, tc.alloc.SignedIdentities[taskName])
				must.Eq(t, tc.expectedKeyID, tc.alloc.SigningKeyID)
			}

			must.Len(t, tc.callNum, tc.signer.calls, must.Sprint("unexpected call count"))
			if tc.callNum > 0 {
				call := tc.signer.calls[tc.callNum-1]
				must.NotNil(t, call)
				must.Eq(t, call.AllocationID, tc.alloc.ID)
				must.Eq(t, call.Namespace, tc.alloc.Namespace)
				must.Eq(t, call.JobID, job.ID)
				must.Eq(t, call.TaskName, taskName)
				if tc.additionalChecks != nil {
					tc.additionalChecks(t, call)
				}
			}
		})
	}
}

// TestPlanApply_KeyringNotReady asserts we safely fail to apply a plan if the
// leader's keyring is not ready
func TestPlanApply_KeyringNotReady(t *testing.T) {
	ci.Parallel(t)

	srv, cleanup := TestServer(t, func(c *Config) {
		c.KEKProviderConfigs = []*structs.KEKProviderConfig{{
			Provider: "no-such-provider",
			Active:   true,
		}}
	})
	defer cleanup()
	testutil.WaitForLeader(t, srv.RPC) // don't WaitForKeyring

	node := mock.Node()
	alloc := mock.Alloc()
	deploy := mock.Deployment()
	dupdates := []*structs.DeploymentStatusUpdate{
		{
			DeploymentID:      uuid.Generate(),
			Status:            "foo",
			StatusDescription: "bar",
		},
	}
	plan := &structs.Plan{
		Job: alloc.Job,
		JobInfo: &structs.PlanJobTuple{
			Namespace: alloc.Job.Namespace,
			ID:        alloc.Job.ID,
		},
		NodeAllocation: map[string][]*structs.Allocation{
			node.ID: {alloc},
		},
		Deployment:        deploy,
		DeploymentUpdates: dupdates,
	}
	must.NoError(t, srv.State().UpsertJob(structs.MsgTypeTestSetup, 1000, nil, alloc.Job))

	planRes := &structs.PlanResult{
		NodeAllocation: map[string][]*structs.Allocation{
			node.ID: {alloc},
		},
		NodeUpdate:        map[string][]*structs.Allocation{},
		NodePreemptions:   map[string][]*structs.Allocation{},
		Deployment:        deploy,
		DeploymentUpdates: dupdates,
	}
	snap, _ := srv.State().Snapshot()

	_, err := srv.applyPlan(plan, planRes, snap)
	must.EqError(t, err, "keyring has not been initialized yet")
}

func TestPlanApply_EvalPlan_Simple(t *testing.T) {
	ci.Parallel(t)
	state := testStateStore(t)
	node := mock.Node()
	state.UpsertNode(structs.MsgTypeTestSetup, 1000, node)
	snap, _ := state.Snapshot()

	alloc := mock.Alloc()
	plan := &structs.Plan{
		JobInfo: &structs.PlanJobTuple{
			Namespace: alloc.Job.Namespace,
			ID:        alloc.Job.ID,
		},
		NodeAllocation: map[string][]*structs.Allocation{
			node.ID: {alloc},
		},
		Deployment: mock.Deployment(),
		DeploymentUpdates: []*structs.DeploymentStatusUpdate{
			{
				DeploymentID:      uuid.Generate(),
				Status:            "foo",
				StatusDescription: "bar",
			},
		},
	}

	pool := NewEvaluatePool(workerPoolSize, workerPoolBufferSize)
	defer pool.Shutdown()

	result, err := evaluatePlan(pool, snap, plan, testlog.HCLogger(t))
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if result == nil {
		t.Fatalf("missing result")
	}
	if !reflect.DeepEqual(result.NodeAllocation, plan.NodeAllocation) {
		t.Fatalf("incorrect node allocations")
	}
	if !reflect.DeepEqual(result.Deployment, plan.Deployment) {
		t.Fatalf("incorrect deployment")
	}
	if !reflect.DeepEqual(result.DeploymentUpdates, plan.DeploymentUpdates) {
		t.Fatalf("incorrect deployment updates")
	}
}

func TestPlanApply_EvalPlan_Preemption(t *testing.T) {
	ci.Parallel(t)
	state := testStateStore(t)
	node := mock.Node()
	node.NodeResources = &structs.NodeResources{
		Cpu: structs.LegacyNodeCpuResources{
			CpuShares:          2000,
			TotalCpuCores:      2,
			ReservableCpuCores: []uint16{0, 1},
		},
		Memory: structs.NodeMemoryResources{
			MemoryMB: 4192,
		},
		Disk: structs.NodeDiskResources{
			DiskMB: 30 * 1024,
		},
		Networks: []*structs.NetworkResource{
			{
				Device: "eth0",
				CIDR:   "192.168.0.100/32",
				MBits:  1000,
			},
		},
	}
	node.NodeResources.Compatibility()

	state.UpsertNode(structs.MsgTypeTestSetup, 1000, node)

	preemptedAlloc := mock.Alloc()
	preemptedAlloc.NodeID = node.ID
	preemptedAlloc.AllocatedResources = &structs.AllocatedResources{
		Shared: structs.AllocatedSharedResources{
			DiskMB: 25 * 1024,
		},
		Tasks: map[string]*structs.AllocatedTaskResources{
			"web": {
				Cpu: structs.AllocatedCpuResources{
					CpuShares: 1500,
				},
				Memory: structs.AllocatedMemoryResources{
					MemoryMB: 4000,
				},
				Networks: []*structs.NetworkResource{
					{
						Device:        "eth0",
						IP:            "192.168.0.100",
						ReservedPorts: []structs.Port{{Label: "admin", Value: 5000}},
						MBits:         800,
						DynamicPorts:  []structs.Port{{Label: "http", Value: 9876}},
					},
				},
			},
		},
	}

	// Insert a preempted alloc such that the alloc will fit only after preemption
	must.NoError(t, state.UpsertJob(structs.MsgTypeTestSetup, 1000, nil, preemptedAlloc.Job))
	state.UpsertAllocs(structs.MsgTypeTestSetup, 1001, []*structs.Allocation{preemptedAlloc})

	alloc := mock.Alloc()
	alloc.AllocatedResources = &structs.AllocatedResources{
		Shared: structs.AllocatedSharedResources{
			DiskMB: 24 * 1024,
		},
		Tasks: map[string]*structs.AllocatedTaskResources{
			"web": {
				Cpu: structs.AllocatedCpuResources{
					CpuShares: 1500,
				},
				Memory: structs.AllocatedMemoryResources{
					MemoryMB: 3200,
				},
				Networks: []*structs.NetworkResource{
					{
						Device:        "eth0",
						IP:            "192.168.0.100",
						ReservedPorts: []structs.Port{{Label: "admin", Value: 5000}},
						MBits:         800,
						DynamicPorts:  []structs.Port{{Label: "http", Value: 9876}},
					},
				},
			},
		},
	}
	plan := &structs.Plan{
		JobInfo: &structs.PlanJobTuple{
			Namespace: alloc.Job.Namespace,
			ID:        alloc.Job.ID,
		},
		EvalID: uuid.Generate(),
		NodeAllocation: map[string][]*structs.Allocation{
			node.ID: {alloc},
		},
		NodePreemptions: map[string][]*structs.Allocation{
			node.ID: {preemptedAlloc},
		},
		Deployment: mock.Deployment(),
		DeploymentUpdates: []*structs.DeploymentStatusUpdate{
			{
				DeploymentID:      uuid.Generate(),
				Status:            "foo",
				StatusDescription: "bar",
			},
		},
	}
	snap, _ := state.Snapshot()

	pool := NewEvaluatePool(workerPoolSize, workerPoolBufferSize)
	defer pool.Shutdown()

	result, err := evaluatePlan(pool, snap, plan, testlog.HCLogger(t))

	require := require.New(t)
	require.NoError(err)
	require.NotNil(result)

	require.Equal(result.NodeAllocation, plan.NodeAllocation)
	require.Equal(result.Deployment, plan.Deployment)
	require.Equal(result.DeploymentUpdates, plan.DeploymentUpdates)
	require.Equal(result.NodePreemptions, plan.NodePreemptions)

}

func TestPlanApply_EvalPlan_Partial(t *testing.T) {
	ci.Parallel(t)
	state := testStateStore(t)
	node := mock.Node()
	state.UpsertNode(structs.MsgTypeTestSetup, 1000, node)
	node2 := mock.Node()
	state.UpsertNode(structs.MsgTypeTestSetup, 1001, node2)
	snap, _ := state.Snapshot()

	alloc := mock.Alloc()
	alloc2 := mock.Alloc() // Ensure alloc2 does not fit
	alloc2.AllocatedResources = structs.NodeResourcesToAllocatedResources(node2.NodeResources)

	// Create a deployment where the allocs are markeda as canaries
	d := mock.Deployment()
	d.TaskGroups["web"].PlacedCanaries = []string{alloc.ID, alloc2.ID}

	plan := &structs.Plan{
		JobInfo: &structs.PlanJobTuple{
			Namespace: alloc.Job.Namespace,
			ID:        alloc.Job.ID,
		},
		NodeAllocation: map[string][]*structs.Allocation{
			node.ID:  {alloc},
			node2.ID: {alloc2},
		},
		Deployment: d,
	}

	pool := NewEvaluatePool(workerPoolSize, workerPoolBufferSize)
	defer pool.Shutdown()

	result, err := evaluatePlan(pool, snap, plan, testlog.HCLogger(t))
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if result == nil {
		t.Fatalf("missing result")
	}

	if _, ok := result.NodeAllocation[node.ID]; !ok {
		t.Fatalf("should allow alloc")
	}
	if _, ok := result.NodeAllocation[node2.ID]; ok {
		t.Fatalf("should not allow alloc2")
	}

	// Check the deployment was updated
	if result.Deployment == nil || len(result.Deployment.TaskGroups) == 0 {
		t.Fatalf("bad: %v", result.Deployment)
	}
	placedCanaries := result.Deployment.TaskGroups["web"].PlacedCanaries
	if len(placedCanaries) != 1 || placedCanaries[0] != alloc.ID {
		t.Fatalf("bad: %v", placedCanaries)
	}

	if result.RefreshIndex != 1001 {
		t.Fatalf("bad: %d", result.RefreshIndex)
	}
}

func TestPlanApply_EvalPlan_Partial_AllAtOnce(t *testing.T) {
	ci.Parallel(t)
	state := testStateStore(t)
	node := mock.Node()
	state.UpsertNode(structs.MsgTypeTestSetup, 1000, node)
	node2 := mock.Node()
	state.UpsertNode(structs.MsgTypeTestSetup, 1001, node2)
	snap, _ := state.Snapshot()

	alloc := mock.Alloc()
	alloc2 := mock.Alloc() // Ensure alloc2 does not fit
	alloc2.AllocatedResources = structs.NodeResourcesToAllocatedResources(node2.NodeResources)
	plan := &structs.Plan{
		JobInfo: &structs.PlanJobTuple{
			Namespace: alloc.Job.Namespace,
			ID:        alloc.Job.ID,
		},
		AllAtOnce: true, // Require all to make progress
		NodeAllocation: map[string][]*structs.Allocation{
			node.ID:  {alloc},
			node2.ID: {alloc2},
		},
		Deployment: mock.Deployment(),
		DeploymentUpdates: []*structs.DeploymentStatusUpdate{
			{
				DeploymentID:      uuid.Generate(),
				Status:            "foo",
				StatusDescription: "bar",
			},
		},
	}

	pool := NewEvaluatePool(workerPoolSize, workerPoolBufferSize)
	defer pool.Shutdown()

	result, err := evaluatePlan(pool, snap, plan, testlog.HCLogger(t))
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if result == nil {
		t.Fatalf("missing result")
	}

	if len(result.NodeAllocation) != 0 {
		t.Fatalf("should not alloc: %v", result.NodeAllocation)
	}
	if result.RefreshIndex != 1001 {
		t.Fatalf("bad: %d", result.RefreshIndex)
	}
	if result.Deployment != nil || len(result.DeploymentUpdates) != 0 {
		t.Fatalf("bad: %v", result)
	}
}

func TestPlanApply_EvalNodePlan_Simple(t *testing.T) {
	ci.Parallel(t)
	state := testStateStore(t)
	node := mock.Node()
	state.UpsertNode(structs.MsgTypeTestSetup, 1000, node)
	snap, _ := state.Snapshot()

	alloc := mock.Alloc()
	plan := &structs.Plan{
		JobInfo: &structs.PlanJobTuple{
			Namespace: alloc.Job.Namespace,
			ID:        alloc.Job.ID,
		},
		NodeAllocation: map[string][]*structs.Allocation{
			node.ID: {alloc},
		},
	}

	fit, reason, err := evaluateNodePlan(snap, plan, node.ID, time.Now)
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if !fit {
		t.Fatalf("bad")
	}
	if reason != "" {
		t.Fatalf("bad")
	}
}

func TestPlanApply_EvalNodePlan_NodeNotReady(t *testing.T) {
	ci.Parallel(t)
	state := testStateStore(t)
	node := mock.Node()
	node.Status = structs.NodeStatusInit
	state.UpsertNode(structs.MsgTypeTestSetup, 1000, node)
	snap, _ := state.Snapshot()

	alloc := mock.Alloc()
	plan := &structs.Plan{
		JobInfo: &structs.PlanJobTuple{
			Namespace: alloc.Job.Namespace,
			ID:        alloc.Job.ID,
		},
		NodeAllocation: map[string][]*structs.Allocation{
			node.ID: {alloc},
		},
	}

	fit, reason, err := evaluateNodePlan(snap, plan, node.ID, time.Now)
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if fit {
		t.Fatalf("bad")
	}
	if reason == "" {
		t.Fatalf("bad")
	}
}

func TestPlanApply_EvalNodePlan_NodeDrain(t *testing.T) {
	ci.Parallel(t)
	state := testStateStore(t)
	node := mock.DrainNode()
	state.UpsertNode(structs.MsgTypeTestSetup, 1000, node)
	snap, _ := state.Snapshot()

	alloc := mock.Alloc()
	plan := &structs.Plan{
		JobInfo: &structs.PlanJobTuple{
			Namespace: alloc.Job.Namespace,
			ID:        alloc.Job.ID,
		},
		NodeAllocation: map[string][]*structs.Allocation{
			node.ID: {alloc},
		},
	}

	fit, reason, err := evaluateNodePlan(snap, plan, node.ID, time.Now)
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if fit {
		t.Fatalf("bad")
	}
	if reason == "" {
		t.Fatalf("bad")
	}
}

func TestPlanApply_EvalNodePlan_DurationAwareDrainBackfillBuffer(t *testing.T) {
	ci.Parallel(t)
	scheduledAt := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)

	for _, jobType := range []string{structs.JobTypeBatch, structs.JobTypeSysBatch} {
		t.Run(jobType, func(t *testing.T) {
			for _, tc := range []struct {
				name    string
				elapsed time.Duration
				accept  bool
			}{
				{name: "before buffer", accept: true},
				{name: "runtime enters buffer", elapsed: 30 * time.Second, accept: true},
				{name: "shutdown reaches drain deadline", elapsed: 40 * time.Second, accept: true},
				{name: "shutdown exceeds drain deadline", elapsed: 41 * time.Second, accept: false},
			} {
				t.Run(tc.name, func(t *testing.T) {
					appliedAt := scheduledAt.Add(tc.elapsed)
					state := testStateStore(t)
					node := mock.Node()
					node.SchedulingEligibility = structs.NodeSchedulingIneligible
					node.DrainStrategy = &structs.DrainStrategy{
						DrainSpec: structs.DrainSpec{
							Deadline:       2 * time.Minute,
							DurationAware:  true,
							BackfillBuffer: 30 * time.Second,
						},
						ForceDeadline: scheduledAt.Add(2 * time.Minute),
					}
					must.NoError(t, state.UpsertNode(structs.MsgTypeTestSetup, 1000, node))
					snap, err := state.Snapshot()
					must.NoError(t, err)

					job := mock.BatchJob()
					job.Type = jobType
					tg := job.TaskGroups[0]
					tg.MaxRunDuration = new(70 * time.Second)
					tg.Tasks[0].KillTimeout = 10 * time.Second
					alloc := mock.MinAllocForJob(job)
					alloc.NodeID = node.ID
					plan := &structs.Plan{
						Job: job,
						JobInfo: &structs.PlanJobTuple{
							Namespace: job.Namespace,
							ID:        job.ID,
						},
						NodeAllocation: map[string][]*structs.Allocation{
							node.ID: {alloc},
						},
					}

					// The scheduler enforces the buffer: this job fits when first
					// scheduled, but cannot be scheduled at the later time (appliedAt).
					ctx := feasible.NewEvalContext(nil, state, plan, testlog.HCLogger(t))
					checker := feasible.NewDrainChecker(ctx)
					checker.SetJob(job)
					checker.SetTaskGroup(tg, nil, scheduledAt)
					must.True(t, checker.Feasible(node))
					checker.SetTaskGroup(tg, nil, appliedAt)
					must.Eq(t, tc.elapsed == 0, checker.Feasible(node))

					if tc.elapsed > 0 {
						bufferStarts := node.DrainStrategy.ForceDeadline.Add(-node.DrainStrategy.BackfillBuffer)
						runtimeEnds := appliedAt.Add(*tg.MaxRunDuration)
						must.True(t, runtimeEnds.After(bufferStarts))
						must.True(t, runtimeEnds.Before(node.DrainStrategy.ForceDeadline))
					}

					// Plan application tolerates scheduling delay or clock skew,
					// but runtime plus shutdown must not exceed the drain deadline.
					fit, reason, err := evaluateNodePlan(snap, plan, node.ID, func() time.Time { return appliedAt })
					must.NoError(t, err)
					must.Eq(t, tc.accept, fit)
					if tc.accept {
						must.Eq(t, "", reason)
					} else {
						must.Eq(t, "allocation exceeds node drain time budget", reason)
					}
				})
			}
		})
	}
}

func TestPlanApply_EvalNodePlan_NodeNotExist(t *testing.T) {
	ci.Parallel(t)
	state := testStateStore(t)
	snap, _ := state.Snapshot()

	nodeID := "12345678-abcd-efab-cdef-123456789abc"
	alloc := mock.Alloc()
	plan := &structs.Plan{
		JobInfo: &structs.PlanJobTuple{
			Namespace: alloc.Job.Namespace,
			ID:        alloc.Job.ID,
		},
		NodeAllocation: map[string][]*structs.Allocation{
			nodeID: {alloc},
		},
	}

	fit, reason, err := evaluateNodePlan(snap, plan, nodeID, time.Now)
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if fit {
		t.Fatalf("bad")
	}
	if reason == "" {
		t.Fatalf("bad")
	}
}

func TestPlanApply_EvalNodePlan_NodeFull(t *testing.T) {
	ci.Parallel(t)
	alloc := mock.Alloc()
	state := testStateStore(t)
	node := mock.Node()
	node.ReservedResources = nil
	alloc.NodeID = node.ID
	alloc.AllocatedResources = structs.NodeResourcesToAllocatedResources(node.NodeResources)
	state.UpsertJobSummary(999, mock.JobSummary(alloc.JobID))
	state.UpsertNode(structs.MsgTypeTestSetup, 1000, node)
	must.NoError(t, state.UpsertJob(structs.MsgTypeTestSetup, 1001, nil, alloc.Job))
	must.NoError(t, state.UpsertAllocs(structs.MsgTypeTestSetup, 1002, []*structs.Allocation{alloc}))

	alloc2 := mock.Alloc()
	alloc2.NodeID = node.ID
	state.UpsertJobSummary(1200, mock.JobSummary(alloc2.JobID))

	snap, _ := state.Snapshot()
	plan := &structs.Plan{
		JobInfo: &structs.PlanJobTuple{
			Namespace: alloc.Job.Namespace,
			ID:        alloc.Job.ID,
		},
		NodeAllocation: map[string][]*structs.Allocation{
			node.ID: {alloc2},
		},
	}

	fit, reason, err := evaluateNodePlan(snap, plan, node.ID, time.Now)
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if fit {
		t.Fatalf("bad")
	}
	if reason == "" {
		t.Fatalf("bad")
	}
}

// Test that we detect device oversubscription
func TestPlanApply_EvalNodePlan_NodeFull_Device(t *testing.T) {
	ci.Parallel(t)
	require := require.New(t)
	alloc := mock.Alloc()
	state := testStateStore(t)
	node := mock.NvidiaNode()
	node.ReservedResources = nil

	nvidia0 := node.NodeResources.Devices[0].Instances[0].ID

	// Have the allocation use a Nvidia device
	alloc.NodeID = node.ID
	alloc.AllocatedResources.Tasks["web"].Devices = []*structs.AllocatedDeviceResource{
		{
			Type:      "gpu",
			Vendor:    "nvidia",
			Name:      "1080ti",
			DeviceIDs: []string{nvidia0},
		},
	}

	must.NoError(t, state.UpsertJobSummary(998, mock.JobSummary(alloc.JobID)))
	must.NoError(t, state.UpsertJob(structs.MsgTypeTestSetup, 999, nil, alloc.Job))
	must.NoError(t, state.UpsertNode(structs.MsgTypeTestSetup, 1000, node))
	must.NoError(t, state.UpsertAllocs(structs.MsgTypeTestSetup, 1001, []*structs.Allocation{alloc}))

	// Alloc2 tries to use the same device
	alloc2 := mock.Alloc()
	alloc2.AllocatedResources.Tasks["web"].Networks = nil
	alloc2.AllocatedResources.Tasks["web"].Devices = []*structs.AllocatedDeviceResource{
		{
			Type:      "gpu",
			Vendor:    "nvidia",
			Name:      "1080ti",
			DeviceIDs: []string{nvidia0},
		},
	}
	alloc2.NodeID = node.ID
	state.UpsertJobSummary(1200, mock.JobSummary(alloc2.JobID))

	snap, _ := state.Snapshot()
	plan := &structs.Plan{
		JobInfo: &structs.PlanJobTuple{
			Namespace: alloc.Job.Namespace,
			ID:        alloc.Job.ID,
		},
		NodeAllocation: map[string][]*structs.Allocation{
			node.ID: {alloc2},
		},
	}

	fit, reason, err := evaluateNodePlan(snap, plan, node.ID, time.Now)
	require.NoError(err)
	require.False(fit)
	require.Equal("device oversubscribed", reason)
}

func TestPlanApply_ProposedNodeAllocs(t *testing.T) {
	ci.Parallel(t)
	as := []*structs.Allocation{{ID: "a"}, {ID: "b"}}
	next := &structs.Allocation{ID: "c"}
	p := &structs.Plan{NodeAllocation: map[string][]*structs.Allocation{"n": {next}}}
	must.Eq(t, []*structs.Allocation{as[0], as[1], next}, proposedNodeAllocs(as, p, "n"))
	p.NodeUpdate = map[string][]*structs.Allocation{"n": {as[0]}}
	must.Eq(t, []*structs.Allocation{as[1], next}, proposedNodeAllocs(as, p, "n"))
	p.NodeUpdate = nil
	p.NodePreemptions = map[string][]*structs.Allocation{"n": {as[1]}}
	must.Eq(t, []*structs.Allocation{as[0], next}, proposedNodeAllocs(as, p, "n"))
}

// TestPlanApply_EvalNodePlan_MatchesAllocsFit checks evaluateNodePlan against
// AllocsFit on a proposal built from every allocation the plan names.
func TestPlanApply_EvalNodePlan_MatchesAllocsFit(t *testing.T) {
	ci.Parallel(t)

	// The node has 96000 MHz, 8192 MB of memory, 102400 MB of disk, 32 cores
	// and two device instances.
	type spec struct {
		cpu, mem, disk int64
		cores          []uint16
		port, gpu      int
		reserveCPU     int64
	}
	cases := []struct {
		name          string
		noDevices     bool
		existing      []spec
		stop, preempt []int
		place         []spec
		fit           bool
		reason        string
	}{
		{name: "one fits", existing: []spec{{cpu: 1000, mem: 1024}}, place: []spec{{cpu: 1000, mem: 1024}}, fit: true},
		{name: "one over cpu", existing: []spec{{cpu: 95500}}, place: []spec{{cpu: 1000}}, reason: "cpu"},
		{name: "one over memory", existing: []spec{{mem: 8000}}, place: []spec{{mem: 256}}, reason: "memory"},
		{name: "one over disk", existing: []spec{{disk: 102400}}, place: []spec{{disk: 1}}, reason: "disk"},
		{name: "one on a reserved core", existing: []spec{{cores: []uint16{1, 2}}}, place: []spec{{cores: []uint16{2, 3}}}, reason: "cores"},
		{name: "one on a free core", existing: []spec{{cores: []uint16{1, 2}}}, place: []spec{{cores: []uint16{3}}}, fit: true},
		{name: "one on a used port", existing: []spec{{port: 8080}}, place: []spec{{port: 8080}}, reason: "reserved alloc port collision"},
		{name: "one on a free port", existing: []spec{{port: 8080}}, place: []spec{{port: 8081}}, fit: true},
		{name: "one on a used device", existing: []spec{{gpu: 1}}, place: []spec{{gpu: 1}}, reason: "device oversubscribed"},
		{name: "one on a free device", existing: []spec{{gpu: 1}}, place: []spec{{gpu: 2}}, fit: true},
		{name: "one on a device the node lacks", noDevices: true, existing: []spec{{gpu: 1}}, place: []spec{{gpu: 1}}, fit: true},
		{name: "one beside a reduced reservation", existing: []spec{{cpu: 96000, reserveCPU: 1000}}, place: []spec{{cpu: 2000}}, fit: true},
		{name: "one over a reduced reservation", existing: []spec{{cpu: 96000, reserveCPU: 95000}}, place: []spec{{cpu: 2000}}, reason: "cpu"},
		{name: "one after a stop", existing: []spec{{mem: 8000}}, stop: []int{0}, place: []spec{{mem: 8000}}, fit: true},
		{name: "one after a preemption", existing: []spec{{mem: 8000}}, preempt: []int{0}, place: []spec{{mem: 8000}}, fit: true},
		{name: "one after an unrelated stop", existing: []spec{{mem: 8000}, {mem: 100}}, stop: []int{1}, place: []spec{{mem: 200}}, reason: "memory"},
		{name: "two fit", existing: []spec{{mem: 1024}}, place: []spec{{mem: 1024}, {mem: 1024}}, fit: true},
		{name: "two over memory", existing: []spec{{mem: 4096}}, place: []spec{{mem: 2048}, {mem: 2049}}, reason: "memory"},
		{name: "two on one core", place: []spec{{cores: []uint16{4}}, {cores: []uint16{4}}}, reason: "cores"},
		{name: "two on one port", place: []spec{{port: 8080}, {port: 8080}}, reason: "reserved alloc port collision"},
		{name: "two on one device", place: []spec{{gpu: 1}, {gpu: 1}}, reason: "device oversubscribed"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			node := mock.NvidiaNode()
			node.ReservedResources = nil
			gpus := node.NodeResources.Devices[0].Instances
			if tc.noDevices {
				node.NodeResources.Devices = nil
			}
			job := mock.Job()
			build := func(specs []spec) []*structs.Allocation {
				out := make([]*structs.Allocation, len(specs))
				for i, s := range specs {
					a := mock.Alloc()
					a.Job, a.JobID, a.NodeID = job, job.ID, node.ID
					a.AllocatedResources.Shared.DiskMB = s.disk
					task := a.AllocatedResources.Tasks["web"]
					task.Networks = nil
					task.Cpu = structs.AllocatedCpuResources{CpuShares: s.cpu, ReservedCores: s.cores}
					task.Memory.MemoryMB = s.mem
					if s.port > 0 {
						a.AllocatedResources.Shared.Ports = structs.AllocatedPorts{{HostIP: "192.168.0.100", Value: s.port}}
					}
					if s.gpu > 0 {
						task.Devices = []*structs.AllocatedDeviceResource{{
							Type: "gpu", Vendor: "nvidia", Name: "1080ti", DeviceIDs: []string{gpus[s.gpu-1].ID},
						}}
					}
					if s.reserveCPU > 0 {
						a.Reservation = &structs.AllocReservation{CpuShares: &s.reserveCPU}
					}
					out[i] = a
				}
				return out
			}
			pick := func(allocs []*structs.Allocation, idx []int) []*structs.Allocation {
				var out []*structs.Allocation
				for _, i := range idx {
					out = append(out, allocs[i])
				}
				return out
			}

			state := testStateStore(t)
			existing := build(tc.existing)
			must.NoError(t, state.UpsertJobSummary(998, mock.JobSummary(job.ID)))
			must.NoError(t, state.UpsertJob(structs.MsgTypeTestSetup, 999, nil, job))
			must.NoError(t, state.UpsertNode(structs.MsgTypeTestSetup, 1000, node))
			must.NoError(t, state.UpsertAllocs(structs.MsgTypeTestSetup, 1001, existing))
			snap, err := state.Snapshot()
			must.NoError(t, err)

			place := build(tc.place)
			plan := &structs.Plan{
				Job:            job,
				NodeAllocation: map[string][]*structs.Allocation{node.ID: place},
			}
			stop, preempt := pick(existing, tc.stop), pick(existing, tc.preempt)
			if len(stop) > 0 {
				plan.NodeUpdate = map[string][]*structs.Allocation{node.ID: stop}
			}
			if len(preempt) > 0 {
				plan.NodePreemptions = map[string][]*structs.Allocation{node.ID: preempt}
			}

			stored, err := snap.AllocsByNodeTerminal(nil, node.ID, false)
			must.NoError(t, err)
			must.Len(t, len(existing), stored)
			full := structs.RemoveAllocs(stored, slices.Concat(stop, preempt, place))
			full = append(full, withStoredReservations(stored, place)...)
			wantFit, wantReason, _, err := structs.AllocsFit(node, full, nil, true)
			must.NoError(t, err)

			fit, reason, err := evaluateNodePlan(snap, plan, node.ID, time.Now)
			must.NoError(t, err)
			must.Eq(t, wantFit, fit)
			must.Eq(t, wantReason, reason)
			must.Eq(t, tc.fit, fit, must.Sprint(reason))
			must.StrHasPrefix(t, tc.reason, reason)
		})
	}
}

func TestPlanApply_EvalNodePlan_UpdateExisting(t *testing.T) {
	ci.Parallel(t)
	alloc := mock.Alloc()
	state := testStateStore(t)
	node := mock.Node()
	node.ReservedResources = nil
	alloc.NodeID = node.ID
	alloc.AllocatedResources = structs.NodeResourcesToAllocatedResources(node.NodeResources)
	state.UpsertNode(structs.MsgTypeTestSetup, 1000, node)
	state.UpsertAllocs(structs.MsgTypeTestSetup, 1001, []*structs.Allocation{alloc})
	snap, _ := state.Snapshot()

	plan := &structs.Plan{
		JobInfo: &structs.PlanJobTuple{
			Namespace: alloc.Job.Namespace,
			ID:        alloc.Job.ID,
		},
		NodeAllocation: map[string][]*structs.Allocation{
			node.ID: {alloc},
		},
	}

	fit, reason, err := evaluateNodePlan(snap, plan, node.ID, time.Now)
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if !fit {
		t.Fatalf("bad")
	}
	if reason != "" {
		t.Fatalf("bad")
	}
}

func TestPlanApply_EvalNodePlan_UpdateExisting_Ineligible(t *testing.T) {
	ci.Parallel(t)
	alloc := mock.Alloc()
	state := testStateStore(t)
	node := mock.Node()
	node.ReservedResources = nil
	node.SchedulingEligibility = structs.NodeSchedulingIneligible
	alloc.NodeID = node.ID
	alloc.AllocatedResources = structs.NodeResourcesToAllocatedResources(node.NodeResources)
	must.NoError(t, state.UpsertNode(structs.MsgTypeTestSetup, 99, node))
	must.NoError(t, state.UpsertJob(structs.MsgTypeTestSetup, 1000, nil, alloc.Job))
	must.NoError(t, state.UpsertAllocs(structs.MsgTypeTestSetup, 1001, []*structs.Allocation{alloc}))
	snap, _ := state.Snapshot()

	plan := &structs.Plan{
		JobInfo: &structs.PlanJobTuple{
			Namespace: alloc.Job.Namespace,
			ID:        alloc.Job.ID,
		},
		NodeAllocation: map[string][]*structs.Allocation{
			node.ID: {alloc},
		},
	}

	fit, reason, err := evaluateNodePlan(snap, plan, node.ID, time.Now)
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if !fit {
		t.Fatalf("bad")
	}
	if reason != "" {
		t.Fatalf("bad")
	}
}

func TestPlanApply_EvalNodePlan_NodeFull_Evict(t *testing.T) {
	ci.Parallel(t)
	alloc := mock.Alloc()
	state := testStateStore(t)
	node := mock.Node()
	node.ReservedResources = nil
	alloc.NodeID = node.ID
	alloc.AllocatedResources = structs.NodeResourcesToAllocatedResources(node.NodeResources)
	state.UpsertNode(structs.MsgTypeTestSetup, 1000, node)
	state.UpsertAllocs(structs.MsgTypeTestSetup, 1001, []*structs.Allocation{alloc})
	snap, _ := state.Snapshot()

	allocEvict := new(structs.Allocation)
	*allocEvict = *alloc
	allocEvict.DesiredStatus = structs.AllocDesiredStatusEvict
	alloc2 := mock.Alloc()
	plan := &structs.Plan{
		JobInfo: &structs.PlanJobTuple{
			Namespace: alloc.Job.Namespace,
			ID:        alloc.Job.ID,
		},
		NodeUpdate: map[string][]*structs.Allocation{
			node.ID: {allocEvict},
		},
		NodeAllocation: map[string][]*structs.Allocation{
			node.ID: {alloc2},
		},
	}

	fit, reason, err := evaluateNodePlan(snap, plan, node.ID, time.Now)
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if !fit {
		t.Fatalf("bad")
	}
	if reason != "" {
		t.Fatalf("bad")
	}
}

func TestPlanApply_EvalNodePlan_NodeFull_AllocEvict(t *testing.T) {
	ci.Parallel(t)
	alloc := mock.Alloc()
	state := testStateStore(t)
	node := mock.Node()
	node.ReservedResources = nil
	alloc.NodeID = node.ID
	alloc.DesiredStatus = structs.AllocDesiredStatusEvict
	alloc.AllocatedResources = structs.NodeResourcesToAllocatedResources(node.NodeResources)
	state.UpsertNode(structs.MsgTypeTestSetup, 1000, node)
	state.UpsertAllocs(structs.MsgTypeTestSetup, 1001, []*structs.Allocation{alloc})
	snap, _ := state.Snapshot()

	alloc2 := mock.Alloc()
	plan := &structs.Plan{
		JobInfo: &structs.PlanJobTuple{
			Namespace: alloc.Job.Namespace,
			ID:        alloc.Job.ID,
		},
		NodeAllocation: map[string][]*structs.Allocation{
			node.ID: {alloc2},
		},
	}

	fit, reason, err := evaluateNodePlan(snap, plan, node.ID, time.Now)
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if !fit {
		t.Fatalf("bad")
	}
	if reason != "" {
		t.Fatalf("bad")
	}
}

func TestPlanApply_EvalNodePlan_NodeDown_EvictOnly(t *testing.T) {
	ci.Parallel(t)
	alloc := mock.Alloc()
	state := testStateStore(t)
	node := mock.Node()
	alloc.NodeID = node.ID
	alloc.AllocatedResources = structs.NodeResourcesToAllocatedResources(node.NodeResources)
	node.ReservedResources = nil
	node.Status = structs.NodeStatusDown
	state.UpsertNode(structs.MsgTypeTestSetup, 1000, node)
	state.UpsertAllocs(structs.MsgTypeTestSetup, 1001, []*structs.Allocation{alloc})
	snap, _ := state.Snapshot()

	allocEvict := new(structs.Allocation)
	*allocEvict = *alloc
	allocEvict.DesiredStatus = structs.AllocDesiredStatusEvict
	plan := &structs.Plan{
		JobInfo: &structs.PlanJobTuple{
			Namespace: alloc.Job.Namespace,
			ID:        alloc.Job.ID,
		},
		NodeUpdate: map[string][]*structs.Allocation{
			node.ID: {allocEvict},
		},
	}

	fit, reason, err := evaluateNodePlan(snap, plan, node.ID, time.Now)
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if !fit {
		t.Fatalf("bad")
	}
	if reason != "" {
		t.Fatalf("bad")
	}
}

// TestPlanApply_EvalNodePlan_Node_Disconnected tests that plans for disconnected
// nodes can only contain allocs with client status unknown.
func TestPlanApply_EvalNodePlan_Node_Disconnected(t *testing.T) {
	ci.Parallel(t)

	state := testStateStore(t)
	node := mock.Node()
	node.Status = structs.NodeStatusDisconnected
	_ = state.UpsertNode(structs.MsgTypeTestSetup, 1000, node)
	snap, _ := state.Snapshot()

	unknownAlloc := mock.Alloc()
	unknownAlloc.ClientStatus = structs.AllocClientStatusUnknown

	runningAlloc := unknownAlloc.Copy()
	runningAlloc.ClientStatus = structs.AllocClientStatusRunning

	job := unknownAlloc.Job

	type testCase struct {
		name           string
		nodeAllocs     map[string][]*structs.Allocation
		expectedFit    bool
		expectedReason string
	}

	testCases := []testCase{
		{
			name: "unknown-valid",
			nodeAllocs: map[string][]*structs.Allocation{
				node.ID: {unknownAlloc},
			},
			expectedFit:    true,
			expectedReason: "",
		},
		{
			name: "running-invalid",
			nodeAllocs: map[string][]*structs.Allocation{
				node.ID: {runningAlloc},
			},
			expectedFit:    false,
			expectedReason: "node is disconnected and contains invalid updates",
		},
		{
			name: "multiple-invalid",
			nodeAllocs: map[string][]*structs.Allocation{
				node.ID: {runningAlloc, unknownAlloc},
			},
			expectedFit:    false,
			expectedReason: "node is disconnected and contains invalid updates",
		},
		{
			name: "multiple-valid",
			nodeAllocs: map[string][]*structs.Allocation{
				node.ID: {unknownAlloc, unknownAlloc.Copy()},
			},
			expectedFit:    true,
			expectedReason: "",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			plan := &structs.Plan{
				JobInfo: &structs.PlanJobTuple{
					Namespace: job.Namespace,
					ID:        job.ID,
				},
				NodeAllocation: tc.nodeAllocs,
			}

			fit, reason, err := evaluateNodePlan(snap, plan, node.ID, time.Now)
			require.NoError(t, err)
			require.Equal(t, tc.expectedFit, fit)
			require.Equal(t, tc.expectedReason, reason)
		})
	}
}

// TestPlanApply_PipelinedPlans tests that multiple plans can be in-flight
// simultaneously
func TestPlanApply_PipelinedPlans(t *testing.T) {
	ci.Parallel(t)

	// Set up sink to capture batching metrics
	sink := metrics.NewInmemSink(10*time.Second, time.Minute)
	cfg := metrics.DefaultConfig("nomad")
	cfg.EnableHostname = false
	metrics.NewGlobal(cfg, sink)

	// Configure Raft to increase batching window
	srv, cleanup := TestServer(t, func(c *Config) {
		c.PlanApplyPipeline = 16
		c.RaftConfig.CommitTimeout = 100 * time.Millisecond
		c.RaftConfig.MaxAppendEntries = 64
	})
	defer cleanup()
	testutil.WaitForKeyring(t, srv.RPC, srv.Region())

	node := mock.Node()
	testRegisterNode(t, srv, node)

	job := mock.Job()
	job.TaskGroups[0].Networks = nil
	for _, task := range job.TaskGroups[0].Tasks {
		task.Resources.Networks = nil
	}
	store := srv.State()
	index, _ := store.LatestIndex()
	index++
	must.NoError(t, store.UpsertJob(structs.MsgTypeTestSetup, index, nil, job))

	eval := mock.Eval()
	eval.JobID = job.ID
	index++
	must.NoError(t, store.UpsertEvals(structs.MsgTypeTestSetup, index, []*structs.Evaluation{eval}))

	// Submit plans and wait for them to complete
	numPlans := 20
	futures := make([]PlanFuture, numPlans)

	for i := range numPlans {
		alloc := mock.MinAllocForJob(job)
		alloc.NodeID = node.ID
		alloc.EvalID = eval.ID

		plan := &structs.Plan{
			Job: job,
			JobInfo: &structs.PlanJobTuple{
				Namespace: job.Namespace,
				ID:        job.ID,
			},
			EvalID:         eval.ID,
			NodeAllocation: map[string][]*structs.Allocation{node.ID: {alloc}},
		}

		future, err := srv.planQueue.Enqueue(plan)
		must.NoError(t, err)
		futures[i] = future
	}
	for i, future := range futures {
		result, err := future.Wait()
		must.NoError(t, err)
		must.NotNil(t, result, must.Sprintf("plan %d result is nil", i))
	}
	allocs, err := store.AllocsByNode(nil, node.ID)
	must.NoError(t, err)
	must.Len(t, numPlans, allocs, must.Sprintf("expected %d allocations", numPlans))

	// Verify that pipelining occurred by checking the batching metrics.
	// Max > 0 means at least one plan observed another plan already in-flight,
	// proving that pipelining occurred (multiple plans in the Raft pipeline
	// simultaneously)

	data := sink.Data()
	must.NotEq(t, 0, len(data), must.Sprint("no metrics data collected"))

	var maxInFlight float64
	for _, interval := range data {
		if sample, ok := interval.Samples["nomad.nomad.plan.outstanding_apply"]; ok {
			if sample.Max > maxInFlight {
				maxInFlight = sample.Max
			}
		}
	}
	must.Greater(t, 0.0, maxInFlight, must.Sprint("expected pipelined plans"))
}

func TestPlanApply_applyPlan_StaleSnapshotMissingEval(t *testing.T) {
	ci.Parallel(t)

	srv, cleanup := TestServer(t, nil)
	defer cleanup()
	testutil.WaitForKeyring(t, srv.RPC, srv.Region())

	// Register node
	node := mock.Node()
	testRegisterNode(t, srv, node)

	// Seed the job needed by the allocation and plan
	alloc := mock.Alloc()
	alloc.NodeID = node.ID
	setupIndex := srv.raft.AppliedIndex()
	must.NoError(t, srv.State().UpsertJobSummary(setupIndex, mock.JobSummary(alloc.JobID)))
	must.NoError(t, srv.State().UpsertJob(structs.MsgTypeTestSetup, setupIndex, nil, alloc.Job))

	// Take the planner's optimistic snapshot before registering the eval
	snap, err := srv.State().Snapshot()
	must.NoError(t, err)

	// Register eval - canonical state now contains the evaluation, but the older
	// optimistic snapshot does not
	eval := mock.Eval()
	eval.JobID = alloc.JobID
	eval.Namespace = alloc.Namespace
	alloc.EvalID = eval.ID
	must.NoError(t, srv.State().UpsertEvals(
		structs.MsgTypeTestSetup,
		setupIndex,
		[]*structs.Evaluation{eval},
	))

	// Verify the snapshot reproduces the missing evaluation condition
	snapshotEval, err := snap.EvalByID(nil, eval.ID)
	must.NoError(t, err)
	must.Nil(t, snapshotEval)

	plan := &structs.Plan{
		Job:    alloc.Job,
		EvalID: eval.ID,
	}
	result := &structs.PlanResult{
		NodeAllocation: map[string][]*structs.Allocation{
			node.ID: {alloc},
		},
	}

	// Applying the plan must succeed despite the evaluation being absent from the
	// optimistic snapshot
	future, err := srv.applyPlan(plan, result, snap)
	must.NoError(t, err)
	must.NoError(t, future.Error())
	must.Nil(t, future.Response())

	// Verify the rest of the plan was applied to the optimistic snapshot
	optimisticAlloc, err := snap.AllocByID(nil, alloc.ID)
	must.NoError(t, err)
	must.NotNil(t, optimisticAlloc)

	// Verify the Raft request retained EvalID and advanced the eval's ModifyIndex
	// in canonical state
	canonicalEval, err := srv.State().EvalByID(nil, eval.ID)
	must.NoError(t, err)
	must.NotNil(t, canonicalEval)
	must.Eq(t, future.Index(), canonicalEval.ModifyIndex)
}

// TestPlanApply_EvalNodePlan_StaleReservation asserts that an allocation
// updated in place is counted with its stored reservation, not the one in the
// scheduler's copy.
func TestPlanApply_EvalNodePlan_StaleReservation(t *testing.T) {
	ci.Parallel(t)

	released := &structs.AllocReservation{
		CpuShares: new(int64),
		MemoryMB:  new(int64),
	}

	cases := []struct {
		name    string
		stored  *structs.AllocReservation
		planned *structs.AllocReservation
		fit     bool
	}{
		{name: "restored after the snapshot", stored: nil, planned: released, fit: false},
		{name: "released after the snapshot", stored: released, planned: nil, fit: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			state := testStateStore(t)
			node := mock.Node()
			node.ReservedResources = nil

			// The existing allocation holds all of the node's CPU and memory.
			alloc := mock.Alloc()
			alloc.NodeID = node.ID
			alloc.AllocatedResources = structs.NodeResourcesToAllocatedResources(node.NodeResources)
			alloc.AllocatedResources.Shared.DiskMB = 0
			alloc.Reservation = tc.stored.Copy()
			must.NoError(t, state.UpsertJobSummary(999, mock.JobSummary(alloc.JobID)))
			must.NoError(t, state.UpsertNode(structs.MsgTypeTestSetup, 1000, node))
			must.NoError(t, state.UpsertJob(structs.MsgTypeTestSetup, 1001, nil, alloc.Job))
			must.NoError(t, state.UpsertAllocs(structs.MsgTypeTestSetup, 1002, []*structs.Allocation{alloc}))

			// The plan updates a stale copy in place and adds a new allocation.
			updated := alloc.Copy()
			updated.Reservation = tc.planned.Copy()
			placed := mock.Alloc()
			placed.NodeID = node.ID

			snap, err := state.Snapshot()
			must.NoError(t, err)
			plan := &structs.Plan{
				Job: alloc.Job,
				NodeAllocation: map[string][]*structs.Allocation{
					node.ID: {updated, placed},
				},
			}

			fit, reason, err := evaluateNodePlan(snap, plan, node.ID, time.Now)
			must.NoError(t, err)
			must.Eq(t, tc.fit, fit, must.Sprintf("reason: %q", reason))

			// The plan is not changed.
			must.True(t, updated.Reservation.Equal(tc.planned))
		})
	}
}
