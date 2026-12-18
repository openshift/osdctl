## osdctl cluster boot-image-drift

Detect boot-image (AMI) drift on OSD/ROSA Classic clusters

### Synopsis

Detect boot-image (AMI) drift on managed OSD and ROSA Classic clusters.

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
(OCM/Insights) fleet signal.

```
osdctl cluster boot-image-drift [CLUSTER_ID] [flags]
```

### Examples

```
  # Single cluster
  osdctl cluster boot-image-drift <cluster-id>

  # Whole fleet, only show drifted clusters, JSON output
  osdctl cluster boot-image-drift --fleet --drift-only -o json
```

### Options

```
      --concurrency int    Number of clusters to scan in parallel in fleet mode (default 4)
      --drift-only         Only report clusters with detected drift
      --fleet              Scan all managed non-HCP AWS clusters instead of a single cluster
  -h, --help               help for boot-image-drift
  -o, --output string      Output format. One of: json
      --search string      OCM search expression used for fleet selection (default "managed = 'true' and cloud_provider.id = 'aws' and hypershift.enabled = 'false'")
      --timeout duration   Per-cluster timeout for backplane login and inspection (default 2m0s)
```

### Options inherited from parent commands

```
      --as string                        Username to impersonate for the operation. User could be a regular user or a service account in a namespace.
      --cluster string                   The name of the kubeconfig cluster to use
      --context string                   The name of the kubeconfig context to use
      --insecure-skip-tls-verify         If true, the server's certificate will not be checked for validity. This will make your HTTPS connections insecure
      --kubeconfig string                Path to the kubeconfig file to use for CLI requests.
      --request-timeout string           The length of time to wait before giving up on a single server request. Non-zero values should contain a corresponding time unit (e.g. 1s, 2m, 3h). A value of zero means don't timeout requests. (default "0")
  -s, --server string                    The address and port of the Kubernetes API server
      --skip-aws-proxy-check aws_proxy   Don't use the configured aws_proxy value
  -S, --skip-version-check               skip checking to see if this is the most recent release
```

### SEE ALSO

* [osdctl cluster](osdctl_cluster.md)	 - Provides information for a specified cluster

