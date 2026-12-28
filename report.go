package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Report formats
const (
	ReportFormatJSON     = "json"
	ReportFormatMarkdown = "markdown"
)

// ReportFormats lists the values accepted by --report-format
var ReportFormats = []string{ReportFormatJSON, ReportFormatMarkdown}

// ReportGitHub is the --report value which appends the Markdown report to the
// GitHub Actions step summary (the file named by GITHUB_STEP_SUMMARY)
const ReportGitHub = "github"

// ReportStdout is the --report value which writes the report to stdout (JSON
// unless --report-format markdown). The output for humans then goes to
// stderr, so stdout holds only the report.
const ReportStdout = "-"

// ReportFormatVersion is the shape version of the JSON report. It is bumped
// only for a breaking change.
const ReportFormatVersion = 1

// EnvGitHubStepSummary is set by GitHub Actions to the step summary file
const EnvGitHubStepSummary = "GITHUB_STEP_SUMMARY"

// Report status values
const (
	ReportStatusSuccess = "success"
	ReportStatusFailed  = "failed"
)

// RunReport is the machine-readable record of a run
type RunReport struct {
	FormatVersion   int            `json:"formatVersion"`
	ToolVersion     string         `json:"toolVersion"`
	Manifest        string         `json:"manifest"`
	Host            string         `json:"host,omitempty"`
	StartTime       time.Time      `json:"startTime"`
	DurationSeconds float64        `json:"durationSeconds"`
	DryRun          bool           `json:"dryRun"`
	Error           string         `json:"error,omitempty"`
	Summary         ReportSummary  `json:"summary"`
	Results         []ReportResult `json:"results"`
	// Sections are the elapsed times of the sections which run once per
	// run (such as tenants), and Targets those of each target and its
	// sections, in the order the targets started
	Sections []ReportSectionTiming `json:"sections,omitempty"`
	Targets  []ReportTargetTiming  `json:"targets,omitempty"`

	// continued is set when Error holds the errors of the targets of a run
	// with --on-error continue, which was not aborted by them
	continued bool
}

// ReportTargetTiming is the elapsed time of a target and of its sections,
// summed over the attempts of the run
type ReportTargetTiming struct {
	// Tenant is the label of the target: its tenant ID, or "current"
	Tenant          string                `json:"tenant"`
	DurationSeconds float64               `json:"durationSeconds"`
	Sections        []ReportSectionTiming `json:"sections,omitempty"`
}

// ReportSectionTiming is the elapsed time of a section
type ReportSectionTiming struct {
	Section         string  `json:"section"`
	DurationSeconds float64 `json:"durationSeconds"`
}

// ReportSummary aggregates the results of a run
type ReportSummary struct {
	// Status is success when no item failed and the run was not aborted
	Status string `json:"status"`
	Total  int    `json:"total"`
	// Changes counts the created, updated and planned items
	Changes int            `json:"changes"`
	Counts  map[Action]int `json:"counts"`
}

// ReportResult is a single item of a run
type ReportResult struct {
	Tenant  string `json:"tenant,omitempty"`
	Section string `json:"section"`
	Item    string `json:"item"`
	Action  Action `json:"action"`
	Detail  string `json:"detail,omitempty"`
	Error   string `json:"error,omitempty"`
	// Attempts is the number of attempts the item took, when it failed in
	// an attempt and --retry-failed applied it again
	Attempts int `json:"attempts,omitempty"`
	// Delete is set when the item deletes or removes something, or would
	// in a dry run
	Delete bool `json:"delete,omitempty"`
}

// reportOutput is a resolved --report destination
type reportOutput struct {
	// Path is the file to write, or ReportGitHub
	Path   string
	Format string
	// Append adds to an existing file instead of replacing it (step summary)
	Append bool
	// Automatic marks the step summary added without --report: a failure to
	// write it is only a warning
	Automatic bool
	// Stdout writes the report to Writer (--report -) instead of a file
	Stdout bool
	Writer io.Writer
}

