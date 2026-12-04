package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// ProgressMode is how the progress of the targets of a run is shown
type ProgressMode int

const (
	// ProgressPlain prints the output line by line, for logs and CI: the
	// start and end of targets applied at the same time, a heartbeat
	// while several targets run, and GitHub Actions groups
	ProgressPlain ProgressMode = iota
	// ProgressLive keeps a status area at the bottom of the terminal
	// (stderr), redrawn while the targets run
	ProgressLive
)

// String names the mode
func (m ProgressMode) String() string {
	if m == ProgressLive {
		return "live"
	}
	return "plain"
}

// Environment variables which select the progress mode
const (
	// EnvForceStderrTTY is the go-c8y-cli override of the terminal check
	// of stderr (a boolean: true treats stderr as a terminal, false as not)
	EnvForceStderrTTY = "C8Y_FORCE_STDERR_TTY"
	// EnvNoProgress is the go-c8y-cli noProgress setting (true: plain
	// output unless --progress is given)
	EnvNoProgress = "C8Y_SETTINGS_DEFAULTS_NOPROGRESS"
	// EnvCI is set by most CI services
	EnvCI = "CI"
)

// ciVariables are the environment variables which mark a CI job: CI (set
// by most services), and those of GitHub Actions, GitLab CI, Buildkite,
// Azure Pipelines (TF_BUILD) and Jenkins (JENKINS_URL, BUILD_NUMBER). Any
// of them set to a value other than "", "false" or "0" counts.
var ciVariables = []string{EnvCI, EnvGitHubActions, "GITLAB_CI", "BUILDKITE", "TF_BUILD", "JENKINS_URL", "BUILD_NUMBER"}

// ciValue reports whether the value of a CI variable marks a CI job
func ciValue(value string) bool {
	value = strings.ToLower(strings.TrimSpace(value))
	return value != "" && value != "false" && value != "0"
}

// progressInput is what the progress mode is chosen from
type progressInput struct {
	// StderrTTY reports whether stderr is a terminal
	StderrTTY bool
	// Runtime holds the environment (C8Y_FORCE_STDERR_TTY, the noProgress
	// setting, TERM and the CI variables)
	Runtime Runtime
	// Progress and NoProgress are the --progress and --noProgress flags
	Progress   bool
	NoProgress bool
	// Verbose is set by --verbose or --debug
	Verbose bool
}

// detectProgressMode chooses how the progress is shown. --progress forces
// the live view and --noProgress plain output (both is an error). Otherwise
// the output is plain with the noProgress setting, --verbose or --debug,
// when stderr is not a terminal (C8Y_FORCE_STDERR_TTY overrides the check),
// with TERM=dumb, or inside CI; it is live in all other cases.
func detectProgressMode(in progressInput) (ProgressMode, error) {
	switch {
	case in.Progress && in.NoProgress:
		return ProgressPlain, errors.New("--progress and --noProgress can't be combined")
	case in.Progress:
		return ProgressLive, nil
	case in.NoProgress, in.Runtime.NoProgress, in.Verbose:
		return ProgressPlain, nil
	}
	tty := in.StderrTTY
	if in.Runtime.ForceStderrTTY != nil {
		tty = *in.Runtime.ForceStderrTTY
	}
	if !tty || strings.EqualFold(strings.TrimSpace(in.Runtime.Term), "dumb") || in.Runtime.CI != "" {
		return ProgressPlain, nil
	}
	return ProgressLive, nil
}

// targetsPhaseTitle is the title of the phase which applies the targets,
// and microservicesPhaseTitle the one of the phase which subscribes their
// microservices before the credentials are created
const (
	targetsPhaseTitle       = "Tenants"
	microservicesPhaseTitle = "Microservices"
)

// defaultHeartbeatInterval is the time between two heartbeat lines of
// plain output while several targets run
const defaultHeartbeatInterval = 30 * time.Second

// progressTracker follows the targets of a phase of a run (the targets
// applied, or the targets whose microservices are subscribed first). It is
// safe for concurrent use.
type progressTracker struct {
	mu      sync.Mutex
	title   string
	total   int
	done    int
	failed  int
	started time.Time
	running []*targetProgress
	now     func() time.Time
	// live shows the targets as bars (nil: plain output)
	live *livePhase
}

// newProgressTracker returns a tracker of total targets
func newProgressTracker(title string, total int, now func() time.Time) *progressTracker {
	if now == nil {
		now = time.Now
	}
	return &progressTracker{title: title, total: total, started: now(), now: now}
}

// targetProgress is the progress of one target. Its methods are no-ops on
// a nil receiver.
type targetProgress struct {
	tracker *progressTracker
	label   string
	detail  string
	started time.Time
	// section is the section running, read by the bar of the target
	section atomic.Pointer[sectionProgress]
	// finished is set by the first finish
	finished atomic.Bool
}

