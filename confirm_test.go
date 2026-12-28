package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDetectConfirmMode(t *testing.T) {
	terminal := confirmInput{StdinTTY: true, StderrTTY: true}
	with := func(change func(*confirmInput)) confirmInput {
		in := terminal
		change(&in)
		return in
	}
	for _, tc := range []struct {
		name string
		in   confirmInput
		want confirmMode
	}{
		{name: "terminal", in: terminal, want: confirmAuto},
		{name: "force", in: with(func(in *confirmInput) { in.Force = true }), want: confirmNever},
		{name: "confirm", in: with(func(in *confirmInput) { in.Confirm = true }), want: confirmAlways},
		{name: "confirm wins over force", in: with(func(in *confirmInput) { in.Confirm, in.Force = true, true }), want: confirmAlways},
		{name: "dry run", in: with(func(in *confirmInput) { in.DryRun = true }), want: confirmNever},
		{name: "dry run with confirm", in: with(func(in *confirmInput) { in.DryRun, in.Confirm = true, true }), want: confirmNever},
		{name: "CI", in: with(func(in *confirmInput) { in.CI = true }), want: confirmNever},
		{name: "confirm in CI", in: with(func(in *confirmInput) { in.CI, in.Confirm = true, true }), want: confirmAlways},
		{name: "stdin not a terminal", in: with(func(in *confirmInput) { in.StdinTTY = false }), want: confirmNever},
		{name: "stderr not a terminal", in: with(func(in *confirmInput) { in.StderrTTY = false }), want: confirmNever},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := detectConfirmMode(tc.in)
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}

	_, err := detectConfirmMode(confirmInput{Confirm: true, StderrTTY: true})
	assert.ErrorContains(t, err, "--confirm needs a terminal")
}

func TestRuntimeConfirmSettings(t *testing.T) {
	env := map[string]string{EnvForce: "true", EnvConfirm: "1", EnvCIMode: "true"}
	runtime := runtimeFromLookup(func(key string) (string, bool) {
		v, ok := env[key]
		return v, ok
	})
	assert.True(t, runtime.Force)
	assert.True(t, runtime.Confirm)
	assert.True(t, runtime.CIMode)
}

func TestRunFlagsForceReplaceConfirm(t *testing.T) {
	cmd := newRunCmd()
	require.NoError(t, cmd.ParseFlags([]string{"-f", "--replace", "--confirm"}))
	for _, name := range []string{"force", "replace", "confirm"} {
		value, err := cmd.Flags().GetBool(name)
		require.NoError(t, err)
		assert.True(t, value, name)
	}
	assert.Equal(t, "f", cmd.Flags().Lookup("force").Shorthand)
}

func childTargets(n int) []Target {
	targets := make([]Target, n)
	for i := range targets {
		targets[i] = Target{TenantID: fmt.Sprintf("t%d", 100+i), Domain: fmt.Sprintf("tenant%d.example.com", i)}
	}
	return targets
}

func TestParseConfirmAnswer(t *testing.T) {
	for text, want := range map[string]confirmAnswer{
		"": answerYes, "y": answerYes, " YES ": answerYes,
		"a": answerYesToAll, "YesToAll": answerYesToAll,
		"n": answerNo, "No": answerNo,
		"l": answerNoToAll, "notoall": answerNoToAll,
	} {
		got, ok := parseConfirmAnswer(text)
		assert.True(t, ok, text)
		assert.Equal(t, want, got, text)
	}
	_, ok := parseConfirmAnswer("nope")
	assert.False(t, ok)
}

