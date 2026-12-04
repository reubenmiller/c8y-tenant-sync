package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const reportManifest = `tenantOptions:
  - category: configuration
    key: my.setting
    value: "on"
retentionRules:
  - dataType: MEASUREMENT
    maximumAge: 365
`

// runForReport runs the manifest in dry-run mode and returns the run error
func runForReport(t *testing.T, manifest string, args ...string) (error, string) {
	t.Helper()
	t.Setenv("C8Y_SETTINGS_DEFAULTS_DRY", "true")
	t.Setenv(EnvGitHubStepSummary, "")
	var runErr error
	stdout, _ := captureStdio(t, func() {
		runErr = runRoot(t, append([]string{"run", manifest}, args...)...)
	})
	return runErr, stdout
}

func readReport(t *testing.T, path string) RunReport {
	t.Helper()
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	var report RunReport
	require.NoError(t, json.Unmarshal(raw, &report), string(raw))
	return report
}

func readText(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	return string(raw)
}

func TestParseReportOutputs(t *testing.T) {
	outputs, err := parseReportOutputs([]string{"a.json", "b.md", "c.MARKDOWN", ReportGitHub}, "")
	require.NoError(t, err)
	assert.Equal(t, []reportOutput{
		{Path: "a.json", Format: ReportFormatJSON},
		{Path: "b.md", Format: ReportFormatMarkdown},
		{Path: "c.MARKDOWN", Format: ReportFormatMarkdown},
		{Path: ReportGitHub, Format: ReportFormatMarkdown, Append: true},
	}, outputs)

	// The format flag overrides the extension
	outputs, err = parseReportOutputs([]string{"report.txt", "a.md"}, "JSON")
	require.NoError(t, err)
	assert.Equal(t, ReportFormatJSON, outputs[0].Format)
	assert.Equal(t, ReportFormatJSON, outputs[1].Format)

	_, err = parseReportOutputs([]string{"report.txt"}, "")
	assert.ErrorContains(t, err, `cannot tell the format of report "report.txt"`)
	_, err = parseReportOutputs([]string{"a.json"}, "xml")
	assert.ErrorContains(t, err, `invalid --report-format "xml"`)
	_, err = parseReportOutputs([]string{ReportGitHub}, "json")
	assert.ErrorContains(t, err, "writes Markdown")
}

func TestRunReportJSONAndMarkdownInDryRun(t *testing.T) {
	dir := t.TempDir()
	manifest := filepath.Join(dir, "tenant.yaml")
	require.NoError(t, os.WriteFile(manifest, []byte(reportManifest), 0o644))
	jsonPath := filepath.Join(dir, "reports", "run.json")
	mdPath := filepath.Join(dir, "reports", "run.md")

	runErr, stdout := runForReport(t, manifest, "--report", jsonPath, "--report", mdPath)
	require.NoError(t, runErr, stdout)

	report := readReport(t, jsonPath)
	assert.Equal(t, version, report.ToolVersion)
	assert.Equal(t, manifest, report.Manifest)
	assert.True(t, report.DryRun)
	assert.False(t, report.StartTime.IsZero())
	assert.GreaterOrEqual(t, report.DurationSeconds, 0.0)
	assert.Empty(t, report.Error)
	assert.Equal(t, ReportSummary{
		Status:  ReportStatusSuccess,
		Total:   2,
		Changes: 2,
		Counts:  map[Action]int{ActionPlanned: 2},
	}, report.Summary)
	require.Len(t, report.Results, 2)
	assert.Equal(t, ReportResult{
		Section: SectionTenantOptions,
		Item:    "configuration/my.setting",
		Action:  ActionPlanned,
		Detail:  "set value",
	}, report.Results[0])
	assert.Equal(t, SectionRetentionRules, report.Results[1].Section)
	assert.Empty(t, report.Results[1].Tenant, "no tenant label for a single-tenant run")

	md := readText(t, mdPath)
	assert.Contains(t, md, "## Tenant sync report: success")
	assert.Contains(t, md, "| Mode | dry-run |")
	assert.Contains(t, md, "| planned | 2 |")
	assert.Contains(t, md, "| **total** | **2** |")
	assert.Contains(t, md, "| tenantOptions | configuration/my.setting | planned | set value |")
	assert.Contains(t, md, "| retentionRules | MEASUREMENT/\\*/\\*/\\* | planned | ensure maximumAge=365 |", "emphasis characters are escaped")
	assert.NotContains(t, md, "### Tenant", "no tenant headings for a single tenant")
}

