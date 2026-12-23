package restore

import (
	"context"
	"fmt"
	"io"
	"strings"
	"time"

	internalclient "github.com/openshift/osdctl/cmd/hcp/internal/client"
	internalcmd "github.com/openshift/osdctl/cmd/hcp/internal/cmd"
	hcpflags "github.com/openshift/osdctl/cmd/hcp/internal/flags"
	"github.com/openshift/osdctl/pkg/utils"
	logrus "github.com/sirupsen/logrus"
	"github.com/spf13/cobra"
)

// newOCMRestoreManager is a seam so command tests can run without a real OCM connection.
var newOCMRestoreManager = func(cmd *cobra.Command) (internalcmd.OCMRestoreManager, func(), error) {
	logger := logrus.New()
	logger.SetOutput(cmd.ErrOrStderr())
	ocmConn, err := utils.CreateConnection()
	if err != nil {
		return nil, nil, fmt.Errorf("creating OCM connection: %w", err)
	}
	manager := internalcmd.NewDefaultOCMRestoreManager(internalclient.NewOCMClient(ocmConn, internalclient.WithLogger{Logger: logger}))
	return manager, func() { ocmConn.Close() }, nil
}

type ocmPrepareFlags struct {
	hcpflags.Cluster
	hcpflags.Destination
}

func NewCmdOCMPrepare() *cobra.Command {
	flags := &ocmPrepareFlags{}
	cmd := &cobra.Command{
		Use:   "ocm-prepare --cluster-id <cluster-id> [--target-mc <management-cluster>]",
		Short: "Create a ClusterRestore in OCM to lock an HCP in maintenance before restoring it",
		Long: `Create a ClusterRestore resource in OCM for an HCP cluster.

Clusters Service places the cluster into maintenance and, for a cross-MC restore,
grants the target management cluster access to the cluster's backups and
reassigns the cluster to it. Run this before executing the restore runbook, then
finish with "ocm-complete" or abort with "ocm-cancel".

Omit --target-mc (or pass the current management cluster) for a single-MC restore.`,
		Example: `  # Restore on the current management cluster
  osdctl hcp restore ocm-prepare --cluster-id ${CLUSTER_ID}

  # Restore onto a different management cluster
  osdctl hcp restore ocm-prepare --cluster-id ${CLUSTER_ID} --target-mc ${TARGET_MC}`,
		Args:              cobra.NoArgs,
		DisableAutoGenTag: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			manager, closer, err := newOCMRestoreManager(cmd)
			if err != nil {
				return err
			}
			defer closer()
			return runOCMPrepare(cmd.Context(), cmd.InOrStdin(), cmd.OutOrStdout(), cmd.ErrOrStderr(), manager, internalcmd.OCMRestorePrepareRequest{
				ClusterID: string(flags.Cluster),
				TargetMC:  string(flags.Destination),
			})
		},
	}
	flags.AddRequired(cmd)
	flags.Destination.Add(cmd, "Internal ID, name, or external ID of the target management cluster (defaults to the current one)")
	return cmd
}

func runOCMPrepare(ctx context.Context, in io.Reader, out, errOut io.Writer, manager internalcmd.OCMRestoreManager, request internalcmd.OCMRestorePrepareRequest) error {
	plan, err := manager.PlanPrepare(ctx, request)
	if err != nil {
		return err
	}
	mode := "single-MC (cluster stays on its current management cluster)"
	if plan.CrossManagementCluster {
		mode = "cross-MC (cluster is moved to the target management cluster)"
	}
	message := fmt.Sprintf("Create ClusterRestore in OCM? The cluster will be placed into maintenance.\nHCP: %s\nRestore mode: %s\nSource management cluster: %s (%s)\nTarget management cluster: %s (%s)\nContinue? [y/N] ",
		plan.HCPClusterID, mode, plan.SourceManagementCluster, plan.SourceManagementClusterID, plan.TargetManagementCluster, plan.TargetManagementClusterID)
	if !confirm(in, errOut, message) {
		_, err := fmt.Fprintln(errOut, "ClusterRestore creation cancelled.")
		return err
	}
	restore, err := manager.Prepare(ctx, plan)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(out, "ClusterRestore created for HCP %s.\n", plan.HCPClusterID); err != nil {
		return err
	}
	return printClusterRestore(out, restore)
}