func TestPrompterAnswers(t *testing.T) {
	// The tenants section (job 1) and three targets (jobs 2 to 4)
	req := confirmRequest{Manifest: "tenant.yaml", Targets: childTargets(3), ChildTenants: 1}
	all := append(childTargets(3), Target{TenantID: "new"})
	for _, tc := range []struct {
		name, input string
		prompts     int
		skipTenants bool
		selected    []string
		err         error
	}{
		{name: "yes to each", input: "y\nyes\n\ny\n", prompts: 4, selected: []string{"t100", "t101", "t102", "new"}},
		{name: "yes to all", input: "a\n", prompts: 1, selected: []string{"t100", "t101", "t102", "new"}},
		{name: "no then yes to all", input: "y\nn\na\n", prompts: 3, selected: []string{"t101", "t102", "new"}},
		{name: "tenants section declined", input: "n\na\n", prompts: 2, skipTenants: true, selected: []string{"t100", "t101", "t102", "new"}},
		{name: "no to all keeps the confirmed jobs", input: "y\ny\nl\n", prompts: 3, selected: []string{"t100", "new"}},
		{name: "end of input is no to all", input: "y\ny\n", prompts: 3, selected: []string{"t100", "new"}},
		{name: "answer without a newline", input: "a", prompts: 1, selected: []string{"t100", "t101", "t102", "new"}},
		{name: "unknown answer is asked again", input: "nope\na\n", prompts: 2, selected: []string{"t100", "t101", "t102", "new"}},
		{name: "unknown answer at the end of input", input: "nope", prompts: 1, err: errNotConfirmed},
		{name: "no to each", input: "n\nn\nn\nn\n", prompts: 4, err: errNotConfirmed},
		{name: "no to all", input: "l\n", prompts: 1, err: errNotConfirmed},
		{name: "no answer", input: "", prompts: 1, err: errNotConfirmed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			p := &prompter{in: strings.NewReader(tc.input), out: &out, mode: confirmAuto}
			got, err := p.Confirm(context.Background(), req)
			assert.Equal(t, tc.prompts, strings.Count(out.String(), "? Confirm (job: "))
			if tc.err != nil {
				assert.ErrorIs(t, err, tc.err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.skipTenants, got.skipTenants)
			var selected []string
			for _, target := range got.selectTargets(all) {
				selected = append(selected, target.Label())
			}
			assert.Equal(t, tc.selected, selected)
		})
	}
}

func TestPrompterSkipsTheCurrentTenantOnly(t *testing.T) {
	current := confirmRequest{Manifest: "tenant.yaml", Host: "https://parent.example.com", Targets: []Target{{Current: true}}}

	var out bytes.Buffer
	auto := &prompter{in: strings.NewReader(""), out: &out, mode: confirmAuto}
	_, err := auto.Confirm(context.Background(), current)
	assert.NoError(t, err)
	assert.Empty(t, out.String(), "no prompt for the current tenant")

	// A single job has no overview: the same prompt as go-c8y-cli
	always := &prompter{in: strings.NewReader("n\n"), out: &out, mode: confirmAlways}
	_, err = always.Confirm(context.Background(), current)
	assert.ErrorIs(t, err, errNotConfirmed)
	assert.Equal(t, "? Confirm (job: 1)\n"+
		"Apply tenant.yaml on host parent.example.com\n"+
		"[y] Yes  [a] Yes to All  [n] No  [l] No to All (y) \n", out.String())

	// Child tenants of the tenants section are other tenants
	out.Reset()
	children := confirmRequest{Manifest: "tenant.yaml", Targets: []Target{{Current: true}}, ChildTenants: 2}
	_, err = auto.Confirm(context.Background(), children)
	assert.ErrorIs(t, err, errNotConfirmed)
	assert.Contains(t, out.String(), "Creates or updates first 2 child tenants of the tenants section")
	assert.Contains(t, out.String(), "? Confirm (job: 1)\nCreate or update 2 child tenants\n")

	var never *prompter
	_, err = never.Confirm(context.Background(), children)
	assert.NoError(t, err)
}

func TestTargetQuestion(t *testing.T) {
	req := confirmRequest{Manifest: "tenant.yaml", Host: "https://parent.example.com/"}
	for want, target := range map[string]Target{
		"Apply tenant.yaml on host a.example.com (tenant t1)":      {TenantID: "t1", Domain: "a.example.com"},
		"Apply tenant.yaml on tenant t2":                           {TenantID: "t2"},
		"Apply tenant.yaml on host parent.example.com (tenant t3)": {TenantID: "t3", Current: true},
		"Apply tenant.yaml on host parent.example.com":             {Current: true},
	} {
		assert.Equal(t, want, targetQuestion(req, target))
	}
	assert.Equal(t, "Apply tenant.yaml on the tenant of the session", targetQuestion(confirmRequest{Manifest: "tenant.yaml"}, Target{Current: true}))
}

