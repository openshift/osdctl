package cmd

import (
	"context"
	"encoding/json"
	"testing"

	gcpv1 "github.com/openshift/hive/apis/hive/v1/gcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	hivev1 "github.com/openshift/hive/apis/hive/v1"
)

func TestDefaultGCPSecretRotatorPrepareAndRotate(t *testing.T) {
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: "cluster-a", Name: "gcp-creds"},
		Data: map[string][]byte{
			DefaultSecretDataKey: existingImpersonationCredentials("project-a", "deployer@project-a.iam.gserviceaccount.com"),
			"preserved":          []byte("value"),
		},
	}
	kubeClient := newGCPSecretClient(t,
		secret,
		clusterDeployment("cluster-a", "cluster", "gcp-creds", DefaultWIFLabelKey, DefaultWIFLabelValue),
		clusterDeployment("cluster-a", "duplicate", "gcp-creds", DefaultWIFLabelKey, DefaultWIFLabelValue),
		clusterDeployment("cluster-b", "not-wif", "unused", "other", "true"),
	)
	rotator := NewDefaultGCPSecretRotator(kubeClient)

	sourceCredentials := validServiceAccountCredentials()
	plan, err := rotator.Prepare(context.Background(), GCPSecretRotationRequest{Credentials: sourceCredentials})
	require.NoError(t, err)
	assert.Equal(t, 1, plan.UpdateCount)
	assert.Equal(t, 0, plan.UnchangedCount)
	assert.Equal(t, []GCPSecretRotationTarget{{Namespace: "cluster-a", Name: "gcp-creds"}}, plan.Targets)

	result, err := rotator.Rotate(context.Background(), plan)
	require.NoError(t, err)
	assert.Equal(t, GCPSecretRotationResult{Updated: 1}, result)

	updated := &corev1.Secret{}
	require.NoError(t, kubeClient.Get(context.Background(), types.NamespacedName{Namespace: "cluster-a", Name: "gcp-creds"}, updated))
	assertCredentialDocument(t, updated.Data[DefaultSecretDataKey], "project-a", "deployer@project-a.iam.gserviceaccount.com", sourceCredentials)
	assert.Equal(t, []byte("value"), updated.Data["preserved"])
}

func TestDefaultGCPSecretRotatorOptions(t *testing.T) {
	const (
		labelKey   = "example.com/wif"
		labelValue = "enabled"
		secretKey  = "custom.json"
	)
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: "cluster-a", Name: "gcp-creds"},
		Data: map[string][]byte{
			DefaultSecretDataKey: []byte("preserved"),
			secretKey:            existingImpersonationCredentials("project-a", "deployer@project-a.iam.gserviceaccount.com"),
		},
	}
	kubeClient := newGCPSecretClient(t, secret, clusterDeployment("cluster-a", "cluster", "gcp-creds", labelKey, labelValue))
	rotator := NewDefaultGCPSecretRotator(kubeClient, WithWIFLabel{Key: labelKey, Value: labelValue}, WithSecretDataKey(secretKey))

	sourceCredentials := validServiceAccountCredentials()
	plan, err := rotator.Prepare(context.Background(), GCPSecretRotationRequest{Credentials: sourceCredentials})
	require.NoError(t, err)
	assert.Equal(t, 1, plan.UpdateCount)
	_, err = rotator.Rotate(context.Background(), plan)
	require.NoError(t, err)

	updated := &corev1.Secret{}
	require.NoError(t, kubeClient.Get(context.Background(), types.NamespacedName{Namespace: "cluster-a", Name: "gcp-creds"}, updated))
	assertCredentialDocument(t, updated.Data[secretKey], "project-a", "deployer@project-a.iam.gserviceaccount.com", sourceCredentials)
	assert.Equal(t, []byte("preserved"), updated.Data[DefaultSecretDataKey])
}

func TestDefaultGCPSecretRotatorPrepareRejectsInvalidJSON(t *testing.T) {
	rotator := NewDefaultGCPSecretRotator(newGCPSecretClient(t))

	_, err := rotator.Prepare(context.Background(), GCPSecretRotationRequest{Credentials: []byte("not JSON")})

	require.Error(t, err)
	assert.Contains(t, err.Error(), "parsing credentials file")
}

