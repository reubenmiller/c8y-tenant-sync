package main

import (
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestMain clears the GitHub Actions variables, so runs in the tests never
// append to the step summary of the CI job running them, and the other CI
// variables and progress settings, so the runs in the tests choose the
// same output locally and in CI
func TestMain(m *testing.M) {
	os.Unsetenv(EnvGitHubStepSummary)
	for _, key := range ciVariables {
		os.Unsetenv(key)
	}
	os.Unsetenv(EnvNoProgress)
	// Plain output also when the tests run with stderr on a terminal
	// (tests which need the live view set it themselves)
	os.Setenv(EnvForceStderrTTY, "false")
	// A workers setting of the shell running the tests must not apply
	os.Unsetenv(EnvWorkers)
	os.Exit(m.Run())
}

func TestManifestPathFromArgs(t *testing.T) {
	path, err := manifestPathFromArgs("", nil)
	require.NoError(t, err)
	assert.Equal(t, "tenant.yaml", path)

	path, err = manifestPathFromArgs("custom.yaml", nil)
	require.NoError(t, err)
	assert.Equal(t, "custom.yaml", path)

	path, err = manifestPathFromArgs("", []string{"positional.yaml"})
	require.NoError(t, err)
	assert.Equal(t, "positional.yaml", path)

	_, err = manifestPathFromArgs("a.yaml", []string{"b.yaml"})
	assert.Error(t, err)

	_, err = manifestPathFromArgs("", []string{"a.yaml", "b.yaml"})
	assert.Error(t, err)
}

func TestLoadManifestStrictParsing(t *testing.T) {
	path := writeManifest(t, "softwares: []\n")
	_, err := LoadManifest(path)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "softwares")
}

func TestLoadManifestEmpty(t *testing.T) {
	path := writeManifest(t, "")
	manifest, err := LoadManifest(path)
	require.NoError(t, err)
	assert.Empty(t, manifest.Software)
}

func TestInitTemplatesAreValid(t *testing.T) {
	// The minimal init template must produce a valid manifest
	minimal := writeManifest(t, minimalTemplate)
	_, err := LoadManifest(minimal)
	require.NoError(t, err, "minimal init template must validate")

	// The embedded full example must be valid too
	full := writeManifest(t, manifestTemplate)
	_, err = LoadManifest(full)
	require.NoError(t, err, "full example manifest must validate")
}
