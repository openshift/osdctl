// Package bootimagedrift implements `osdctl cluster boot-image-drift`, which
// detects boot-image (AMI) drift on managed OSD and ROSA Classic clusters, for a
// single cluster or across the fleet.
package bootimagedrift

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"text/tabwriter"
	"time"

	sdk "github.com/openshift-online/ocm-sdk-go"
	cmv1 "github.com/openshift-online/ocm-sdk-go/clustersmgmt/v1"
	"github.com/openshift/osdctl/pkg/bootimage"
	"github.com/openshift/osdctl/pkg/k8s"
	"github.com/openshift/osdctl/pkg/utils"
	"github.com/spf13/cobra"
	"k8s.io/client-go/dynamic"
)

// fleetSearch selects managed, non-HCP AWS clusters. ROSA HCP is excluded
// because its worker boot images track the release payload via NodePools and it
// has no CPMS/master Machine to drift. GCP is excluded because v1 only supports
// the AWS AMI image model.
const fleetSearch = "managed = 'true' and cloud_provider.id = 'aws' and hypershift.enabled = 'false'"

type options struct {
	fleet       bool
	search      string
	output      string
	concurrency int
	driftOnly   bool
	timeout     time.Duration
}

// NewCmdBootImageDrift returns the `boot-image-drift` cobra command.
func NewCmdBootImageDrift() *cobra.Command {
	o := &options{}
	cmd := &cobra.Command{
		Use:   "boot-image-drift [CLUSTER_ID]",
		Short: "Detect boot-image (AMI) drift on OSD/ROSA Classic clusters",
		Long: `Detect boot-image (AMI) drift on managed OSD and ROSA Classic clusters.

For each cluster the command compares the AMIs referenced by the
ControlPlaneMachineSet (masters) and MachineSets (workers/infra) against the set
of expected AMIs published in that cluster's coreos-bootimages ConfigMap, and
reports masters, workers and infra separately.

Pass a cluster identifier to scan a single cluster, or --fleet to scan all
managed, non-HCP AWS clusters.

Drift is assessed for OSD. For ROSA the expected boot image is resolved by
clusters-service (not the in-cluster coreos-bootimages), so ROSA clusters are
reported as "inventory" - their boot-image AMIs are listed but not classified as
drift/no-drift. ROSA HCP is out of scope (worker boot images are managed by
NodePools/HyperShift) and GCP uses a different image model that is not yet
supported. Clusters that are not reachable or not yet installed are reported as
"unknown".

Note: fleet mode performs a backplane login per cluster, which is slow and
generates access records at scale; it is a stopgap pending a server-side
(OCM/Insights) fleet signal.`,
		Example: `  # Single cluster
  osdctl cluster boot-image-drift <cluster-id>

  # Whole fleet, only show drifted clusters, JSON output
  osdctl cluster boot-image-drift --fleet --drift-only -o json`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return o.run(cmd.Context(), args)
		},
	}
	cmd.Flags().BoolVar(&o.fleet, "fleet", false, "Scan all managed non-HCP AWS clusters instead of a single cluster")
	cmd.Flags().StringVar(&o.search, "search", fleetSearch, "OCM search expression used for fleet selection")
	cmd.Flags().StringVarP(&o.output, "output", "o", "", "Output format. One of: json")
	cmd.Flags().IntVar(&o.concurrency, "concurrency", 4, "Number of clusters to scan in parallel in fleet mode")
	cmd.Flags().BoolVar(&o.driftOnly, "drift-only", false, "Only report clusters with detected drift")
	cmd.Flags().DurationVar(&o.timeout, "timeout", 120*time.Second, "Per-cluster timeout for backplane login and inspection")
	return cmd
}

func (o *options) run(ctx context.Context, args []string) error {
	if o.fleet && len(args) > 0 {
		return fmt.Errorf("specify either a cluster id or --fleet, not both")
	}
	if !o.fleet && len(args) == 0 {
		return fmt.Errorf("provide a cluster id, or use --fleet to scan the fleet")
	}
	if o.output != "" && o.output != "json" {
		return fmt.Errorf("unsupported output format %q (supported: json)", o.output)
	}
	if ctx == nil {
		ctx = context.Background()
	}

	conn, err := utils.CreateConnection()
	if err != nil {
		return err
	}
	defer conn.Close()

	clusters, err := o.selectClusters(conn, args)
	if err != nil {
		return err
	}
	if len(clusters) == 0 {
		return fmt.Errorf("no matching clusters found")
	}
	if !o.fleet && len(clusters) > 1 {
		fmt.Fprintf(os.Stderr, "warning: identifier %q matched %d clusters; scanning all of them\n", args[0], len(clusters))
	}

	reports := o.scanAll(ctx, clusters)

	sort.Slice(reports, func(i, j int) bool { return reports[i].Name < reports[j].Name })
	if o.driftOnly {
		filtered := reports[:0]
		for _, r := range reports {
			if r.Status == bootimage.StatusDrift {
				filtered = append(filtered, r)
			}
		}
		reports = filtered
	}

	if o.output == "json" {
		return printJSON(reports)
	}
	return printTable(reports)
}

func (o *options) selectClusters(conn *sdk.Connection, args []string) ([]*cmv1.Cluster, error) {
	if o.fleet {
		return utils.ApplyFilters(conn, []string{o.search})
	}
	return utils.ApplyFilters(conn, []string{utils.GenerateQuery(args[0])})
}

