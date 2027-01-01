## osdctl hcp restore ocm-prepare

Create a ClusterRestore in OCM to lock an HCP in maintenance before restoring it

### Synopsis

Create a ClusterRestore resource in OCM for an HCP cluster.

Clusters Service places the cluster into maintenance and, for a cross-MC restore,
grants the target management cluster access to the cluster's backups and
reassigns the cluster to it. Run this before executing the restore runbook, then
finish with "ocm-complete" or abort with "ocm-cancel".

Omit --target-mc (or pass the current management cluster) for a single-MC restore.

```
osdctl hcp restore ocm-prepare --cluster-id <cluster-id> [--target-mc <management-cluster>] [flags]
```

### Examples

```
  # Restore on the current management cluster
  osdctl hcp restore ocm-prepare --cluster-id ${CLUSTER_ID}

  # Restore onto a different management cluster
  osdctl hcp restore ocm-prepare --cluster-id ${CLUSTER_ID} --target-mc ${TARGET_MC}
```

### Options

```
  -C, --cluster-id string   Internal ID, name, or external ID of the HCP cluster
  -h, --help                help for ocm-prepare
      --target-mc string    Internal ID, name, or external ID of the target management cluster (defaults to the current one)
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

