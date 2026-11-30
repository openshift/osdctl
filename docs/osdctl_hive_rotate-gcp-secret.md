## osdctl hive rotate-gcp-secret

Rotate GCP credentials for WIF-enabled Hive clusters

### Synopsis

Replace source_credentials in osServiceAccount.json for every
WIF-enabled GCP ClusterDeployment on the current Hive. The existing credential
configuration supplies the customer project and impersonated service account.
The credential document's delegates and type are preserved. Secrets missing
either value are reported and skipped.

```
osdctl hive rotate-gcp-secret [flags]
```

### Examples

```
  # Preview the Secrets and update them after confirmation
  osdctl hive rotate-gcp-secret --file credentials.json --reason OHSS-1234
```

### Options

```
  -f, --file string     Path to the GCP service account JSON file
  -h, --help            help for rotate-gcp-secret
      --reason string   Reason for privilege elevation (for example, OHSS-1234 or PD incident ID)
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

* [osdctl hive](osdctl_hive.md)	 - hive related utilities

