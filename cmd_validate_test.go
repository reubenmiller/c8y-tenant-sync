package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// writeManifestFile writes a manifest file into dir and returns its path
func writeManifestFile(t *testing.T, dir, name, content string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, os.WriteFile(path, []byte(content), 0o644))
	return path
}

// validateJSON runs validate -o json and returns the parsed document, the
// command error and stderr. Stdout must be a single JSON document.
func validateJSON(t *testing.T, args ...string) (validateResult, error, string) {
	t.Helper()
	var runErr error
	stdout, stderr := captureStdio(t, func() {
		runErr = runRoot(t, append(append([]string{"validate"}, args...), "-o", "json")...)
	})
	var result validateResult
	decoder := json.NewDecoder(strings.NewReader(stdout))
	require.NoError(t, decoder.Decode(&result), "stdout: %s\nstderr: %s", stdout, stderr)
	assert.False(t, decoder.More(), "stdout holds a single JSON document: %s", stdout)
	assert.Equal(t, 1, result.FormatVersion)
	return result, runErr, stderr
}

func TestValidateJSONValid(t *testing.T) {
	dir := t.TempDir()
	writeManifestFile(t, dir, "common/base.yaml", `tenantOptions:
  - category: a
    key: b
    value: c
`)
	manifest := writeManifestFile(t, dir, "tenant.yaml", `include:
  - common/base.yaml
tenantOptions:
  - category: a
    key: d
    value: e
software:
  - name: agent
    version: "1.0"
    url: https://example.com/agent.deb
`)

	result, err, _ := validateJSON(t, manifest)
	require.NoError(t, err)
	assert.True(t, result.Valid)
	assert.Equal(t, []string{manifest}, result.Manifests)
	assert.Equal(t, []string{filepath.Join("common", "base.yaml")}, result.Includes)
	assert.Equal(t, map[string]int{"tenantOptions": 2, "software": 1}, result.Sections, "only the sections which are set")
	assert.Empty(t, result.Errors)
	assert.NotNil(t, result.Errors, "errors is an empty list, not null")
	assert.Empty(t, result.Warnings)
}

func TestValidateJSONUnknownField(t *testing.T) {
	manifest := writeManifestFile(t, t.TempDir(), "tenant.yaml", `software:
  - sourcee:
      path: ./x
`)
	result, err, stderr := validateJSON(t, manifest)
	require.ErrorIs(t, err, errExitFailures)
	assert.NotContains(t, stderr, "Error:")
	assert.False(t, result.Valid)
	require.Len(t, result.Errors, 1)
	problem := result.Errors[0]
	assert.Equal(t, problemUnknownField, problem.Code)
	assert.Equal(t, "tenant.yaml", problem.File)
	assert.Equal(t, 2, problem.Line)
	assert.Equal(t, "software[0].sourcee", problem.Path)
	assert.Equal(t, "software", problem.Section)
	assert.Equal(t, "field sourcee not found in type main.SoftwareSpec", problem.Message)
	assert.Contains(t, problem.Hint, `did you mean "source"?`)
	assert.Contains(t, problem.Hint, "Valid fields: name, url, description, deviceType, namePrefix, type, typeMap, version, source")
	assert.Equal(t, "c8y tenant-sync schema --section software -o text", problem.Schema)
}

