package cmd

import (
	"context"
	"fmt"
	"strings"

	cmv1 "github.com/openshift-online/ocm-sdk-go/clustersmgmt/v1"
	internalclient "github.com/openshift/osdctl/cmd/hcp/internal/client"
)

// OCMRestoreManager drives the Clusters Service ClusterRestore resource that
// locks an HCP in maintenance while SREs run the out-of-band restore runbook.
type OCMRestoreManager interface {
	PlanPrepare(context.Context, OCMRestorePrepareRequest) (OCMRestorePreparePlan, error)
	Prepare(context.Context, OCMRestorePreparePlan) (*internalclient.ClusterRestore, error)
	PlanTransition(context.Context, OCMRestoreTransitionRequest) (OCMRestoreTransitionPlan, error)
	Transition(context.Context, OCMRestoreTransitionPlan) (*internalclient.ClusterRestore, error)
}

// OCMRestorePrepareRequest identifies the HCP and the optional target management cluster.
type OCMRestorePrepareRequest struct {
	ClusterID string
	TargetMC  string
}

// OCMRestorePreparePlan describes the ClusterRestore that will be created.
type OCMRestorePreparePlan struct {
	HCPClusterID              string
	SourceManagementCluster   string
	SourceManagementClusterID string
	TargetManagementCluster   string
	TargetManagementClusterID string
	CrossManagementCluster    bool
}

// OCMRestoreTransitionRequest identifies the HCP and the caller-driven state to apply.
type OCMRestoreTransitionRequest struct {
	ClusterID string
	State     internalclient.ClusterRestoreState
}

// OCMRestoreTransitionPlan describes the ClusterRestore state change ready for confirmation.
type OCMRestoreTransitionPlan struct {
	HCPClusterID string
	Restore      *internalclient.ClusterRestore
	TargetState  internalclient.ClusterRestoreState
	// AlreadyInState is set when a previous invocation already applied the
	// transition and the worker has not yet finalized it.
	AlreadyInState bool
}

type ocmRestoreClient interface {
	internalclient.ClusterResolver
	Cluster(ctx context.Context, identifier string) (*cmv1.Cluster, error)
	ClusterRestore(ctx context.Context, clusterID string) (*internalclient.ClusterRestore, error)
	CreateClusterRestore(ctx context.Context, clusterID, managementCluster string) (*internalclient.ClusterRestore, error)
	UpdateClusterRestoreState(ctx context.Context, clusterID string, state internalclient.ClusterRestoreState) (*internalclient.ClusterRestore, error)
}

// DefaultOCMRestoreManager is the production OCM restore implementation.
type DefaultOCMRestoreManager struct{ ocmClient ocmRestoreClient }

// NewDefaultOCMRestoreManager creates an OCM restore manager backed by OCM.
func NewDefaultOCMRestoreManager(ocmClient ocmRestoreClient) *DefaultOCMRestoreManager {
	return &DefaultOCMRestoreManager{ocmClient: ocmClient}
}

// Caller-driven transitions accepted by Clusters Service; anything else is
// rejected client-side so the SRE gets an actionable message before confirming.
var allowedRestoreTransitions = map[internalclient.ClusterRestoreState][]internalclient.ClusterRestoreState{
	internalclient.ClusterRestoreStateCompleted: {internalclient.ClusterRestoreStateInProgress},
	internalclient.ClusterRestoreStateCancelled: {internalclient.ClusterRestoreStatePending, internalclient.ClusterRestoreStateInProgress, internalclient.ClusterRestoreStateFailed},
}

// IsActiveRestoreState reports whether Clusters Service treats the restore as
// blocking a new one for the same cluster.
func IsActiveRestoreState(state internalclient.ClusterRestoreState) bool {
	switch state {
	case internalclient.ClusterRestoreStatePending, internalclient.ClusterRestoreStateInProgress, internalclient.ClusterRestoreStateFailed:
		return true
	}
	return false
}

