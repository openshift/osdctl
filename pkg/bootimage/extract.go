package bootimage

import (
	"encoding/json"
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
// be nil (e.g. not found or not readable); fields are best-effort.
func ExtractMgmtState(machineConfig, machineConfigCO map[string]interface{}) MgmtState {
	st := MgmtState{}
	if machineConfig != nil {
		enabled := bootImageMgmtEnabled(machineConfig)
		st.BootImageMgmtEnabled = enabled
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

// bootImageMgmtEnabled interprets spec.managedBootImages. Absent/empty means the
// platform default (managed on AWS/GCP), so nil managedBootImages => enabled; an
// explicit empty machineManagers list => disabled.
func bootImageMgmtEnabled(mc map[string]interface{}) *bool {
	t, f := true, false
	spec, ok := mc["spec"].(map[string]interface{})
	if !ok {
		return &t
	}
	mbi, ok := spec["managedBootImages"]
	if !ok || mbi == nil {
		return &t
	}
	mbiMap, ok := mbi.(map[string]interface{})
	if !ok {
		return &t
	}
	managers, ok := mbiMap["machineManagers"].([]interface{})
	if !ok {
		return &t
	}
	if len(managers) == 0 {
		return &f
	}
	return &t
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
