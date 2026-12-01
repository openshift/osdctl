package bootimage

import (
	"encoding/json"
	"strings"
	"testing"
)

func set(amis ...string) map[string]struct{} {
	m := map[string]struct{}{}
	for _, a := range amis {
		m[a] = struct{}{}
	}
	return m
}

func findRole(r ClusterDriftReport, role Role) RoleFinding {
	for _, f := range r.Roles {
		if f.Role == role {
			return f
		}
	}
	return RoleFinding{}
}

func boolp(b bool) *bool { return &b }

// completeReads represents a scan where all required resources were read.
var completeReads = ReadStatus{MastersRead: true, MachineSetsRead: true}

// verdict calls Verdict assuming a complete scan, for the tests that exercise
// classification independent of read-completeness.
func verdict(base ClusterDriftReport, obs Observed, expected map[string]struct{}, mgmt MgmtState) ClusterDriftReport {
	return Verdict(base, obs, expected, mgmt, completeReads)
}

func hasReason(r ClusterDriftReport, substr string) bool {
	for _, reason := range r.Reasons {
		if strings.Contains(reason, substr) {
			return true
		}
	}
	return false
}

func TestVerdict_AllCurrent(t *testing.T) {
	obs := Observed{
		MasterAMIs: set("ami-1"),
		WorkerAMIs: set("ami-1"),
		InfraAMIs:  set("ami-1"),
	}
	r := verdict(ClusterDriftReport{}, obs, set("ami-1", "ami-2"), MgmtState{BootImageMgmtEnabled: boolp(true)})
	if r.Status != StatusOK {
		t.Fatalf("expected ok, got %s (%v)", r.Status, r.Reasons)
	}
}

func TestVerdict_WorkerDrift(t *testing.T) {
	obs := Observed{
		MasterAMIs: set("ami-current"),
		WorkerAMIs: set("ami-stale"),
		InfraAMIs:  set("ami-current"),
	}
	r := verdict(ClusterDriftReport{}, obs, set("ami-current"), MgmtState{BootImageMgmtEnabled: boolp(true)})
	if r.Status != StatusDrift {
		t.Fatalf("expected drift, got %s", r.Status)
	}
	if !findRole(r, RoleWorker).Drifted {
		t.Fatal("expected worker drift")
	}
	if findRole(r, RoleMaster).Drifted {
		t.Fatal("master should not be drifted")
	}
}

func TestVerdict_MasterDriftFromActualMachines(t *testing.T) {
	// Masters are assessed from actual Machine AMIs, not the CPMS template.
	obs := Observed{
		MasterAMIs: set("ami-old"),
		WorkerAMIs: set("ami-current"),
		InfraAMIs:  set("ami-current"),
	}
	r := verdict(ClusterDriftReport{}, obs, set("ami-current"), MgmtState{})
	if !findRole(r, RoleMaster).Drifted {
		t.Fatal("expected master drift from actual Machine AMIs")
	}
	if !hasReason(r, "master image stale while worker images are current") {
		t.Fatalf("expected master-stale-while-workers-current reason, got %v", r.Reasons)
	}
}

func TestVerdict_MasterDriftGuidanceIsRoleAware(t *testing.T) {
	// Masters drifted, workers/infra current: guidance must say master drift is
	// not auto-remediated, and must NOT claim MCO reconciles for this cluster.
	obs := Observed{
		MasterAMIs: set("ami-old"),
		WorkerAMIs: set("ami-current"),
		InfraAMIs:  set("ami-current"),
	}
	r := verdict(ClusterDriftReport{}, obs, set("ami-current"), MgmtState{BootImageMgmtEnabled: boolp(true)})
	if !hasReason(r, "master: boot-image drift is not auto-remediated") {
		t.Fatalf("expected master not-auto-remediated reason, got %v", r.Reasons)
	}
	if hasReason(r, "new machines use the current image") {
		t.Fatalf("must not give worker/infra reconcile guidance when only masters drift, got %v", r.Reasons)
	}
}