func (o *options) scanAll(ctx context.Context, clusters []*cmv1.Cluster) []bootimage.ClusterDriftReport {
	results := make([]bootimage.ClusterDriftReport, len(clusters))
	sem := make(chan struct{}, max(1, o.concurrency))
	total := len(clusters)
	var done int64
	var wg sync.WaitGroup
	for i, c := range clusters {
		wg.Add(1)
		go func(i int, c *cmv1.Cluster) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			results[i] = o.scanOne(ctx, c)
			// Stream progress to stderr so long fleet runs are observable and a
			// crash still leaves a trail of what completed.
			n := atomic.AddInt64(&done, 1)
			fmt.Fprintf(os.Stderr, "[%d/%d] %s %s\n", n, total, results[i].Name, results[i].Status)
		}(i, c)
	}
	wg.Wait()
	return results
}

// scanOne builds the base report from OCM metadata, then (for reachable AWS
// clusters) logs in via backplane and runs the in-cluster comparison, bounded by
// a per-cluster timeout so one unresponsive cluster cannot stall the run.
func (o *options) scanOne(parent context.Context, c *cmv1.Cluster) bootimage.ClusterDriftReport {
	ctx, cancel := context.WithTimeout(parent, o.timeout)
	defer cancel()
	base := bootimage.ClusterDriftReport{
		ClusterID:     c.ID(),
		Name:          c.Name(),
		Product:       c.Product().ID(),
		CloudProvider: c.CloudProvider().ID(),
		Region:        c.Region().ID(),
		Version:       c.Version().RawID(),
	}

	// Guard: HCP should be filtered out already, but never scan it.
	if c.Hypershift().Enabled() {
		base.Status = bootimage.StatusUnknown
		base.Reasons = append(base.Reasons, "HCP cluster - out of scope")
		return base
	}
	// v1 supports AWS AMI drift only; GCP uses a different image model.
	if base.CloudProvider != "aws" {
		base.Status = bootimage.StatusUnknown
		base.Reasons = append(base.Reasons, "non-AWS cloud provider not yet supported")
		return base
	}
	// Only reachable (installed) clusters can be inspected; others are unknown.
	if c.State() != cmv1.ClusterStateReady {
		base.Status = bootimage.StatusUnknown
		base.Reasons = append(base.Reasons, fmt.Sprintf("cluster not ready (state=%s)", c.State()))
		return base
	}

	// Run login + inspection in a goroutine so the per-cluster timeout also
	// bounds the (context-unaware) backplane login, not just the API reads.
	resultCh := make(chan bootimage.ClusterDriftReport, 1)
	go func() {
		cfg, err := k8s.NewRestConfig(c.ID())
		if err != nil {
			resultCh <- unreachable(base, err)
			return
		}
		dyn, err := dynamic.NewForConfig(cfg)
		if err != nil {
			resultCh <- unreachable(base, err)
			return
		}
		resultCh <- bootimage.ScanCluster(ctx, dyn, base)
	}()

	select {
	case <-ctx.Done():
		return unreachable(base, fmt.Errorf("timed out after %s", o.timeout))
	case rep := <-resultCh:
		return rep
	}
}

func unreachable(base bootimage.ClusterDriftReport, err error) bootimage.ClusterDriftReport {
	base.Status = bootimage.StatusUnknown
	base.Reachable = false
	base.Error = err.Error()
	return base
}

func printJSON(reports []bootimage.ClusterDriftReport) error {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(reports)
}

func printTable(reports []bootimage.ClusterDriftReport) error {
	w := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
	if _, err := fmt.Fprintln(w, "CLUSTER\tID\tPRODUCT\tREGION\tVERSION\tSTATUS\tMASTERS\tWORKERS\tINFRA\tMGMT\tUPGRADEABLE\tNOTES"); err != nil {
		return err
	}
	var drift, unknown, inventory int
	for _, r := range reports {
		switch r.Status {
		case bootimage.StatusDrift:
			drift++
		case bootimage.StatusUnknown:
			unknown++
		case bootimage.StatusInventory:
			inventory++
		}
		notes := joinReasons(r)
		if _, err := fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
			r.Name, r.ClusterID, r.Product, r.Region, r.Version, r.Status,
			roleCell(r, bootimage.RoleMaster), roleCell(r, bootimage.RoleWorker), roleCell(r, bootimage.RoleInfra),
			mgmtCell(r), upgradeableCell(r), notes); err != nil {
			return err
		}
	}
	if err := w.Flush(); err != nil {
		return err
	}
	_, err := fmt.Printf("\n%d cluster(s): %d drift, %d unknown, %d inventory (ROSA), %d ok\n",
		len(reports), drift, unknown, inventory, len(reports)-drift-unknown-inventory)
	return err
}

func roleCell(r bootimage.ClusterDriftReport, role bootimage.Role) string {
	for _, f := range r.Roles {
		if f.Role == role {
			if len(f.ObservedAMIs) == 0 {
				return "-"
			}
			// Inventory rows (ROSA) list the AMIs rather than a drift verdict.
			if r.Status == bootimage.StatusInventory {
				return strings.Join(f.ObservedAMIs, ",")
			}
			if f.Drifted {
				return "DRIFT"
			}
			return "ok"
		}
	}
	return "-"
}

func mgmtCell(r bootimage.ClusterDriftReport) string {
	if r.BootImageMgmtEnabled == nil {
		return "-"
	}
	if *r.BootImageMgmtEnabled {
		return "managed"
	}
	return "pinned"
}

func upgradeableCell(r bootimage.ClusterDriftReport) string {
	if r.Upgradeable == "" {
		return "-"
	}
	return r.Upgradeable
}

func joinReasons(r bootimage.ClusterDriftReport) string {
	out := ""
	for i, reason := range r.Reasons {
		if i > 0 {
			out += "; "
		}
		out += reason
	}
	for _, warning := range r.Warnings {
		if out != "" {
			out += "; "
		}
		out += "warn: " + warning
	}
	if r.Error != "" {
		if out != "" {
			out += "; "
		}
		out += r.Error
	}
	return out
}