func TestValidateJSONNestedUnknownField(t *testing.T) {
	dir := t.TempDir()
	alarms := writeManifestFile(t, dir, "alarms.yaml", `alarmMapping:
  - type: a
    severity: MAJOR
  - type: b
    severity: MINOR
    bogus: 1
`)
	result, err, _ := validateJSON(t, alarms)
	require.ErrorIs(t, err, errExitFailures)
	require.Len(t, result.Errors, 1)
	problem := result.Errors[0]
	assert.Equal(t, problemUnknownField, problem.Code)
	assert.Equal(t, 2, problem.Line, "the line of the enclosing node, not the inner line")
	assert.Equal(t, "alarmMapping[1].bogus", problem.Path)
	assert.Equal(t, "alarmMapping", problem.Section)
	assert.Contains(t, problem.Hint, "Valid fields: type, severity, description, state")

	extensions := writeManifestFile(t, dir, "extensions.yaml", `applications:
  - name: cockpit
    extensions:
      mode: exact
      itemz: [a]
`)
	result, err, _ = validateJSON(t, extensions)
	require.ErrorIs(t, err, errExitFailures)
	require.Len(t, result.Errors, 1)
	problem = result.Errors[0]
	assert.Equal(t, problemUnknownField, problem.Code)
	assert.Equal(t, 4, problem.Line)
	assert.Equal(t, "applications[0].extensions.itemz", problem.Path)
	assert.Equal(t, `did you mean "items"? Valid fields: mode, items`, problem.Hint)

	objects := writeManifestFile(t, dir, "objects.yaml", `applications:
  - name: cockpit
    extensions:
      - name: a
        bogus: 1
`)
	result, err, _ = validateJSON(t, objects)
	require.ErrorIs(t, err, errExitFailures)
	require.Len(t, result.Errors, 1)
	assert.Equal(t, "applications[0].extensions[0].bogus", result.Errors[0].Path)
	assert.Contains(t, result.Errors[0].Hint, "Valid fields: name, version, installed")
}

func TestValidateJSONPlainDecodeError(t *testing.T) {
	dir := t.TempDir()
	include := writeManifestFile(t, dir, "include.yaml", `include:
  - file: x
`)
	result, err, _ := validateJSON(t, include)
	require.ErrorIs(t, err, errExitFailures)
	require.Len(t, result.Errors, 1)
	problem := result.Errors[0]
	assert.Equal(t, problemUnknownField, problem.Code)
	assert.Equal(t, 2, problem.Line)
	assert.Equal(t, "include[0].file", problem.Path)
	assert.Contains(t, problem.Hint, "Valid fields: path, github, manifest, sha256, optional")

	// A severity which is not a scalar stops the decoder with a plain error
	severity := writeManifestFile(t, dir, "severity.yaml", `alarmMapping:
  - type: a
    severity: [MAJOR]
`)
	result, err, _ = validateJSON(t, severity)
	require.ErrorIs(t, err, errExitFailures)
	require.Len(t, result.Errors, 1)
	problem = result.Errors[0]
	assert.Equal(t, problemType, problem.Code)
	assert.Equal(t, 2, problem.Line)
	assert.Equal(t, "alarmMapping", problem.Path)
	assert.Contains(t, problem.Message, "severity must be one of")

	// A wrong type of a plain field
	wrongType := writeManifestFile(t, dir, "type.yaml", `software:
  - name: agent
    version: [a]
`)
	result, err, _ = validateJSON(t, wrongType)
	require.ErrorIs(t, err, errExitFailures)
	require.Len(t, result.Errors, 1)
	problem = result.Errors[0]
	assert.Equal(t, problemType, problem.Code)
	assert.Equal(t, 3, problem.Line)
	assert.Equal(t, "software[0].version", problem.Path)
}

func TestValidateJSONRuleErrors(t *testing.T) {
	manifest := writeManifestFile(t, t.TempDir(), "tenant.yaml", `retentionRules:
  - dataType: ALARM
    maximumAge: 0
tenantOptions:
  - category: c
    value: v
`)
	result, err, _ := validateJSON(t, manifest)
	require.ErrorIs(t, err, errExitFailures)
	require.Len(t, result.Errors, 2)
	byPath := map[string]ValidationProblem{}
	for _, problem := range result.Errors {
		assert.Equal(t, problemInvalid, problem.Code)
		assert.Equal(t, "tenant.yaml", problem.File)
		byPath[problem.Path] = problem
	}
	require.Contains(t, byPath, "retentionRules[0]")
	assert.Equal(t, "maximumAge must be at least 1 (days)", byPath["retentionRules[0]"].Message)
	assert.Equal(t, "retentionRules", byPath["retentionRules[0]"].Section)
	assert.Equal(t, "c8y tenant-sync schema --section retentionRules -o text", byPath["retentionRules[0]"].Schema)
	require.Contains(t, byPath, "tenantOptions[0]")
	assert.Equal(t, "category and key are required", byPath["tenantOptions[0]"].Message)
}