func TestVerdict_WorkerDriftGuidanceScoped(t *testing.T) {
	// Workers drifted, masters current: guidance is worker/infra-scoped, with no
	// master remediation note.
	obs := Observed{
		MasterAMIs: set("ami-current"),
		WorkerAMIs: set("ami-old"),
		InfraAMIs:  set("ami-current"),
	}
	r := verdict(ClusterDriftReport{}, obs, set("ami-current"), MgmtState{BootImageMgmtEnabled: boolp(true)})
	if !hasReason(r, "worker/infra: boot-image management enabled") {
		t.Fatalf("expected worker/infra reconcile guidance, got %v", r.Reasons)
	}
	if hasReason(r, "master: boot-image drift") {
		t.Fatalf("must not give master guidance when masters are current, got %v", r.Reasons)
	}
}

func TestVerdict_InactiveCPMSStaleIsInformationalOnly(t *testing.T) {
	// Actual masters current, but an Inactive CPMS has a stale template: should
	// not be counted as drift (no master-roll risk), only noted.
	obs := Observed{
		MasterAMIs:       set("ami-current"),
		WorkerAMIs:       set("ami-current"),
		InfraAMIs:        set("ami-current"),
		CPMSState:        "Inactive",
		CPMSTemplateAMIs: set("ami-old"),
	}
	r := verdict(ClusterDriftReport{}, obs, set("ami-current"), MgmtState{BootImageMgmtEnabled: boolp(true)})
	if r.Status != StatusOK {
		t.Fatalf("Inactive CPMS stale template should not be drift, got %s (%v)", r.Status, r.Reasons)
	}
	if !hasReason(r, "Inactive") {
		t.Fatalf("expected informational Inactive CPMS note, got %v", r.Reasons)
	}
}

func TestVerdict_ActiveCPMSStaleIsDrift(t *testing.T) {
	obs := Observed{
		MasterAMIs:       set("ami-current"),
		WorkerAMIs:       set("ami-current"),
		InfraAMIs:        set("ami-current"),
		CPMSState:        "Active",
		CPMSTemplateAMIs: set("ami-old"),
	}
	r := verdict(ClusterDriftReport{}, obs, set("ami-current"), MgmtState{BootImageMgmtEnabled: boolp(true)})
	if r.Status != StatusDrift {
		t.Fatalf("Active CPMS stale template should be drift, got %s", r.Status)
	}
	// The CPMS boot-image fix means healthy masters are not rolled; the message
	// must say so and must NOT warn about a roll risk.
	if !hasReason(r, "healthy masters are not rolled") {
		t.Fatalf("expected no-roll reason, got %v", r.Reasons)
	}
	if hasReason(r, "may roll masters") {
		t.Fatalf("stale CPMS template must not be reported as a roll risk, got %v", r.Reasons)
	}
}

func TestVerdict_PinnedDriftFlaggedUnmanaged(t *testing.T) {
	obs := Observed{WorkerAMIs: set("ami-stale"), MasterAMIs: set("ami-current"), InfraAMIs: set("ami-current")}
	r := verdict(ClusterDriftReport{}, obs, set("ami-current"), MgmtState{BootImageMgmtEnabled: boolp(false)})
	if !hasReason(r, "will NOT self-heal") {
		t.Fatalf("expected pinned/unmanaged remediation reason, got %v", r.Reasons)
	}
}

func TestVerdict_StuckProvisionedMaster(t *testing.T) {
	obs := Observed{
		MasterAMIs:              set("ami-current"),
		WorkerAMIs:              set("ami-current"),
		InfraAMIs:               set("ami-current"),
		MastersStuckProvisioned: []string{"master-0"},
	}
	r := verdict(ClusterDriftReport{}, obs, set("ami-current"), MgmtState{})
	if !hasReason(r, "stuck in Provisioned") {
		t.Fatalf("expected stuck-Provisioned reason, got %v", r.Reasons)
	}
}

func TestVerdict_UpgradeableFalseSurfaced(t *testing.T) {
	obs := Observed{MasterAMIs: set("ami-current"), WorkerAMIs: set("ami-current"), InfraAMIs: set("ami-current")}
	r := verdict(ClusterDriftReport{}, obs, set("ami-current"),
		MgmtState{UpgradeableStatus: "False", UpgradeableReason: "ClusterBootImageSkewError"})
	if !hasReason(r, "Upgradeable=False") || !hasReason(r, "ClusterBootImageSkewError") {
		t.Fatalf("expected Upgradeable=False surfaced, got %v", r.Reasons)
	}
}