func TestRunReportGroupsByTenant(t *testing.T) {
	dir := t.TempDir()
	manifest := filepath.Join(dir, "tenant.yaml")
	require.NoError(t, os.WriteFile(manifest, []byte(reportManifest), 0o644))
	jsonPath := filepath.Join(dir, "run.json")
	mdPath := filepath.Join(dir, "run.md")

	runErr, stdout := runForReport(t, manifest, "--target", "t100,t200", "--report", jsonPath, "--report", mdPath)
	require.NoError(t, runErr, stdout)

	report := readReport(t, jsonPath)
	require.Len(t, report.Results, 4)
	tenants := []string{}
	for _, result := range report.Results {
		tenants = append(tenants, result.Tenant)
		assert.False(t, strings.Contains(result.Item, ": "), "the tenant is not folded into the item: %q", result.Item)
	}
	assert.Equal(t, []string{"t100", "t100", "t200", "t200"}, tenants)
	assert.Contains(t, stdout, "[tenantOptions] t100: configuration/my.setting", "the console output keeps the label")

	md := readText(t, mdPath)
	first := strings.Index(md, "### Tenant `t100`")
	second := strings.Index(md, "### Tenant `t200`")
	require.GreaterOrEqual(t, first, 0, md)
	require.Greater(t, second, first, md)
	assert.Equal(t, 2, strings.Count(md[first:second], "| planned |"))
}

func TestReportMarkdownCollapsesUnchangedItems(t *testing.T) {
	results := []ChangeResult{
		{Section: SectionUsers, Item: "a@example.invalid", Action: ActionUnchanged},
		{Section: SectionUsers, Item: "b@example.invalid", Action: ActionCreated, Detail: "in groups: a|b"},
		{Section: SectionUsers, Item: "c@example.invalid", Action: ActionFailed, Detail: "create", Err: errors.New("line 1\nline 2")},
	}
	md := BuildRunReport(results, nil, "tenant.yaml", "https://example.invalid", time.Now(), time.Second, false, nil).Markdown()

	assert.Contains(t, md, "## Tenant sync report: failed")
	assert.Contains(t, md, "| Mode | apply |")
	assert.Contains(t, md, "| users | b@example.invalid | created | in groups: a\\|b |")
	assert.Contains(t, md, "| users | c@example.invalid | failed | create: line 1<br>line 2 |")
	details := strings.Index(md, "<details>")
	require.GreaterOrEqual(t, details, 0)
	assert.Contains(t, md, "<summary>1 unchanged item(s)</summary>")
	assert.Greater(t, strings.Index(md, "a@example.invalid"), details, "unchanged items are inside the details block")
	assert.Less(t, strings.Index(md, "b@example.invalid"), details)
}

func TestReportRedactsSecrets(t *testing.T) {
	redactor := &Redactor{}
	redactor.Add("Top-Secret-Value-1")
	results := []ChangeResult{{
		Section: SectionTenantOptions,
		Item:    "integration/api.secret",
		Action:  ActionFailed,
		Detail:  "value Top-Secret-Value-1",
		Err:     errors.New("rejected Top-Secret-Value-1"),
	}}
	report := BuildRunReport(results, redactor, "tenant.yaml", "", time.Now(), 0, false, errors.New("aborted with Top-Secret-Value-1"))

	raw, err := report.JSON()
	require.NoError(t, err)
	// Markdown escapes the mask as \*\*\*
	for content, mask := range map[string]string{string(raw): "***", report.Markdown(): `\*\*\*`} {
		assert.NotContains(t, content, "Top-Secret-Value-1")
		assert.Contains(t, content, "rejected "+mask)
		assert.Contains(t, content, "value "+mask)
		assert.Contains(t, content, "aborted with "+mask)
	}
}

func TestRunReportWrittenOnFailureWithoutSecrets(t *testing.T) {
	f := newFakeC8y(t)
	f.JSON("GET /tenant/currentTenant", http.StatusOK, map[string]any{"name": "t123"})
	f.JSON("POST /tenant/options", http.StatusUnprocessableEntity, map[string]any{
		"error":   "options/validationError",
		"message": "value Env-Secret-Value-42 is not allowed",
	})
	setupRunAgainst(t, f)
	t.Setenv("TS_REPORT_SECRET", "Env-Secret-Value-42")

	dir := t.TempDir()
	manifest := filepath.Join(dir, "tenant.yaml")
	require.NoError(t, os.WriteFile(manifest, []byte(`tenantOptions:
  - category: integration
    key: api.secret
    valueFrom:
      env: TS_REPORT_SECRET
`), 0o644))
	jsonPath := filepath.Join(dir, "run.json")
	mdPath := filepath.Join(dir, "run.md")

	var runErr error
	stdout, _ := captureStdio(t, func() {
		runErr = runRoot(t, "run", manifest, "--report", jsonPath, "--report", mdPath)
	})
	require.ErrorIs(t, runErr, errExitFailures, stdout)

	report := readReport(t, jsonPath)
	assert.Equal(t, ReportStatusFailed, report.Summary.Status)
	assert.False(t, report.DryRun)
	assert.Equal(t, f.server.URL, report.Host)
	require.Len(t, report.Results, 1)
	assert.Equal(t, ActionFailed, report.Results[0].Action)
	assert.Contains(t, report.Results[0].Error, "***", "the error reaches the report, masked")

	for _, path := range []string{jsonPath, mdPath} {
		assert.NotContains(t, readText(t, path), "Env-Secret-Value-42", path)
	}
	assert.Contains(t, readText(t, mdPath), "## Tenant sync report: failed")
}

