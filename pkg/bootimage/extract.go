package bootimage

import (
	"encoding/json"
	"strconv"
	"strings"
)

// ExpectedAMIsForRegion parses a coreos-bootimages ConfigMap object and returns
// the set of AWS AMIs it publishes for the given region, across all
// architectures. This is the set MCO's boot image controller reconciles toward,
// so any observed AMI outside it is drifted (stale or custom/unknown).
//
// The ConfigMap stores a JSON document under data.stream shaped like:
//
//	{"architectures": {"x86_64": {"images": {"aws": {"regions":
//	    {"us-east-1": {"image": "ami-..."}}}}}}}
func ExpectedAMIsForRegion(configMap map[string]interface{}, region string) map[string]struct{} {
	out := map[string]struct{}{}
	if configMap == nil || region == "" {
		return out
	}
	data, _ := configMap["data"].(map[string]interface{})
	streamRaw, _ := data["stream"].(string)
	if streamRaw == "" {
		return out
	}
	var stream map[string]interface{}
	if err := json.Unmarshal([]byte(streamRaw), &stream); err != nil {
		return out
	}
	arches, _ := stream["architectures"].(map[string]interface{})
	for _, archVal := range arches {
		arch, ok := archVal.(map[string]interface{})
		if !ok {
			continue
		}
		regions := nestedMap(arch, "images", "aws", "regions")
		if regions == nil {
			continue
		}
		r, ok := regions[region].(map[string]interface{})
		if !ok {
			continue
		}
		if ami, _ := r["image"].(string); ami != "" {
			out[ami] = struct{}{}
		}
	}
	return out
}

// ObservedFromCluster extracts the AMIs in use, grouped by role, from the raw
// CPMS object, the list of MachineSet objects, and the list of master Machine
// objects. Master AMIs come from the actual Machines (authoritative); the CPMS
// template AMIs and state are recorded separately as the desired master image.
func ObservedFromCluster(cpms map[string]interface{}, machineSets, masterMachines []map[string]interface{}) Observed {
	obs := Observed{
		MasterAMIs:       map[string]struct{}{},
		WorkerAMIs:       map[string]struct{}{},
		InfraAMIs:        map[string]struct{}{},
		CPMSTemplateAMIs: map[string]struct{}{},
	}

	// CPMS: record state and the template (desired) AMIs. Use a recursive search
	// so we are resilient to the versioned "machines_v1beta1_..." key nesting.
	if cpms != nil {
		obs.CPMSState = nestedString(cpms, "spec", "state")
		for _, ami := range collectAMIIDs(cpms) {
			obs.CPMSTemplateAMIs[ami] = struct{}{}
		}
	}

	// Masters: authoritative AMIs from the actual master Machine objects, plus
	// detection of masters stuck in the Provisioned phase.
	for _, m := range masterMachines {
		for _, ami := range collectAMIIDs(m) {
			obs.MasterAMIs[ami] = struct{}{}
		}
		if phase := nestedString(m, "status", "phase"); phase == "Provisioned" {
			if name := nestedString(m, "metadata", "name"); name != "" {
				obs.MastersStuckProvisioned = append(obs.MastersStuckProvisioned, name)
			}
		}
	}

	for _, ms := range machineSets {
		amis := collectAMIIDs(ms)
		if len(amis) == 0 {
			continue
		}
		switch machineSetRole(ms) {
		case RoleInfra:
			for _, a := range amis {
				obs.InfraAMIs[a] = struct{}{}
			}
		default:
			for _, a := range amis {
				obs.WorkerAMIs[a] = struct{}{}
			}
		}
	}
	return obs
}

// ExtractMgmtState reads the boot-image management posture from the
// MachineConfiguration object and the machine-config ClusterOperator. Either may
// be nil (e.g. not found or not readable); fields are best-effort. version is the
// cluster's OpenShift version, needed to resolve the default when
// managedBootImages is unset (the AWS default changed across releases).
func ExtractMgmtState(machineConfig, machineConfigCO map[string]interface{}, version string) MgmtState {
	st := MgmtState{}
	if machineConfig != nil {
		st.BootImageMgmtEnabled = bootImageMgmtEnabled(machineConfig, version)
		// Skew mode may live under status or spec depending on version.
		st.SkewMode = firstNonEmpty(
			nestedString(machineConfig, "status", "bootImageSkewEnforcementStatus", "mode"),
			nestedString(machineConfig, "spec", "bootImageSkewEnforcement", "mode"),
		)
	}
	if machineConfigCO != nil {
		status, reason, message := upgradeableCondition(machineConfigCO)
		st.UpgradeableStatus = status
		st.UpgradeableReason = reason
		st.UpgradeableMessage = message
	}
	return st
}