func TestInventory_ListsAMIsWithoutVerdict(t *testing.T) {
	obs := Observed{
		MasterAMIs: set("ami-m"),
		WorkerAMIs: set("ami-w1", "ami-w2"),
		InfraAMIs:  set("ami-i"),
		CPMSState:  "Active",
	}
	r := Inventory(ClusterDriftReport{Product: "rosa"}, obs,
		MgmtState{UpgradeableStatus: "True"},
		ReadStatus{MastersRead: true, MachineSetsRead: true})
	if r.Status != StatusInventory {
		t.Fatalf("expected inventory status, got %s", r.Status)
	}
	if !hasReason(r, "drift not assessed") {
		t.Fatalf("expected drift-not-assessed reason, got %v", r.Reasons)
	}
	w := findRole(r, RoleWorker)
	if len(w.ObservedAMIs) != 2 || w.Drifted {
		t.Fatalf("expected 2 worker AMIs and no drift flag, got %+v", w)
	}
	if m := findRole(r, RoleMaster); len(m.ObservedAMIs) != 1 {
		t.Fatalf("expected 1 master AMI, got %+v", m)
	}
}

func TestInventory_FallsBackToCPMSTemplateForMasters(t *testing.T) {
	obs := Observed{CPMSTemplateAMIs: set("ami-cpms"), CPMSState: "Active"}
	r := Inventory(ClusterDriftReport{Product: "rosa"}, obs, MgmtState{}, ReadStatus{MastersRead: true, MachineSetsRead: true})
	if m := findRole(r, RoleMaster); len(m.ObservedAMIs) != 1 || m.ObservedAMIs[0] != "ami-cpms" {
		t.Fatalf("expected master AMI from CPMS template, got %+v", m)
	}
}

func TestVerdict_NoExpectedIsUnknown(t *testing.T) {
	obs := Observed{MasterAMIs: set("ami-1")}
	r := verdict(ClusterDriftReport{}, obs, set(), MgmtState{})
	if r.Status != StatusUnknown {
		t.Fatalf("expected unknown when no expected AMIs, got %s", r.Status)
	}
}

func TestVerdict_IncompleteScanNotOK(t *testing.T) {
	// MachineSet list failed: workers/infra empty but unverified. Masters current.
	obs := Observed{MasterAMIs: set("ami-current")}
	r := Verdict(ClusterDriftReport{}, obs, set("ami-current"),
		MgmtState{BootImageMgmtEnabled: boolp(true)},
		ReadStatus{MastersRead: true, MachineSetsRead: false})
	if r.Status != StatusUnknown {
		t.Fatalf("incomplete scan must not be ok, got %s", r.Status)
	}
	if !hasReason(r, "incomplete scan") {
		t.Fatalf("expected incomplete-scan reason, got %v", r.Reasons)
	}
}

func TestVerdict_IncompleteScanPreservesDrift(t *testing.T) {
	// Masters read and drifted; MachineSets failed. Drift must be preserved.
	obs := Observed{MasterAMIs: set("ami-old")}
	r := Verdict(ClusterDriftReport{}, obs, set("ami-current"),
		MgmtState{BootImageMgmtEnabled: boolp(true)},
		ReadStatus{MastersRead: true, MachineSetsRead: false})
	if r.Status != StatusDrift {
		t.Fatalf("detected drift must be preserved despite incomplete scan, got %s", r.Status)
	}
	if !hasReason(r, "incomplete scan") {
		t.Fatalf("expected incomplete-scan reason, got %v", r.Reasons)
	}
}

func TestBootImageMgmt_VersionDefault(t *testing.T) {
	mcNoField := map[string]interface{}{"spec": map[string]interface{}{}}
	// 4.18: AWS default off when managedBootImages unset.
	if got := bootImageMgmtEnabled(mcNoField, "4.18.20"); got == nil || *got {
		t.Fatalf("4.18 unset should be disabled, got %v", got)
	}
	// 4.19+: AWS default on.
	if got := bootImageMgmtEnabled(mcNoField, "4.19.5"); got == nil || !*got {
		t.Fatalf("4.19 unset should be enabled, got %v", got)
	}
	// Unparseable version: unknown.
	if got := bootImageMgmtEnabled(mcNoField, "weird"); got != nil {
		t.Fatalf("unparseable version should be unknown(nil), got %v", got)
	}
}

