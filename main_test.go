package main

import (
	"errors"
	"fmt"
	"os"
	"testing"

	"github.com/spf13/cobra"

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

func TestExitCode(t *testing.T) {
	redactor := &Redactor{}
	redactor.Add("Secret-Exit-9")
	changes := fmt.Errorf("%w: 2 item(s) created, updated or planned (Secret-Exit-9)", errChangesDetected)
	tests := []struct {
		name string
		err  error
		code int
	}{
		{"nil", nil, exitOK},
		{"examples shown", errExamplesShown, exitOK},
		{"changes detected", changes, exitChanges},
		{"redacted changes detected", newMaskedError(redactor.Redact(changes.Error()), changes), exitChanges},
		{"failures", errExitFailures, exitError},
		{"redacted failures", newMaskedError("x", fmt.Errorf("wrapped: %w", errExitFailures)), exitError},
		{"other", errors.New("boom"), exitError},
		{"report write wins", fmt.Errorf("failed to write report x: %w", os.ErrPermission), exitError},
	}
	for _, tt := range tests {
		assert.Equal(t, tt.code, exitCode(tt.err), tt.name)
	}

	// Only errChangesDetected maps to 2
	for _, sentinel := range []error{
		errExitFailures, errNotConfirmed, ErrNothingToDo, errParentSourceNotResolvable, ErrRateLimited,
		errSyncUserGlobalRole, errRuleUnknownRole, errNotFound, errSyncUserGlobalRolePermissions,
		errUserMissing, errSyncUser, errSyncUserExact,
	} {
		assert.Equal(t, exitError, exitCode(sentinel), sentinel.Error())
		assert.Equal(t, exitError, exitCode(fmt.Errorf("wrapped: %w", sentinel)), sentinel.Error())
	}

	// A masked error does not unwrap to the original (which holds the secret)
	masked := newMaskedError("masked", fmt.Errorf("x: %w", os.ErrNotExist))
	assert.NotErrorIs(t, masked, os.ErrNotExist)
}

func TestRegisteredCommandInRoot(t *testing.T) {
	saved := registeredCommands
	t.Cleanup(func() { registeredCommands = saved })
	registerCommand(func() *cobra.Command {
		return &cobra.Command{Use: "registered-test", RunE: func(*cobra.Command, []string) error { return nil }}
	})

	root := newRootCmd()
	cmd, _, err := root.Find([]string{"registered-test"})
	require.NoError(t, err)
	assert.Equal(t, "registered-test", cmd.Name())
	// Added after the built-in commands
	names := []string{}
	for _, child := range root.Commands() {
		names = append(names, child.Name())
	}
	assert.Contains(t, names, "registered-test")
	assert.Contains(t, names, "validate")
}
