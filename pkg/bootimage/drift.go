// Package bootimage detects boot-image (AMI) drift on managed OSD and ROSA
// Classic clusters by comparing the AMIs in use by masters (actual master
// Machines, plus the ControlPlaneMachineSet template) and by MachineSets
// (workers/infra) against the set of expected AMIs published in the cluster's
// own coreos-bootimages ConfigMap.
//
// Scope: non-HCP AWS managed clusters. ROSA HCP is excluded - its worker boot
// images are driven by NodePools/HyperShift from the release payload and there
// is no CPMS/master Machine on the hosted side. GCP uses a different image model
// and is not yet supported.
//
// The expected-image source of truth here is the in-cluster coreos-bootimages
// ConfigMap (the OSD/MCO-managed path). ROSA Classic's authoritative source is
// the clusters-service AMI-override table; a resolver for that can be slotted in
// later without changing the verdict logic below.
//
// Known v1 limitation: expected AMIs are unioned across architectures per
// region, so a cross-architecture AMI mismatch within the same region is not
// flagged. This favors robustness over catching a rare case.
package bootimage

import "sort"

// Status is the overall per-cluster verdict.
type Status string

const (
	StatusOK      Status = "ok"
	StatusDrift   Status = "drift"
	StatusUnknown Status = "unknown"
	// StatusInventory means the observed AMIs are listed but drift was not
	// assessed. Used for ROSA, whose expected boot image is resolved by
	// clusters-service (not the in-cluster coreos-bootimages), so comparing
	// against coreos-bootimages here would produce false positives.
	StatusInventory Status = "inventory"
)

// Role groups machines by their function in the cluster.
type Role string

const (
	RoleMaster Role = "master"
	RoleWorker Role = "worker"
	RoleInfra  Role = "infra"
)

// RoleFinding is the drift assessment for one role within a cluster.
type RoleFinding struct {
	Role         Role     `json:"role"`
	ObservedAMIs []string `json:"observed_amis"`
	Drifted      bool     `json:"drifted"`
	Detail       string   `json:"detail,omitempty"`
}

// MgmtState captures how (and whether) boot images are managed on the cluster,
// which is what makes a drift verdict actionable: MCO-managed drift self-heals,
// pinned/unmanaged drift needs manual remediation. It also surfaces MCO's own
// authoritative skew signal.
type MgmtState struct {
	// BootImageMgmtEnabled is nil when it could not be determined.
	BootImageMgmtEnabled *bool  `json:"boot_image_mgmt_enabled,omitempty"`
	SkewMode             string `json:"skew_mode,omitempty"`
	// machine-config ClusterOperator Upgradeable condition.
	UpgradeableStatus  string `json:"machine_config_upgradeable,omitempty"`
	UpgradeableReason  string `json:"machine_config_upgradeable_reason,omitempty"`
	UpgradeableMessage string `json:"-"`
}

// Observed holds the AMIs discovered on a cluster, grouped by role, plus master
// control-plane state. Each role may reference more than one AMI (multi-AZ or
// multi-arch), so values are de-duplicated sets.
type Observed struct {
	// MasterAMIs are read from the actual master Machine objects (authoritative).
	MasterAMIs map[string]struct{}
	WorkerAMIs map[string]struct{}
	InfraAMIs  map[string]struct{}

	// CPMSState is the ControlPlaneMachineSet .spec.state (Active/Inactive) or
	// "" when no CPMS exists. An Inactive CPMS is not reconciling masters, so a
	// stale template on it is informational, not an active master-roll risk.
	CPMSState string
	// CPMSTemplateAMIs are the AMIs in the CPMS template (the desired master
	// image), distinct from the AMIs actually running on master Machines.
	CPMSTemplateAMIs map[string]struct{}
	// MastersStuckProvisioned are master Machine names observed in the
	// Provisioned phase (not yet Running) - a possible stuck master.
	MastersStuckProvisioned []string
}

// ClusterDriftReport is the full per-cluster result.
type ClusterDriftReport struct {
	ClusterID     string `json:"cluster_id"`
	Name          string `json:"name"`
	Product       string `json:"product"`
	CloudProvider string `json:"cloud_provider"`
	Region        string `json:"region"`
	Version       string `json:"version"`

	Status    Status `json:"status"`
	Reachable bool   `json:"reachable"`

	BootImageMgmtEnabled *bool  `json:"boot_image_mgmt_enabled,omitempty"`
	SkewMode             string `json:"skew_mode,omitempty"`
	Upgradeable          string `json:"machine_config_upgradeable,omitempty"`
	CPMSState            string `json:"cpms_state,omitempty"`

	Reasons []string      `json:"reasons,omitempty"`
	Roles   []RoleFinding `json:"roles,omitempty"`
	// Warnings records non-fatal problems encountered during the scan (e.g. a
	// single resource that could not be read) without discarding the rest.
	Warnings []string `json:"warnings,omitempty"`
	// Error is set when the scan could not be completed at all for this cluster.
	Error string `json:"error,omitempty"`
}

