package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"strings"
	"testing"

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

func TestPrompterAnswers(t *testing.T) {
	req := confirmRequest{Manifest: "tenant.yaml", Targets: childTargets(2)}
	for answer, want := range map[string]error{
		"y\n":   nil,
		"YES\n": nil,
		" y \n": nil,
		"\n":    errNotConfirmed,
		"n\n":   errNotConfirmed,
		"nope":  errNotConfirmed,
		"":      errNotConfirmed,
	} {
		t.Run(strings.TrimSpace(answer), func(t *testing.T) {
			var out bytes.Buffer
			p := &prompter{in: strings.NewReader(answer), out: &out, mode: confirmAuto}
			assert.Equal(t, want, p.Confirm(context.Background(), req))
			assert.Contains(t, out.String(), "Confirm (tenant-sync)")
		})
	}
}

func TestPrompterSkipsTheCurrentTenantOnly(t *testing.T) {
	current := confirmRequest{Manifest: "tenant.yaml", Targets: []Target{{Current: true}}}

	var out bytes.Buffer
	auto := &prompter{in: strings.NewReader(""), out: &out, mode: confirmAuto}
	assert.NoError(t, auto.Confirm(context.Background(), current))
	assert.Empty(t, out.String(), "no prompt for the current tenant")

	always := &prompter{in: strings.NewReader("n\n"), out: &out, mode: confirmAlways}
	assert.ErrorIs(t, always.Confirm(context.Background(), current), errNotConfirmed)
	assert.Contains(t, out.String(), "  the tenant of the session\n")

	// Child tenants of the tenants section are other tenants
	out.Reset()
	children := confirmRequest{Manifest: "tenant.yaml", Targets: []Target{{Current: true}}, ChildTenants: 2}
	assert.ErrorIs(t, auto.Confirm(context.Background(), children), errNotConfirmed)
	assert.Contains(t, out.String(), "Creates or updates first 2 child tenants of the tenants section")

	var never *prompter
	assert.NoError(t, never.Confirm(context.Background(), children))
}

func TestPrompterMessage(t *testing.T) {
	targets := append([]Target{{TenantID: "t1", Domain: "parent.example.com", Current: true}}, childTargets(10)...)
	req := confirmRequest{Manifest: "tenant.yaml", Host: "https://parent.example.com", Targets: targets, Sections: []string{"firmware", "software"}}

	p := &prompter{mode: confirmAuto}
	message := p.message(req)
	assert.Contains(t, message, "Apply tenant.yaml to 11 tenants on https://parent.example.com\n")
	assert.Contains(t, message, "  t1    parent.example.com  (current tenant)\n")
	assert.Contains(t, message, "  t100  tenant0.example.com\n")
	assert.NotContains(t, message, "t107", "the list stops after the limit")
	assert.Contains(t, message, "… and 3 more (--verbose lists all)")
	assert.Contains(t, message, "Sections: firmware, software\n")
	assert.True(t, strings.HasSuffix(message, `[y] Yes  [n] No  (default is "n"): `))
	assert.NotContains(t, message, "\x1b[", "no color unless enabled")

	p.verbose = true
	message = p.message(req)
	assert.Contains(t, message, "t109")
	assert.NotContains(t, message, "more (--verbose")

	p.color = true
	assert.Contains(t, p.message(req), "\x1b[1;32m?\x1b[0m")

	onlyTenants := p.message(confirmRequest{Manifest: "tenant.yaml", ChildTenants: 1})
	assert.Contains(t, onlyTenants, "Apply the tenants section of tenant.yaml\n")
	assert.Contains(t, onlyTenants, "Creates or updates 1 child tenant of the tenants section\n")
	assert.Contains(t, onlyTenants, "Sections: all\n")
}

// blockingReader never returns, like a terminal nobody answers on
type blockingReader struct{ done chan struct{} }

func (r blockingReader) Read([]byte) (int, error) {
	<-r.done
	return 0, io.EOF
}

func TestPrompterCancelled(t *testing.T) {
	reader := blockingReader{done: make(chan struct{})}
	defer close(reader.done)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	p := &prompter{in: reader, out: io.Discard, mode: confirmAlways}
	assert.ErrorIs(t, p.Confirm(ctx, confirmRequest{Manifest: "tenant.yaml"}), context.Canceled)
}

func TestConfirmRunBeforeAnythingIsChanged(t *testing.T) {
	manifest := &Manifest{Tenants: []ChildTenantSpec{{}, {}}}

	var got struct {
		targets      []Target
		childTenants int
		calls        int
	}
	s := &Syncer{Confirm: func(_ context.Context, targets []Target, childTenants int) error {
		got.targets, got.childTenants = targets, childTenants
		got.calls++
		return errNotConfirmed
	}}
	err := s.ApplyWithRetries(context.Background(), manifest, nil)
	assert.ErrorIs(t, err, errNotConfirmed)
	assert.Equal(t, 1, got.calls)
	assert.Equal(t, []Target{{Current: true}}, got.targets)
	assert.Equal(t, 2, got.childTenants)
	assert.Nil(t, s.confirmedTargets, "resolved again after the tenants section")
	assert.Empty(t, s.Results, "nothing applied")

	// Without the tenants section the targets are kept for the first attempt
	s.Confirm = func(context.Context, []Target, int) error { return nil }
	require.NoError(t, s.confirmRun(context.Background(), manifest, []string{SectionFirmware}))
	assert.Equal(t, []Target{{Current: true}}, s.confirmedTargets)

	// Only the tenants section: no targets
	s.confirmedTargets = nil
	s.Confirm = func(_ context.Context, targets []Target, childTenants int) error {
		got.targets, got.childTenants = targets, childTenants
		return nil
	}
	require.NoError(t, s.confirmRun(context.Background(), manifest, []string{SectionTenants}))
	assert.Empty(t, got.targets)
	assert.Equal(t, 2, got.childTenants)

	// Dry runs are never confirmed
	s.DryRun = true
	s.Confirm = func(context.Context, []Target, int) error { return errNotConfirmed }
	assert.NoError(t, s.confirmRun(context.Background(), manifest, nil))
}
