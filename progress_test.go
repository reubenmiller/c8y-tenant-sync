package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/mattn/go-runewidth"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// lookupFrom returns an environment lookup over a map
func lookupFrom(env map[string]string) func(string) (string, bool) {
	return func(key string) (string, bool) {
		value, ok := env[key]
		return value, ok
	}
}

func TestDetectProgressMode(t *testing.T) {
	tests := []struct {
		name    string
		tty     bool
		env     map[string]string
		flags   progressInput
		want    ProgressMode
		wantErr bool
	}{
		{name: "terminal", tty: true, want: ProgressLive},
		{name: "not a terminal", tty: false, want: ProgressPlain},
		{name: "CI=true", tty: true, env: map[string]string{"CI": "true"}, want: ProgressPlain},
		{name: "CI=1", tty: true, env: map[string]string{"CI": "1"}, want: ProgressPlain},
		{name: "CI=false", tty: true, env: map[string]string{"CI": "false"}, want: ProgressLive},
		{name: "CI=0", tty: true, env: map[string]string{"CI": "0"}, want: ProgressLive},
		{name: "CI empty", tty: true, env: map[string]string{"CI": ""}, want: ProgressLive},
		{name: "GitHub Actions", tty: true, env: map[string]string{"GITHUB_ACTIONS": "true"}, want: ProgressPlain},
		{name: "GitLab CI", tty: true, env: map[string]string{"GITLAB_CI": "true"}, want: ProgressPlain},
		{name: "Buildkite", tty: true, env: map[string]string{"BUILDKITE": "true"}, want: ProgressPlain},
		{name: "Azure Pipelines", tty: true, env: map[string]string{"TF_BUILD": "True"}, want: ProgressPlain},
		{name: "Jenkins", tty: true, env: map[string]string{"JENKINS_URL": "https://ci.example.com/", "BUILD_NUMBER": "12"}, want: ProgressPlain},
		{name: "TERM=dumb", tty: true, env: map[string]string{"TERM": "dumb"}, want: ProgressPlain},
		{name: "TERM=xterm", tty: true, env: map[string]string{"TERM": "xterm-256color"}, want: ProgressLive},
		{name: "verbose", tty: true, flags: progressInput{Verbose: true}, want: ProgressPlain},
		{name: "noProgress setting", tty: true, env: map[string]string{EnvNoProgress: "true"}, want: ProgressPlain},
		{name: "noProgress setting false", tty: true, env: map[string]string{EnvNoProgress: "false"}, want: ProgressLive},
		{name: "--noProgress", tty: true, flags: progressInput{NoProgress: true}, want: ProgressPlain},
		{name: "--progress without a terminal", tty: false, flags: progressInput{Progress: true}, want: ProgressLive},
		{name: "--progress in CI", tty: false, env: map[string]string{"CI": "true", "TERM": "dumb"}, flags: progressInput{Progress: true}, want: ProgressLive},
		{name: "--progress with the noProgress setting", tty: true, env: map[string]string{EnvNoProgress: "true"}, flags: progressInput{Progress: true}, want: ProgressLive},
		{name: "--progress with --verbose", tty: true, flags: progressInput{Progress: true, Verbose: true}, want: ProgressLive},
		{name: "both flags", tty: true, flags: progressInput{Progress: true, NoProgress: true}, wantErr: true},
		{name: "forced terminal", tty: false, env: map[string]string{EnvForceStderrTTY: "true"}, want: ProgressLive},
		{name: "forced no terminal", tty: true, env: map[string]string{EnvForceStderrTTY: "false"}, want: ProgressPlain},
		{name: "invalid force value is ignored", tty: true, env: map[string]string{EnvForceStderrTTY: "maybe"}, want: ProgressLive},
		{name: "forced terminal in CI", tty: false, env: map[string]string{EnvForceStderrTTY: "1", "CI": "true"}, want: ProgressPlain},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			in := tt.flags
			in.StderrTTY = tt.tty
			in.Runtime = runtimeFromLookup(lookupFrom(tt.env))
			got, err := detectProgressMode(in)
			if tt.wantErr {
				assert.ErrorContains(t, err, "--progress and --noProgress")
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestRuntimeReadsTheProgressSettings(t *testing.T) {
	runtime := runtimeFromLookup(lookupFrom(map[string]string{
		EnvForceStderrTTY: " true ",
		EnvNoProgress:     "true",
		"TERM":            "dumb",
		"GITHUB_ACTIONS":  "true",
	}))
	require.NotNil(t, runtime.ForceStderrTTY)
	assert.True(t, *runtime.ForceStderrTTY)
	assert.True(t, runtime.NoProgress)
	assert.Equal(t, "dumb", runtime.Term)
	assert.Equal(t, EnvGitHubActions, runtime.CI)
	assert.True(t, runtime.GitHubActions)

	runtime = runtimeFromLookup(lookupFrom(nil))
	assert.Nil(t, runtime.ForceStderrTTY)
	assert.Empty(t, runtime.CI)
	assert.False(t, runtime.GitHubActions)
}

func TestRunRejectsBothProgressFlags(t *testing.T) {
	var err error
	captureStdio(t, func() { err = runRoot(t, "run", "tenant.yaml", "--progress", "--noProgress") })
	assert.ErrorContains(t, err, "--progress and --noProgress can't be combined")
}

func TestTargetShortDescription(t *testing.T) {
	assert.Equal(t, "t1", Target{TenantID: "t1"}.ShortDescription())
	assert.Equal(t, "t1 (acme.example.com)", Target{TenantID: "t1", Domain: "acme.example.com", Company: "Acme"}.ShortDescription())
	assert.Equal(t, "t1 (Acme)", Target{TenantID: "t1", Company: "Acme"}.ShortDescription())
	assert.Equal(t, "current", Target{Current: true}.ShortDescription())
}

func TestFormatElapsed(t *testing.T) {
	assert.Equal(t, "0s", formatElapsed(0))
	assert.Equal(t, "12s", formatElapsed(12*time.Second))
	assert.Equal(t, "1m42s", formatElapsed(102*time.Second))
	assert.Equal(t, "1h02m", formatElapsed(62*time.Minute))
}

func TestProgressHeartbeatAndFinalLine(t *testing.T) {
	tracker := newProgressTracker("Tenants", 12, nil)
	for i := range 7 {
		p := tracker.start(&Target{TenantID: fmt.Sprintf("t%d", i)})
		var err error
		if i == 0 {
			err = errors.New("boom")
		}
		p.finish(err)
		p.finish(nil) // only the first call counts
	}
	a := tracker.start(&Target{TenantID: "t108", Domain: "acme.example.com"})
	a.sectionStarted(SectionSoftware, 5, 21)
	tracker.start(&Target{TenantID: "t109"}).sectionStarted(SectionFirmware, 7, 21)
	tracker.start(&Target{TenantID: "t110", Company: "Acme"})

	snap := tracker.snapshot()
	assert.Equal(t, "⏳ 7/12 tenants done (1 failed), running: t108 acme.example.com (software), t109 (firmware), t110 Acme", snap.heartbeatLine())
	assert.Regexp(t, `^✗ 7 of 12 tenants \(1 failed\) in \ds$`, snap.finalLine())

	done := progressSnapshot{total: 12, done: 12, failed: 1, elapsed: 113 * time.Second}
	assert.Equal(t, "✗ 12 tenants (1 failed) in 1m53s", done.finalLine())
	done.failed = 0
	assert.Equal(t, "✓ 12 tenants in 1m53s", done.finalLine())
	assert.Equal(t, "⏳ 12/12 tenants done", done.heartbeatLine())
}

func TestEscapeWorkflowCommands(t *testing.T) {
	assert.Equal(t, "100%25 a%0Db%0Ac: d, e", escapeWorkflowData("100% a\rb\nc: d, e"))
	assert.Equal(t, "t1 (a.example.com%3A443%2C x) 100%25%0A", escapeWorkflowProperty("t1 (a.example.com:443, x) 100%\n"))
	assert.Equal(t, "first", firstLine("first\nsecond"))

	group := string(githubGroup("t104 (acme.example.com)", 14200*time.Millisecond, []byte("line\n"), nil))
	assert.Equal(t, "::group::✓ t104 (acme.example.com) 14.2s\nline\n::endgroup::\n", group)

	group = string(githubGroup("t1 (a:b)", time.Second, []byte("partial"), errors.New("hook pre: exit 1\nmore detail, 50%")))
	assert.Equal(t, "::group::✗ t1 (a:b) 1.0s\npartial\n::endgroup::\n::error title=t1 (a%3Ab) failed::hook pre: exit 1\n", group)
}

// domainTargets are targets t1 to tn with a domain each
func domainTargets(n int) []Target {
	targets := concurrentTargets(n)
	for i := range targets {
		targets[i].Domain = fmt.Sprintf("acme%d.example.com", i+1)
	}
	return targets
}

// The heartbeat names the running targets while several targets run
func TestPlainHeartbeat(t *testing.T) {
	for _, workers := range []int{1, 2} {
		t.Run(fmt.Sprintf("workers %d", workers), func(t *testing.T) {
			var out lockedBuffer
			s, _ := newTestSyncer(t)
			s.multiTarget = true
			s.targetConcurrency = workers
			s.out = &out
			s.HeartbeatInterval = 20 * time.Millisecond
			manifest := &Manifest{Commands: []CommandGroupSpec{{Name: "slow", Actions: []string{"sleep 0.15"}}}}
			require.NoError(t, s.applyTargets(context.Background(), manifest, domainTargets(2), []string{SectionCommands}))

			text := string(out.Bytes())
			assert.Regexp(t, `⏳ [012]/2 tenants done, running: t\d acme\d\.example\.com \(commands\)`, text)
			if workers > 1 {
				assert.Contains(t, text, "▶ t1 (acme1.example.com) started")
				assert.Regexp(t, `✓ t1 \(acme1\.example\.com\) done \(\d+\.\ds\)`, text)
			}
		})
	}

	// No heartbeat with a single target
	var out lockedBuffer
	s, _ := newTestSyncer(t)
	s.out = &out
	s.HeartbeatInterval = 10 * time.Millisecond
	manifest := &Manifest{Commands: []CommandGroupSpec{{Name: "slow", Actions: []string{"sleep 0.1"}}}}
	require.NoError(t, s.applyTargets(context.Background(), manifest, concurrentTargets(1), []string{SectionCommands}))
	assert.NotContains(t, string(out.Bytes()), "⏳")
}

// In GitHub Actions each finished target is a group, and a failed target
// gets an error annotation, also when the targets run one after another
func TestGitHubGroupsAndAnnotations(t *testing.T) {
	for _, workers := range []int{1, 2} {
		t.Run(fmt.Sprintf("workers %d", workers), func(t *testing.T) {
			var out bytes.Buffer
			s, _ := targetsSyncer(t, workers, &out)
			s.GitHubActions = true
			manifest := &Manifest{
				Hooks:    HooksSpec{Pre: []HookSpec{{Name: "gate", Run: `if [ "$C8Y_TENANT" = t2 ]; then echo "50%: no, way" >&2; exit 1; fi`}}},
				Commands: []CommandGroupSpec{{Name: "work", Actions: []string{"echo done"}}},
			}
			err := s.applyTargets(context.Background(), manifest, domainTargets(2), []string{SectionCommands})
			require.Error(t, err)

			text := out.String()
			assert.Regexp(t, `(?m)^::group::✓ t1 \(acme1\.example\.com\) \d+\.\ds\n\n🏢 Tenant: t1 \(acme1\.example\.com\)\n`, text)
			assert.Regexp(t, `(?m)^::group::✗ t2 \(acme2\.example\.com\) \d+\.\ds$`, text)
			assert.Equal(t, 2, strings.Count(text, "::endgroup::\n"), text)
			assert.Regexp(t, `(?m)^::error title=t2 \(acme2\.example\.com\) failed::.+$`, text)
			assert.NotContains(t, text, "✓ t1 (acme1.example.com) done", "the group replaces the done line")
		})
	}
}

// Without GitHub Actions, the sequential output has no groups and no
// progress lines
func TestSequentialPlainOutputHasNoProgressLines(t *testing.T) {
	var out bytes.Buffer
	s, _ := targetsSyncer(t, 1, &out)
	s.HeartbeatInterval = time.Hour
	manifest := &Manifest{Commands: []CommandGroupSpec{{Name: "work", Actions: []string{"echo done"}}}}
	require.NoError(t, s.applyTargets(context.Background(), manifest, domainTargets(2), []string{SectionCommands}))
	assert.Equal(t, "\n🏢 Tenant: t1 (acme1.example.com)\n  ▸ [commands] t1: work[0] (executed): echo done\n      done\n"+
		"\n🏢 Tenant: t2 (acme2.example.com)\n  ▸ [commands] t2: work[0] (executed): echo done\n      done\n", out.String())
}

// ansiPattern matches the escape sequences of the terminal
var ansiPattern = regexp.MustCompile(`\x1b\[[0-9;?]*[A-Za-z]`)

// liveSyncer returns a syncer with the live view drawing into out, as if
// stdout and stderr were the same terminal, with the given width
func liveSyncer(t *testing.T, workers, width int, out *lockedBuffer) *Syncer {
	t.Helper()
	s, _ := newTestSyncer(t)
	s.multiTarget = true
	s.targetConcurrency = workers
	s.live = newLiveView(out, width, true)
	s.out = s.live.writer(out)
	return s
}

// The live view shows the overall bar and a line per running target, the
// blocks of the targets above them, and its final line at the end
func TestProgressLiveViewShowsTheTargets(t *testing.T) {
	var out lockedBuffer
	s := liveSyncer(t, 2, 100, &out)
	manifest := &Manifest{Commands: []CommandGroupSpec{
		{Name: "steps", Actions: []string{"sleep 0.3; echo one", "echo two"}},
	}}
	require.NoError(t, s.applyTargets(context.Background(), manifest, domainTargets(3), []string{SectionCommands}))
	require.Nil(t, s.live.progress, "the bars are gone")

	text := ansiPattern.ReplaceAllString(string(out.Bytes()), "")
	assert.Contains(t, text, "Tenants ")
	assert.Regexp(t, `[0-3]/3`, text)
	assert.Regexp(t, `acme1\.example\.com +t1 +commands +[━─]* *1/1 +\d+s`, text)
	assert.NotContains(t, text, "▶ ", "no start lines with the live view")
	assert.NotContains(t, text, " done (", "no done lines with the live view")

	lines := strings.Split(text, "\n")
	for _, label := range []string{"t1", "t2", "t3"} {
		header := -1
		for i, line := range lines {
			if line == fmt.Sprintf("🏢 Tenant: %s (acme%s.example.com)", label, label[1:]) {
				header = i
			}
		}
		require.NotEqual(t, -1, header, text)
		// The block is printed in one piece: no bar inside it
		assert.Equal(t, []string{
			fmt.Sprintf("  ▸ [commands] %s: steps[0] (executed): sleep 0.3; echo one", label),
			"      one",
			fmt.Sprintf("  ▸ [commands] %s: steps[1] (executed): echo two", label),
			"      two",
		}, lines[header+1:header+5], text)
	}
	assert.Regexp(t, `✓ 3 tenants in \d+s\n$`, text, "the final line comes last")
}

// A single target shows only its line, and no final line
func TestProgressLiveViewSingleTarget(t *testing.T) {
	var out lockedBuffer
	s := liveSyncer(t, 1, 100, &out)
	manifest := &Manifest{Commands: []CommandGroupSpec{{Name: "steps", Actions: []string{"sleep 0.3"}}}}
	require.NoError(t, s.applyTargets(context.Background(), manifest, domainTargets(1), []string{SectionCommands}))

	text := ansiPattern.ReplaceAllString(string(out.Bytes()), "")
	assert.Regexp(t, `acme1\.example\.com +t1 +commands +[━─]* *1/1`, text)
	assert.NotContains(t, text, "Tenants")
	assert.NotContains(t, text, "tenant in")
	assert.Contains(t, text, "🏢 Tenant: t1 (acme1.example.com)\n")
	assert.Contains(t, text, "\n  ▸ [commands] t1: steps[0] (executed): sleep 0.3\n")
}

// Long names are cut to fit the width, keeping the section and the counts
func TestProgressLiveViewTruncatesToTheWidth(t *testing.T) {
	var out lockedBuffer
	s := liveSyncer(t, 2, 60, &out)
	targets := concurrentTargets(2)
	for i := range targets {
		targets[i].Domain = strings.Repeat("x", 80) + ".example.com"
	}
	manifest := &Manifest{Commands: []CommandGroupSpec{{Name: "steps", Actions: []string{"sleep 0.3"}}}}
	require.NoError(t, s.applyTargets(context.Background(), manifest, targets, []string{SectionCommands}))

	text := ansiPattern.ReplaceAllString(string(out.Bytes()), "")
	found := false
	for _, line := range strings.Split(text, "\n") {
		if strings.Contains(line, "xxxx") && !strings.Contains(line, "Tenant:") {
			found = true
			assert.LessOrEqual(t, runewidth.StringWidth(line), 60, line)
			assert.Contains(t, line, "…", line)
			assert.Contains(t, line, "1/1", line)
			assert.Contains(t, line, "commands", line)
		}
	}
	assert.True(t, found, text)
}

// An interrupted run removes the bars at once, and the output goes
// straight to the terminal again
func TestProgressLiveViewCancel(t *testing.T) {
	var out lockedBuffer
	s := liveSyncer(t, 2, 100, &out)
	manifest := &Manifest{Commands: []CommandGroupSpec{{Name: "steps", Actions: []string{"sleep 0.4", "echo late"}}}}
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(200*time.Millisecond, cancel)

	finished := make(chan error, 1)
	go func() { finished <- s.applyTargets(ctx, manifest, domainTargets(4), []string{SectionCommands}) }()
	select {
	case <-finished:
	case <-time.After(10 * time.Second):
		t.Fatal("the run did not end after the cancel")
	}
	assert.Nil(t, s.live.progress, "no bars are left")

	_, err := s.output().Write([]byte("after the run\n"))
	require.NoError(t, err)
	text := ansiPattern.ReplaceAllString(string(out.Bytes()), "")
	assert.True(t, strings.HasSuffix(text, "after the run\n"), "written straight away:\n%s", text)
	assert.Regexp(t, `✗ \d of 4 tenants in \ds\n`, text, "the final line tells how far the run got")
}

// The live writer passes the writes through without bars
func TestLiveWriterWithoutBars(t *testing.T) {
	var out lockedBuffer
	view := newLiveView(&out, 80, true)
	_, err := view.writer(&out).Write([]byte("plain\n"))
	require.NoError(t, err)
	assert.Equal(t, "plain\n", string(out.Bytes()))
	var nilView *liveView
	assert.Equal(t, &out, nilView.writer(&out))
}

// --progress forces the live view on stderr; the results stay on stdout
func TestRunProgressFlagForcesTheLiveView(t *testing.T) {
	dir := t.TempDir()
	manifest := filepath.Join(dir, "tenant.yaml")
	require.NoError(t, os.WriteFile(manifest, []byte("targets:\n  tenants: [t1, t2]\n"), 0o600))
	t.Setenv("C8Y_SETTINGS_DEFAULTS_DRY", "true")

	var err error
	stdout, stderr := captureStdio(t, func() { err = runRoot(t, "run", manifest, "--progress") })
	require.NoError(t, err)
	assert.Contains(t, stdout, "🏢 Tenant: t1")
	assert.Contains(t, stdout, "🏢 Tenant: t2")
	assert.Contains(t, stderr, "Tenants ")
	assert.Regexp(t, `✓ 2 tenants in \d+s`, stderr)

	stdout, stderr = captureStdio(t, func() { err = runRoot(t, "run", manifest) })
	require.NoError(t, err)
	assert.Contains(t, stdout, "🏢 Tenant: t1")
	assert.NotContains(t, stderr, "tenants in", "plain output without a terminal")
}

// Inside GitHub Actions the run wraps the targets in groups
func TestRunGroupsTargetsInGitHubActions(t *testing.T) {
	dir := t.TempDir()
	manifest := filepath.Join(dir, "tenant.yaml")
	require.NoError(t, os.WriteFile(manifest, []byte("targets:\n  tenants: [t1, t2]\n"), 0o600))
	t.Setenv("C8Y_SETTINGS_DEFAULTS_DRY", "true")
	t.Setenv(EnvGitHubActions, "true")
	t.Setenv(EnvGitHubStepSummary, "")

	var err error
	stdout, _ := captureStdio(t, func() { err = runRoot(t, "run", manifest, "--github-summary=false") })
	require.NoError(t, err)
	assert.Regexp(t, `(?m)^::group::✓ t1 \d+\.\ds$`, stdout)
	assert.Regexp(t, `(?m)^::group::✓ t2 \d+\.\ds$`, stdout)
	assert.Equal(t, 2, strings.Count(stdout, "::endgroup::"))
}

// The layout depends on the terminal width only: the section column fits
// the longest section name on a wide terminal, and the bar goes first on a
// narrow one
func TestLiveLayoutFor(t *testing.T) {
	wide := layoutFor(140)
	assert.Equal(t, sectionNameWidth, wide.sectionWidth)
	assert.Equal(t, len(SectionCertificateRevocations), sectionNameWidth, "the longest section name")
	assert.True(t, wide.sectionBar)
	assert.True(t, layoutFor(90).sectionBar)
	assert.False(t, layoutFor(60).sectionBar)
	for _, width := range []int{60, 90, 140} {
		layout := layoutFor(width)
		assert.Less(t, layout.fixed(), width, "room is left for the domain at width %d", width)
	}
}

// The columns after the section don't move when targets run sections with
// names of different lengths
func TestLiveTargetColumnsHaveAFixedWidth(t *testing.T) {
	var out lockedBuffer
	view := newLiveView(&out, 120, true)
	tracker := newProgressTracker(targetsPhaseTitle, 2, nil)
	tracker.live = view.begin(tracker)
	targets := domainTargets(2)
	short := tracker.start(&targets[0])
	long := tracker.start(&targets[1])
	short.sectionStarted(SectionUsers, 3, 25)
	long.sectionStarted(SectionCertificateRevocations, 4, 25)
	time.Sleep(400 * time.Millisecond)
	tracker.live.end()

	text := ansiPattern.ReplaceAllString(string(out.Bytes()), "")
	var shortLine, longLine string
	for _, line := range strings.Split(text, "\n") {
		switch {
		case strings.Contains(line, " users "):
			shortLine = line
		case strings.Contains(line, SectionCertificateRevocations):
			longLine = line
		}
	}
	require.NotEmpty(t, shortLine, text)
	require.NotEmpty(t, longLine, text)
	column := func(line, part string) int { return runewidth.StringWidth(line[:strings.Index(line, part)]) }
	assert.Equal(t, column(shortLine, "3/25"), column(longLine, "4/25"), "the counts line up:\n%s\n%s", shortLine, longLine)
}

// A step shows a spinner with its title, and leaves its summary
func TestLiveStep(t *testing.T) {
	var out lockedBuffer
	view := newLiveView(&out, 80, true)
	done := view.step("Resolving 3 sources")
	time.Sleep(300 * time.Millisecond)
	done("Resolved 3 sources")
	done("again")

	text := ansiPattern.ReplaceAllString(string(out.Bytes()), "")
	assert.Contains(t, text, "Resolving 3 sources")
	assert.Regexp(t, `  ✓ Resolved 3 sources in \d+s\n$`, text)
	assert.NotContains(t, text, "again", "done runs once")
	assert.Nil(t, view.progress, "the line is gone")

	(*liveView)(nil).step("nothing")("ignored")
}

// The microservices phase leaves a final line which names it
func TestMicroservicesPhaseFinalLine(t *testing.T) {
	snap := progressSnapshot{title: microservicesPhaseTitle, total: 10, done: 10, elapsed: 8 * time.Second}
	assert.Equal(t, "✓ Microservices: 10 tenants in 8s", snap.finalLine())
	snap.title = targetsPhaseTitle
	assert.Equal(t, "✓ 10 tenants in 8s", snap.finalLine())
}
