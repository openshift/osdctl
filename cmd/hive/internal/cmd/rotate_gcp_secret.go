package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"

	hivev1 "github.com/openshift/hive/apis/hive/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	DefaultWIFLabelKey   = "api.openshift.com/wif"
	DefaultWIFLabelValue = "true"
	DefaultSecretDataKey = "osServiceAccount.json"
)

var errIncompleteCredentials = errors.New("incomplete impersonated service account credentials")

// GCPSecretRotationRequest contains the service account credentials to embed.
type GCPSecretRotationRequest struct {
	Credentials []byte
}

type serviceAccountCredentials struct {
	Type         string `json:"type"`
	ClientEmail  string `json:"client_email"`
	PrivateKey   string `json:"private_key"`
	PrivateKeyID string `json:"private_key_id"`
	TokenURI     string `json:"token_uri"`
}

// GCPSecretRotationTarget identifies a credentials Secret without exposing its data.
type GCPSecretRotationTarget struct {
	Namespace string
	Name      string
}

// GCPSecretRotationPlan is the reviewed set of Secret updates.
type GCPSecretRotationPlan struct {
	Targets        []GCPSecretRotationTarget
	SkippedTargets []GCPSecretRotationTarget
	UpdateCount    int
	UnchangedCount int

	updates []secretUpdate
}

// GCPSecretRotationResult summarizes completed Secret updates.
type GCPSecretRotationResult struct {
	Updated int
	Failed  int
}

// GCPSecretRotator prepares and applies GCP credential Secret rotations.
type GCPSecretRotator interface {
	Prepare(context.Context, GCPSecretRotationRequest) (GCPSecretRotationPlan, error)
	Rotate(context.Context, GCPSecretRotationPlan) (GCPSecretRotationResult, error)
}

// DefaultGCPSecretRotatorConfig holds configurable discovery and update settings.
type DefaultGCPSecretRotatorConfig struct {
	WIFLabelKey   string
	WIFLabelValue string
	SecretDataKey string
}

// Defaults applies the standard Hive WIF rotation configuration.
func (c *DefaultGCPSecretRotatorConfig) Defaults() {
	if c.WIFLabelKey == "" {
		c.WIFLabelKey = DefaultWIFLabelKey
	}
	if c.WIFLabelValue == "" {
		c.WIFLabelValue = DefaultWIFLabelValue
	}
	if c.SecretDataKey == "" {
		c.SecretDataKey = DefaultSecretDataKey
	}
}

// DefaultGCPSecretRotatorOption configures a DefaultGCPSecretRotator.
type DefaultGCPSecretRotatorOption interface {
	ConfigureDefaultGCPSecretRotator(*DefaultGCPSecretRotatorConfig)
}

// WithWIFLabel overrides the label used to identify WIF-enabled ClusterDeployments.
type WithWIFLabel struct {
	Key   string
	Value string
}

func (w WithWIFLabel) ConfigureDefaultGCPSecretRotator(c *DefaultGCPSecretRotatorConfig) {
	c.WIFLabelKey = w.Key
	c.WIFLabelValue = w.Value
}

// WithSecretDataKey overrides the Secret data key that receives the credentials.
type WithSecretDataKey string

func (w WithSecretDataKey) ConfigureDefaultGCPSecretRotator(c *DefaultGCPSecretRotatorConfig) {
	c.SecretDataKey = string(w)
}

// DefaultGCPSecretRotator rotates GCP credentials using a Hive Kubernetes client.
type DefaultGCPSecretRotator struct {
	client client.Client
	config DefaultGCPSecretRotatorConfig
}

// NewDefaultGCPSecretRotator creates a rotator with default configuration.
func NewDefaultGCPSecretRotator(kubeClient client.Client, opts ...DefaultGCPSecretRotatorOption) *DefaultGCPSecretRotator {
	var config DefaultGCPSecretRotatorConfig
	for _, opt := range opts {
		opt.ConfigureDefaultGCPSecretRotator(&config)
	}
	config.Defaults()
	return &DefaultGCPSecretRotator{client: kubeClient, config: config}
}

func (r *DefaultGCPSecretRotator) Prepare(ctx context.Context, request GCPSecretRotationRequest) (GCPSecretRotationPlan, error) {
	if err := validateServiceAccountCredentials(request.Credentials); err != nil {
		return GCPSecretRotationPlan{}, err
	}

	deployments := &hivev1.ClusterDeploymentList{}
	selector := client.MatchingLabels{r.config.WIFLabelKey: r.config.WIFLabelValue}
	if err := r.client.List(ctx, deployments, selector); err != nil {
		return GCPSecretRotationPlan{}, fmt.Errorf("listing WIF-enabled ClusterDeployments: %w", err)
	}

	targets, err := r.targets(deployments)
	if err != nil {
		return GCPSecretRotationPlan{}, err
	}

	plan := GCPSecretRotationPlan{Targets: make([]GCPSecretRotationTarget, 0, len(targets))}
	for _, target := range targets {
		plan.Targets = append(plan.Targets, target)
		secret := &corev1.Secret{}
		key := types.NamespacedName{Namespace: target.Namespace, Name: target.Name}
		if err := r.client.Get(ctx, key, secret); err != nil {
			return GCPSecretRotationPlan{}, fmt.Errorf("getting credentials Secret %s/%s: %w", target.Namespace, target.Name, err)
		}
		credentials, err := replaceSourceCredentials(secret.Data[r.config.SecretDataKey], request.Credentials)
		if err != nil {
			if errors.Is(err, errIncompleteCredentials) {
				plan.SkippedTargets = append(plan.SkippedTargets, target)
				continue
			}
			return GCPSecretRotationPlan{}, fmt.Errorf(
				"building credentials for Secret %s/%s: %w", target.Namespace, target.Name, err)
		}
		if bytes.Equal(secret.Data[r.config.SecretDataKey], credentials) {
			plan.UnchangedCount++
			continue
		}
		plan.UpdateCount++
		plan.updates = append(plan.updates, secretUpdate{secret: secret, credentials: credentials})
	}
	return plan, nil
}

