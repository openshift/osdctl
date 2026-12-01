package hive

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	internalcmd "github.com/openshift/osdctl/cmd/hive/internal/cmd"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/cli-runtime/pkg/genericclioptions"
)

func TestRotateGCPSecretRunDeclinedDoesNotRotate(t *testing.T) {
	filePath := credentialsFile(t)
	rotator := &stubGCPSecretRotator{
		plan: internalcmd.GCPSecretRotationPlan{
			Targets:     []internalcmd.GCPSecretRotationTarget{{Namespace: "cluster-a", Name: "gcp-creds"}},
			UpdateCount: 1,
		},
	}
	output := &bytes.Buffer{}
	elevation := &stubElevationClient{}
	opts := &rotateGCPSecretOptions{
		IOStreams: genericclioptions.IOStreams{
			In:  bytes.NewBufferString("no\n"),
			Out: output,
		},
		filePath:  filePath,
		reason:    "OHSS-1234",
		rotator:   rotator,
		elevation: elevation,
	}

	require.NoError(t, opts.run(context.Background()))

	assert.Equal(t, []byte(`{"new":true}`), rotator.request.Credentials)
	assert.False(t, rotator.rotated)
	assert.Equal(t, "backplane-cluster-admin", elevation.userName)
	assert.Equal(t, []string{"OHSS-1234", "Elevation required to rotate WIF GCP credentials"}, elevation.reasons)
	assert.Contains(t, output.String(), "No Secrets were updated.")
}

func TestRotateGCPSecretRunConfirmsBeforeRotation(t *testing.T) {
	filePath := credentialsFile(t)
	rotator := &stubGCPSecretRotator{
		plan: internalcmd.GCPSecretRotationPlan{
			Targets:        []internalcmd.GCPSecretRotationTarget{{Namespace: "cluster-a", Name: "gcp-creds"}},
			UpdateCount:    1,
			UnchangedCount: 2,
		},
		result: internalcmd.GCPSecretRotationResult{Updated: 1},
	}
	output := &bytes.Buffer{}
	prompt := &bytes.Buffer{}
	elevation := &stubElevationClient{}
	opts := &rotateGCPSecretOptions{
		IOStreams: genericclioptions.IOStreams{
			In:     bytes.NewBufferString("yes\n"),
			Out:    output,
			ErrOut: prompt,
		},
		filePath:  filePath,
		reason:    "OHSS-1234",
		rotator:   rotator,
		elevation: elevation,
	}

	require.NoError(t, opts.run(context.Background()))

	assert.True(t, rotator.rotated)
	assert.Equal(t, "backplane-cluster-admin", elevation.userName)
	assert.Contains(t, prompt.String(), "1 Secret(s) will be updated.")
	assert.Contains(t, output.String(), "Updated 1 Secret(s); 2 already had the supplied value.")
}

func TestRotateGCPSecretRunReportsSkippedSecrets(t *testing.T) {
	filePath := credentialsFile(t)
	rotator := &stubGCPSecretRotator{
		plan: internalcmd.GCPSecretRotationPlan{
			Targets:        []internalcmd.GCPSecretRotationTarget{{Namespace: "cluster-a", Name: "gcp-creds"}},
			SkippedTargets: []internalcmd.GCPSecretRotationTarget{{Namespace: "cluster-a", Name: "gcp-creds"}},
		},
	}
	output := &bytes.Buffer{}
	opts := &rotateGCPSecretOptions{
		IOStreams: genericclioptions.IOStreams{Out: output},
		filePath:  filePath,
		reason:    "OHSS-1234",
		rotator:   rotator,
		elevation: &stubElevationClient{},
	}

	require.NoError(t, opts.run(context.Background()))

	assert.False(t, rotator.rotated)
	assert.Contains(t, output.String(), "Skipped Secret(s) with incomplete impersonated service account credentials:")
	assert.Contains(t, output.String(), "- cluster-a/gcp-creds")
}