// EnvGitHubActions is set to "true" by GitHub Actions
const EnvGitHubActions = "GITHUB_ACTIONS"

// withGitHubSummary adds the GitHub step summary to the outputs when the run
// is inside GitHub Actions (GITHUB_ACTIONS=true and GITHUB_STEP_SUMMARY set),
// unless the summary is disabled or already requested, so it is written once
func withGitHubSummary(outputs []reportOutput, enabled bool) []reportOutput {
	summary := os.Getenv(EnvGitHubStepSummary)
	if !enabled || os.Getenv(EnvGitHubActions) != "true" || summary == "" {
		return outputs
	}
	for _, output := range outputs {
		if output.Path == ReportGitHub || samePath(output.Path, summary) {
			return outputs
		}
	}
	return append(outputs, reportOutput{Path: ReportGitHub, Format: ReportFormatMarkdown, Append: true, Automatic: true})
}

// samePath reports whether two paths name the same file
func samePath(a, b string) bool {
	absA, errA := filepath.Abs(a)
	absB, errB := filepath.Abs(b)
	return errA == nil && errB == nil && absA == absB
}

// isChange reports whether an action changes (or would change) the tenant
func isChange(action Action) bool {
	return action == ActionCreated || action == ActionUpdated || action == ActionDeleted || action == ActionPlanned
}

// deleteDetailRegexp matches "delete" as a word
var deleteDetailRegexp = regexp.MustCompile(`\bdelete\b`)

// isDeleteResult reports whether a result deletes or removes something, or
// would in a dry run: deleted results, and planned results whose detail
// starts with delete, remove or "mode exact: delete", or contains the word
// delete. The planned details are the contract (see TestIsDeleteResult).
func isDeleteResult(action Action, detail string) bool {
	switch action {
	case ActionDeleted:
		return true
	case ActionPlanned:
		detail = strings.ToLower(strings.TrimSpace(detail))
		return strings.HasPrefix(detail, "delete") ||
			strings.HasPrefix(detail, "remove") ||
			strings.HasPrefix(detail, "mode exact: delete") ||
			deleteDetailRegexp.MatchString(detail)
	default:
		return false
	}
}

// countChanges returns the number of created, updated and planned results
func countChanges(results []ChangeResult) int {
	total := 0
	for _, result := range results {
		if isChange(result.Action) {
			total++
		}
	}
	return total
}

// parseReportOutputs validates the --report and --report-format flags. The
// format is taken from the file extension unless format is given.
func parseReportOutputs(paths []string, format string) ([]reportOutput, error) {
	format = strings.ToLower(strings.TrimSpace(format))
	switch format {
	case "", ReportFormatJSON, ReportFormatMarkdown:
	case "md":
		format = ReportFormatMarkdown
	default:
		return nil, fmt.Errorf("invalid --report-format %q: use %s", format, strings.Join(ReportFormats, " or "))
	}

	var outputs []reportOutput
	stdout := false
	for _, path := range paths {
		path = strings.TrimSpace(path)
		if path == "" {
			return nil, fmt.Errorf("--report needs a file name")
		}
		if path == ReportStdout {
			if stdout {
				return nil, fmt.Errorf("--report %s can only be given once", ReportStdout)
			}
			stdout = true
			outputFormat := ReportFormatJSON
			if format == ReportFormatMarkdown {
				outputFormat = ReportFormatMarkdown
			}
			outputs = append(outputs, reportOutput{Path: ReportStdout, Format: outputFormat, Stdout: true})
			continue
		}
		if path == ReportGitHub {
			if format == ReportFormatJSON {
				return nil, fmt.Errorf("--report %s writes Markdown and cannot be combined with --report-format %s", ReportGitHub, format)
			}
			outputs = append(outputs, reportOutput{Path: ReportGitHub, Format: ReportFormatMarkdown, Append: true})
			continue
		}
		outputFormat := format
		if outputFormat == "" {
			switch strings.ToLower(filepath.Ext(path)) {
			case ".json":
				outputFormat = ReportFormatJSON
			case ".md", ".markdown":
				outputFormat = ReportFormatMarkdown
			default:
				return nil, fmt.Errorf("cannot tell the format of report %q from its extension: use .json or .md, or set --report-format", path)
			}
		}
		outputs = append(outputs, reportOutput{Path: path, Format: outputFormat})
	}
	return outputs, nil
}

