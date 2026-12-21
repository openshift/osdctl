package upgradestatus

import (
	"testing"

	"github.com/openshift/osdctl/cmd/hcp/status"
)

func cond(condType, condStatus, msg string) status.Condition {
	return status.Condition{Type: condType, Status: condStatus, Message: msg}
}

func TestUpgradePhase(t *testing.T) {
	tests := []struct {
		name     string
		s        *status.HCPStatus
		wantPart string
	}{
		{
			name: "CP progressing",
			s: &status.HCPStatus{
				HostedClusterConditions: []status.Condition{
					cond("ClusterVersionProgressing", "True", "Working towards 4.12.25"),
				},
			},
			wantPart: "In Progress",
		},
		{
			name: "generic Progressing condition",
			s: &status.HCPStatus{
				HostedClusterConditions: []status.Condition{
					cond("Progressing", "True", ""),
				},
			},
			wantPart: "In Progress",
		},
		{
			name: "NP rotation in progress",
			s: &status.HCPStatus{
				NodePools: []status.NodePoolStatus{
					{
						Name:       "workers",
						Conditions: []status.Condition{cond("UpdatingVersion", "True", "")},
					},
				},
			},
			wantPart: "In Progress",
		},
		{
			name: "upgrade blocked (ClusterVersionSucceeding False)",
			s: &status.HCPStatus{
				HostedClusterConditions: []status.Condition{
					cond("ClusterVersionSucceeding", "False", "cluster operator insights is not available"),
				},
			},
			wantPart: "Degraded",
		},
		{
			name: "version set but CVO not started yet (propagation phase)",
			s: &status.HCPStatus{
				Version: status.VersionInfo{Current: "4.12.24", Desired: "4.12.25"},
			},
			wantPart: "Propagating",
		},
		{
			name: "no active upgrade",
			s:    &status.HCPStatus{},
			wantPart: "No active upgrade",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := upgradePhase(tt.s)
			if got == "" {
				t.Fatal("upgradePhase returned empty string")
			}
			if len(tt.wantPart) > 0 {
				found := false
				for i := 0; i <= len(got)-len(tt.wantPart); i++ {
					if got[i:i+len(tt.wantPart)] == tt.wantPart {
						found = true
						break
					}
				}
				if !found {
					t.Errorf("upgradePhase() = %q, want substring %q", got, tt.wantPart)
				}
			}
		})
	}
}

func TestFilterConditions(t *testing.T) {
	conditions := []status.Condition{
		cond("ClusterVersionProgressing", "True", ""),
		cond("Available", "True", ""),
		cond("SomethingElse", "False", ""),
	}

	filtered := filterConditions(conditions, upgradeConditions)
	if len(filtered) != 2 {
		t.Errorf("expected 2 conditions after filtering, got %d", len(filtered))
	}
	for _, c := range filtered {
		if !upgradeConditions[c.Type] {
			t.Errorf("unexpected condition type %q in filtered output", c.Type)
		}
	}
}