// bootImageMgmtEnabled interprets spec.managedBootImages and returns whether MCO
// will actively reconcile boot images for the cluster's MachineSets. It returns
// nil ("unknown") whenever it cannot make that call confidently, so callers do
// not emit wrong self-healing guidance:
//   - managedBootImages unset: resolved from the version default (AWS boot-image
//     management is off by default before 4.19, on from 4.19); unknown if the
//     version cannot be parsed.
//   - an explicit empty machineManagers list: disabled.
//   - machineManagers with selection.mode other than "All" (e.g. "Partial",
//     which only updates MachineSets carrying an opt-in label): unknown, since
//     per-resource selection is not evaluated here.
//   - machineManagers all selection.mode "All": enabled.
func bootImageMgmtEnabled(mc map[string]interface{}, version string) *bool {
	t, f := true, false
	spec, ok := mc["spec"].(map[string]interface{})
	if !ok {
		return defaultMgmtForVersion(version)
	}
	mbi, ok := spec["managedBootImages"]
	if !ok || mbi == nil {
		return defaultMgmtForVersion(version)
	}
	mbiMap, ok := mbi.(map[string]interface{})
	if !ok {
		return defaultMgmtForVersion(version)
	}
	managers, ok := mbiMap["machineManagers"].([]interface{})
	if !ok {
		return defaultMgmtForVersion(version)
	}
	if len(managers) == 0 {
		return &f
	}
	for _, m := range managers {
		mm, ok := m.(map[string]interface{})
		if !ok {
			return nil
		}
		if mode := nestedString(mm, "selection", "mode"); mode != "All" {
			// Partial or unrecognized selection: we cannot say whether a given
			// drifted MachineSet is actually managed without evaluating labels.
			return nil
		}
	}
	return &t
}

// defaultMgmtForVersion returns the AWS default for managedBootImages when it is
// unset: disabled before 4.19, enabled from 4.19 onward. Returns nil when the
// version cannot be parsed, so the caller reports the state as unknown rather
// than guessing.
func defaultMgmtForVersion(version string) *bool {
	t, f := true, false
	major, minor, ok := parseMajorMinor(version)
	if !ok {
		return nil
	}
	if major > 4 || (major == 4 && minor >= 19) {
		return &t
	}
	return &f
}

// parseMajorMinor extracts the major and minor numbers from an OpenShift version
// string such as "4.22.22" or "4.15.0-0.nightly-...".
func parseMajorMinor(version string) (major, minor int, ok bool) {
	parts := strings.SplitN(version, ".", 3)
	if len(parts) < 2 {
		return 0, 0, false
	}
	maj, err := strconv.Atoi(strings.TrimSpace(parts[0]))
	if err != nil {
		return 0, 0, false
	}
	min, err := strconv.Atoi(strings.TrimSpace(parts[1]))
	if err != nil {
		return 0, 0, false
	}
	return maj, min, true
}

// upgradeableCondition returns the status/reason/message of the Upgradeable
// condition from a ClusterOperator object.
func upgradeableCondition(co map[string]interface{}) (status, reason, message string) {
	st, ok := co["status"].(map[string]interface{})
	if !ok {
		return "", "", ""
	}
	conds, ok := st["conditions"].([]interface{})
	if !ok {
		return "", "", ""
	}
	for _, c := range conds {
		cm, ok := c.(map[string]interface{})
		if !ok {
			continue
		}
		if t, _ := cm["type"].(string); t == "Upgradeable" {
			status, _ = cm["status"].(string)
			reason, _ = cm["reason"].(string)
			message, _ = cm["message"].(string)
			return status, reason, message
		}
	}
	return "", "", ""
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

// machineSetRole classifies a MachineSet as infra or worker, preferring the
// standard machine-role/type labels and falling back to a name heuristic.
func machineSetRole(ms map[string]interface{}) Role {
	// Template labels are the authoritative signal.
	labels := nestedMap(ms, "spec", "template", "metadata", "labels")
	for _, key := range []string{
		"machine.openshift.io/cluster-api-machine-role",
		"machine.openshift.io/cluster-api-machine-type",
	} {
		if v, _ := labels[key].(string); v != "" {
			if strings.EqualFold(v, "infra") {
				return RoleInfra
			}
			return RoleWorker
		}
	}
	name := nestedString(ms, "metadata", "name")
	if strings.Contains(strings.ToLower(name), "infra") {
		return RoleInfra
	}
	return RoleWorker
}

// collectAMIIDs walks an arbitrary unstructured object and returns every
// string found at an "ami.id" leaf (i.e. a map under key "ami" that has a
// string "id"). This matches the AWS providerSpec shape
// (spec...providerSpec.value.ami.id) regardless of surrounding nesting.
func collectAMIIDs(obj interface{}) []string {
	var out []string
	var walk func(v interface{})
	walk = func(v interface{}) {
		switch t := v.(type) {
		case map[string]interface{}:
			if ami, ok := t["ami"].(map[string]interface{}); ok {
				if id, _ := ami["id"].(string); id != "" {
					out = append(out, id)
				}
			}
			for _, child := range t {
				walk(child)
			}
		case []interface{}:
			for _, child := range t {
				walk(child)
			}
		}
	}
	walk(obj)
	return dedup(out)
}

func dedup(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	seen := map[string]struct{}{}
	var out []string
	for _, s := range in {
		if _, ok := seen[s]; ok {
			continue
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	return out
}

func nestedMap(obj map[string]interface{}, fields ...string) map[string]interface{} {
	curr := obj
	for _, f := range fields {
		next, ok := curr[f].(map[string]interface{})
		if !ok {
			return nil
		}
		curr = next
	}
	return curr
}

func nestedString(obj map[string]interface{}, fields ...string) string {
	curr := obj
	for i, f := range fields {
		if i == len(fields)-1 {
			s, _ := curr[f].(string)
			return s
		}
		next, ok := curr[f].(map[string]interface{})
		if !ok {
			return ""
		}
		curr = next
	}
	return ""
}
