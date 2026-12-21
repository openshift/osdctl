package hcp

import (
	"github.com/openshift/osdctl/cmd/hcp/backup"
	"github.com/openshift/osdctl/cmd/hcp/forceupgrade"
	getcpautoscalingstatus "github.com/openshift/osdctl/cmd/hcp/get-cp-autoscaling-status"
	"github.com/openshift/osdctl/cmd/hcp/mustgather"
	"github.com/openshift/osdctl/cmd/hcp/recover"
	"github.com/openshift/osdctl/cmd/hcp/restore"
	"github.com/openshift/osdctl/cmd/hcp/status"
	"github.com/openshift/osdctl/cmd/hcp/transitiontoeus"
	"github.com/openshift/osdctl/cmd/hcp/upgradestatus"
	"github.com/spf13/cobra"
)

func NewCmdHCP() *cobra.Command {
	hcp := &cobra.Command{
		Use:  "hcp",
		Args: cobra.NoArgs,
	}

	hcp.AddCommand(backup.NewCmdBackup())
	hcp.AddCommand(restore.NewCmdRestore())
	hcp.AddCommand(recover.NewCmdRecover())
	hcp.AddCommand(getcpautoscalingstatus.NewCmdGetCPAutoscalingStatus())
	hcp.AddCommand(mustgather.NewCmdMustGather())
	hcp.AddCommand(forceupgrade.NewCmdForceUpgrade())
	hcp.AddCommand(status.NewCmdStatus())
	hcp.AddCommand(transitiontoeus.NewCmdTransitionToEUS())
	hcp.AddCommand(upgradestatus.NewCmdUpgradeStatus())

	return hcp
}