// sectionProgress is the section a target runs: index of count (from 1)
type sectionProgress struct {
	name         string
	index, count int
}

// start registers a running target (nil-safe: returns nil)
func (t *progressTracker) start(target *Target) *targetProgress {
	if t == nil || target == nil {
		return nil
	}
	t.mu.Lock()
	p := &targetProgress{tracker: t, label: target.Label(), detail: target.shortDetail(), started: t.now()}
	t.running = append(t.running, p)
	live := t.live
	t.mu.Unlock()
	// mpb is called without the lock, which its decorators take
	live.addTarget(p)
	return p
}

// sectionStarted records that a section (index of count, from 1) starts
func (p *targetProgress) sectionStarted(section string, index, count int) {
	if p == nil {
		return
	}
	p.section.Store(&sectionProgress{name: section, index: index, count: count})
}

// currentSection returns the section running (zero before the first)
func (p *targetProgress) currentSection() sectionProgress {
	if current := p.section.Load(); current != nil {
		return *current
	}
	return sectionProgress{}
}

// name is the tenant ID with its domain (or company), as the progress
// lines show it
func (p *targetProgress) name() string {
	if p.detail != "" {
		return p.label + " " + p.detail
	}
	return p.label
}

// finish records the end of the target (failed when err is set). Only the
// first call counts.
func (p *targetProgress) finish(err error) {
	if p == nil || p.finished.Swap(true) {
		return
	}
	t := p.tracker
	t.mu.Lock()
	for i, running := range t.running {
		if running == p {
			t.running = append(t.running[:i:i], t.running[i+1:]...)
			break
		}
	}
	t.done++
	if err != nil {
		t.failed++
	}
	live := t.live
	t.mu.Unlock()
	live.finishTarget(p, err)
}

// counts returns the targets done and failed
func (t *progressTracker) counts() (done, failed int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.done, t.failed
}

// progressSnapshot is a copy of the state of a tracker
type progressSnapshot struct {
	title   string
	total   int
	done    int
	failed  int
	elapsed time.Duration
	running []runningTarget
}

// runningTarget is a copy of the progress of a running target
type runningTarget struct {
	label, detail, section string
	index, count           int
	elapsed                time.Duration
}

// snapshot returns a copy of the state
func (t *progressTracker) snapshot() progressSnapshot {
	t.mu.Lock()
	defer t.mu.Unlock()
	now := t.now()
	snap := progressSnapshot{title: t.title, total: t.total, done: t.done, failed: t.failed, elapsed: now.Sub(t.started)}
	for _, p := range t.running {
		section := p.currentSection()
		snap.running = append(snap.running, runningTarget{
			label: p.label, detail: p.detail, section: section.name,
			index: section.index, count: section.count, elapsed: now.Sub(p.started),
		})
	}
	return snap
}

// heartbeatLine is the line which plain output prints while several
// targets run, e.g. "⏳ 7/12 tenants done (1 failed), running: t108
// acme.example.com (software)"
func (snap progressSnapshot) heartbeatLine() string {
	var b strings.Builder
	fmt.Fprintf(&b, "⏳ %d/%d tenants done", snap.done, snap.total)
	if snap.failed > 0 {
		fmt.Fprintf(&b, " (%d failed)", snap.failed)
	}
	if len(snap.running) > 0 {
		names := make([]string, 0, len(snap.running))
		for _, r := range snap.running {
			name := r.label
			if r.detail != "" {
				name += " " + r.detail
			}
			if r.section != "" {
				name += " (" + r.section + ")"
			}
			names = append(names, name)
		}
		b.WriteString(", running: " + strings.Join(names, ", "))
	}
	return b.String()
}

// finalLine is the line the live view leaves when a phase ends, e.g.
// "✓ 12 tenants (1 failed) in 1m53s". A phase other than the targets
// themselves is named first, e.g. "✓ Microservices: 12 tenants in 8s".
func (snap progressSnapshot) finalLine() string {
	symbol := "✓"
	if snap.failed > 0 || snap.done < snap.total {
		symbol = "✗"
	}
	noun := "tenants"
	if snap.total == 1 {
		noun = "tenant"
	}
	count := fmt.Sprintf("%d %s", snap.done, noun)
	if snap.done < snap.total {
		count = fmt.Sprintf("%d of %d %s", snap.done, snap.total, noun)
	}
	line := symbol + " " + count
	if snap.title != "" && snap.title != targetsPhaseTitle {
		line = symbol + " " + snap.title + ": " + count
	}
	if snap.failed > 0 {
		line += fmt.Sprintf(" (%d failed)", snap.failed)
	}
	return line + " in " + formatElapsed(snap.elapsed)
}

