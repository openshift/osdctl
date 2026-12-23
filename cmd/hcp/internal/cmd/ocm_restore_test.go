package cmd

import (
	"context"
	"errors"
	"fmt"
	"testing"

	cmv1 "github.com/openshift-online/ocm-sdk-go/clustersmgmt/v1"
	internalclient "github.com/openshift/osdctl/cmd/hcp/internal/client"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type restoreUpdate struct {
	clusterID string
	state     internalclient.ClusterRestoreState
}

type testOCMRestoreClient struct {
	cluster  ClusterInfo
	clusters map[string]*cmv1.Cluster
	// restores is consumed one per ClusterRestore call; the last entry repeats.
	restores   []*internalclient.ClusterRestore
	restoreErr error
	created    []string
	updates    []restoreUpdate
}

func (c *testOCMRestoreClient) Resolve(_ context.Context, _ string) (ClusterInfo, error) {
	return c.cluster, nil
}

func (c *testOCMRestoreClient) Cluster(_ context.Context, identifier string) (*cmv1.Cluster, error) {
	cluster, ok := c.clusters[identifier]
	if !ok {
		return nil, fmt.Errorf("unexpected cluster %s", identifier)
	}
	return cluster, nil
}

func (c *testOCMRestoreClient) ClusterRestore(_ context.Context, _ string) (*internalclient.ClusterRestore, error) {
	if c.restoreErr != nil {
		return nil, c.restoreErr
	}
	if len(c.restores) == 0 {
		return nil, nil
	}
	restore := c.restores[0]
	if len(c.restores) > 1 {
		c.restores = c.restores[1:]
	}
	return restore, nil
}

func (c *testOCMRestoreClient) CreateClusterRestore(_ context.Context, _ string, managementCluster string) (*internalclient.ClusterRestore, error) {
	c.created = append(c.created, managementCluster)
	return &internalclient.ClusterRestore{ID: "new", State: internalclient.ClusterRestoreStatePending, ManagementCluster: managementCluster}, nil
}

func (c *testOCMRestoreClient) UpdateClusterRestoreState(_ context.Context, clusterID string, state internalclient.ClusterRestoreState) (*internalclient.ClusterRestore, error) {
	c.updates = append(c.updates, restoreUpdate{clusterID: clusterID, state: state})
	return &internalclient.ClusterRestore{ID: "r1", State: state}, nil
}

func mustCluster(t *testing.T, id, name, region string) *cmv1.Cluster {
	t.Helper()
	builder := cmv1.NewCluster().ID(id).Name(name)
	if region != "" {
		builder.Region(cmv1.NewCloudRegion().ID(region))
	}
	cluster, err := builder.Build()
	require.NoError(t, err)
	return cluster
}

func newTestOCMRestoreClient(t *testing.T) *testOCMRestoreClient {
	t.Helper()
	source := mustCluster(t, "source-id", "source-mc", "us-east-1")
	target := mustCluster(t, "target-id", "target-mc", "us-east-1")
	return &testOCMRestoreClient{
		cluster: ClusterInfo{HCPClusterID: "hcp-id", MgmtClusterID: "source-id", MgmtClusterName: "source-mc"},
		clusters: map[string]*cmv1.Cluster{
			"source-id": source, "source-mc": source,
			"target-id": target, "target-mc": target,
			"other-region": mustCluster(t, "other-id", "other-mc", "us-west-2"),
			"no-region":    mustCluster(t, "noregion-id", "noregion-mc", ""),
		},
	}
}

func TestPlanPrepare(t *testing.T) {
	for _, tt := range []struct {
		name       string
		targetMC   string
		existing   *internalclient.ClusterRestore
		wantCross  bool
		wantTarget string
		wantErr    string
	}{
		{name: "omitted target is single MC", wantTarget: "source-mc"},
		{name: "current MC by name is single MC", targetMC: "source-mc", wantTarget: "source-mc"},
		{name: "current MC by ID is single MC", targetMC: "source-id", wantTarget: "source-mc"},
		{name: "different MC is cross MC", targetMC: "target-id", wantCross: true, wantTarget: "target-mc"},
		{name: "different region rejected", targetMC: "other-region", wantErr: "is in region us-west-2"},
		{name: "target without region rejected", targetMC: "no-region", wantErr: "target management cluster noregion-mc has no region"},
		{name: "unknown target", targetMC: "missing", wantErr: "resolving target management cluster missing"},
		{name: "active restore blocks", existing: &internalclient.ClusterRestore{ID: "r0", State: internalclient.ClusterRestoreStateFailed}, wantErr: "already has an active restore r0 in state failed"},
		{name: "finalizing restore does not block", existing: &internalclient.ClusterRestore{ID: "r0", State: internalclient.ClusterRestoreStateCompleted}, wantTarget: "source-mc"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			client := newTestOCMRestoreClient(t)
			if tt.existing != nil {
				client.restores = []*internalclient.ClusterRestore{tt.existing}
			}
			manager := NewDefaultOCMRestoreManager(client)

			plan, err := manager.PlanPrepare(context.Background(), OCMRestorePrepareRequest{ClusterID: "hcp", TargetMC: tt.targetMC})
			if tt.wantErr != "" {
				assert.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, "hcp-id", plan.HCPClusterID)
			assert.Equal(t, "source-mc", plan.SourceManagementCluster)
			assert.Equal(t, tt.wantCross, plan.CrossManagementCluster)
			assert.Equal(t, tt.wantTarget, plan.TargetManagementCluster)

			_, err = manager.Prepare(context.Background(), plan)
			require.NoError(t, err)
			wantField := ""
			if tt.wantCross {
				wantField = tt.wantTarget
			}
			assert.Equal(t, []string{wantField}, client.created)
		})
	}
}