func (m *DefaultOCMRestoreManager) PlanPrepare(ctx context.Context, request OCMRestorePrepareRequest) (OCMRestorePreparePlan, error) {
	cluster, err := m.ocmClient.Resolve(ctx, request.ClusterID)
	if err != nil {
		return OCMRestorePreparePlan{}, fmt.Errorf("resolving cluster: %w", err)
	}
	if cluster.MgmtClusterName == "" || cluster.MgmtClusterID == "" {
		return OCMRestorePreparePlan{}, fmt.Errorf("source management cluster is incomplete")
	}

	existing, err := m.ocmClient.ClusterRestore(ctx, cluster.HCPClusterID)
	if err != nil {
		return OCMRestorePreparePlan{}, err
	}
	if existing != nil && IsActiveRestoreState(existing.State) {
		return OCMRestorePreparePlan{}, fmt.Errorf("cluster %s already has an active restore %s in state %s; complete or cancel it first", cluster.HCPClusterID, existing.ID, existing.State)
	}

	plan := OCMRestorePreparePlan{
		HCPClusterID:              cluster.HCPClusterID,
		SourceManagementCluster:   cluster.MgmtClusterName,
		SourceManagementClusterID: cluster.MgmtClusterID,
		TargetManagementCluster:   cluster.MgmtClusterName,
		TargetManagementClusterID: cluster.MgmtClusterID,
	}
	if strings.TrimSpace(request.TargetMC) == "" {
		return plan, nil
	}

	source, err := m.ocmClient.Cluster(ctx, cluster.MgmtClusterID)
	if err != nil {
		return OCMRestorePreparePlan{}, fmt.Errorf("resolving source management cluster %s: %w", cluster.MgmtClusterID, err)
	}
	target, err := m.ocmClient.Cluster(ctx, request.TargetMC)
	if err != nil {
		return OCMRestorePreparePlan{}, fmt.Errorf("resolving target management cluster %s: %w", request.TargetMC, err)
	}
	if target.Name() == "" || target.ID() == "" {
		return OCMRestorePreparePlan{}, fmt.Errorf("target management cluster is incomplete")
	}
	if target.ID() == cluster.MgmtClusterID {
		// Clusters Service treats the current MC as a single-MC restore; omitting
		// the field keeps that intent unambiguous.
		return plan, nil
	}
	// Backup data is regional, so a cross-region target can never restore it.
	if source.Region() == nil || source.Region().ID() == "" {
		return OCMRestorePreparePlan{}, fmt.Errorf("source management cluster %s has no region", cluster.MgmtClusterName)
	}
	if target.Region() == nil || target.Region().ID() == "" {
		return OCMRestorePreparePlan{}, fmt.Errorf("target management cluster %s has no region", target.Name())
	}
	if target.Region().ID() != source.Region().ID() {
		return OCMRestorePreparePlan{}, fmt.Errorf("target management cluster %s is in region %s, expected source management cluster region %s", target.Name(), target.Region().ID(), source.Region().ID())
	}

	plan.TargetManagementCluster = target.Name()
	plan.TargetManagementClusterID = target.ID()
	plan.CrossManagementCluster = true
	return plan, nil
}

func (m *DefaultOCMRestoreManager) Prepare(ctx context.Context, plan OCMRestorePreparePlan) (*internalclient.ClusterRestore, error) {
	managementCluster := ""
	if plan.CrossManagementCluster {
		managementCluster = plan.TargetManagementCluster
	}
	return m.ocmClient.CreateClusterRestore(ctx, plan.HCPClusterID, managementCluster)
}

func (m *DefaultOCMRestoreManager) PlanTransition(ctx context.Context, request OCMRestoreTransitionRequest) (OCMRestoreTransitionPlan, error) {
	allowedFrom, ok := allowedRestoreTransitions[request.State]
	if !ok {
		return OCMRestoreTransitionPlan{}, fmt.Errorf("restore state %s cannot be set by callers", request.State)
	}
	cluster, err := m.ocmClient.Resolve(ctx, request.ClusterID)
	if err != nil {
		return OCMRestoreTransitionPlan{}, fmt.Errorf("resolving cluster: %w", err)
	}
	restore, err := m.ocmClient.ClusterRestore(ctx, cluster.HCPClusterID)
	if err != nil {
		return OCMRestoreTransitionPlan{}, err
	}
	if restore == nil {
		return OCMRestoreTransitionPlan{}, fmt.Errorf("cluster %s has no restore in OCM", cluster.HCPClusterID)
	}

	plan := OCMRestoreTransitionPlan{HCPClusterID: cluster.HCPClusterID, Restore: restore, TargetState: request.State}
	if restore.State == request.State {
		plan.AlreadyInState = true
		return plan, nil
	}
	if err := checkRestoreTransition(restore.State, request.State, allowedFrom); err != nil {
		return OCMRestoreTransitionPlan{}, fmt.Errorf("restore %s for cluster %s: %w", restore.ID, cluster.HCPClusterID, err)
	}
	return plan, nil
}

func (m *DefaultOCMRestoreManager) Transition(ctx context.Context, plan OCMRestoreTransitionPlan) (*internalclient.ClusterRestore, error) {
	// The worker may advance the restore while the SRE reads the preview, so
	// re-check the state the confirmation was based on.
	current, err := m.ocmClient.ClusterRestore(ctx, plan.HCPClusterID)
	if err != nil {
		return nil, err
	}
	if current == nil {
		return nil, fmt.Errorf("restore %s for cluster %s no longer exists", plan.Restore.ID, plan.HCPClusterID)
	}
	if current.ID != plan.Restore.ID || current.State != plan.Restore.State {
		return nil, fmt.Errorf("restore for cluster %s changed after preview (was %s in state %s, now %s in state %s); re-run the command", plan.HCPClusterID, plan.Restore.ID, plan.Restore.State, current.ID, current.State)
	}
	return m.ocmClient.UpdateClusterRestoreState(ctx, plan.HCPClusterID, plan.TargetState)
}

func checkRestoreTransition(from, to internalclient.ClusterRestoreState, allowedFrom []internalclient.ClusterRestoreState) error {
	for _, state := range allowedFrom {
		if state == from {
			return nil
		}
	}
	allowed := make([]string, 0, len(allowedFrom))
	for _, state := range allowedFrom {
		allowed = append(allowed, string(state))
	}
	return fmt.Errorf("cannot transition from %s to %s; allowed from: %s", from, to, strings.Join(allowed, ", "))
}