func TestValidateJSONSourceRefs(t *testing.T) {
	manifest := writeManifestFile(t, t.TempDir(), "tenant.yaml", `software:
  - source:
      http:
        from: nope
        path: agent.deb
`)
	result, err, _ := validateJSON(t, manifest)
	require.ErrorIs(t, err, errExitFailures)
	require.Len(t, result.Errors, 1)
	problem := result.Errors[0]
	assert.Equal(t, problemInvalid, problem.Code)
	assert.Equal(t, "software[0]", problem.Path)
	assert.Contains(t, problem.Message, `source.http.from: unknown source "nope"`)
	assert.Equal(t, "tenant.yaml", problem.File, "a single manifest without includes names its file")
}

func TestValidateJSONSyntaxError(t *testing.T) {
	manifest := writeManifestFile(t, t.TempDir(), "tenant.yaml", "software:\n  - name: [\n")
	result, err, _ := validateJSON(t, manifest)
	require.ErrorIs(t, err, errExitFailures)
	require.Len(t, result.Errors, 1)
	problem := result.Errors[0]
	assert.Equal(t, problemSyntax, problem.Code)
	assert.Equal(t, 2, problem.Line)
	assert.Empty(t, problem.Path)
	assert.Empty(t, problem.Section)
}

func TestValidateJSONIncludedFile(t *testing.T) {
	dir := t.TempDir()
	writeManifestFile(t, dir, "base.yaml", `tenantOptions:
  - category: a
    key: b
    value: c
    bogus: 1
`)
	manifest := writeManifestFile(t, dir, "tenant.yaml", `include:
  - base.yaml
`)
	result, err, _ := validateJSON(t, manifest)
	require.ErrorIs(t, err, errExitFailures)
	require.Len(t, result.Errors, 1)
	problem := result.Errors[0]
	assert.Equal(t, problemUnknownField, problem.Code)
	assert.Equal(t, "base.yaml", problem.File)
	assert.Equal(t, 5, problem.Line)
	assert.Equal(t, "tenantOptions[0].bogus", problem.Path, "the path is looked up in the included file")

	// A missing include is a load error of the including file
	missing := writeManifestFile(t, dir, "missing.yaml", `include:
  - path: other.yaml
`)
	result, err, _ = validateJSON(t, missing)
	require.ErrorIs(t, err, errExitFailures)
	require.Len(t, result.Errors, 1)
	assert.Equal(t, problemLoad, result.Errors[0].Code)
	assert.Equal(t, "missing.yaml", result.Errors[0].File)
}

func TestValidateJSONMergedProblems(t *testing.T) {
	dir := t.TempDir()
	// A named source is checked in the merged manifest only, since it may
	// be declared in another file
	const unknownSource = `software:
  - source:
      http:
        from: nope
        path: agent.deb
`
	writeManifestFile(t, dir, "a.yaml", unknownSource)
	manifest := writeManifestFile(t, dir, "tenant.yaml", `include:
  - a.yaml
`)
	result, err, _ := validateJSON(t, manifest)
	require.ErrorIs(t, err, errExitFailures)
	require.Len(t, result.Errors, 1)
	problem := result.Errors[0]
	assert.Equal(t, problemInvalid, problem.Code)
	assert.Empty(t, problem.File, "merged problems of several files name no file")
	assert.Equal(t, "software[0]", problem.Path)
	assert.Equal(t, "software", problem.Section)
	assert.Equal(t, []string{"a.yaml"}, result.Includes)

	single := writeManifestFile(t, dir, "single.yaml", unknownSource)
	result, err, _ = validateJSON(t, single)
	require.ErrorIs(t, err, errExitFailures)
	require.Len(t, result.Errors, 1)
	assert.Equal(t, "single.yaml", result.Errors[0].File, "a single file without includes is named")

	// Two manifests on the command line: no file either
	other := writeManifestFile(t, dir, "other.yaml", "tenantOptions: []\n")
	result, err, _ = validateJSON(t, other, single)
	require.ErrorIs(t, err, errExitFailures)
	require.Len(t, result.Errors, 1)
	assert.Empty(t, result.Errors[0].File)
}