func TestDefaultGCPSecretRotatorPrepareSkipsIncompleteCredentials(t *testing.T) {
	testCases := []struct {
		name string
		data map[string][]byte
	}{
		{
			name: "missing secret data key",
			data: map[string][]byte{},
		},
		{
			name: "empty secret data value",
			data: map[string][]byte{DefaultSecretDataKey: {}},
		},
		{
			name: "missing target fields",
			data: map[string][]byte{DefaultSecretDataKey: []byte(`{}`)},
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			secret := &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{Namespace: "cluster-a", Name: "gcp-creds"},
				Data:       testCase.data,
			}
			rotator := NewDefaultGCPSecretRotator(
				newGCPSecretClient(t,
					secret,
					clusterDeployment("cluster-a", "cluster", "gcp-creds", DefaultWIFLabelKey, DefaultWIFLabelValue),
				),
			)

			plan, err := rotator.Prepare(
				context.Background(),
				GCPSecretRotationRequest{Credentials: validServiceAccountCredentials()},
			)

			require.NoError(t, err)
			assert.Equal(t, []GCPSecretRotationTarget{{Namespace: "cluster-a", Name: "gcp-creds"}}, plan.Targets)
			assert.Equal(t, plan.Targets, plan.SkippedTargets)
			assert.Zero(t, plan.UpdateCount)
			assert.Zero(t, plan.UnchangedCount)
			assert.Empty(t, plan.updates)
		})
	}
}

func TestDefaultGCPSecretRotatorPrepareRejectsIncompleteServiceAccountCredentials(t *testing.T) {
	rotator := NewDefaultGCPSecretRotator(newGCPSecretClient(t))

	_, err := rotator.Prepare(context.Background(), GCPSecretRotationRequest{Credentials: []byte(`{"type":"service_account"}`)})

	assert.EqualError(t, err, "credentials file is missing client_email")
}

func TestReplaceSourceCredentialsRejectsMalformedExistingCredentials(t *testing.T) {
	_, err := replaceSourceCredentials([]byte(`not JSON`), validServiceAccountCredentials())

	require.Error(t, err)
	assert.NotErrorIs(t, err, errIncompleteCredentials)
}

func validServiceAccountCredentials() []byte {
	return []byte(`{
		"type":"service_account",
		"client_email":"redhat-ocm@example.iam.gserviceaccount.com",
		"private_key_id":"new-key",
		"private_key":"-----BEGIN PRIVATE KEY-----\nnot-a-real-key\n-----END PRIVATE KEY-----\n",
		"token_uri":"https://oauth2.googleapis.com/token"
	}`)
}

func existingImpersonationCredentials(projectID, serviceAccount string) []byte {
	return []byte(`{
		"project_id":"` + projectID + `",
		"delegates":["delegate"],
		"service_account_impersonation_url":"https://iamcredentials.googleapis.com/v1/projects/-/serviceAccounts/` + serviceAccount + `:generateAccessToken",
		"source_credentials":{"private_key_id":"old-key"},
		"type":"impersonated_service_account"
	}`)
}

func assertCredentialDocument(t *testing.T, credentials []byte, projectID, serviceAccount string, sourceCredentials []byte) {
	t.Helper()
	var actual impersonatedServiceAccountCredentials
	require.NoError(t, json.Unmarshal(credentials, &actual))
	assert.Equal(t, projectID, actual.ProjectID)
	assert.Equal(t, []string{"delegate"}, actual.Delegates)
	assert.Equal(t,
		"https://iamcredentials.googleapis.com/v1/projects/-/serviceAccounts/"+serviceAccount+":generateAccessToken",
		actual.ServiceAccountImpersonationURL)
	assert.JSONEq(t, string(sourceCredentials), string(actual.SourceCredentials))
	assert.Equal(t, "impersonated_service_account", actual.Type)
}

func TestReplaceSourceCredentialsPreservesDelegatesAndType(t *testing.T) {
	existing := []byte(`{
		"project_id":"project-a",
		"delegates":["delegate-a", "delegate-b"],
		"service_account_impersonation_url":"https://iamcredentials.googleapis.com/v1/projects/-/serviceAccounts/deployer@project-a.iam.gserviceaccount.com:generateAccessToken",
		"source_credentials":{"private_key_id":"old-key"},
		"type":"custom_impersonated_service_account"
	}`)

	credentials, err := replaceSourceCredentials(existing, validServiceAccountCredentials())

	require.NoError(t, err)
	var actual impersonatedServiceAccountCredentials
	require.NoError(t, json.Unmarshal(credentials, &actual))
	assert.Equal(t, []string{"delegate-a", "delegate-b"}, actual.Delegates)
	assert.Equal(t, "custom_impersonated_service_account", actual.Type)
}

func clusterDeployment(namespace, name, secretName, labelKey, labelValue string) *hivev1.ClusterDeployment {
	return &hivev1.ClusterDeployment{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: namespace,
			Name:      name,
			Labels: map[string]string{
				labelKey: labelValue,
			},
		},
		Spec: hivev1.ClusterDeploymentSpec{
			Platform: hivev1.Platform{
				GCP: &gcpv1.Platform{CredentialsSecretRef: corev1.LocalObjectReference{Name: secretName}},
			},
		},
	}
}

func newGCPSecretClient(t *testing.T, objects ...runtime.Object) client.Client {
	t.Helper()
	scheme := runtime.NewScheme()
	require.NoError(t, corev1.AddToScheme(scheme))
	require.NoError(t, hivev1.AddToScheme(scheme))
	return fake.NewClientBuilder().WithScheme(scheme).WithRuntimeObjects(objects...).Build()
}