func TestRotateGCPSecretRunDoesNotRotateWhenPreviewFails(t *testing.T) {
	filePath := credentialsFile(t)
	rotator := &stubGCPSecretRotator{
		plan: internalcmd.GCPSecretRotationPlan{
			Targets:     []internalcmd.GCPSecretRotationTarget{{Namespace: "cluster-a", Name: "gcp-creds"}},
			UpdateCount: 1,
		},
	}
	opts := &rotateGCPSecretOptions{
		IOStreams: genericclioptions.IOStreams{
			In:     bytes.NewBufferString("yes\n"),
			Out:    failingWriter{},
			ErrOut: &bytes.Buffer{},
		},
		filePath:  filePath,
		reason:    "OHSS-1234",
		rotator:   rotator,
		elevation: &stubElevationClient{},
	}

	err := opts.run(context.Background())

	require.Error(t, err)
	assert.False(t, rotator.rotated)
}

func TestRotateGCPSecretRunReturnsRotationAndReportErrors(t *testing.T) {
	filePath := credentialsFile(t)
	rotationErr := errors.New("rotation failed")
	rotator := &stubGCPSecretRotator{
		plan: internalcmd.GCPSecretRotationPlan{
			Targets:     []internalcmd.GCPSecretRotationTarget{{Namespace: "cluster-a", Name: "gcp-creds"}},
			UpdateCount: 1,
		},
		err: rotationErr,
	}
	opts := &rotateGCPSecretOptions{
		IOStreams: genericclioptions.IOStreams{
			In:     bytes.NewBufferString("yes\n"),
			Out:    &failsAfterWriter{writes: 2},
			ErrOut: &bytes.Buffer{},
		},
		filePath:  filePath,
		reason:    "OHSS-1234",
		rotator:   rotator,
		elevation: &stubElevationClient{},
	}

	err := opts.run(context.Background())

	require.Error(t, err)
	assert.ErrorIs(t, err, rotationErr)
}

func TestConfirmRotation(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected bool
	}{
		{name: "yes", input: "yes\n", expected: true},
		{name: "short yes", input: "y\n", expected: true},
		{name: "no", input: "no\n", expected: false},
		{name: "empty", input: "", expected: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			output := &bytes.Buffer{}
			assert.Equal(t, tt.expected, confirmRotation(strings.NewReader(tt.input), output, "Continue? [y/N] "))
			assert.Equal(t, "Continue? [y/N] ", output.String())
		})
	}
}

func TestConfirmRotationRejectsPartialResponseWithReadError(t *testing.T) {
	output := &bytes.Buffer{}

	confirmed := confirmRotation(failingReader{data: "yes", err: errors.New("read failed")}, output, "Continue? [y/N] ")

	assert.False(t, confirmed)
}

func credentialsFile(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "credentials.json")
	require.NoError(t, os.WriteFile(path, []byte(`{"new":true}`), 0o600))
	return path
}

type stubGCPSecretRotator struct {
	request internalcmd.GCPSecretRotationRequest
	plan    internalcmd.GCPSecretRotationPlan
	result  internalcmd.GCPSecretRotationResult
	err     error
	rotated bool
}

type stubElevationClient struct {
	userName string
	reasons  []string
}

func (s *stubElevationClient) Impersonate(userName string, reasons ...string) {
	s.userName = userName
	s.reasons = reasons
}

func (s *stubGCPSecretRotator) Prepare(_ context.Context, request internalcmd.GCPSecretRotationRequest) (internalcmd.GCPSecretRotationPlan, error) {
	s.request = request
	return s.plan, nil
}

func (s *stubGCPSecretRotator) Rotate(_ context.Context, _ internalcmd.GCPSecretRotationPlan) (internalcmd.GCPSecretRotationResult, error) {
	s.rotated = true
	return s.result, s.err
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) {
	return 0, errors.New("write failed")
}

type failsAfterWriter struct {
	writes int
}

func (w *failsAfterWriter) Write(p []byte) (int, error) {
	if w.writes == 0 {
		return 0, errors.New("write failed")
	}
	w.writes--
	return len(p), nil
}

type failingReader struct {
	data string
	err  error
}

func (r failingReader) Read(p []byte) (int, error) {
	n := copy(p, r.data)
	return n, r.err
}