func TestRunReportFormatOverride(t *testing.T) {
	dir := t.TempDir()
	manifest := filepath.Join(dir, "tenant.yaml")
	require.NoError(t, os.WriteFile(manifest, []byte(reportManifest), 0o644))
	path := filepath.Join(dir, "report.txt")

	runErr, stdout := runForReport(t, manifest, "--report", path, "--report-format", "json")
	require.NoError(t, runErr, stdout)
	assert.Equal(t, 2, readReport(t, path).Summary.Total)

	runErr, stdout = runForReport(t, manifest, "--report", path, "--report-format", "markdown")
	require.NoError(t, runErr, stdout)
	assert.True(t, strings.HasPrefix(readText(t, path), "## Tenant sync report"), "the file is replaced")
}

func TestRunReportBadFormat(t *testing.T) {
	dir := t.TempDir()
	manifest := filepath.Join(dir, "tenant.yaml")
	require.NoError(t, os.WriteFile(manifest, []byte(reportManifest), 0o644))

	runErr, _ := runForReport(t, manifest, "--report", filepath.Join(dir, "a.json"), "--report-format", "xml")
	assert.ErrorContains(t, runErr, `invalid --report-format "xml"`)
	runErr, _ = runForReport(t, manifest, "--report", filepath.Join(dir, "a.txt"))
	assert.ErrorContains(t, runErr, "cannot tell the format")
	assert.NoFileExists(t, filepath.Join(dir, "a.json"))
}

func TestRunReportGitHubStepSummary(t *testing.T) {
	dir := t.TempDir()
	manifest := filepath.Join(dir, "tenant.yaml")
	require.NoError(t, os.WriteFile(manifest, []byte(reportManifest), 0o644))
	summary := filepath.Join(dir, "step-summary.md")
	require.NoError(t, os.WriteFile(summary, []byte("# Earlier step\n\n"), 0o644))

	t.Setenv("C8Y_SETTINGS_DEFAULTS_DRY", "true")
	t.Setenv(EnvGitHubStepSummary, summary)
	var runErr error
	stdout, _ := captureStdio(t, func() {
		runErr = runRoot(t, "run", manifest, "--report", ReportGitHub)
	})
	require.NoError(t, runErr, stdout)

	content := readText(t, summary)
	assert.True(t, strings.HasPrefix(content, "# Earlier step\n\n## Tenant sync report: success"), "appended: %s", content)

	// Without GITHUB_STEP_SUMMARY the report is skipped
	runErr, stdout = runForReport(t, manifest, "--report", ReportGitHub)
	assert.NoError(t, runErr, stdout)
}

func TestRunReportWriteErrorDoesNotHideFailure(t *testing.T) {
	dir := t.TempDir()
	manifest := filepath.Join(dir, "tenant.yaml")
	require.NoError(t, os.WriteFile(manifest, []byte(reportManifest), 0o644))
	blocker := filepath.Join(dir, "file")
	require.NoError(t, os.WriteFile(blocker, nil, 0o644))
	badPath := filepath.Join(blocker, "run.json") // parent is a file

	// A successful sync reports the write error
	runErr, _ := runForReport(t, manifest, "--report", badPath)
	assert.ErrorContains(t, runErr, "failed to write report")

	// A failed sync keeps its own error
	f := newFakeC8y(t)
	f.JSON("POST /tenant/options", http.StatusUnprocessableEntity, map[string]any{"error": "x/y", "message": "rejected"})
	setupRunAgainst(t, f)
	t.Setenv(EnvGitHubStepSummary, "")
	var failErr error
	captureStdio(t, func() {
		failErr = runRoot(t, "run", manifest, "--only", SectionTenantOptions, "--report", badPath)
	})
	assert.ErrorIs(t, failErr, errExitFailures)
}