// BuildRunReport creates the report of a run. All text passes through the
// redactor, so secrets never reach the report.
func BuildRunReport(results []ChangeResult, redactor *Redactor, manifest, host string, start time.Time, elapsed time.Duration, dryRun bool, runErr error) *RunReport {
	redact := func(text string) string {
		if redactor == nil {
			return text
		}
		return redactor.Redact(text)
	}

	report := &RunReport{
		FormatVersion:   ReportFormatVersion,
		ToolVersion:     version,
		Manifest:        redact(manifest),
		Host:            redact(host),
		StartTime:       start.UTC().Truncate(time.Millisecond),
		DurationSeconds: float64(elapsed.Milliseconds()) / 1000,
		DryRun:          dryRun,
		Summary:         ReportSummary{Counts: map[Action]int{}},
		Results:         make([]ReportResult, 0, len(results)),
	}
	if runErr != nil {
		report.Error = redact(runErr.Error())
		report.continued = errors.As(runErr, new(*targetErrors))
	}

	failed := runErr != nil
	for _, result := range results {
		entry := ReportResult{
			Tenant:   redact(result.Tenant),
			Section:  result.Section,
			Item:     redact(result.Item),
			Action:   result.Action,
			Detail:   redact(result.Detail),
			Attempts: result.Attempts,
			// Computed from the final action and detail, so a result
			// amended later (a failed wait) is not marked
			Delete: isDeleteResult(result.Action, result.Detail),
		}
		if result.Err != nil {
			entry.Error = redact(result.Err.Error())
		}
		if result.Action == ActionFailed {
			failed = true
		}
		if isChange(result.Action) {
			report.Summary.Changes++
		}
		report.Summary.Counts[result.Action]++
		report.Summary.Total++
		report.Results = append(report.Results, entry)
	}
	report.Summary.Status = ReportStatusSuccess
	if failed {
		report.Summary.Status = ReportStatusFailed
	}
	return report
}

// reportSeconds converts a duration to seconds, rounded to milliseconds
func reportSeconds(d time.Duration) float64 {
	return float64(d.Milliseconds()) / 1000
}

// AddTimings adds the elapsed times of the targets and their sections to
// the report. The sections which run once per run (target "") go to
// Sections.
func (r *RunReport) AddTimings(timings []TargetTiming) {
	for _, timing := range timings {
		sections := make([]ReportSectionTiming, 0, len(timing.Sections))
		for _, section := range timing.Sections {
			sections = append(sections, ReportSectionTiming{Section: section.Section, DurationSeconds: reportSeconds(section.Duration)})
		}
		if timing.Target == "" {
			r.Sections = append(r.Sections, sections...)
			continue
		}
		r.Targets = append(r.Targets, ReportTargetTiming{
			Tenant:          timing.Target,
			DurationSeconds: reportSeconds(timing.Duration),
			Sections:        sections,
		})
	}
}

// targetDuration returns the elapsed time of a target in seconds, and
// whether the report has it
func (r *RunReport) targetDuration(tenant string) (float64, bool) {
	for _, timing := range r.Targets {
		if timing.Tenant == tenant {
			return timing.DurationSeconds, true
		}
	}
	return 0, false
}

// JSON renders the report as indented JSON
func (r *RunReport) JSON() ([]byte, error) {
	out, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(out, '\n'), nil
}