func TestBootImageMgmt_PartialSelectionIsUnknown(t *testing.T) {
	mc := map[string]interface{}{
		"spec": map[string]interface{}{
			"managedBootImages": map[string]interface{}{
				"machineManagers": []interface{}{
					map[string]interface{}{
						"resource":  "machinesets",
						"selection": map[string]interface{}{"mode": "Partial"},
					},
				},
			},
		},
	}
	if got := bootImageMgmtEnabled(mc, "4.22.0"); got != nil {
		t.Fatalf("Partial selection should be unknown(nil), got %v", got)
	}
}

func TestBootImageMgmt_AllSelectionEnabled(t *testing.T) {
	mc := map[string]interface{}{
		"spec": map[string]interface{}{
			"managedBootImages": map[string]interface{}{
				"machineManagers": []interface{}{
					map[string]interface{}{"selection": map[string]interface{}{"mode": "All"}},
				},
			},
		},
	}
	if got := bootImageMgmtEnabled(mc, "4.22.0"); got == nil || !*got {
		t.Fatalf("All selection should be enabled, got %v", got)
	}
}

func TestBootImageMgmt_EmptyManagersDisabled(t *testing.T) {
	mc := map[string]interface{}{
		"spec": map[string]interface{}{
			"managedBootImages": map[string]interface{}{"machineManagers": []interface{}{}},
		},
	}
	if got := bootImageMgmtEnabled(mc, "4.22.0"); got == nil || *got {
		t.Fatalf("empty machineManagers should be disabled, got %v", got)
	}
}

func TestExpectedAMIsForRegion(t *testing.T) {
	stream := map[string]interface{}{
		"architectures": map[string]interface{}{
			"x86_64": map[string]interface{}{
				"images": map[string]interface{}{
					"aws": map[string]interface{}{
						"regions": map[string]interface{}{
							"us-east-1": map[string]interface{}{"image": "ami-x86-use1"},
							"us-west-2": map[string]interface{}{"image": "ami-x86-usw2"},
						},
					},
				},
			},
			"aarch64": map[string]interface{}{
				"images": map[string]interface{}{
					"aws": map[string]interface{}{
						"regions": map[string]interface{}{
							"us-east-1": map[string]interface{}{"image": "ami-arm-use1"},
						},
					},
				},
			},
		},
	}
	streamJSON, _ := json.Marshal(stream)
	cm := map[string]interface{}{"data": map[string]interface{}{"stream": string(streamJSON)}}

	got := ExpectedAMIsForRegion(cm, "us-east-1")
	if len(got) != 2 {
		t.Fatalf("expected 2 AMIs for us-east-1 (both arches), got %d: %v", len(got), got)
	}
	if _, ok := got["ami-x86-use1"]; !ok {
		t.Fatal("missing x86 use1 AMI")
	}
	if _, ok := got["ami-arm-use1"]; !ok {
		t.Fatal("missing arm use1 AMI")
	}
	if _, ok := got["ami-x86-usw2"]; ok {
		t.Fatal("us-west-2 AMI should not be included for us-east-1 query")
	}
}