// Inventory produces an observed-AMI listing without a drift verdict. It is used
// for products (ROSA) whose expected boot image is not derivable from the
// in-cluster coreos-bootimages ConfigMap. It still surfaces control-plane state
// and MCO's skew signal, which remain meaningful regardless of product.
func Inventory(base ClusterDriftReport, obs Observed, mgmt MgmtState, reads ReadStatus) ClusterDriftReport {
	rep := base
	rep.Reachable = true
	rep.Status = StatusInventory
	rep.CPMSState = obs.CPMSState
	rep.SkewMode = mgmt.SkewMode
	rep.Upgradeable = mgmt.UpgradeableStatus

	masterAMIs := obs.MasterAMIs
	if len(masterAMIs) == 0 {
		masterAMIs = obs.CPMSTemplateAMIs
	}
	rep.Roles = []RoleFinding{
		{Role: RoleMaster, ObservedAMIs: sortedKeys(masterAMIs)},
		{Role: RoleWorker, ObservedAMIs: sortedKeys(obs.WorkerAMIs)},
		{Role: RoleInfra, ObservedAMIs: sortedKeys(obs.InfraAMIs)},
	}

	rep.Reasons = append(rep.Reasons, "ROSA: boot-image AMIs listed; drift not assessed (expected image resolved by clusters-service)")
	if len(obs.MastersStuckProvisioned) > 0 {
		rep.Reasons = append(rep.Reasons, "master Machine(s) stuck in Provisioned: "+joinComma(obs.MastersStuckProvisioned))
	}
	if mgmt.UpgradeableStatus == "False" {
		msg := "machine-config ClusterOperator Upgradeable=False"
		if mgmt.UpgradeableReason != "" {
			msg += " (" + mgmt.UpgradeableReason + ")"
		}
		rep.Reasons = append(rep.Reasons, msg)
	}
	if !reads.MastersRead || !reads.MachineSetsRead {
		var missing []string
		if !reads.MastersRead {
			missing = append(missing, "master Machines")
		}
		if !reads.MachineSetsRead {
			missing = append(missing, "MachineSets")
		}
		rep.Warnings = append(rep.Warnings, "incomplete inventory: could not read "+joinComma(missing))
	}
	return rep
}

// ReadStatus records whether the resources required for a confident verdict were
// actually read. It lets Verdict distinguish a genuinely empty result (no
// MachineSets) from a failed read, so an incomplete scan is never reported as
// "ok".
type ReadStatus struct {
	MastersRead     bool
	MachineSetsRead bool
}