func TestRunReportWrittenWhenAborted(t *testing.T) {
	f := newFakeC8y(t)
	setupRunAgainst(t, f)
	t.Setenv(EnvGitHubStepSummary, "")

	dir := t.TempDir()
	manifest := filepath.Join(dir, "tenant.yaml")
	require.NoError(t, os.WriteFile(manifest, []byte(`hooks:
  pre:
    - name: precheck
      run: exit 3
`+reportManifest), 0o644))
	jsonPath := filepath.Join(dir, "run.json")

	var runErr error
	stdout, _ := captureStdio(t, func() {
		runErr = runRoot(t, "run", manifest, "--report", jsonPath)
	})
	require.Error(t, runErr, stdout)

	report := readReport(t, jsonPath)
	assert.Equal(t, ReportStatusFailed, report.Summary.Status)
	assert.NotEmpty(t, report.Error)
	assert.Equal(t, 1, report.Summary.Counts[ActionFailed], "the failed hook is recorded")
}

func TestRunFailOnChange(t *testing.T) {
	dir := t.TempDir()
	manifest := filepath.Join(dir, "tenant.yaml")
	require.NoError(t, os.WriteFile(manifest, []byte(reportManifest), 0o644))
	jsonPath := filepath.Join(dir, "run.json")

	runErr, _ := runForReport(t, manifest, "--fail-on-change", "--report", jsonPath)
	require.ErrorIs(t, runErr, errChangesDetected)
	assert.ErrorContains(t, runErr, "changes detected: 2 item(s) created, updated or planned")
	assert.Equal(t, exitChanges, exitCode(runErr), "changes exit 2")
	assert.Equal(t, 2, readReport(t, jsonPath).Summary.Changes, "the report is written too")

	// No changes: success
	empty := filepath.Join(dir, "empty.yaml")
	require.NoError(t, os.WriteFile(empty, []byte("tenantOptions: []\n"), 0o644))
	runErr, _ = runForReport(t, empty, "--fail-on-change")
	assert.NoError(t, runErr)

	// Unchanged items do not count
	f := newFakeC8y(t)
	f.JSON("GET /tenant/options/configuration/my.setting", http.StatusOK, map[string]any{"category": "configuration", "key": "my.setting", "value": "on"})
	setupRunAgainst(t, f)
	var applyErr error
	captureStdio(t, func() {
		applyErr = runRoot(t, "run", manifest, "--only", SectionTenantOptions, "--fail-on-change")
	})
	assert.NoError(t, applyErr)
	assert.Equal(t, exitOK, exitCode(applyErr))

	// A failed item and a change: errors win (exit 1)
	f = newFakeC8y(t)
	f.JSON("POST /tenant/options", http.StatusUnprocessableEntity, map[string]any{"error": "x/y", "message": "rejected"})
	f.JSON("GET /tenant/currentTenant", http.StatusOK, map[string]any{"name": "t123"})
	setupRunAgainst(t, f)
	twoOptions := filepath.Join(dir, "two.yaml")
	require.NoError(t, os.WriteFile(twoOptions, []byte(`tenantOptions:
  - category: configuration
    key: my.setting
    value: "on"
retentionRules:
  - dataType: MEASUREMENT
    maximumAge: 365
`), 0o644))
	f.JSON("GET /retention/retentions", http.StatusOK, map[string]any{"retentionRules": []any{}})
	f.JSON("POST /retention/retentions", http.StatusCreated, map[string]any{"id": "1", "dataType": "MEASUREMENT", "maximumAge": 365})
	captureStdio(t, func() {
		applyErr = runRoot(t, "run", twoOptions, "--fail-on-change", "--report", jsonPath)
	})
	require.ErrorIs(t, applyErr, errExitFailures)
	mixed := readReport(t, jsonPath)
	assert.Positive(t, mixed.Summary.Changes, "an item changed")
	assert.Equal(t, 1, mixed.Summary.Counts[ActionFailed], "an item failed")
	assert.Equal(t, exitError, exitCode(applyErr), "a failed item exits 1 also when items changed")
}

// inGitHubActions simulates a GitHub Actions runner with an existing step
// summary and returns its path
func inGitHubActions(t *testing.T) string {
	t.Helper()
	summary := filepath.Join(t.TempDir(), "step-summary.md")
	require.NoError(t, os.WriteFile(summary, []byte("# Earlier step\n\n"), 0o644))
	t.Setenv("C8Y_SETTINGS_DEFAULTS_DRY", "true")
	t.Setenv(EnvGitHubActions, "true")
	t.Setenv(EnvGitHubStepSummary, summary)
	return summary
}

func runCaptured(t *testing.T, args ...string) (error, string, string) {
	t.Helper()
	var runErr error
	stdout, stderr := captureStdio(t, func() {
		runErr = runRoot(t, args...)
	})
	return runErr, stdout, stderr
}