func TestObservedFromCluster_RolesAndAMIPaths(t *testing.T) {
	cpms := map[string]interface{}{
		"spec": map[string]interface{}{
			"template": map[string]interface{}{
				"machines_v1beta1_machine_openshift_io": map[string]interface{}{
					"spec": map[string]interface{}{
						"providerSpec": map[string]interface{}{
							"value": map[string]interface{}{
								"ami": map[string]interface{}{"id": "ami-master"},
							},
						},
					},
				},
			},
		},
	}
	workerMS := map[string]interface{}{
		"metadata": map[string]interface{}{"name": "cl-worker-us-east-1a"},
		"spec": map[string]interface{}{
			"template": map[string]interface{}{
				"metadata": map[string]interface{}{
					"labels": map[string]interface{}{
						"machine.openshift.io/cluster-api-machine-role": "worker",
					},
				},
				"spec": map[string]interface{}{
					"providerSpec": map[string]interface{}{
						"value": map[string]interface{}{
							"ami": map[string]interface{}{"id": "ami-worker"},
						},
					},
				},
			},
		},
	}
	infraMS := map[string]interface{}{
		"metadata": map[string]interface{}{"name": "cl-infra-us-east-1a"},
		"spec": map[string]interface{}{
			"template": map[string]interface{}{
				"metadata": map[string]interface{}{
					"labels": map[string]interface{}{
						"machine.openshift.io/cluster-api-machine-role": "infra",
					},
				},
				"spec": map[string]interface{}{
					"providerSpec": map[string]interface{}{
						"value": map[string]interface{}{
							"ami": map[string]interface{}{"id": "ami-infra"},
						},
					},
				},
			},
		},
	}

	masterMachine := map[string]interface{}{
		"metadata": map[string]interface{}{"name": "cl-master-0"},
		"status":   map[string]interface{}{"phase": "Running"},
		"spec": map[string]interface{}{
			"providerSpec": map[string]interface{}{
				"value": map[string]interface{}{
					"ami": map[string]interface{}{"id": "ami-master-actual"},
				},
			},
		},
	}

	obs := ObservedFromCluster(cpms, []map[string]interface{}{workerMS, infraMS}, []map[string]interface{}{masterMachine})
	// Master AMIs come from the actual Machine, CPMS template is tracked separately.
	if _, ok := obs.MasterAMIs["ami-master-actual"]; !ok {
		t.Fatalf("master AMI not extracted from Machine: %v", obs.MasterAMIs)
	}
	if _, ok := obs.CPMSTemplateAMIs["ami-master"]; !ok {
		t.Fatalf("CPMS template AMI not extracted: %v", obs.CPMSTemplateAMIs)
	}
	if _, ok := obs.WorkerAMIs["ami-worker"]; !ok {
		t.Fatalf("worker AMI not extracted: %v", obs.WorkerAMIs)
	}
	if _, ok := obs.InfraAMIs["ami-infra"]; !ok {
		t.Fatalf("infra AMI not extracted: %v", obs.InfraAMIs)
	}
}

func TestObservedFromCluster_StuckProvisioned(t *testing.T) {
	m := map[string]interface{}{
		"metadata": map[string]interface{}{"name": "cl-master-1"},
		"status":   map[string]interface{}{"phase": "Provisioned"},
		"spec":     map[string]interface{}{},
	}
	obs := ObservedFromCluster(nil, nil, []map[string]interface{}{m})
	if len(obs.MastersStuckProvisioned) != 1 || obs.MastersStuckProvisioned[0] != "cl-master-1" {
		t.Fatalf("expected cl-master-1 flagged stuck, got %v", obs.MastersStuckProvisioned)
	}
}

func TestExtractMgmtState(t *testing.T) {
	mc := map[string]interface{}{
		"spec": map[string]interface{}{
			"managedBootImages": map[string]interface{}{"machineManagers": []interface{}{}},
		},
		"status": map[string]interface{}{
			"bootImageSkewEnforcementStatus": map[string]interface{}{"mode": "Manual"},
		},
	}
	co := map[string]interface{}{
		"status": map[string]interface{}{
			"conditions": []interface{}{
				map[string]interface{}{"type": "Available", "status": "True"},
				map[string]interface{}{"type": "Upgradeable", "status": "False", "reason": "ClusterBootImageSkewError", "message": "boot image too old"},
			},
		},
	}
	st := ExtractMgmtState(mc, co, "4.22.22")
	if st.BootImageMgmtEnabled == nil || *st.BootImageMgmtEnabled {
		t.Fatalf("expected management disabled (empty machineManagers), got %v", st.BootImageMgmtEnabled)
	}
	if st.SkewMode != "Manual" {
		t.Fatalf("expected skew mode Manual, got %q", st.SkewMode)
	}
	if st.UpgradeableStatus != "False" || st.UpgradeableReason != "ClusterBootImageSkewError" {
		t.Fatalf("expected Upgradeable False/ClusterBootImageSkewError, got %q/%q", st.UpgradeableStatus, st.UpgradeableReason)
	}
}

func TestMachineSetRole_NameFallback(t *testing.T) {
	ms := map[string]interface{}{
		"metadata": map[string]interface{}{"name": "cl-infra-abc"},
		"spec":     map[string]interface{}{"template": map[string]interface{}{}},
	}
	if got := machineSetRole(ms); got != RoleInfra {
		t.Fatalf("expected infra from name heuristic, got %s", got)
	}
}