// formatElapsed formats a duration for the progress output: 12s, 1m42s or
// 1h02m
func formatElapsed(d time.Duration) string {
	d = d.Round(time.Second)
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm%02ds", int(d.Minutes()), int(d.Seconds())%60)
	default:
		return fmt.Sprintf("%dh%02dm", int(d.Hours()), int(d.Minutes())%60)
	}
}

// targetPhase is a set of targets applied with forEachTarget, whose
// progress is shown in the live view or with heartbeat lines
type targetPhase struct {
	syncer  *Syncer
	tracker *progressTracker
	// count is the number of targets of the phase, and limit the number
	// applied at the same time
	count, limit int
	// final prints the final line of the live view when the phase ends
	final bool
	stop  chan struct{}
	done  chan struct{}
	once  sync.Once
}

// concurrent reports whether targets are applied at the same time
func (p *targetPhase) concurrent() bool {
	return p != nil && p.limit > 1
}

// targets returns the number of targets of the phase
func (p *targetPhase) targets() int {
	if p == nil {
		return 1
	}
	return p.count
}

// startPhase starts following count targets applied limit at a time: the
// live view shows them as bars, or plain output prints a heartbeat while
// more than one target runs. Call end when the targets are done.
func (s *Syncer) startPhase(ctx context.Context, title string, count, limit int, final bool) *targetPhase {
	p := &targetPhase{
		syncer:  s,
		tracker: newProgressTracker(title, count, nil),
		count:   count,
		limit:   limit,
		final:   final,
		stop:    make(chan struct{}),
		done:    make(chan struct{}),
	}
	if s.live != nil {
		p.tracker.live = s.live.begin(p.tracker)
		go func() {
			defer close(p.done)
			select {
			case <-p.stop:
			case <-ctx.Done():
				// Interrupted: the bars are removed at once, the targets
				// still running print their output without them
				p.tracker.live.end()
			}
		}()
		return p
	}
	if count <= 1 {
		close(p.done)
		return p
	}
	interval := s.HeartbeatInterval
	if interval <= 0 {
		interval = defaultHeartbeatInterval
	}
	go func() {
		defer close(p.done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-p.stop:
				return
			case <-ctx.Done():
				return
			case <-ticker.C:
				s.printProgress("%s\n", p.tracker.snapshot().heartbeatLine())
			}
		}
	}()
	return p
}

// end stops following the targets. The bars of the live view are removed,
// and the final line printed in their place.
func (p *targetPhase) end() {
	if p == nil {
		return
	}
	p.once.Do(func() {
		close(p.stop)
		<-p.done
		live := p.tracker.live
		if live == nil {
			return
		}
		live.end()
		if p.final && p.count > 1 {
			live.view.printDirect(live.view.finalLine(p.tracker.snapshot().finalLine()))
		}
	})
}

// start registers a running target of the phase (nil-safe)
func (p *targetPhase) start(target *Target) *targetProgress {
	if p == nil {
		return nil
	}
	return p.tracker.start(target)
}

// escapeWorkflowData escapes the data of a GitHub Actions workflow command
func escapeWorkflowData(s string) string {
	return strings.NewReplacer("%", "%25", "\r", "%0D", "\n", "%0A").Replace(s)
}

// escapeWorkflowProperty escapes a property value of a GitHub Actions
// workflow command
func escapeWorkflowProperty(s string) string {
	return strings.NewReplacer("%", "%25", "\r", "%0D", "\n", "%0A", ":", "%3A", ",", "%2C").Replace(s)
}

// firstLine returns the first line of s
func firstLine(s string) string {
	if i := strings.IndexAny(s, "\r\n"); i >= 0 {
		return s[:i]
	}
	return s
}

// githubGroup wraps the output block of a finished target in a GitHub
// Actions group, followed by an error annotation when it failed
func githubGroup(name string, elapsed time.Duration, block []byte, err error) []byte {
	var b bytes.Buffer
	symbol := "✓"
	if err != nil {
		symbol = "✗"
	}
	fmt.Fprintf(&b, "::group::%s\n", escapeWorkflowData(fmt.Sprintf("%s %s %.1fs", symbol, name, elapsed.Seconds())))
	b.Write(block)
	if len(block) > 0 && block[len(block)-1] != '\n' {
		b.WriteByte('\n')
	}
	b.WriteString("::endgroup::\n")
	if err != nil {
		fmt.Fprintf(&b, "::error title=%s::%s\n", escapeWorkflowProperty(name+" failed"), escapeWorkflowData(firstLine(err.Error())))
	}
	return b.Bytes()
}