func TestRunGitHubSummaryAutomatic(t *testing.T) {
	summary := inGitHubActions(t)
	manifest := writeManifest(t, reportManifest)

	runErr, stdout, _ := runCaptured(t, "run", manifest)
	require.NoError(t, runErr, stdout)
	content := readText(t, summary)
	assert.True(t, strings.HasPrefix(content, "# Earlier step\n\n## Tenant sync report: success"), "appended: %s", content)
	assert.Equal(t, 1, strings.Count(content, "## Tenant sync report"))
}

func TestRunGitHubSummaryOptOut(t *testing.T) {
	summary := inGitHubActions(t)
	manifest := writeManifest(t, reportManifest)

	runErr, stdout, _ := runCaptured(t, "run", manifest, "--github-summary=false")
	require.NoError(t, runErr, stdout)
	assert.Equal(t, "# Earlier step\n\n", readText(t, summary))

	// An explicit --report github still writes it
	runErr, stdout, _ = runCaptured(t, "run", manifest, "--github-summary=false", "--report", ReportGitHub)
	require.NoError(t, runErr, stdout)
	assert.Equal(t, 1, strings.Count(readText(t, summary), "## Tenant sync report"))
}

func TestRunGitHubSummaryNotInActions(t *testing.T) {
	summary := inGitHubActions(t)
	t.Setenv(EnvGitHubActions, "")
	manifest := writeManifest(t, reportManifest)

	runErr, stdout, _ := runCaptured(t, "run", manifest)
	require.NoError(t, runErr, stdout)
	assert.Equal(t, "# Earlier step\n\n", readText(t, summary), "nothing is written outside GitHub Actions")
}

func TestRunGitHubSummaryWrittenOnce(t *testing.T) {
	summary := inGitHubActions(t)
	manifest := writeManifest(t, reportManifest)

	runErr, stdout, _ := runCaptured(t, "run", manifest, "--report", ReportGitHub)
	require.NoError(t, runErr, stdout)
	assert.Equal(t, 1, strings.Count(readText(t, summary), "## Tenant sync report"))

	// Also when the summary file is given as a --report path
	runErr, stdout, _ = runCaptured(t, "run", manifest, "--report-format", "markdown", "--report", summary)
	require.NoError(t, runErr, stdout)
	assert.Equal(t, 1, strings.Count(readText(t, summary), "## Tenant sync report"))
}

func TestRunGitHubSummaryWriteFailureIsAWarning(t *testing.T) {
	inGitHubActions(t)
	blocker := filepath.Join(t.TempDir(), "file")
	require.NoError(t, os.WriteFile(blocker, nil, 0o644))
	t.Setenv(EnvGitHubStepSummary, filepath.Join(blocker, "summary.md")) // parent is a file
	manifest := writeManifest(t, reportManifest)

	runErr, stdout, stderr := runCaptured(t, "run", manifest)
	assert.NoError(t, runErr, stdout)
	assert.Contains(t, stderr, "failed to write report")
	assert.Contains(t, stderr, "GitHub step summary, ignored")

	// An explicit request fails the run
	runErr, _, _ = runCaptured(t, "run", manifest, "--report", ReportGitHub)
	assert.ErrorContains(t, runErr, "failed to write report")
}

func TestRunGitHubSummaryOnFailure(t *testing.T) {
	f := newFakeC8y(t)
	f.JSON("POST /tenant/options", http.StatusUnprocessableEntity, map[string]any{"error": "x/y", "message": "rejected"})
	setupRunAgainst(t, f)
	summary := filepath.Join(t.TempDir(), "summary.md")
	t.Setenv(EnvGitHubActions, "true")
	t.Setenv(EnvGitHubStepSummary, summary)
	manifest := writeManifest(t, reportManifest)

	runErr, _, _ := runCaptured(t, "run", manifest, "--only", SectionTenantOptions)
	assert.ErrorIs(t, runErr, errExitFailures)
	assert.Contains(t, readText(t, summary), "## Tenant sync report: failed")
}

