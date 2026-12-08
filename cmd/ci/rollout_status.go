package ci

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"text/tabwriter"

	"github.com/openshift/osdctl/internal/observatorium"
	"github.com/spf13/cobra"
)

type rolloutStatusOptions struct {
	operators []string
	channel   string
	sha       string
	json      bool
}

func newCmdRolloutStatus() *cobra.Command {
	opts := &rolloutStatusOptions{}

	cmd := &cobra.Command{
		Use:   "rollout-status",
		Short: "Show SRE operator rollout status from the OSD Observatorium metrics",
		Long: `Show SRE operator rollout status from the sre:operators recording rules.

Answers "did the promotion actually roll out": successful installs per version,
dominant version share, and failing/missing installations, queried directly
from the OSD production Observatorium (the data source behind the SRE
Operators Grafana dashboard).

Counts refer to installs during the last 7 days, NOT current fleet state.
A low dominant-version percentage usually means a new version is mid-rollout
(or the install window has few data points), not fleet-wide version skew.

Credentials come from the observatorium tenant vault secret, so a valid vault
login is required.`,
		Example: `  # All operators on the production channel
  osdctl ci rollout-status

  # One operator, highlighting installs of a promoted commit
  osdctl ci rollout-status --operator route-monitor-operator --sha 4799ce1`,
		Args:              cobra.NoArgs,
		DisableAutoGenTag: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return opts.run(cmd.Context())
		},
	}

	cmd.Flags().StringSliceVar(&opts.operators, "operator", nil, "Operator name(s), comma-separated (default: all)")
	cmd.Flags().StringVar(&opts.channel, "channel", "production", "Metrics channel label to match")
	cmd.Flags().StringVar(&opts.sha, "sha", "", "Commit SHA (7-40 lowercase hex chars) of a promoted build; reports its install count per operator")
	cmd.Flags().BoolVar(&opts.json, "json", false, "Output raw JSON")

	return cmd
}

func (o *rolloutStatusOptions) run(ctx context.Context) error {
	if o.json && o.sha != "" {
		return fmt.Errorf("--sha is only supported with table output; match the version suffix against the versions list in the JSON output instead")
	}
	if o.sha != "" && !observatorium.ValidSha(o.sha) {
		return fmt.Errorf("invalid --sha %q: must be 7-40 hexadecimal characters", o.sha)
	}

	client, err := observatorium.NewClient()
	if err != nil {
		return fmt.Errorf("building observatorium client: %w", err)
	}

	statuses, err := observatorium.QueryOperatorStatus(ctx, client, o.operators, o.channel)
	if err != nil {
		return err
	}

	if o.json {
		encoder := json.NewEncoder(os.Stdout)
		encoder.SetIndent("", "  ")
		return encoder.Encode(statuses)
	}

	if len(statuses) == 0 {
		_, err := fmt.Println("No install data found for the selected operators.")
		return err
	}

	w := tabwriter.NewWriter(os.Stdout, 4, 0, 3, ' ', 0)
	if _, err := fmt.Fprintln(w, "OPERATOR\tINSTALLS(7d)\tDOMINANT VERSION\tDOM%\tFAILING\tMISSING"); err != nil {
		return err
	}
	for i := range statuses {
		s := &statuses[i]
		dominant, domPercent := "-", "-"
		if d := s.Dominant(); d != nil {
			dominant = d.Version
			domPercent = fmt.Sprintf("%.1f%%", s.DominantPercent())
		}
		if _, err := fmt.Fprintf(w, "%s\t%.0f\t%s\t%s\t%.0f\t%.0f\n",
			s.Name, s.Installs7d, dominant, domPercent, s.Failed, s.Missing); err != nil {
			return err
		}

		if o.sha != "" {
			if v := s.FindBySha(o.sha); v != nil {
				if _, err := fmt.Fprintf(w, "  %s: %.0f installs\n", o.sha, v.Count); err != nil {
					return err
				}
			} else {
				if _, err := fmt.Fprintf(w, "  %s: no installs yet\n", o.sha); err != nil {
					return err
				}
			}
		}
	}
	if err := w.Flush(); err != nil {
		return err
	}

	_, err = fmt.Println("\nCounts are installs during the last 7 days, not current fleet state.")
	return err
}
