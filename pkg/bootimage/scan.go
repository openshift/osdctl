package bootimage

import (
	"context"
	"fmt"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
)

const (
	machineAPINamespace = "openshift-machine-api"
	mcoNamespace        = "openshift-machine-config-operator"
	coreosBootimagesCM  = "coreos-bootimages"
	masterRoleSelector  = "machine.openshift.io/cluster-api-machine-role=master"
	// productROSA is the OCM product id for ROSA (Classic). ROSA HCP is filtered
	// out before scanning, so a ROSA product id here means ROSA Classic.
	productROSA = "rosa"
)

var (
	controlPlaneMachineSetGVR = schema.GroupVersionResource{
		Group: "machine.openshift.io", Version: "v1", Resource: "controlplanemachinesets",
	}
	machineSetGVR = schema.GroupVersionResource{
		Group: "machine.openshift.io", Version: "v1beta1", Resource: "machinesets",
	}
	machineGVR = schema.GroupVersionResource{
		Group: "machine.openshift.io", Version: "v1beta1", Resource: "machines",
	}
	machineConfigurationGVR = schema.GroupVersionResource{
		Group: "operator.openshift.io", Version: "v1", Resource: "machineconfigurations",
	}
	clusterOperatorGVR = schema.GroupVersionResource{
		Group: "config.openshift.io", Version: "v1", Resource: "clusteroperators",
	}
	configMapGVR = schema.GroupVersionResource{
		Group: "", Version: "v1", Resource: "configmaps",
	}
)

// ScanCluster reads the resources needed to assess boot-image drift from a
// reachable cluster via the supplied dynamic client and returns a verdict. base
// must already carry the cluster metadata (ID, region, ...) from OCM; region
// drives the expected-AMI lookup.
//
// Reads are best-effort: a failure to read one resource is recorded as a warning
// and the scan continues, rather than discarding everything. The one hard
// requirement is the coreos-bootimages ConfigMap - without it there is no
// expected set and the verdict is "unknown".
func ScanCluster(ctx context.Context, dyn dynamic.Interface, base ClusterDriftReport) ClusterDriftReport {
	var warnings []string
	warn := func(what string, err error) {
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("%s: %v", what, err))
		}
	}

	cpms, err := getOne(ctx, dyn, controlPlaneMachineSetGVR, machineAPINamespace, "cluster")
	warn("ControlPlaneMachineSet", err)

	machineSets, msErr := list(ctx, dyn, machineSetGVR, machineAPINamespace, metav1.ListOptions{})
	warn("MachineSets", msErr)

	masterMachines, masterErr := list(ctx, dyn, machineGVR, machineAPINamespace, metav1.ListOptions{LabelSelector: masterRoleSelector})
	warn("master Machines", masterErr)

	mc, err := getOne(ctx, dyn, machineConfigurationGVR, "", "cluster")
	warn("MachineConfiguration", err)

	co, err := getOne(ctx, dyn, clusterOperatorGVR, "", "machine-config")
	warn("machine-config ClusterOperator", err)

	obs := ObservedFromCluster(cpms, machineSets, masterMachines)
	mgmt := ExtractMgmtState(mc, co, base.Version)
	reads := ReadStatus{MastersRead: masterErr == nil, MachineSetsRead: msErr == nil}

	// ROSA's expected boot image is resolved by clusters-service, not by the
	// in-cluster coreos-bootimages ConfigMap, so comparing here would be wrong.
	// List the observed AMIs instead of asserting drift.
	if base.Product == productROSA {
		rep := Inventory(base, obs, mgmt, reads)
		rep.Warnings = append(rep.Warnings, warnings...)
		return rep
	}

	cm, err := getOne(ctx, dyn, configMapGVR, mcoNamespace, coreosBootimagesCM)
	if err != nil {
		// Without the expected set we cannot make a verdict, but we did reach the
		// cluster - report that honestly.
		base.Reachable = true
		base.Status = StatusUnknown
		base.Warnings = append(base.Warnings, warnings...)
		base.Error = fmt.Sprintf("reading coreos-bootimages ConfigMap: %v", err)
		return base
	}

	expected := ExpectedAMIsForRegion(cm, base.Region)
	rep := Verdict(base, obs, expected, mgmt, reads)
	rep.Warnings = append(rep.Warnings, warnings...)
	return rep
}

// getOne fetches a single named resource, returning (nil, nil) when it does not
// exist (e.g. a cluster with no CPMS).
func getOne(ctx context.Context, dyn dynamic.Interface, gvr schema.GroupVersionResource, ns, name string) (map[string]interface{}, error) {
	ri := resourceInterface(dyn, gvr, ns)
	obj, err := ri.Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return obj.Object, nil
}

func list(ctx context.Context, dyn dynamic.Interface, gvr schema.GroupVersionResource, ns string, opts metav1.ListOptions) ([]map[string]interface{}, error) {
	l, err := resourceInterface(dyn, gvr, ns).List(ctx, opts)
	if err != nil {
		return nil, err
	}
	out := make([]map[string]interface{}, 0, len(l.Items))
	for i := range l.Items {
		out = append(out, l.Items[i].Object)
	}
	return out, nil
}

func resourceInterface(dyn dynamic.Interface, gvr schema.GroupVersionResource, ns string) dynamic.ResourceInterface {
	if ns != "" {
		return dyn.Resource(gvr).Namespace(ns)
	}
	return dyn.Resource(gvr)
}