// TestReportFailureCategories keeps the README section "Moving from the
// microservice-deployer" honest: pipelines tell download failures from
// subscription failures by the section and detail of a failed item, and an
// aborted run (such as a failed tenant lookup) by the top-level error
func TestReportFailureCategories(t *testing.T) {
	f := fakeApplicationTenant(t, builtinApps())
	f.JSON("POST /tenant/tenants/t123/applications", http.StatusInternalServerError, map[string]any{
		"error": "general/internalError", "message": "subscription failed",
	})
	s := newFakeSyncer(t, f)
	missing := filepath.Join(t.TempDir(), "missing", "my-service.zip")

	require.NoError(t, s.SyncMicroservices(context.Background(), []MicroserviceSpec{
		{Name: "own-service"},
		{Name: "my-service", Source: &Source{Path: missing}},
	}))

	runErr := errors.New("targets did not match any tenant")
	raw, err := json.Marshal(BuildRunReport(s.Results, nil, "tenant.yaml", "", time.Now(), time.Second, false, runErr))
	require.NoError(t, err)
	var report RunReport
	require.NoError(t, json.Unmarshal(raw, &report))

	assert.Equal(t, ReportStatusFailed, report.Summary.Status)
	assert.Equal(t, "targets did not match any tenant", report.Error)

	failed := map[string]ReportResult{}
	for _, result := range report.Results {
		if result.Action == ActionFailed {
			failed[result.Item] = result
		}
	}
	require.Len(t, failed, 2)

	download := failed["my-service"]
	assert.Equal(t, SectionMicroservices, download.Section)
	assert.Equal(t, "resolve source", download.Detail, "download failures")
	assert.Contains(t, download.Error, missing, "the error names the source")

	subscription := failed["own-service"]
	assert.Equal(t, SectionMicroservices, subscription.Section)
	assert.Equal(t, "subscribe", subscription.Detail, "subscription failures")
	assert.NotEmpty(t, subscription.Error)
}

// noSession clears the session variables, so a dry run never reads a
// tenant
func noSession(t *testing.T) {
	t.Helper()
	for _, key := range []string{"C8Y_HOST", "C8Y_BASEURL", "C8Y_URL", "C8Y_TOKEN", "C8Y_SESSION", "C8Y_USER", "C8Y_USERNAME", "C8Y_PASSWORD", "C8Y_TENANT"} {
		t.Setenv(key, "")
	}
}

// decodeSingleReport parses stdout as exactly one JSON report
func decodeSingleReport(t *testing.T, stdout string) RunReport {
	t.Helper()
	var report RunReport
	decoder := json.NewDecoder(strings.NewReader(stdout))
	require.NoError(t, decoder.Decode(&report), "stdout: %s", stdout)
	assert.False(t, decoder.More(), "stdout holds only the report: %s", stdout)
	return report
}

func TestParseReportOutputsStdout(t *testing.T) {
	outputs, err := parseReportOutputs([]string{"-", "run.md"}, "")
	require.NoError(t, err)
	assert.Equal(t, []reportOutput{
		{Path: ReportStdout, Format: ReportFormatJSON, Stdout: true},
		{Path: "run.md", Format: ReportFormatMarkdown},
	}, outputs)

	outputs, err = parseReportOutputs([]string{"-"}, "markdown")
	require.NoError(t, err)
	assert.Equal(t, ReportFormatMarkdown, outputs[0].Format)

	_, err = parseReportOutputs([]string{"-", " - "}, "")
	assert.EqualError(t, err, "--report - can only be given once")
}

func TestRunReportStdout(t *testing.T) {
	noSession(t)
	dir := t.TempDir()
	manifest := filepath.Join(dir, "tenant.yaml")
	require.NoError(t, os.WriteFile(manifest, []byte(reportManifest), 0o644))
	t.Setenv("C8Y_SETTINGS_DEFAULTS_DRY", "true")

	runErr, stdout, stderr := runCaptured(t, "run", manifest, "--report", "-")
	require.NoError(t, runErr, stderr)
	report := decodeSingleReport(t, stdout)
	assert.Equal(t, ReportFormatVersion, report.FormatVersion)
	assert.Equal(t, 1, report.FormatVersion)
	assert.True(t, report.DryRun)
	assert.Equal(t, ReportStatusSuccess, report.Summary.Status)
	assert.Equal(t, 2, report.Summary.Changes)
	assert.Contains(t, stderr, "Tenant Sync for Cumulocity", "the banner goes to stderr")
	assert.Contains(t, stderr, "Dry run complete", "the summary goes to stderr")
	assert.Contains(t, string(must(json.Marshal(report))), `"formatVersion":1`)

	// Markdown
	runErr, stdout, _ = runCaptured(t, "run", manifest, "--report", "-", "--report-format", "markdown")
	require.NoError(t, runErr)
	assert.True(t, strings.HasPrefix(stdout, "## Tenant sync report: success"), stdout)

	// Together with a file: the same report
	jsonPath := filepath.Join(dir, "run.json")
	runErr, stdout, _ = runCaptured(t, "run", manifest, "--report", "-", "--report", jsonPath)
	require.NoError(t, runErr)
	assert.Equal(t, readText(t, jsonPath), stdout)

	// Only one -
	runErr, stdout, _ = runCaptured(t, "run", manifest, "--report", "-", "--report", "-")
	assert.EqualError(t, runErr, "--report - can only be given once")
	report = decodeSingleReport(t, stdout)
	assert.Equal(t, ReportStatusFailed, report.Summary.Status, "the flag error is reported on stdout too")
}

