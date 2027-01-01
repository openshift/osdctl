// Package upgradestatus provides the osdctl hcp upgrade-status command, which
// surfaces upgrade-phase conditions for HCP clusters from the OCM live resources
// endpoint. This covers the in-progress upgrade gap identified in MCS-1752 and
// MCS-1787: the OCM API goes silent after policy removal, but the ManifestWork
// statusFeedback provides HostedCluster and NodePool conditions that reveal the
// actual upgrade phase.
package upgradestatus

import (
	"fmt"
	"os"
	"strings"
	"text/tabwriter"

	"github.com/openshift/osdctl/cmd/hcp/status"
	"github.com/openshift/osdctl/pkg/utils"
	"github.com/spf13/cobra"
)

// upgradeConditions are the HostedCluster conditions relevant to an in-progress
// or recently completed upgrade. Any of these appearing with a non-AsExpected
// reason signals something worth surfacing to SRE.
var upgradeConditions = map[string]bool{
	"ClusterVersionReleaseAccepted": true,
	"ClusterVersionUpgradeable":     true,
	"ClusterVersionSucceeding":      true,
	"ClusterVersionProgressing":     true,
	"DataPlaneConnectionAvailable":  true,
	// Generic HostedCluster conditions that also reflect upgrade state
	"Available":   true,
	"Progressing": true,
}

// nodePoolUpgradeConditions are the NodePool conditions relevant to in-progress
// node rotation during an upgrade.
var nodePoolUpgradeConditions = map[string]bool{
	"UpdatingVersion": true,
	"AllNodesHealthy": true,
	"Ready":           true,
}

type upgradeStatusOptions struct {
	clusterID string
}

// NewCmdUpgradeStatus creates and returns the upgrade-status command.
func NewCmdUpgradeStatus() *cobra.Command {
	opts := &upgradeStatusOptions{}

	cmd := &cobra.Command{
		Use:   "upgrade-status",
		Short: "Show in-progress or recent upgrade conditions for an HCP cluster",
		Long: `Display upgrade-phase conditions for a ROSA HCP cluster using the OCM live
resources endpoint. Shows ClusterVersion conditions from the HostedCluster and
per-NodePool rotation state, giving SRE/MCS visibility into in-flight upgrades
without requiring direct backplane access to the management cluster.

Upgrade-relevant conditions surfaced:
  HostedCluster: ClusterVersionReleaseAccepted, ClusterVersionUpgradeable,
                 ClusterVersionSucceeding, ClusterVersionProgressing,
                 DataPlaneConnectionAvailable
  NodePool:      UpdatingVersion, AllNodesHealthy

If these conditions are not present in the output, the ManifestWork statusFeedback
rules may not yet include them. In that case, use backplane to access the management
cluster directly and inspect the HostedCluster and NodePool CRs.`,
		Example: `  # Show upgrade status by cluster name
  osdctl hcp upgrade-status --cluster-id my-cluster

  # Show upgrade status by cluster ID
  osdctl hcp upgrade-status --cluster-id 2o9r9r1q4tp0bulsfksdc8fesls54sql`,
		Args:              cobra.NoArgs,
		DisableAutoGenTag: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return opts.run()
		},
	}

	cmd.Flags().StringVarP(&opts.clusterID, "cluster-id", "C", "", "Cluster name, ID, or external ID")
	_ = cmd.MarkFlagRequired("cluster-id")

	return cmd
}

func (o *upgradeStatusOptions) run() error {
	conn, err := utils.CreateConnection()
	if err != nil {
		return fmt.Errorf("failed to create OCM connection: %w", err)
	}
	defer conn.Close()

	cluster, err := utils.GetCluster(conn, o.clusterID)
	if err != nil {
		return fmt.Errorf("failed to find cluster: %w", err)
	}

	if !cluster.Hypershift().Enabled() {
		return fmt.Errorf("cluster %q is not an HCP cluster", o.clusterID)
	}

	liveResponse, err := conn.ClustersMgmt().V1().Clusters().Cluster(cluster.ID()).Resources().Live().Get().Send()
	if err != nil {
		return fmt.Errorf("failed to get live resources: %w", err)
	}

	resources := liveResponse.Body().Resources()
	if len(resources) == 0 {
		return fmt.Errorf("no live resources found for cluster %s", cluster.ID())
	}

	hcpStatus, err := status.ParseLiveResources(resources, cluster.ID())
	if err != nil {
		return fmt.Errorf("failed to parse live resources: %w", err)
	}

	hcpStatus.ClusterID = cluster.ExternalID()
	hcpStatus.ClusterName = cluster.Name()
	hcpStatus.ClusterState = string(cluster.State())

	printUpgradeStatus(hcpStatus)
	return nil
}