// Markdown renders the report as GitHub flavoured Markdown: the run details,
// a table of counts, and per tenant a table of the changed and failed items,
// with the unchanged items collapsed in a details block
func (r *RunReport) Markdown() string {
	var b strings.Builder
	fmt.Fprintf(&b, "## Tenant sync report: %s\n\n", r.Summary.Status)

	mode := "apply"
	if r.DryRun {
		mode = "dry-run"
	}
	b.WriteString("| | |\n|---|---|\n")
	fmt.Fprintf(&b, "| Manifest | %s |\n", mdCode(r.Manifest))
	if r.Host != "" {
		fmt.Fprintf(&b, "| Host | %s |\n", mdCode(r.Host))
	}
	fmt.Fprintf(&b, "| Mode | %s |\n", mode)
	fmt.Fprintf(&b, "| Started | %s |\n", r.StartTime.Format(time.RFC3339))
	fmt.Fprintf(&b, "| Duration | %.1fs |\n", r.DurationSeconds)
	fmt.Fprintf(&b, "| Version | %s |\n", mdCell(r.ToolVersion))
	b.WriteString("\n")

	if r.Error != "" {
		title := "Run aborted"
		if r.continued {
			title = "Run failed"
		}
		fmt.Fprintf(&b, "> **%s:** %s\n\n", title, mdCell(r.Error))
	}

	b.WriteString("| Action | Count |\n|---|---:|\n")
	actions := make([]string, 0, len(r.Summary.Counts))
	for action := range r.Summary.Counts {
		actions = append(actions, string(action))
	}
	sort.Strings(actions)
	for _, action := range actions {
		fmt.Fprintf(&b, "| %s | %d |\n", action, r.Summary.Counts[Action(action)])
	}
	fmt.Fprintf(&b, "| **total** | **%d** |\n\n", r.Summary.Total)

	// Group by tenant in the order the tenants were applied
	var tenants []string
	groups := map[string][]ReportResult{}
	for _, result := range r.Results {
		if _, seen := groups[result.Tenant]; !seen {
			tenants = append(tenants, result.Tenant)
		}
		groups[result.Tenant] = append(groups[result.Tenant], result)
	}
	grouped := len(tenants) > 1 || (len(tenants) == 1 && tenants[0] != "")

	for _, tenant := range tenants {
		if grouped {
			fmt.Fprintf(&b, "### Tenant %s\n\n", mdCode(tenant))
			if seconds, ok := r.targetDuration(tenant); ok {
				fmt.Fprintf(&b, "Duration: %.1fs\n\n", seconds)
			}
		}
		var changed, unchanged []ReportResult
		for _, result := range groups[tenant] {
			if result.Action == ActionUnchanged {
				unchanged = append(unchanged, result)
			} else {
				changed = append(changed, result)
			}
		}
		if len(changed) > 0 {
			writeMarkdownTable(&b, changed)
		} else {
			b.WriteString("No changes.\n\n")
		}
		if len(unchanged) > 0 {
			fmt.Fprintf(&b, "<details>\n<summary>%d unchanged item(s)</summary>\n\n", len(unchanged))
			writeMarkdownTable(&b, unchanged)
			b.WriteString("</details>\n\n")
		}
	}
	return b.String()
}

func writeMarkdownTable(b *strings.Builder, results []ReportResult) {
	b.WriteString("| Section | Item | Action | Detail |\n|---|---|---|---|\n")
	for _, result := range results {
		detail := result.Detail
		if result.Error != "" {
			if detail != "" {
				detail += ": "
			}
			detail += result.Error
		}
		action := string(result.Action)
		if result.Attempts > 1 {
			action += fmt.Sprintf(" (%d attempts)", result.Attempts)
		}
		fmt.Fprintf(b, "| %s | %s | %s | %s |\n", result.Section, mdCell(result.Item), action, mdCell(detail))
	}
	b.WriteString("\n")
}

