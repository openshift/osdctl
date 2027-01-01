## osdctl hcp restore ocm-complete

Complete the HCP ClusterRestore in OCM once the restore runbook has finished

### Synopsis

Mark the ClusterRestore resource in OCM for an HCP cluster as completed.

Run this only after the out-of-band restore steps (etcd restore and HostedCluster
migration) have been verified. Allowed only while the restore is in_progress.
Clusters Service then takes the cluster out of maintenance and deletes the
restore resource.

```
osdctl hcp restore ocm-complete --cluster-id <cluster-id> [flags]
```

### Examples

```
  osdctl hcp restore ocm-complete --cluster-id ${CLUSTER_ID}
```

### Options

```
  -C, --cluster-id string   Internal ID, name, or external ID of the HCP cluster
  -h, --help                help for ocm-complete
```

### Options inherited from parent commands

```
      --as string                        Username to impersonate for the operation. User could be a regular user or a service account in a namespace.
      --cluster string                   The name of the kubeconfig cluster to use
      --context string                   The name of the kubeconfig context to use
      --insecure-skip-tls-verify         If true, the server's certificate will not be checked for validity. This will make your HTTPS connections insecure
      --kubeconfig string                Path to the kubeconfig file to use for CLI requests.
  -o, --output string                    Valid formats are ['', 'json', 'yaml', 'env']
      --request-timeout string           The length of time to wait before giving up on a single server request. Non-zero values should contain a corresponding time unit (e.g. 1s, 2m, 3h). A value of zero means don't timeout requests. (default "0")
  -s, --server string                    The address and port of the Kubernetes API server
      --skip-aws-proxy-check aws_proxy   Don't use the configured aws_proxy value
  -S, --skip-version-check               skip checking to see if this is the most recent release
```

### SEE ALSO

* [osdctl hcp restore](osdctl_hcp_restore.md)	 - Prepare and restore HCP clusters during disaster recovery