func TestPlanPrepareIncompleteSource(t *testing.T) {
	client := newTestOCMRestoreClient(t)
	client.cluster.MgmtClusterName = ""
	_, err := NewDefaultOCMRestoreManager(client).PlanPrepare(context.Background(), OCMRestorePrepareRequest{ClusterID: "hcp"})
	assert.ErrorContains(t, err, "source management cluster is incomplete")
}

func TestPlanPrepareRestoreLookupError(t *testing.T) {
	client := newTestOCMRestoreClient(t)
	client.restoreErr = errors.New("ocm down")
	_, err := NewDefaultOCMRestoreManager(client).PlanPrepare(context.Background(), OCMRestorePrepareRequest{ClusterID: "hcp"})
	assert.ErrorContains(t, err, "ocm down")
}

func TestPlanTransition(t *testing.T) {
	restore := func(state internalclient.ClusterRestoreState) *internalclient.ClusterRestore {
		return &internalclient.ClusterRestore{ID: "r1", State: state}
	}
	for _, tt := range []struct {
		name        string
		restore     *internalclient.ClusterRestore
		target      internalclient.ClusterRestoreState
		wantAlready bool
		wantErr     string
	}{
		{name: "complete in progress", restore: restore(internalclient.ClusterRestoreStateInProgress), target: internalclient.ClusterRestoreStateCompleted},
		{name: "complete pending rejected", restore: restore(internalclient.ClusterRestoreStatePending), target: internalclient.ClusterRestoreStateCompleted, wantErr: "cannot transition from pending to completed; allowed from: in_progress"},
		{name: "complete failed rejected", restore: restore(internalclient.ClusterRestoreStateFailed), target: internalclient.ClusterRestoreStateCompleted, wantErr: "cannot transition from failed to completed"},
		{name: "complete already completed", restore: restore(internalclient.ClusterRestoreStateCompleted), target: internalclient.ClusterRestoreStateCompleted, wantAlready: true},
		{name: "cancel pending", restore: restore(internalclient.ClusterRestoreStatePending), target: internalclient.ClusterRestoreStateCancelled},
		{name: "cancel in progress", restore: restore(internalclient.ClusterRestoreStateInProgress), target: internalclient.ClusterRestoreStateCancelled},
		{name: "cancel failed", restore: restore(internalclient.ClusterRestoreStateFailed), target: internalclient.ClusterRestoreStateCancelled},
		{name: "cancel completed rejected", restore: restore(internalclient.ClusterRestoreStateCompleted), target: internalclient.ClusterRestoreStateCancelled, wantErr: "cannot transition from completed to cancelled; allowed from: pending, in_progress, failed"},
		{name: "cancel already cancelled", restore: restore(internalclient.ClusterRestoreStateCancelled), target: internalclient.ClusterRestoreStateCancelled, wantAlready: true},
		{name: "no restore", target: internalclient.ClusterRestoreStateCancelled, wantErr: "cluster hcp-id has no restore in OCM"},
		{name: "worker-only state rejected", restore: restore(internalclient.ClusterRestoreStatePending), target: internalclient.ClusterRestoreStateInProgress, wantErr: "cannot be set by callers"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			client := newTestOCMRestoreClient(t)
			if tt.restore != nil {
				client.restores = []*internalclient.ClusterRestore{tt.restore}
			}
			plan, err := NewDefaultOCMRestoreManager(client).PlanTransition(context.Background(), OCMRestoreTransitionRequest{ClusterID: "hcp", State: tt.target})
			if tt.wantErr != "" {
				assert.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.wantAlready, plan.AlreadyInState)
			assert.Equal(t, tt.target, plan.TargetState)
			assert.Same(t, tt.restore, plan.Restore)
		})
	}
}

func TestTransition(t *testing.T) {
	previewed := &internalclient.ClusterRestore{ID: "r1", State: internalclient.ClusterRestoreStateInProgress}
	plan := OCMRestoreTransitionPlan{HCPClusterID: "hcp-id", Restore: previewed, TargetState: internalclient.ClusterRestoreStateCompleted}

	for _, tt := range []struct {
		name        string
		current     *internalclient.ClusterRestore
		wantErr     string
		wantUpdated bool
	}{
		{name: "unchanged", current: &internalclient.ClusterRestore{ID: "r1", State: internalclient.ClusterRestoreStateInProgress}, wantUpdated: true},
		{name: "state changed", current: &internalclient.ClusterRestore{ID: "r1", State: internalclient.ClusterRestoreStateFailed}, wantErr: "changed after preview"},
		{name: "replaced", current: &internalclient.ClusterRestore{ID: "r2", State: internalclient.ClusterRestoreStateInProgress}, wantErr: "changed after preview"},
		{name: "deleted", wantErr: "no longer exists"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			client := newTestOCMRestoreClient(t)
			if tt.current != nil {
				client.restores = []*internalclient.ClusterRestore{tt.current}
			}
			result, err := NewDefaultOCMRestoreManager(client).Transition(context.Background(), plan)
			if tt.wantErr != "" {
				assert.ErrorContains(t, err, tt.wantErr)
				assert.Empty(t, client.updates)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, internalclient.ClusterRestoreStateCompleted, result.State)
			assert.Equal(t, []restoreUpdate{{clusterID: "hcp-id", state: internalclient.ClusterRestoreStateCompleted}}, client.updates)
		})
	}
}