func (r *DefaultGCPSecretRotator) Rotate(ctx context.Context, plan GCPSecretRotationPlan) (GCPSecretRotationResult, error) {
	var result GCPSecretRotationResult
	var updateErrors []error
	for _, update := range plan.updates {
		if update.secret.Data == nil {
			update.secret.Data = make(map[string][]byte)
		}
		update.secret.Data[r.config.SecretDataKey] = update.credentials
		if err := r.client.Update(ctx, update.secret); err != nil {
			result.Failed++
			updateErrors = append(updateErrors, fmt.Errorf("updating credentials Secret %s/%s: %w", update.secret.Namespace, update.secret.Name, err))
			continue
		}
		result.Updated++
	}
	return result, errors.Join(updateErrors...)
}

type secretUpdate struct {
	secret      *corev1.Secret
	credentials []byte
}

type impersonatedServiceAccountCredentials struct {
	ProjectID                      string          `json:"project_id"`
	Delegates                      []string        `json:"delegates"`
	ServiceAccountImpersonationURL string          `json:"service_account_impersonation_url"`
	SourceCredentials              json.RawMessage `json:"source_credentials"`
	Type                           string          `json:"type"`
}

func replaceSourceCredentials(existing, sourceCredentials []byte) ([]byte, error) {
	if len(existing) == 0 {
		return nil, fmt.Errorf("%w: missing %s", errIncompleteCredentials, DefaultSecretDataKey)
	}

	var current impersonatedServiceAccountCredentials
	if err := json.Unmarshal(existing, &current); err != nil {
		return nil, fmt.Errorf("parsing existing credentials: %w", err)
	}

	if current.ProjectID == "" {
		return nil, fmt.Errorf("%w: missing project_id", errIncompleteCredentials)
	}
	if current.ServiceAccountImpersonationURL == "" {
		return nil, fmt.Errorf("%w: missing service_account_impersonation_url", errIncompleteCredentials)
	}

	current.SourceCredentials = sourceCredentials

	credentials, err := json.Marshal(current)
	if err != nil {
		return nil, fmt.Errorf("marshaling impersonated service account credentials: %w", err)
	}
	return credentials, nil
}

func validateServiceAccountCredentials(credentials []byte) error {
	var serviceAccount serviceAccountCredentials
	if err := json.Unmarshal(credentials, &serviceAccount); err != nil {
		return fmt.Errorf("parsing credentials file: %w", err)
	}
	if serviceAccount.Type != "service_account" {
		return fmt.Errorf("credentials file must have type %q", "service_account")
	}
	if serviceAccount.ClientEmail == "" {
		return fmt.Errorf("credentials file is missing client_email")
	}
	if serviceAccount.PrivateKeyID == "" {
		return fmt.Errorf("credentials file is missing private_key_id")
	}
	if serviceAccount.PrivateKey == "" {
		return fmt.Errorf("credentials file is missing private_key")
	}
	if serviceAccount.TokenURI == "" {
		return fmt.Errorf("credentials file is missing token_uri")
	}
	return nil
}

func (r *DefaultGCPSecretRotator) targets(deployments *hivev1.ClusterDeploymentList) ([]GCPSecretRotationTarget, error) {
	found := make(map[types.NamespacedName]GCPSecretRotationTarget)
	for _, deployment := range deployments.Items {
		if deployment.Spec.Platform.GCP == nil {
			continue
		}
		name := deployment.Spec.Platform.GCP.CredentialsSecretRef.Name
		if name == "" {
			return nil, fmt.Errorf("ClusterDeployment %s/%s has no GCP credentials Secret reference", deployment.Namespace, deployment.Name)
		}
		key := types.NamespacedName{Namespace: deployment.Namespace, Name: name}
		found[key] = GCPSecretRotationTarget{Namespace: deployment.Namespace, Name: name}
	}

	targets := make([]GCPSecretRotationTarget, 0, len(found))
	for target := range found {
		targets = append(targets, found[target])
	}
	sort.Slice(targets, func(i, j int) bool {
		if targets[i].Namespace == targets[j].Namespace {
			return targets[i].Name < targets[j].Name
		}
		return targets[i].Namespace < targets[j].Namespace
	})
	return targets, nil
}