// printUpgradeStatus renders the upgrade-focused view of an HCP cluster.
func printUpgradeStatus(s *status.HCPStatus) {
	fmt.Printf("HCP Upgrade Status: %s (%s)\n", s.ClusterName, s.ClusterID)
	if s.ManagementCluster != "" {
		fmt.Printf("Management Cluster:  %s\n", s.ManagementCluster)
	}
	fmt.Println()

	// Determine overall upgrade phase from conditions
	phase := upgradePhase(s)
	fmt.Printf("UPGRADE PHASE: %s\n\n", phase)

	// Control plane section
	fmt.Println("CONTROL PLANE")
	w := newTabWriter()
	if s.Version.Current != "" || s.Version.Desired != "" {
		fmt.Fprintf(w, "  Current Version:\t%s\n", orUnknown(s.Version.Current))
		if s.Version.Desired != "" && s.Version.Desired != s.Version.Current {
			fmt.Fprintf(w, "  Target Version:\t%s\n", s.Version.Desired)
		}
		if s.Version.Status != "" {
			fmt.Fprintf(w, "  CVO Status:\t%s\n", s.Version.Status)
		}
	} else {
		fmt.Fprintf(w, "  Version:\t(not available)\n")
	}
	w.Flush()

	cpConditions := filterConditions(s.HostedClusterConditions, upgradeConditions)
	if len(cpConditions) > 0 {
		fmt.Println()
		fmt.Println("  UPGRADE CONDITIONS")
		printConditionTable("  ", cpConditions)
	} else {
		fmt.Println()
		fmt.Println("  No upgrade conditions available from live resources.")
		fmt.Println("  If an upgrade is in progress, check HostedCluster CR on the management cluster via backplane.")
	}
	fmt.Println()

	// NodePool section
	if len(s.NodePools) == 0 {
		fmt.Println("NODE POOLS")
		fmt.Println("  No NodePool information available")
		fmt.Println()
		return
	}

	for _, np := range s.NodePools {
		header := fmt.Sprintf("NODE POOL: %s", np.Name)
		if np.Version != "" {
			if s.Version.Desired != "" && s.Version.Desired != np.Version {
				header += fmt.Sprintf(" (%s → %s)", np.Version, s.Version.Desired)
			} else {
				header += fmt.Sprintf(" (v%s)", np.Version)
			}
		}
		fmt.Println(header)

		npConds := filterConditions(np.Conditions, nodePoolUpgradeConditions)
		if len(npConds) > 0 {
			printConditionTable("  ", npConds)
		} else {
			fmt.Println("  No upgrade conditions available for this node pool.")
		}
		fmt.Println()
	}
}

// upgradePhase derives a human-readable phase string from the cluster conditions.
func upgradePhase(s *status.HCPStatus) string {
	for _, c := range s.HostedClusterConditions {
		if c.Type == "ClusterVersionProgressing" && c.Status == "True" {
			return "In Progress (control plane upgrading)"
		}
		if c.Type == "Progressing" && c.Status == "True" {
			return "In Progress"
		}
	}

	for _, np := range s.NodePools {
		for _, c := range np.Conditions {
			if c.Type == "UpdatingVersion" && c.Status == "True" {
				return "In Progress (node pool rotation)"
			}
		}
	}

	for _, c := range s.HostedClusterConditions {
		if c.Type == "ClusterVersionSucceeding" && c.Status == "False" {
			return "Degraded (upgrade blocked — see conditions below)"
		}
	}

	if s.Version.Desired != "" && s.Version.Current != "" && s.Version.Desired != s.Version.Current {
		return "Propagating (target version set, waiting for CVO to start)"
	}

	return "No active upgrade"
}

// filterConditions returns only conditions whose type is in the allowed set.
func filterConditions(conditions []status.Condition, allowed map[string]bool) []status.Condition {
	out := make([]status.Condition, 0, len(conditions))
	for _, c := range conditions {
		if allowed[c.Type] {
			out = append(out, c)
		}
	}
	return out
}

// printConditionTable writes a formatted table of conditions.
func printConditionTable(indent string, conditions []status.Condition) {
	w := newTabWriter()
	fmt.Fprintf(w, "%sCONDITION\tSTATUS\tMESSAGE\n", indent)
	for _, c := range conditions {
		msg := c.Message
		if msg == "" {
			msg = c.Reason
		}
		lines := strings.Split(msg, "\n")
		fmt.Fprintf(w, "%s%s\t%s\t%s\n", indent, c.Type, c.Status, lines[0])
		for i := 1; i < len(lines); i++ {
			line := strings.TrimSpace(lines[i])
			if line != "" {
				fmt.Fprintf(w, "%s\t\t%s\n", indent, line)
			}
		}
	}
	w.Flush()
}

func orUnknown(s string) string {
	if s == "" {
		return "(unknown)"
	}
	return s
}

func newTabWriter() *tabwriter.Writer {
	return tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
}
