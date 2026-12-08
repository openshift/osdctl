## osdctl ci rollout-status

Show SRE operator rollout status from the OSD Observatorium metrics

### Synopsis

Show SRE operator rollout status from the sre:operators recording rules.

Answers "did the promotion actually roll out": successful installs per version,
dominant version share, and failing/missing installations, queried directly
from the OSD production Observatorium (the data source behind the SRE
Operators Grafana dashboard).

Counts refer to installs during the last 7 days, NOT current fleet state.
A low dominant-version percentage usually means a new version is mid-rollout
(or the install window has few data points), not fleet-wide version skew.

Credentials come from the observatorium tenant vault secret, so a valid vault
login is required.

```
osdctl ci rollout-status [flags]
```

### Examples

```
  # All operators on the production channel
  osdctl ci rollout-status

  # One operator, highlighting installs of a promoted commit
  osdctl ci rollout-status --operator route-monitor-operator --sha 4799ce1
```

### Options

```
      --channel string     Metrics channel label to match (default "production")
  -h, --help               help for rollout-status
      --json               Output raw JSON
      --operator strings   Operator name(s), comma-separated (default: all)
      --sha string         Commit SHA (7-40 lowercase hex chars) of a promoted build; reports its install count per operator
```

### Options inherited from parent commands

```
  -S, --skip-version-check   skip checking to see if this is the most recent release
```

### SEE ALSO

* [osdctl ci](osdctl_ci.md)	 - Commands for managing CI pipelines and jobs