func TestValidateJSONWarnings(t *testing.T) {
	manifest := writeManifestFile(t, t.TempDir(), "tenant.yaml", `applications:
  - name: cockpit
    extensions:
      - my-widget
`)
	result, err, _ := validateJSON(t, manifest)
	require.NoError(t, err)
	assert.True(t, result.Valid)
	require.Len(t, result.Warnings, 1)
	warning := result.Warnings[0]
	assert.Equal(t, problemWarning, warning.Code)
	assert.Equal(t, "applications[0].extensions[0]", warning.Path)
	assert.Equal(t, "applications", warning.Section)
	assert.Contains(t, warning.Message, `"my-widget" is not uploaded by the extensions section`)
	assert.Equal(t, "tenant.yaml", warning.File)
}

func TestValidateJSONMissingFile(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing.yaml")
	result, err, stderr := validateJSON(t, missing)
	require.ErrorIs(t, err, errExitFailures)
	assert.NotContains(t, stderr, "Error:")
	assert.False(t, result.Valid)
	require.Len(t, result.Errors, 1)
	assert.Equal(t, problemLoad, result.Errors[0].Code)
	assert.Contains(t, result.Errors[0].Message, "no such file")
	assert.Equal(t, []string{missing}, result.Manifests)
}

func TestValidateJSONStdin(t *testing.T) {
	withStdin(t, "software:\n  - sourcee:\n      path: ./x\n")
	result, err, _ := validateJSON(t, "-")
	require.ErrorIs(t, err, errExitFailures)
	require.Len(t, result.Errors, 1)
	assert.Equal(t, "software[0].sourcee", result.Errors[0].Path, "the path is looked up in the text read from stdin")
	assert.Equal(t, stdinManifestName, result.Errors[0].File)
	assert.Equal(t, []string{stdinManifestName}, result.Manifests)
}

func TestValidateJSONNoSecretLeak(t *testing.T) {
	t.Setenv("TS_VALIDATE_SECRET", "Validate-Secret-Value-7")
	manifest := writeManifestFile(t, t.TempDir(), "tenant.yaml", `tenantOptions:
  - category: a
    key: b
    valuee: ${TS_VALIDATE_SECRET}
software:
  - name: agent
    version:
      nested: ${TS_VALIDATE_SECRET}
  - name: agent
    version: "1"
    namePrefix: [${TS_VALIDATE_SECRET}]
`)
	var runErr error
	stdout, stderr := captureStdio(t, func() {
		runErr = runRoot(t, "validate", manifest, "-o", "json")
	})
	require.ErrorIs(t, runErr, errExitFailures)
	assert.Contains(t, stdout, "unknown_field")
	assert.NotContains(t, stdout, "Validate-Secret-Value-7")
	assert.NotContains(t, stderr, "Validate-Secret-Value-7")
}

