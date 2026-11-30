package hive

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	internalcmd "github.com/openshift/osdctl/cmd/hive/internal/cmd"
	"github.com/spf13/cobra"
	"k8s.io/cli-runtime/pkg/genericclioptions"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

type rotateGCPSecretOptions struct {
	genericclioptions.IOStreams

	filePath  string
	reason    string
	rotator   internalcmd.GCPSecretRotator
	elevation elevationClient
}

type elevationClient interface {
	Impersonate(userName string, elevationReasons ...string)
}

// NewCmdRotateGCPSecret creates the command to rotate GCP credentials for WIF clusters.
func NewCmdRotateGCPSecret(streams genericclioptions.IOStreams, kubeCli client.Client) *cobra.Command {
	opts := &rotateGCPSecretOptions{
		IOStreams: streams,
		rotator:   internalcmd.NewDefaultGCPSecretRotator(kubeCli),
	}
	opts.elevation, _ = kubeCli.(elevationClient)

	cmd := &cobra.Command{
		Use:   "rotate-gcp-secret",
		Short: "Rotate GCP credentials for WIF-enabled Hive clusters",
		Long: `Replace source_credentials in osServiceAccount.json for every
WIF-enabled GCP ClusterDeployment on the current Hive. The existing credential
configuration supplies the customer project and impersonated service account.
The credential document's delegates and type are preserved. Secrets missing
either value are reported and skipped.`,
		Example: `  # Preview the Secrets and update them after confirmation
  osdctl hive rotate-gcp-secret --file credentials.json --reason OHSS-1234`,
		Args:              cobra.NoArgs,
		DisableAutoGenTag: true,
		SilenceUsage:      true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return opts.run(cmd.Context())
		},
	}

	cmd.Flags().StringVarP(&opts.filePath, "file", "f", "", "Path to the GCP service account JSON file")
	cmd.Flags().StringVar(&opts.reason, "reason", "", "Reason for privilege elevation (for example, OHSS-1234 or PD incident ID)")
	if err := cmd.MarkFlagRequired("file"); err != nil {
		panic(fmt.Sprintf("marking file flag required: %v", err))
	}
	if err := cmd.MarkFlagRequired("reason"); err != nil {
		panic(fmt.Sprintf("marking reason flag required: %v", err))
	}

	return cmd
}

func (o *rotateGCPSecretOptions) run(ctx context.Context) error {
	if strings.TrimSpace(o.reason) == "" {
		return fmt.Errorf("reason is required")
	}

	contents, err := os.ReadFile(o.filePath)
	if err != nil {
		return fmt.Errorf("reading credentials file: %w", err)
	}

	if o.elevation == nil {
		return fmt.Errorf("configuring elevated Kubernetes client: client does not support impersonation")
	}
	o.elevation.Impersonate(
		"backplane-cluster-admin",
		o.reason,
		"Elevation required to rotate WIF GCP credentials",
	)

	plan, err := o.rotator.Prepare(ctx, internalcmd.GCPSecretRotationRequest{Credentials: contents})
	if err != nil {
		return err
	}
	if len(plan.Targets) == 0 {
		return writeLine(o.Out, "No WIF-enabled GCP ClusterDeployments found.")
	}

	if _, err := fmt.Fprintf(o.Out, "Found %d GCP credentials Secret(s):\n", len(plan.Targets)); err != nil {
		return fmt.Errorf("writing Secret preview: %w", err)
	}
	for _, target := range plan.Targets {
		if _, err := fmt.Fprintf(o.Out, "- %s/%s\n", target.Namespace, target.Name); err != nil {
			return fmt.Errorf("writing Secret preview: %w", err)
		}
	}
	if len(plan.SkippedTargets) > 0 {
		if err := writeLine(o.Out, "Skipped Secret(s) with incomplete impersonated service account credentials:"); err != nil {
			return fmt.Errorf("writing Secret preview: %w", err)
		}
		for _, target := range plan.SkippedTargets {
			if _, err := fmt.Fprintf(o.Out, "- %s/%s\n", target.Namespace, target.Name); err != nil {
				return fmt.Errorf("writing Secret preview: %w", err)
			}
		}
	}

	if plan.UpdateCount == 0 {
		if len(plan.SkippedTargets) > 0 {
			return writeLine(o.Out, "No eligible Secrets require an update.")
		}
		return writeLine(o.Out, "All Secrets already contain credentials derived from the supplied file.")
	}
	if !confirmRotation(o.In, o.ErrOut, fmt.Sprintf("%d Secret(s) will be updated. Continue? [y/N] ", plan.UpdateCount)) {
		return writeLine(o.Out, "No Secrets were updated.")
	}

	result, rotateErr := o.rotator.Rotate(ctx, plan)
	_, reportErr := fmt.Fprintf(o.Out, "Updated %d Secret(s); %d already had the supplied value.\n", result.Updated, plan.UnchangedCount)
	return errors.Join(rotateErr, reportErr)
}

func writeLine(out io.Writer, message string) error {
	if _, err := fmt.Fprintln(out, message); err != nil {
		return fmt.Errorf("writing command output: %w", err)
	}
	return nil
}

func confirmRotation(in io.Reader, out io.Writer, prompt string) bool {
	if in == nil || out == nil {
		return false
	}
	if _, err := fmt.Fprint(out, prompt); err != nil {
		return false
	}
	response, err := bufio.NewReader(in).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return false
	}
	response = strings.TrimSpace(strings.ToLower(response))
	return response == "y" || response == "yes"
}