func TestPrompterOverview(t *testing.T) {
	targets := append([]Target{{TenantID: "t1", Domain: "parent.example.com", Current: true}}, childTargets(10)...)
	req := confirmRequest{Manifest: "tenant.yaml", Host: "https://parent.example.com", Targets: targets, Sections: []string{"firmware", "software"}}

	p := &prompter{mode: confirmAuto}
	overview := p.overview(req)
	assert.Contains(t, overview, "Apply tenant.yaml to 11 tenants on https://parent.example.com\n")
	assert.Contains(t, overview, "  t1    parent.example.com  (current tenant)\n")
	assert.Contains(t, overview, "  t100  tenant0.example.com\n")
	assert.NotContains(t, overview, "t107", "the list stops after the limit")
	assert.Contains(t, overview, "… and 3 more (--verbose lists all)")
	assert.True(t, strings.HasSuffix(overview, "Sections: firmware, software\n"))
	assert.NotContains(t, overview, "\x1b[", "no color unless enabled")

	p.verbose = true
	overview = p.overview(req)
	assert.Contains(t, overview, "t109")
	assert.NotContains(t, overview, "more (--verbose")

	p.color = true
	assert.Contains(t, p.prompt(1, "Apply"), "\x1b[1;92m?\x1b[0m")
}

// blockingReader never returns, like a terminal nobody answers on
type blockingReader struct{ done chan struct{} }

func (r blockingReader) Read([]byte) (int, error) {
	<-r.done
	return 0, io.EOF
}

// Ctrl+C at the prompt reads like a run which was not confirmed, also when
// earlier jobs were confirmed, and still matches the context error
func TestPrompterCancelled(t *testing.T) {
	for name, answers := range map[string]string{"first job": "", "after a confirmed job": "y\n"} {
		t.Run(name, func(t *testing.T) {
			terminal := blockingReader{done: make(chan struct{})}
			defer close(terminal.done)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			// Cancelled once the question which is not answered is shown
			questions := strings.Count(answers, "\n") + 1
			out := writerFunc(func(p []byte) (int, error) {
				if strings.Contains(string(p), fmt.Sprintf("Confirm (job: %d)", questions)) {
					cancel()
				}
				return len(p), nil
			})
			p := &prompter{in: io.MultiReader(strings.NewReader(answers), terminal), out: out, mode: confirmAlways}
			_, err := p.Confirm(ctx, confirmRequest{Manifest: "tenant.yaml", Targets: childTargets(2)})
			assert.EqualError(t, err, "the run was not confirmed, so nothing was changed")
			assert.ErrorIs(t, err, context.Canceled)
			assert.ErrorIs(t, err, errNotConfirmed)
			assert.Equal(t, exitError, exitCode(err))

			var report bytes.Buffer
			require.NoError(t, writeEarlyFailureReport(&report, ReportFormatJSON, nil, "tenant.yaml", time.Now(), false, err))
			assert.Contains(t, report.String(), `"error": "the run was not confirmed, so nothing was changed"`)
		})
	}
}