// must returns the value and fails on an error
func must[T any](value T, err error) T {
	if err != nil {
		panic(err)
	}
	return value
}

func TestRunReportStdoutEarlyFailure(t *testing.T) {
	noSession(t)
	t.Setenv(EnvGitHubStepSummary, "")
	dir := t.TempDir()

	// An invalid manifest
	invalid := filepath.Join(dir, "invalid.yaml")
	require.NoError(t, os.WriteFile(invalid, []byte("retentionRules:\n  - dataType: ALARM\n    maximumAge: 0\n"), 0o644))
	runErr, stdout, _ := runCaptured(t, "run", invalid, "--dry", "--report", "-")
	require.Error(t, runErr)
	assert.Equal(t, exitError, exitCode(runErr))
	report := decodeSingleReport(t, stdout)
	assert.Equal(t, 1, report.FormatVersion)
	assert.Equal(t, ReportStatusFailed, report.Summary.Status)
	assert.Contains(t, report.Error, "maximumAge must be at least 1 (days)")
	assert.Equal(t, "invalid.yaml", filepath.Base(report.Manifest))
	assert.True(t, report.DryRun)
	assert.NotNil(t, report.Results)
	assert.Empty(t, report.Results)
	assert.Contains(t, stdout, `"results": []`)

	// A missing session
	manifest := filepath.Join(dir, "tenant.yaml")
	require.NoError(t, os.WriteFile(manifest, []byte(reportManifest), 0o644))
	runErr, stdout, _ = runCaptured(t, "run", manifest, "--force", "--report", "-")
	require.ErrorContains(t, runErr, "no active session")
	report = decodeSingleReport(t, stdout)
	assert.Equal(t, ReportStatusFailed, report.Summary.Status)
	assert.Contains(t, report.Error, "no active session")
	assert.False(t, report.DryRun)

	// A file report in the same case is not written (unchanged)
	jsonPath := filepath.Join(dir, "run.json")
	runErr, stdout, _ = runCaptured(t, "run", invalid, "--dry", "--report", jsonPath)
	require.Error(t, runErr)
	assert.NoFileExists(t, jsonPath)
	assert.NotContains(t, stdout, "formatVersion")
}

func TestRunReportStdoutRestoresStdout(t *testing.T) {
	f := fakeUsers(t)
	f.JSON("GET /tenant/currentTenant", http.StatusOK, map[string]any{"name": "t123"})
	setupRunAgainst(t, f)
	t.Setenv(EnvGitHubStepSummary, "")

	dir := t.TempDir()
	manifest := filepath.Join(dir, "tenant.yaml")
	require.NoError(t, os.WriteFile(manifest, []byte(generatedUserManifest), 0o644))

	var runErr error
	var before, after *os.File
	stdout, stderr := captureStdio(t, func() {
		before = os.Stdout
		runErr = runRoot(t, "run", manifest, "--force", "--report", "-")
		after = os.Stdout
	})
	require.NoError(t, runErr, stderr)
	assert.Same(t, before, after, "os.Stdout is restored")

	report := decodeSingleReport(t, stdout)
	assert.Equal(t, ReportStatusSuccess, report.Summary.Status)
	assert.Contains(t, stderr, "Generated 1 value(s)", "the secrets notice goes to stderr")
	value := readSecretsFile(t, filepath.Join(dir, "tenant.secrets.yaml"))["svc-dashboard-password"].Value
	require.NotEmpty(t, value)
	assert.NotContains(t, stdout, value)
	assert.NotContains(t, stderr, value)
}

func TestRunReportStdoutRedacts(t *testing.T) {
	f := newFakeC8y(t)
	f.JSON("GET /tenant/currentTenant", http.StatusOK, map[string]any{"name": "t123"})
	f.JSON("POST /tenant/options", http.StatusUnprocessableEntity, map[string]any{
		"error":   "options/validationError",
		"message": "value Env-Secret-Value-43 is not allowed",
	})
	setupRunAgainst(t, f)
	t.Setenv(EnvGitHubStepSummary, "")
	t.Setenv("TS_REPORT_SECRET", "Env-Secret-Value-43")

	dir := t.TempDir()
	manifest := filepath.Join(dir, "tenant.yaml")
	require.NoError(t, os.WriteFile(manifest, []byte(`tenantOptions:
  - category: integration
    key: api.secret
    valueFrom:
      env: TS_REPORT_SECRET
`), 0o644))

	runErr, stdout, stderr := runCaptured(t, "run", manifest, "--force", "--report", "-")
	require.ErrorIs(t, runErr, errExitFailures)
	report := decodeSingleReport(t, stdout)
	require.Len(t, report.Results, 1)
	assert.Contains(t, report.Results[0].Error, "***")
	assert.NotContains(t, stdout, "Env-Secret-Value-43")
	assert.NotContains(t, stderr, "Env-Secret-Value-43")

	// The error of an early failure is masked too
	runErr, stdout, _ = runCaptured(t, "run", manifest, "--force", "--only", "Env-Secret-Value-43", "--report", "-")
	require.Error(t, runErr)
	assert.NotContains(t, runErr.Error(), "Env-Secret-Value-43")
	report = decodeSingleReport(t, stdout)
	assert.Contains(t, report.Error, "unknown section")
	assert.Contains(t, report.Error, "***")
	assert.NotContains(t, stdout, "Env-Secret-Value-43")
}

