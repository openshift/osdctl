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

// completeReads represents a scan where all required resources were read.
var completeReads = ReadStatus{MastersRead: true, MachineSetsRead: true}

// verdict calls Verdict assuming a complete scan, for the tests that exercise
// classification independent of read-completeness.
func verdict(base ClusterDriftReport, obs Observed, expected map[string]struct{}) ClusterDriftReport {
	return Verdict(base, obs, expected, MgmtState{}, completeReads)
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
	r := verdict(ClusterDriftReport{}, obs, set("ami-1", "ami-2"))
	if r.Status != StatusOK {
		t.Fatalf("expected ok, got %s (%v)", r.Status, r.Reasons)
	}
	if len(r.Reasons) != 0 {
		t.Fatalf("a clean cluster should carry no reasons, got %v", r.Reasons)
	}
}

func TestVerdict_WorkerDrift(t *testing.T) {
	obs := Observed{
		MasterAMIs: set("ami-current"),
		WorkerAMIs: set("ami-stale"),
		InfraAMIs:  set("ami-current"),
	}
	r := verdict(ClusterDriftReport{}, obs, set("ami-current"))
	if r.Status != StatusDrift {
		t.Fatalf("expected drift, got %s", r.Status)
	}
	if !findRole(r, RoleWorker).Drifted {
		t.Fatal("expected worker drift")
	}
	if findRole(r, RoleMaster).Drifted {
		t.Fatal("master should not be drifted")
	}
	// No advisory statements - just the drift verdict and the per-role detail.
	if len(r.Reasons) != 0 {
		t.Fatalf("expected no advisory reasons, got %v", r.Reasons)
	}
}

func TestVerdict_MasterDriftFromActualMachines(t *testing.T) {
	obs := Observed{
		MasterAMIs: set("ami-old"),
		WorkerAMIs: set("ami-current"),
		InfraAMIs:  set("ami-current"),
	}
	r := verdict(ClusterDriftReport{}, obs, set("ami-current"))
	if r.Status != StatusDrift {
		t.Fatalf("expected drift, got %s", r.Status)
	}
	m := findRole(r, RoleMaster)
	if !m.Drifted {
		t.Fatal("expected master drift from actual Machine AMIs")
	}
	if m.Detail == "" {
		t.Fatal("expected detail naming the stale AMI")
	}
}

func TestVerdict_InactiveCPMSStaleIsNotDrift(t *testing.T) {
	// Masters current, but an Inactive CPMS has a stale template. An Inactive
	// CPMS is not applied, so its template is not counted - no drift.
	obs := Observed{
		MasterAMIs:       set("ami-current"),
		WorkerAMIs:       set("ami-current"),
		InfraAMIs:        set("ami-current"),
		CPMSState:        "Inactive",
		CPMSTemplateAMIs: set("ami-old"),
	}
	r := verdict(ClusterDriftReport{}, obs, set("ami-current"))
	if r.Status != StatusOK {
		t.Fatalf("Inactive CPMS stale template should not be drift, got %s (%v)", r.Status, r.Reasons)
	}
	if findRole(r, RoleMaster).Drifted {
		t.Fatal("master should not be drifted for an Inactive CPMS")
	}
}

func TestVerdict_ActiveCPMSStaleCountsAsMasterDrift(t *testing.T) {
	// Masters themselves current, but an Active CPMS template is stale: the
	// template an Active CPMS would apply is drifted, so master is drifted.
	obs := Observed{
		MasterAMIs:       set("ami-current"),
		WorkerAMIs:       set("ami-current"),
		InfraAMIs:        set("ami-current"),
		CPMSState:        "Active",
		CPMSTemplateAMIs: set("ami-old"),
	}
	r := verdict(ClusterDriftReport{}, obs, set("ami-current"))
	if r.Status != StatusDrift {
		t.Fatalf("Active CPMS stale template should be drift, got %s", r.Status)
	}
	if !findRole(r, RoleMaster).Drifted {
		t.Fatal("expected master drift from Active CPMS template")
	}
}

func TestVerdict_StuckProvisionedMaster(t *testing.T) {
	obs := Observed{
		MasterAMIs:              set("ami-current"),
		WorkerAMIs:              set("ami-current"),
		InfraAMIs:               set("ami-current"),
		MastersStuckProvisioned: []string{"master-0"},
	}
	r := verdict(ClusterDriftReport{}, obs, set("ami-current"))
	if !hasReason(r, "stuck in Provisioned") {
		t.Fatalf("expected stuck-Provisioned reason, got %v", r.Reasons)
	}
}

func TestVerdict_UpgradeableReportedAsField(t *testing.T) {
	obs := Observed{MasterAMIs: set("ami-current"), WorkerAMIs: set("ami-current"), InfraAMIs: set("ami-current")}
	r := Verdict(ClusterDriftReport{}, obs, set("ami-current"),
		MgmtState{UpgradeableStatus: "False", UpgradeableReason: "ClusterBootImageSkewError"}, completeReads)
	if r.Upgradeable != "False" {
		t.Fatalf("expected Upgradeable field False, got %q", r.Upgradeable)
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
	r := verdict(ClusterDriftReport{}, obs, set())
	if r.Status != StatusUnknown {
		t.Fatalf("expected unknown when no expected AMIs, got %s", r.Status)
	}
}

func TestVerdict_IncompleteScanNotOK(t *testing.T) {
	// MachineSet list failed: workers/infra empty but unverified. Masters current.
	obs := Observed{MasterAMIs: set("ami-current")}
	r := Verdict(ClusterDriftReport{}, obs, set("ami-current"),
		MgmtState{}, ReadStatus{MastersRead: true, MachineSetsRead: false})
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
		MgmtState{}, ReadStatus{MastersRead: true, MachineSetsRead: false})
	if r.Status != StatusDrift {
		t.Fatalf("detected drift must be preserved despite incomplete scan, got %s", r.Status)
	}
	if !hasReason(r, "incomplete scan") {
		t.Fatalf("expected incomplete-scan reason, got %v", r.Reasons)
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
	st := ExtractMgmtState(mc, co)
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