func TestValidateJSONCheckSources(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "present.deb"), []byte("x"), 0o644))
	manifest := writeManifestFile(t, dir, "tenant.yaml", `software:
  - source:
      path: ./present.deb
  - source:
      path: ./missing.deb
`)
	result, err, _ := validateJSON(t, manifest, "--check-sources")
	require.ErrorIs(t, err, errExitFailures)
	assert.False(t, result.Valid)
	require.Len(t, result.Sources, 2)
	assert.Equal(t, sourceCheck{Path: "software[0]", OK: true, Files: 1}, result.Sources[0])
	assert.Equal(t, "software[1]", result.Sources[1].Path)
	assert.False(t, result.Sources[1].OK)
	assert.NotEmpty(t, result.Sources[1].Error)

	require.Len(t, result.Errors, 1)
	assert.Equal(t, problemSource, result.Errors[0].Code)
	assert.Equal(t, "software[1]", result.Errors[0].Path)
	assert.Equal(t, "software", result.Errors[0].Section)
}

func TestValidateTextUnchanged(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "present.deb"), []byte("x"), 0o644))
	writeManifestFile(t, dir, "base.yaml", `tenantOptions:
  - category: a
    key: b
    value: c
`)
	manifest := writeManifestFile(t, dir, "tenant.yaml", `include:
  - base.yaml
software:
  - source:
      path: ./present.deb
  - source:
      path: ./missing.deb
applications:
  - name: cockpit
    extensions:
      - my-widget
`)
	var runErr error
	stdout, _ := captureStdio(t, func() {
		runErr = runRoot(t, "validate", manifest, "--check-sources")
	})
	require.EqualError(t, runErr, "1 source(s) failed to resolve")

	lines := strings.Split(stdout, "\n")
	require.GreaterOrEqual(t, len(lines), 30)
	assert.Equal(t, "✓ "+manifest+" is valid", lines[0])
	assert.Equal(t, "  includes base.yaml", lines[1])
	assert.Equal(t, "", lines[2])
	assert.Equal(t, "  tenantOptions:              1 item(s)", lines[3])
	assert.Equal(t, "  alarmMapping:               0 item(s)", lines[4])
	assert.Equal(t, "  deploymentManager:          0 item(s)", lines[27])
	assert.Equal(t, "", lines[28])
	assert.Equal(t, "Checking sources...", lines[29])
	assert.Equal(t, "  ✓ software[0]: 1 file(s)", lines[30])
	assert.True(t, strings.HasPrefix(lines[31], "  ✗ software[1]: "), lines[31])
	assert.Equal(t, "", lines[32])
	assert.True(t, strings.HasPrefix(lines[33], `  ⚠ applications[0].extensions[0]: "my-widget" is not uploaded`), lines[33])
	assert.Contains(t, stdout, "  software:                   2 item(s)\n")
	assert.NotContains(t, stdout, "All sources resolved")

	// Without --check-sources: the counts and the warnings
	stdout, _ = captureStdio(t, func() {
		runErr = runRoot(t, "validate", filepath.Join(dir, "base.yaml"))
	})
	require.NoError(t, runErr)
	assert.True(t, strings.HasPrefix(stdout, "✓ "+filepath.Join(dir, "base.yaml")+" is valid\n\n  tenantOptions:              1 item(s)\n"), stdout)
	assert.NotContains(t, stdout, "Checking sources")

	// An invalid manifest returns the error as before (printed by main)
	bad := writeManifestFile(t, dir, "bad.yaml", "software:\n  - sourcee: x\n")
	stdout, _ = captureStdio(t, func() {
		runErr = runRoot(t, "validate", bad)
	})
	assert.Empty(t, stdout)
	assert.EqualError(t, runErr, "failed to parse manifest: yaml: unmarshal errors:\n  line 2: field sourcee not found in type main.SoftwareSpec")
}

func TestValidateBadOutput(t *testing.T) {
	manifest := writeManifestFile(t, t.TempDir(), "tenant.yaml", "tenantOptions: []\n")
	var runErr error
	stdout, _ := captureStdio(t, func() {
		runErr = runRoot(t, "validate", manifest, "-o", "yaml")
	})
	require.EqualError(t, runErr, `invalid --output "yaml": use text or json`)
	assert.NotErrorIs(t, runErr, errExitFailures, "printed as a plain error by main")
	assert.Empty(t, stdout, "no JSON")
}