func TestRunReportWriteFailsWithChanges(t *testing.T) {
	noSession(t)
	dir := t.TempDir()
	manifest := filepath.Join(dir, "tenant.yaml")
	require.NoError(t, os.WriteFile(manifest, []byte(reportManifest), 0o644))
	blocker := filepath.Join(dir, "file")
	require.NoError(t, os.WriteFile(blocker, nil, 0o644))

	runErr, _ := runForReport(t, manifest, "--fail-on-change", "--report", filepath.Join(blocker, "run.json"))
	require.ErrorContains(t, runErr, "failed to write report")
	assert.NotErrorIs(t, runErr, errChangesDetected)
	assert.Equal(t, exitError, exitCode(runErr), "a report which cannot be written exits 1, not 2")
}

func TestIsDeleteResult(t *testing.T) {
	// Every planned detail which deletes or removes something, as recorded
	// in the code today (grep -n 'ActionPlanned' sync_*.go alarm_mapping.go)
	deletes := []string{
		"delete if it exists",
		"delete the mappings of alarm types which are not listed (mode exact)",
		`delete (was severity MAJOR, description "old")`,
		"delete if it exists, after the users section",
		"delete after the users section",
		"delete if it exists and is empty, after the users section",
		"delete after the users section (fails if not empty)",
		"delete and create again: key changed",
		"delete: not listed, mode exact",
		"delete",
		"remove",
		"remove the installed extensions which are not listed (mode exact)",
		"mode exact: delete every deployment",
		"delete (with all its versions)",
		"not listed, mode exact: delete (with all its versions)",
		"delete (renamed to new-key)",
		`delete definitions tagged "tenant-sync" which are not declared`,
		"delete after the users section (fails if still assigned)",
	}
	for _, detail := range deletes {
		assert.True(t, isDeleteResult(ActionPlanned, detail), detail)
		assert.False(t, isDeleteResult(ActionFailed, detail), "a failed delete is not marked: %s", detail)
	}
	assert.True(t, isDeleteResult(ActionDeleted, `was severity MAJOR, description "old"`))
	assert.True(t, isDeleteResult(ActionDeleted, ""))

	for _, detail := range []string{
		"create",
		"update version",
		"set severity MAJOR",
		"ensure smart group",
		"ensure user; inventory roles: Reader on Plant Paris; mode exact: inventory roles which are not listed are removed",
		"updated; deleted 2 old binaries",
		"5 version(s)",
		"",
	} {
		assert.False(t, isDeleteResult(ActionPlanned, detail), detail)
	}
	assert.False(t, isDeleteResult(ActionUpdated, "delete"))
	assert.False(t, isDeleteResult(ActionUnchanged, "absent"))
}

func TestRunReportDelete(t *testing.T) {
	noSession(t)
	dir := t.TempDir()
	manifest := filepath.Join(dir, "tenant.yaml")
	require.NoError(t, os.WriteFile(manifest, []byte(`alarmMapping:
  mode: exact
  items:
    - type: gone
      state: absent
    - type: kept
      severity: MINOR
smartGroups:
  - name: old
    state: absent
  - name: new
    query: has(c8y_IsLinux)
`), 0o644))
	t.Setenv("C8Y_SETTINGS_DEFAULTS_DRY", "true")

	runErr, stdout, stderr := runCaptured(t, "run", manifest, "--report", "-")
	require.NoError(t, runErr, stderr)
	report := decodeSingleReport(t, stdout)
	deletes := map[string]bool{}
	for _, result := range report.Results {
		deletes[result.Section+"/"+result.Item] = result.Delete
	}
	assert.Equal(t, map[string]bool{
		SectionAlarmMapping + "/gone":                    true,
		SectionAlarmMapping + "/kept":                    false,
		SectionAlarmMapping + "/" + AlarmMappingCategory: true,
		SectionSmartGroups + "/old":                      true,
		SectionSmartGroups + "/new":                      false,
	}, deletes)
	assert.NotContains(t, stdout, `"delete": false`, "omitted when false")
}
