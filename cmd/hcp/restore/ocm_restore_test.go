package restore

import (
	"context"
	"errors"
	"strings"
	"testing"

	internalclient "github.com/openshift/osdctl/cmd/hcp/internal/client"
	internalcmd "github.com/openshift/osdctl/cmd/hcp/internal/cmd"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakeOCMRestoreManager struct {
	preparePlan    internalcmd.OCMRestorePreparePlan
	transitionPlan internalcmd.OCMRestoreTransitionPlan
	planErr        error
	prepareReqs    []internalcmd.OCMRestorePrepareRequest
	transitionReqs []internalcmd.OCMRestoreTransitionRequest
	prepared       int
	transitioned   int
}

func (m *fakeOCMRestoreManager) PlanPrepare(_ context.Context, request internalcmd.OCMRestorePrepareRequest) (internalcmd.OCMRestorePreparePlan, error) {
	m.prepareReqs = append(m.prepareReqs, request)
	return m.preparePlan, m.planErr
}

func (m *fakeOCMRestoreManager) Prepare(_ context.Context, plan internalcmd.OCMRestorePreparePlan) (*internalclient.ClusterRestore, error) {
	m.prepared++
	return &internalclient.ClusterRestore{ID: "r1", State: internalclient.ClusterRestoreStatePending, ManagementCluster: "target-mc"}, nil
}

func (m *fakeOCMRestoreManager) PlanTransition(_ context.Context, request internalcmd.OCMRestoreTransitionRequest) (internalcmd.OCMRestoreTransitionPlan, error) {
	m.transitionReqs = append(m.transitionReqs, request)
	return m.transitionPlan, m.planErr
}

func (m *fakeOCMRestoreManager) Transition(_ context.Context, plan internalcmd.OCMRestoreTransitionPlan) (*internalclient.ClusterRestore, error) {
	m.transitioned++
	return &internalclient.ClusterRestore{ID: plan.Restore.ID, State: plan.TargetState}, nil
}

func useFakeOCMRestoreManager(t *testing.T, manager *fakeOCMRestoreManager) {
	t.Helper()
	original := newOCMRestoreManager
	newOCMRestoreManager = func(*cobra.Command) (internalcmd.OCMRestoreManager, func(), error) {
		return manager, func() {}, nil
	}
	t.Cleanup(func() { newOCMRestoreManager = original })
}

func runRestoreCommand(t *testing.T, input string, args ...string) (string, string, error) {
	t.Helper()
	cmd := NewCmdRestore()
	var out, errOut strings.Builder
	cmd.SetIn(strings.NewReader(input))
	cmd.SetOut(&out)
	cmd.SetErr(&errOut)
	cmd.SetArgs(args)
	err := cmd.Execute()
	return out.String(), errOut.String(), err
}

func TestOCMRestoreCommandFlags(t *testing.T) {
	restore := NewCmdRestore()
	for name, flags := range map[string][]string{
		"ocm-prepare":  {"cluster-id", "target-mc"},
		"ocm-cancel":   {"cluster-id"},
		"ocm-complete": {"cluster-id"},
	} {
		cmd, _, err := restore.Find([]string{name})
		require.NoError(t, err)
		for _, flag := range flags {
			assert.NotNil(t, cmd.Flags().Lookup(flag), "%s --%s", name, flag)
		}
		assert.Contains(t, cmd.Example, "osdctl hcp restore "+name)
	}
}

func TestOCMPrepareCommand(t *testing.T) {
	plan := internalcmd.OCMRestorePreparePlan{
		HCPClusterID: "hcp-id", SourceManagementCluster: "source-mc", SourceManagementClusterID: "source-id",
		TargetManagementCluster: "target-mc", TargetManagementClusterID: "target-id", CrossManagementCluster: true,
	}

	t.Run("confirmed", func(t *testing.T) {
		manager := &fakeOCMRestoreManager{preparePlan: plan}
		useFakeOCMRestoreManager(t, manager)

		out, errOut, err := runRestoreCommand(t, "y\n", "ocm-prepare", "-C", "hcp", "--target-mc", "target-mc")

		require.NoError(t, err)
		assert.Equal(t, []internalcmd.OCMRestorePrepareRequest{{ClusterID: "hcp", TargetMC: "target-mc"}}, manager.prepareReqs)
		assert.Equal(t, 1, manager.prepared)
		assert.Contains(t, errOut, "Restore mode: cross-MC")
		assert.Contains(t, errOut, "Target management cluster: target-mc (target-id)")
		assert.Contains(t, out, "ClusterRestore created for HCP hcp-id.")
		assert.Contains(t, out, "Restore ID: r1")
		assert.Contains(t, out, "State: pending")
	})

	t.Run("declined", func(t *testing.T) {
		single := plan
		single.CrossManagementCluster = false
		manager := &fakeOCMRestoreManager{preparePlan: single}
		useFakeOCMRestoreManager(t, manager)

		out, errOut, err := runRestoreCommand(t, "n\n", "ocm-prepare", "-C", "hcp")

		require.NoError(t, err)
		assert.Zero(t, manager.prepared)
		assert.Contains(t, errOut, "Restore mode: single-MC")
		assert.Contains(t, errOut, "ClusterRestore creation cancelled.")
		assert.Empty(t, out)
	})

	t.Run("plan error", func(t *testing.T) {
		manager := &fakeOCMRestoreManager{planErr: errors.New("already has an active restore")}
		useFakeOCMRestoreManager(t, manager)

		_, _, err := runRestoreCommand(t, "y\n", "ocm-prepare", "-C", "hcp")

		assert.ErrorContains(t, err, "already has an active restore")
		assert.Zero(t, manager.prepared)
	})

	t.Run("cluster required", func(t *testing.T) {
		useFakeOCMRestoreManager(t, &fakeOCMRestoreManager{})
		_, _, err := runRestoreCommand(t, "", "ocm-prepare")
		assert.ErrorContains(t, err, `"cluster-id" not set`)
	})
}

func TestOCMTransitionCommands(t *testing.T) {
	for _, tt := range []struct {
		command  string
		state    internalclient.ClusterRestoreState
		from     internalclient.ClusterRestoreState
		wantDone string
	}{
		{command: "ocm-complete", state: internalclient.ClusterRestoreStateCompleted, from: internalclient.ClusterRestoreStateInProgress, wantDone: "completed; Clusters Service will exit maintenance"},
		{command: "ocm-cancel", state: internalclient.ClusterRestoreStateCancelled, from: internalclient.ClusterRestoreStateFailed, wantDone: "cancelled; Clusters Service will roll back"},
	} {
		previewed := &internalclient.ClusterRestore{ID: "r1", State: tt.from, StateDescription: "details", ManagementCluster: "target-mc"}
		plan := internalcmd.OCMRestoreTransitionPlan{HCPClusterID: "hcp-id", Restore: previewed, TargetState: tt.state}

		t.Run(tt.command+" confirmed", func(t *testing.T) {
			manager := &fakeOCMRestoreManager{transitionPlan: plan}
			useFakeOCMRestoreManager(t, manager)

			out, errOut, err := runRestoreCommand(t, "yes\n", tt.command, "-C", "hcp")

			require.NoError(t, err)
			assert.Equal(t, []internalcmd.OCMRestoreTransitionRequest{{ClusterID: "hcp", State: tt.state}}, manager.transitionReqs)
			assert.Equal(t, 1, manager.transitioned)
			assert.Contains(t, errOut, "State: "+string(tt.from))
			assert.Contains(t, errOut, "State description: details")
			assert.Contains(t, errOut, "New state: "+string(tt.state))
			assert.Contains(t, out, tt.wantDone)
		})

		t.Run(tt.command+" declined", func(t *testing.T) {
			manager := &fakeOCMRestoreManager{transitionPlan: plan}
			useFakeOCMRestoreManager(t, manager)

			_, errOut, err := runRestoreCommand(t, "\n", tt.command, "-C", "hcp")

			require.NoError(t, err)
			assert.Zero(t, manager.transitioned)
			assert.Contains(t, errOut, "ClusterRestore was not updated.")
		})

		t.Run(tt.command+" already applied", func(t *testing.T) {
			already := plan
			already.AlreadyInState = true
			already.Restore = &internalclient.ClusterRestore{ID: "r1", State: tt.state}
			manager := &fakeOCMRestoreManager{transitionPlan: already}
			useFakeOCMRestoreManager(t, manager)

			out, _, err := runRestoreCommand(t, "", tt.command, "-C", "hcp")

			require.NoError(t, err)
			assert.Zero(t, manager.transitioned)
			assert.Contains(t, out, "is already "+string(tt.state)+". Nothing to update.")
		})
	}
}

func TestPrintClusterRestoreDefaultsManagementCluster(t *testing.T) {
	var out strings.Builder
	require.NoError(t, printClusterRestore(&out, &internalclient.ClusterRestore{ID: "r1", State: internalclient.ClusterRestoreStatePending}))
	assert.Contains(t, out.String(), "Target management cluster: (current)")
	assert.NotContains(t, out.String(), "State description")
	assert.NoError(t, printClusterRestore(&out, nil))
}