// mdCell escapes text for a Markdown table cell
func mdCell(text string) string {
	text = strings.ReplaceAll(text, "&", "&amp;")
	text = strings.ReplaceAll(text, "<", "&lt;")
	text = strings.ReplaceAll(text, ">", "&gt;")
	for _, special := range []string{"\\", "|", "*", "_", "`"} {
		text = strings.ReplaceAll(text, special, "\\"+special)
	}
	text = strings.ReplaceAll(text, "\r\n", "<br>")
	text = strings.ReplaceAll(text, "\n", "<br>")
	return text
}

// mdCode formats text as inline code in a table cell
func mdCode(text string) string {
	if text == "" {
		return ""
	}
	return "`" + strings.ReplaceAll(strings.ReplaceAll(text, "`", "'"), "|", "\\|") + "`"
}

// WriteReports writes the report to every output and prints each failure. It
// returns the first error of an explicitly requested output; failures of the
// automatic GitHub step summary are only warnings.
func WriteReports(report *RunReport, outputs []reportOutput) error {
	var firstErr error
	for _, output := range outputs {
		err := writeReport(report, output)
		if err == nil {
			continue
		}
		if output.Automatic {
			fmt.Fprintf(os.Stderr, "\n⚠ %v (GitHub step summary, ignored)\n", err)
			continue
		}
		fmt.Fprintf(os.Stderr, "\n⚠ %v\n", err)
		if firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

func writeReport(report *RunReport, output reportOutput) error {
	if output.Stdout {
		return writeReportTo(output.Writer, report, output.Format)
	}
	path := output.Path
	if path == ReportGitHub {
		path = os.Getenv(EnvGitHubStepSummary)
		if path == "" {
			fmt.Fprintf(os.Stderr, "ℹ %s is not set, skipping the GitHub step summary report\n", EnvGitHubStepSummary)
			return nil
		}
	}

	var content []byte
	switch output.Format {
	case ReportFormatJSON:
		var err error
		if content, err = report.JSON(); err != nil {
			return fmt.Errorf("failed to write report %s: %w", output.Path, err)
		}
	default:
		content = []byte(report.Markdown())
	}

	if dir := filepath.Dir(path); dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("failed to write report %s: %w", path, err)
		}
	}
	flags := os.O_CREATE | os.O_WRONLY | os.O_TRUNC
	if output.Append {
		flags = os.O_CREATE | os.O_WRONLY | os.O_APPEND
	}
	file, err := os.OpenFile(path, flags, 0o644)
	if err != nil {
		return fmt.Errorf("failed to write report %s: %w", path, err)
	}
	if _, err := file.Write(content); err != nil {
		file.Close()
		return fmt.Errorf("failed to write report %s: %w", path, err)
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("failed to write report %s: %w", path, err)
	}
	return nil
}

// renderReport renders the report in a format
func renderReport(report *RunReport, format string) ([]byte, error) {
	if format == ReportFormatMarkdown {
		return []byte(report.Markdown()), nil
	}
	return report.JSON()
}

// writeReportTo writes the report to w (stdout when w is nil)
func writeReportTo(w io.Writer, report *RunReport, format string) error {
	if w == nil {
		w = os.Stdout
	}
	content, err := renderReport(report, format)
	if err != nil {
		return fmt.Errorf("failed to write report to stdout: %w", err)
	}
	if _, err := w.Write(content); err != nil {
		return fmt.Errorf("failed to write report to stdout: %w", err)
	}
	return nil
}

// writeEarlyFailureReport writes the report of a run which stopped before
// it synced anything (--report - only, so stdout is never empty): the
// error, a failed summary and no results. The error passes through the
// redactor.
func writeEarlyFailureReport(w io.Writer, format string, redactor *Redactor, manifest string, start time.Time, dryRun bool, runErr error) error {
	return writeReportTo(w, BuildRunReport(nil, redactor, manifest, "", start, 0, dryRun, runErr), format)
}