func NewCmdOCMCancel() *cobra.Command {
	return newOCMTransitionCommand(ocmTransition{
		use:   "ocm-cancel",
		short: "Cancel the HCP ClusterRestore in OCM, rolling back changes and leaving maintenance",
		long: `Cancel the ClusterRestore resource in OCM for an HCP cluster.

Allowed while the restore is pending, in_progress or failed. Clusters Service
reverts the cluster references it changed, takes the cluster out of maintenance
and deletes the restore resource. Use this to abort a restore, or after reviewing
a failed one.`,
		state: internalclient.ClusterRestoreStateCancelled,
		verb:  "Cancel",
		done:  "cancelled; Clusters Service will roll back any changes, exit maintenance and remove the restore",
	})
}

func NewCmdOCMComplete() *cobra.Command {
	return newOCMTransitionCommand(ocmTransition{
		use:   "ocm-complete",
		short: "Complete the HCP ClusterRestore in OCM once the restore runbook has finished",
		long: `Mark the ClusterRestore resource in OCM for an HCP cluster as completed.

Run this only after the out-of-band restore steps (etcd restore and HostedCluster
migration) have been verified. Allowed only while the restore is in_progress.
Clusters Service then takes the cluster out of maintenance and deletes the
restore resource.`,
		state: internalclient.ClusterRestoreStateCompleted,
		verb:  "Complete",
		done:  "completed; Clusters Service will exit maintenance and remove the restore",
	})
}

type ocmTransition struct {
	use, short, long string
	state            internalclient.ClusterRestoreState
	verb, done       string
}

func newOCMTransitionCommand(transition ocmTransition) *cobra.Command {
	var cluster hcpflags.Cluster
	cmd := &cobra.Command{
		Use:               transition.use + " --cluster-id <cluster-id>",
		Short:             transition.short,
		Long:              transition.long,
		Example:           fmt.Sprintf("  osdctl hcp restore %s --cluster-id ${CLUSTER_ID}", transition.use),
		Args:              cobra.NoArgs,
		DisableAutoGenTag: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			manager, closer, err := newOCMRestoreManager(cmd)
			if err != nil {
				return err
			}
			defer closer()
			return runOCMTransition(cmd.Context(), cmd.InOrStdin(), cmd.OutOrStdout(), cmd.ErrOrStderr(), manager, transition, string(cluster))
		},
	}
	cluster.AddRequired(cmd)
	return cmd
}

func runOCMTransition(ctx context.Context, in io.Reader, out, errOut io.Writer, manager internalcmd.OCMRestoreManager, transition ocmTransition, clusterID string) error {
	plan, err := manager.PlanTransition(ctx, internalcmd.OCMRestoreTransitionRequest{ClusterID: clusterID, State: transition.state})
	if err != nil {
		return err
	}
	if plan.AlreadyInState {
		if _, err := fmt.Fprintf(out, "ClusterRestore for HCP %s is already %s. Nothing to update.\n", plan.HCPClusterID, transition.state); err != nil {
			return err
		}
		return printClusterRestore(out, plan.Restore)
	}

	var details strings.Builder
	_ = printClusterRestore(&details, plan.Restore)
	message := fmt.Sprintf("%s ClusterRestore in OCM?\nHCP: %s\n%sNew state: %s\nContinue? [y/N] ", transition.verb, plan.HCPClusterID, details.String(), transition.state)
	if !confirm(in, errOut, message) {
		_, err := fmt.Fprintf(errOut, "ClusterRestore was not updated.\n")
		return err
	}
	restore, err := manager.Transition(ctx, plan)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(out, "ClusterRestore for HCP %s %s.\n", plan.HCPClusterID, transition.done); err != nil {
		return err
	}
	return printClusterRestore(out, restore)
}

func printClusterRestore(out io.Writer, restore *internalclient.ClusterRestore) error {
	if restore == nil {
		return nil
	}
	managementCluster := restore.ManagementCluster
	if managementCluster == "" {
		managementCluster = "(current)"
	}
	lines := []string{
		"Restore ID: " + restore.ID,
		"State: " + string(restore.State),
	}
	if restore.StateDescription != "" {
		lines = append(lines, "State description: "+restore.StateDescription)
	}
	lines = append(lines, "Target management cluster: "+managementCluster)
	if restore.UpdateTimestamp != nil {
		lines = append(lines, "Last updated: "+restore.UpdateTimestamp.Format(time.RFC3339))
	}
	for _, line := range lines {
		if _, err := fmt.Fprintln(out, line); err != nil {
			return err
		}
	}
	return nil
}
