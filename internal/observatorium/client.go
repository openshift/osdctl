// Package observatorium queries the OSD production Observatorium metrics API
// (the data source behind the SRE Operators Grafana dashboard) directly,
// without going through Grafana.
package observatorium

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/prometheus/common/model"
	"github.com/spf13/viper"

	"github.com/openshift/osdctl/pkg/utils"
)

const (
	// defaultGatewayURL is the OSD tenant on the production Observatorium API
	// gateway. Can be overridden by the receiver-url key in the vault secret.
	defaultGatewayURL = "https://observatorium-mst.api.openshift.com/api/metrics/v1/osd"

	issuerURL = "https://sso.redhat.com/auth/realms/redhat-external/protocol/openid-connect/token"
	audience  = "observatorium-telemeter"

	vaultPathKey = "observatorium_osd_vault_path"

	tokenExpiryMargin = time.Minute
)

// Client runs instant PromQL queries against Observatorium.
type Client struct {
	httpClient *http.Client
	gatewayURL string
	getToken   func(ctx context.Context) (string, error)
}

// NewClient builds a Client whose credentials come from the
// grafana-proxy-credentials vault secret (the same credentials the Grafana
// stage token-refresher proxy uses).
func NewClient() (*Client, error) {
	viper.SetDefault(utils.VaultAddrKey, "https://vault.devshift.net/")
	viper.SetDefault(vaultPathKey, "osd-sre/hive-production/observatorium-tenant/grafana-proxy-credentials")

	vaultRef, err := utils.GetVaultRef(vaultPathKey)
	if err != nil {
		return nil, err
	}
	secret, err := utils.GetSecretFromVault(vaultRef)
	if err != nil {
		return nil, err
	}

	clientID, ok := (*secret)["client-id"]
	if !ok {
		return nil, fmt.Errorf("no 'client-id' key in %s", vaultRef.Path)
	}
	clientSecret, ok := (*secret)["client-secret"]
	if !ok {
		return nil, fmt.Errorf("no 'client-secret' key in %s", vaultRef.Path)
	}

	gatewayURL := defaultGatewayURL
	if receiverURL, ok := (*secret)["receiver-url"]; ok && receiverURL != "" {
		gatewayURL = strings.TrimSuffix(receiverURL, "/")
	}

	return &Client{
		httpClient: &http.Client{Timeout: 30 * time.Second},
		gatewayURL: gatewayURL,
		getToken:   newOIDCTokenProvider(clientID, clientSecret),
	}, nil
}

// newClientForTests builds a Client with an injected gateway URL and token
// provider, so tests never touch vault or SSO.
func newClientForTests(gatewayURL string, getToken func(ctx context.Context) (string, error)) *Client {
	return &Client{
		httpClient: &http.Client{Timeout: 5 * time.Second},
		gatewayURL: gatewayURL,
		getToken:   getToken,
	}
}

// newOIDCTokenProvider mints OIDC tokens via the client-credentials grant and
// caches them until shortly before expiry (tokens are valid for ~15 minutes).
func newOIDCTokenProvider(clientID, clientSecret string) func(ctx context.Context) (string, error) {
	var (
		mu          sync.Mutex
		cachedToken string
		expiresAt   time.Time
	)
	// The mint is rare (once per ~15 minutes), so a dedicated bounded client
	// is cheaper than threading the query client through the cache.
	mintClient := &http.Client{Timeout: 15 * time.Second}
	return func(ctx context.Context) (string, error) {
		mu.Lock()
		defer mu.Unlock()
		if cachedToken != "" && time.Now().Before(expiresAt) {
			return cachedToken, nil
		}

		form := url.Values{
			"grant_type":    {"client_credentials"},
			"client_id":     {clientID},
			"client_secret": {clientSecret},
			"audience":      {audience},
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, issuerURL, strings.NewReader(form.Encode()))
		if err != nil {
			return "", fmt.Errorf("building OIDC token request: %w", err)
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

		resp, err := mintClient.Do(req)
		if err != nil {
			return "", fmt.Errorf("requesting OIDC token: %w", err)
		}
		defer resp.Body.Close()

		body, err := io.ReadAll(resp.Body)
		if err != nil {
			return "", fmt.Errorf("reading OIDC token response: %w", err)
		}
		if resp.StatusCode != http.StatusOK {
			return "", fmt.Errorf("OIDC token request failed with status %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
		}

		var token struct {
			AccessToken string `json:"access_token"`
			ExpiresIn   int    `json:"expires_in"`
		}
		if err := json.Unmarshal(body, &token); err != nil {
			return "", fmt.Errorf("parsing OIDC token response: %w", err)
		}
		if token.AccessToken == "" {
			return "", fmt.Errorf("OIDC token response contained no access_token: %s", strings.TrimSpace(string(body)))
		}

		cachedToken = token.AccessToken
		expiresAt = time.Now().Add(time.Duration(token.ExpiresIn)*time.Second - tokenExpiryMargin)
		return cachedToken, nil
	}
}

// Query runs an instant PromQL query and returns the result vector.
func (c *Client) Query(ctx context.Context, promql string) (model.Vector, error) {
	token, err := c.getToken(ctx)
	if err != nil {
		return nil, err
	}

	form := url.Values{"query": {promql}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.gatewayURL+"/api/v1/query", strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Authorization", "Bearer "+token)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("querying observatorium: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("reading query response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("observatorium query failed with status %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	var parsed struct {
		Status string `json:"status"`
		Data   struct {
			ResultType string       `json:"resultType"`
			Result     model.Vector `json:"result"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, fmt.Errorf("parsing query response: %w", err)
	}
	if parsed.Status != "success" {
		return nil, fmt.Errorf("observatorium query returned status %q: %s", parsed.Status, strings.TrimSpace(string(body)))
	}
	if parsed.Data.ResultType != "vector" {
		return nil, fmt.Errorf("unexpected observatorium result type %q", parsed.Data.ResultType)
	}
	return parsed.Data.Result, nil
}