// Verdict compares observed AMIs against the expected set and produces a
// per-cluster report. expected is the set of AMIs published in the cluster's
// coreos-bootimages stream for its region. reads indicates which required
// observations succeeded. It is pure to stay unit-testable.
func Verdict(base ClusterDriftReport, obs Observed, expected map[string]struct{}, mgmt MgmtState, reads ReadStatus) ClusterDriftReport {
	rep := base
	rep.Reachable = true
	rep.BootImageMgmtEnabled = mgmt.BootImageMgmtEnabled
	rep.SkewMode = mgmt.SkewMode
	rep.Upgradeable = mgmt.UpgradeableStatus
	rep.CPMSState = obs.CPMSState

	if len(expected) == 0 {
		rep.Status = StatusUnknown
		rep.Reasons = append(rep.Reasons, "could not resolve expected AMIs from coreos-bootimages")
		return rep
	}

	// Masters: prefer the actual master Machine AMIs; fall back to the CPMS
	// template only when no master Machines were read.
	var masterF RoleFinding
	if len(obs.MasterAMIs) > 0 {
		masterF = assess(RoleMaster, obs.MasterAMIs, expected)
	} else if len(obs.CPMSTemplateAMIs) > 0 {
		masterF = assess(RoleMaster, obs.CPMSTemplateAMIs, expected)
		masterF.Detail = appendDetail(masterF.Detail, "no master Machines read; assessed from CPMS template")
	} else {
		masterF = RoleFinding{Role: RoleMaster}
	}
	workerF := assess(RoleWorker, obs.WorkerAMIs, expected)
	infraF := assess(RoleInfra, obs.InfraAMIs, expected)
	rep.Roles = []RoleFinding{masterF, workerF, infraF}

	anyDrift := masterF.Drifted || workerF.Drifted || infraF.Drifted

	// Stale CPMS template: not a roll risk (healthy masters are not rolled for a
	// boot-image-only diff), but a replaced master would use the stale image.
	cpmsTemplateStale := setHasOutlier(obs.CPMSTemplateAMIs, expected)
	if cpmsTemplateStale {
		if obs.CPMSState == "Active" {
			rep.Reasons = append(rep.Reasons, "CPMS template AMI stale (CPMS Active); healthy masters are not rolled by this - a replaced master would use the stale image until the template is reconciled")
			anyDrift = true
		} else if obs.CPMSState != "" {
			rep.Reasons = append(rep.Reasons, "CPMS template AMI stale but CPMS is "+obs.CPMSState+" (informational)")
		}
	}

	if masterF.Drifted && !workerF.Drifted && len(workerF.ObservedAMIs) > 0 {
		rep.Reasons = append(rep.Reasons, "master image stale while worker images are current")
	}

	if len(obs.MastersStuckProvisioned) > 0 {
		rep.Reasons = append(rep.Reasons, "master Machine(s) stuck in Provisioned: "+joinComma(obs.MastersStuckProvisioned))
	}

	// An incomplete scan must not read as "ok": downgrade a clean verdict to
	// unknown, but keep any drift already found.
	if !reads.MastersRead || !reads.MachineSetsRead {
		var missing []string
		if !reads.MastersRead {
			missing = append(missing, "master Machines")
		}
		if !reads.MachineSetsRead {
			missing = append(missing, "MachineSets")
		}
		rep.Reasons = append(rep.Reasons, "incomplete scan: could not read "+joinComma(missing))
		if !anyDrift {
			rep.Status = StatusUnknown
			return rep
		}
	}

	if anyDrift {
		rep.Status = StatusDrift

		// MCO boot-image management applies to worker/infra MachineSets: it
		// updates the template so new machines use the current image, but does
		// not roll existing nodes.
		if workerF.Drifted || infraF.Drifted {
			switch {
			case mgmt.BootImageMgmtEnabled == nil:
				rep.Reasons = append(rep.Reasons, "worker/infra: boot-image management state unknown")
			case *mgmt.BootImageMgmtEnabled:
				rep.Reasons = append(rep.Reasons, "worker/infra: boot-image management enabled - new machines use the current image; existing drifted nodes need replacement")
			default:
				rep.Reasons = append(rep.Reasons, "worker/infra: boot-image management disabled/pinned - MCO will NOT self-heal; manual remediation required")
			}
		}

		// Master drift is not reconciled by MCO: healthy masters are not rolled.
		if masterF.Drifted {
			rep.Reasons = append(rep.Reasons, "master: boot-image drift is not auto-remediated (healthy masters are not rolled); remediate manually if required")
		}
	} else {
		rep.Status = StatusOK
	}

	// Surface MCO's own authoritative skew block regardless of AMI verdict.
	if mgmt.UpgradeableStatus == "False" {
		msg := "machine-config ClusterOperator Upgradeable=False"
		if mgmt.UpgradeableReason != "" {
			msg += " (" + mgmt.UpgradeableReason + ")"
		}
		rep.Reasons = append(rep.Reasons, msg)
	}

	return rep
}

func assess(role Role, observed, expected map[string]struct{}) RoleFinding {
	f := RoleFinding{Role: role, ObservedAMIs: sortedKeys(observed)}
	var unknown []string
	for ami := range observed {
		if _, ok := expected[ami]; !ok {
			f.Drifted = true
			unknown = append(unknown, ami)
		}
	}
	if len(unknown) > 0 {
		sort.Strings(unknown)
		f.Detail = appendDetail(f.Detail, "AMI(s) not in coreos-bootimages stream: "+joinComma(unknown))
	}
	return f
}

// setHasOutlier reports whether any member of s is absent from expected.
func setHasOutlier(s, expected map[string]struct{}) bool {
	for ami := range s {
		if _, ok := expected[ami]; !ok {
			return true
		}
	}
	return false
}

func appendDetail(existing, add string) string {
	if existing == "" {
		return add
	}
	return existing + "; " + add
}

func sortedKeys(m map[string]struct{}) []string {
	if len(m) == 0 {
		return nil
	}
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func joinComma(s []string) string {
	out := ""
	for i, v := range s {
		if i > 0 {
			out += ", "
		}
		out += v
	}
	return out
}
