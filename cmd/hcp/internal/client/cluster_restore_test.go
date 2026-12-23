package client

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	ocmsdk "github.com/openshift-online/ocm-sdk-go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const restorePath = "/api/clusters_mgmt/v1/clusters/hcp-id/control_plane/restore"

type restoreHandler func(t *testing.T, w http.ResponseWriter, r *http.Request, body string)

func newRestoreTestClient(t *testing.T, handler restoreHandler) *OCMClient {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/token" {
			_, _ = w.Write([]byte(`{"access_token":"eyJhbGciOiJub25lIn0.eyJleHAiOjQxMDAwMDAwMDB9.signature","expires_in":3600}`)) // notsecret
			return
		}
		if !assert.Equal(t, restorePath, r.URL.Path) {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		body, err := io.ReadAll(r.Body)
		require.NoError(t, err)
		handler(t, w, r, string(body))
	}))
	t.Cleanup(server.Close)

	conn, err := ocmsdk.NewConnectionBuilder().
		URL(server.URL).
		TokenURL(server.URL+"/token").
		Insecure(true).
		Client("client", "secret").
		Build()
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	return NewOCMClient(conn)
}

func TestClusterRestoreGet(t *testing.T) {
	t.Run("found", func(t *testing.T) {
		client := newRestoreTestClient(t, func(t *testing.T, w http.ResponseWriter, r *http.Request, _ string) {
			assert.Equal(t, http.MethodGet, r.Method)
			_, _ = w.Write([]byte(`{"kind":"ClusterRestore","id":"r1","state":"in_progress","state_description":"working","management_cluster":"mc-b","update_timestamp":"2026-03-23T12:00:00Z"}`))
		})
		restore, err := client.ClusterRestore(context.Background(), "hcp-id")
		require.NoError(t, err)
		require.NotNil(t, restore)
		assert.Equal(t, "r1", restore.ID)
		assert.Equal(t, ClusterRestoreStateInProgress, restore.State)
		assert.Equal(t, "working", restore.StateDescription)
		assert.Equal(t, "mc-b", restore.ManagementCluster)
		require.NotNil(t, restore.UpdateTimestamp)
		assert.Equal(t, 2026, restore.UpdateTimestamp.Year())
	})

	t.Run("not found", func(t *testing.T) {
		client := newRestoreTestClient(t, func(t *testing.T, w http.ResponseWriter, _ *http.Request, _ string) {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"kind":"Error","id":"404","reason":"not found"}`))
		})
		restore, err := client.ClusterRestore(context.Background(), "hcp-id")
		require.NoError(t, err)
		assert.Nil(t, restore)
	})

	t.Run("api error", func(t *testing.T) {
		client := newRestoreTestClient(t, func(t *testing.T, w http.ResponseWriter, _ *http.Request, _ string) {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"kind":"Error","id":"400","reason":"boom"}`))
		})
		_, err := client.ClusterRestore(context.Background(), "hcp-id")
		assert.ErrorContains(t, err, "boom")
	})
}

func TestCreateClusterRestore(t *testing.T) {
	for _, tt := range []struct {
		name, managementCluster, wantBody string
	}{
		{name: "single MC omits management cluster", wantBody: `{}`},
		{name: "cross MC", managementCluster: "mc-b", wantBody: `{"management_cluster":"mc-b"}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			client := newRestoreTestClient(t, func(t *testing.T, w http.ResponseWriter, r *http.Request, body string) {
				assert.Equal(t, http.MethodPost, r.Method)
				assert.JSONEq(t, tt.wantBody, body)
				w.WriteHeader(http.StatusCreated)
				_, _ = w.Write([]byte(`{"kind":"ClusterRestore","id":"r1","state":"pending"}`))
			})
			restore, err := client.CreateClusterRestore(context.Background(), "hcp-id", tt.managementCluster)
			require.NoError(t, err)
			assert.Equal(t, ClusterRestoreStatePending, restore.State)
		})
	}

	t.Run("conflict", func(t *testing.T) {
		client := newRestoreTestClient(t, func(t *testing.T, w http.ResponseWriter, _ *http.Request, _ string) {
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"kind":"Error","id":"409","reason":"restore already active"}`))
		})
		_, err := client.CreateClusterRestore(context.Background(), "hcp-id", "")
		assert.ErrorContains(t, err, "restore already active")
	})
}

func TestUpdateClusterRestoreState(t *testing.T) {
	client := newRestoreTestClient(t, func(t *testing.T, w http.ResponseWriter, r *http.Request, body string) {
		assert.Equal(t, http.MethodPatch, r.Method)
		assert.JSONEq(t, `{"state":"completed"}`, body)
		_, _ = w.Write([]byte(`{"kind":"ClusterRestore","id":"r1","state":"completed"}`))
	})
	restore, err := client.UpdateClusterRestoreState(context.Background(), "hcp-id", ClusterRestoreStateCompleted)
	require.NoError(t, err)
	assert.Equal(t, ClusterRestoreStateCompleted, restore.State)
}

func TestDecodeClusterRestoreNonOCMError(t *testing.T) {
	_, err := decodeClusterRestore(http.StatusBadGateway, []byte("bad gateway"))
	assert.ErrorContains(t, err, "unexpected status 502: bad gateway")
}
