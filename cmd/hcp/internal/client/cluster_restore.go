package client

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"time"

	ocmerrors "github.com/openshift-online/ocm-sdk-go/errors"
)

// The typed ClusterRestore client only ships in ocm-sdk-go releases whose API
// model drops servicelogs SeverityWarning, which ocm-cli still references. Until
// that is resolved upstream the endpoint is called through the generic request API.

// ClusterRestoreState is the lifecycle state of a Clusters Service ClusterRestore.
type ClusterRestoreState string

const (
	ClusterRestoreStatePending    ClusterRestoreState = "pending"
	ClusterRestoreStateInProgress ClusterRestoreState = "in_progress"
	ClusterRestoreStateFailed     ClusterRestoreState = "failed"
	ClusterRestoreStateCompleted  ClusterRestoreState = "completed"
	ClusterRestoreStateCancelled  ClusterRestoreState = "cancelled"
)

// ClusterRestore is the HCP control-plane restore resource exposed by Clusters Service.
type ClusterRestore struct {
	Kind              string              `json:"kind,omitempty"`
	ID                string              `json:"id,omitempty"`
	HREF              string              `json:"href,omitempty"`
	State             ClusterRestoreState `json:"state,omitempty"`
	StateDescription  string              `json:"state_description,omitempty"`
	ManagementCluster string              `json:"management_cluster,omitempty"`
	CreationTimestamp *time.Time          `json:"creation_timestamp,omitempty"`
	UpdateTimestamp   *time.Time          `json:"update_timestamp,omitempty"`
}

func clusterRestorePath(clusterID string) string {
	return "/api/clusters_mgmt/v1/clusters/" + url.PathEscape(clusterID) + "/control_plane/restore"
}

// ClusterRestore returns the HCP control-plane restore resource, or nil when
// the cluster has none. A missing resource is the normal steady state, so it is
// not reported as an error.
func (c *OCMClient) ClusterRestore(ctx context.Context, clusterID string) (*ClusterRestore, error) {
	response, err := c.conn.Get().Path(clusterRestorePath(clusterID)).SendContext(ctx)
	if err != nil {
		return nil, fmt.Errorf("getting restore for cluster %s: %w", clusterID, err)
	}
	if response.Status() == http.StatusNotFound {
		return nil, nil
	}
	restore, err := decodeClusterRestore(response.Status(), response.Bytes())
	if err != nil {
		return nil, fmt.Errorf("getting restore for cluster %s: %w", clusterID, err)
	}
	return restore, nil
}

// CreateClusterRestore creates the HCP control-plane restore resource. An empty
// managementCluster omits the field so Clusters Service performs a single-MC restore.
func (c *OCMClient) CreateClusterRestore(ctx context.Context, clusterID, managementCluster string) (*ClusterRestore, error) {
	body, err := json.Marshal(ClusterRestore{ManagementCluster: managementCluster})
	if err != nil {
		return nil, fmt.Errorf("building restore for cluster %s: %w", clusterID, err)
	}
	response, err := c.conn.Post().Path(clusterRestorePath(clusterID)).Bytes(body).SendContext(ctx)
	if err != nil {
		return nil, fmt.Errorf("creating restore for cluster %s: %w", clusterID, err)
	}
	restore, err := decodeClusterRestore(response.Status(), response.Bytes())
	if err != nil {
		return nil, fmt.Errorf("creating restore for cluster %s: %w", clusterID, err)
	}
	return restore, nil
}

// UpdateClusterRestoreState patches only the state of the HCP control-plane restore resource.
func (c *OCMClient) UpdateClusterRestoreState(ctx context.Context, clusterID string, state ClusterRestoreState) (*ClusterRestore, error) {
	body, err := json.Marshal(ClusterRestore{State: state})
	if err != nil {
		return nil, fmt.Errorf("building restore update for cluster %s: %w", clusterID, err)
	}
	response, err := c.conn.Patch().Path(clusterRestorePath(clusterID)).Bytes(body).SendContext(ctx)
	if err != nil {
		return nil, fmt.Errorf("updating restore state for cluster %s to %s: %w", clusterID, state, err)
	}
	restore, err := decodeClusterRestore(response.Status(), response.Bytes())
	if err != nil {
		return nil, fmt.Errorf("updating restore state for cluster %s to %s: %w", clusterID, state, err)
	}
	return restore, nil
}

func decodeClusterRestore(status int, body []byte) (*ClusterRestore, error) {
	if status >= http.StatusBadRequest {
		apiErr, err := ocmerrors.UnmarshalErrorStatus(body, status)
		if err != nil {
			return nil, fmt.Errorf("unexpected status %d: %s", status, string(body))
		}
		return nil, apiErr
	}
	var restore ClusterRestore
	if err := json.Unmarshal(body, &restore); err != nil {
		return nil, fmt.Errorf("decoding restore: %w", err)
	}
	return &restore, nil
}