// writerFunc is a writer which calls the function
type writerFunc func(p []byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

// A run which is interrupted after it was confirmed does not claim that
// nothing was changed
func TestCancelledAfterConfirmation(t *testing.T) {
	f := newFakeC8y(t)
	f.JSON("GET /tenant/currentTenant", http.StatusOK, map[string]any{"name": "t1", "domainName": "t1.example.com"})
	f.JSON("GET /tenant/tenants/t2", http.StatusOK, map[string]any{"id": "t2", "domain": "t2.example.com"})
	s := newFakeSyncer(t, f)
	s.Targets = &TargetsSpec{Tenants: []string{"t1", "t2"}, Workers: intPtr(2)}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	p := &prompter{in: strings.NewReader("a\n"), out: io.Discard, mode: confirmAuto}
	s.Confirm = func(ctx context.Context, req confirmRequest) (confirmation, error) {
		defer cancel()
		return p.Confirm(ctx, req)
	}
	manifest := &Manifest{Commands: []CommandGroupSpec{{Name: "first", Actions: []string{"echo a"}}}}
	err := s.ApplyWithRetries(ctx, manifest, []string{SectionCommands})
	assert.ErrorIs(t, err, context.Canceled)
	assert.NotErrorIs(t, err, errNotConfirmed)
	assert.NotContains(t, err.Error(), "nothing was changed")
}

func TestConfirmRunBeforeAnythingIsChanged(t *testing.T) {
	manifest := &Manifest{Tenants: []ChildTenantSpec{{}, {}}}

	var got struct {
		targets      []Target
		childTenants int
		calls        int
	}
	record := func(result confirmation, err error) func(context.Context, confirmRequest) (confirmation, error) {
		return func(_ context.Context, req confirmRequest) (confirmation, error) {
			got.targets, got.childTenants = req.Targets, req.ChildTenants
			got.calls++
			return result, err
		}
	}
	s := &Syncer{Confirm: record(confirmation{}, errNotConfirmed)}
	err := s.ApplyWithRetries(context.Background(), manifest, nil)
	assert.ErrorIs(t, err, errNotConfirmed)
	assert.Equal(t, 1, got.calls)
	assert.Equal(t, []Target{{Current: true}}, got.targets)
	assert.Equal(t, 2, got.childTenants)
	assert.Empty(t, s.Results, "nothing applied")

	// The targets are resolved again after the tenants section
	s.Confirm = record(confirmation{}, nil)
	only, err := s.confirmRun(context.Background(), manifest, nil)
	require.NoError(t, err)
	assert.Empty(t, only, "all sections")
	assert.Nil(t, s.confirmedTargets)

	// Without the tenants section they are kept for the first attempt, also
	// when the user declined the section
	only, err = s.confirmRun(context.Background(), manifest, []string{SectionFirmware})
	require.NoError(t, err)
	assert.Equal(t, []string{SectionFirmware}, only)
	assert.Equal(t, []Target{{Current: true}}, s.confirmedTargets)

	s.confirmedTargets = nil
	s.Confirm = record(confirmation{skipTenants: true}, nil)
	only, err = s.confirmRun(context.Background(), manifest, nil)
	require.NoError(t, err)
	assert.False(t, sectionEnabled(only, SectionTenants))
	assert.Equal(t, targetSections(nil), only)
	assert.Equal(t, []Target{{Current: true}}, s.confirmedTargets)

	// Only the tenants section: no targets
	s.confirmedTargets = nil
	s.Confirm = record(confirmation{}, nil)
	_, err = s.confirmRun(context.Background(), manifest, []string{SectionTenants})
	require.NoError(t, err)
	assert.Empty(t, got.targets)
	assert.Equal(t, 2, got.childTenants)

	// Dry runs are never confirmed
	s.DryRun = true
	s.Confirm = record(confirmation{}, errNotConfirmed)
	_, err = s.confirmRun(context.Background(), manifest, nil)
	assert.NoError(t, err)
}

func TestDeclinedTargetIsNotApplied(t *testing.T) {
	f := newFakeC8y(t)
	f.JSON("GET /tenant/currentTenant", http.StatusOK, map[string]any{"name": "t1", "domainName": "t1.example.com"})
	f.JSON("GET /tenant/tenants/t2", http.StatusOK, map[string]any{"id": "t2", "domain": "t2.example.com"})
	s := newFakeSyncer(t, f)
	s.Targets = &TargetsSpec{Tenants: []string{"t1", "t2"}}

	var out bytes.Buffer
	p := &prompter{in: strings.NewReader("y\nn\n"), out: &out, mode: confirmAuto}
	s.Confirm = func(ctx context.Context, req confirmRequest) (confirmation, error) {
		req.Manifest = "tenant.yaml"
		return p.Confirm(ctx, req)
	}
	manifest := &Manifest{Commands: []CommandGroupSpec{{Name: "first", Actions: []string{"echo a"}}}}
	require.NoError(t, s.ApplyWithRetries(context.Background(), manifest, []string{SectionCommands}))

	assert.Contains(t, out.String(), "? Confirm (job: 2)\nApply tenant.yaml on host t2.example.com (tenant t2)\n")
	assert.Contains(t, out.String(), "Skipping 1 of 2 jobs")
	assert.Equal(t, []string{"t1"}, s.attempt.targets, "t2 is left out")
	require.Len(t, s.Results, 1)
}

func TestConfirmRunWithTargetsTheRunCreates(t *testing.T) {
	children := []ChildTenantSpec{{Domain: "new.example.com", Company: "New"}}
	for _, tc := range []struct {
		name     string
		targets  *TargetsSpec
		children []ChildTenantSpec
		only     []string
		known    []string
		created  []string
		err      string
	}{
		{name: "by domain", targets: &TargetsSpec{Tenants: []string{" New.example.com "}}, children: children, created: []string{"new.example.com"}},
		{name: "with an existing target", targets: &TargetsSpec{Tenants: []string{"t1", "new.example.com"}}, children: children, known: []string{"t1"}, created: []string{"new.example.com"}},
		{name: "all children", targets: &TargetsSpec{AllChildren: true}, children: children, created: []string{"new.example.com"}},
		{name: "selector", targets: &TargetsSpec{Selector: &TenantSelector{Domain: "new.*"}}, children: children, created: []string{"new.example.com"}},
		{name: "selector which matches nothing", targets: &TargetsSpec{Selector: &TenantSelector{Domain: "other.*"}}, children: children, err: "targets did not match any tenant"},
		{name: "current tenant only", children: children, known: []string{"current"}},
		{name: "domain nobody creates", targets: &TargetsSpec{Tenants: []string{"typo.example.com"}}, children: children, err: `no tenant found with domain "typo.example.com"`},
		{name: "tenants section not run", targets: &TargetsSpec{Tenants: []string{"new.example.com"}}, children: children, only: []string{SectionCommands}, err: `no tenant found with domain "new.example.com"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeC8y(t)
			f.JSON("GET /tenant/currentTenant", http.StatusOK, map[string]any{"name": "t1", "domainName": "t1.example.com"})
			f.JSON("GET /tenant/tenants", http.StatusOK, map[string]any{"tenants": []any{}})
			s := newFakeSyncer(t, f)
			var got confirmRequest
			s.Confirm = func(_ context.Context, req confirmRequest) (confirmation, error) {
				got = req
				return confirmation{}, nil
			}
			_, err := s.confirmRun(context.Background(), &Manifest{Tenants: tc.children, Targets: tc.targets}, tc.only)
			if tc.err != "" {
				assert.ErrorContains(t, err, tc.err)
				return
			}
			require.NoError(t, err)
			var known []string
			for _, target := range got.Targets {
				known = append(known, target.Label())
			}
			assert.Equal(t, tc.known, known)
			assert.Equal(t, tc.created, got.NewTargets)
		})
	}
}

// Declining the tenants section leaves its new tenants out of every attempt
func TestDeclinedTenantsSectionSkipsItsTargets(t *testing.T) {
	f := newFakeC8y(t)
	f.JSON("GET /tenant/currentTenant", http.StatusOK, map[string]any{"name": "t1", "domainName": "t1.example.com"})
	f.JSON("GET /tenant/tenants", http.StatusOK, map[string]any{"tenants": []any{}})
	s := newFakeSyncer(t, f)
	s.RetryFailed = 1
	s.Confirm = func(context.Context, confirmRequest) (confirmation, error) {
		return confirmation{skipTenants: true}, nil
	}
	manifest := &Manifest{
		Tenants:  []ChildTenantSpec{{Domain: "new.example.com"}},
		Targets:  &TargetsSpec{Tenants: []string{"t1", "new.example.com"}},
		Commands: []CommandGroupSpec{{Name: "first", Actions: []string{"exit 1"}}},
	}
	err := s.ApplyWithRetries(context.Background(), manifest, []string{SectionTenants, SectionCommands})
	if err != nil {
		assert.NotContains(t, err.Error(), "no tenant found")
	}
	assert.Equal(t, []string{"t1"}, s.attempt.targets)
	require.Len(t, s.Results, 1)
	assert.Equal(t, 2, s.Results[0].Attempts, "the retry ran")
	assert.Empty(t, f.Requests(http.MethodPost, "/tenant/tenants"))
}

func TestPrompterNamesTheNewTenants(t *testing.T) {
	req := confirmRequest{Manifest: "tenant.yaml", Host: "https://parent.example.com", ChildTenants: 1, NewTargets: []string{"new.example.com"}}
	assert.Equal(t, "Create or update 1 child tenant on host parent.example.com, then apply tenant.yaml to new.example.com", tenantsQuestion(req))

	p := &prompter{mode: confirmAuto}
	req.Targets = childTargets(7)
	req.NewTargets = []string{"new1.example.com", "new2.example.com"}
	overview := p.overview(req)
	assert.Contains(t, overview, "Apply tenant.yaml to 9 tenants")
	assert.Contains(t, overview, "  new1.example.com  (created by this run)\n")
	assert.NotContains(t, overview, "new2")
	assert.Contains(t, overview, "… and 1 more")
}
