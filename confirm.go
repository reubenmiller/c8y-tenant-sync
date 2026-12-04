package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
)

// The go-c8y-cli settings for confirmations. Extensions see them when they
// are set in the environment (c8y does not pass on its own flags for them)
const (
	// EnvForce skips confirmations, like the go-c8y-cli --force flag
	EnvForce = "C8Y_SETTINGS_DEFAULTS_FORCE"
	// EnvConfirm always asks for confirmation, like the go-c8y-cli --confirm
	// flag
	EnvConfirm = "C8Y_SETTINGS_DEFAULTS_CONFIRM"
	// EnvCIMode is the go-c8y-cli CI mode, in which nothing is confirmed
	EnvCIMode = "C8Y_SETTINGS_CI"
)

// confirmMode says whether a run asks before it changes tenants
type confirmMode int

const (
	// confirmNever runs without asking
	confirmNever confirmMode = iota
	// confirmAuto asks when the run changes other tenants than the current
	// one (targets or child tenants)
	confirmAuto
	// confirmAlways asks before every run
	confirmAlways
)

// confirmInput is what the confirm mode is chosen from
type confirmInput struct {
	// Force skips the confirmation (--force or EnvForce)
	Force bool
	// Confirm always asks (--confirm or EnvConfirm). It wins over Force, as
	// in go-c8y-cli
	Confirm bool
	DryRun  bool
	// StdinTTY and StderrTTY report whether the prompt can be answered
	StdinTTY  bool
	StderrTTY bool
	// CI is set in CI jobs and in the go-c8y-cli CI mode
	CI bool
}

// detectConfirmMode chooses whether the run asks before it changes the
// tenants. A dry run changes nothing and is never confirmed. --confirm needs
// a terminal to answer on. Otherwise a run without a terminal, in CI or with
// --force runs without asking, so scripts and pipelines need no flag.
func detectConfirmMode(in confirmInput) (confirmMode, error) {
	if in.DryRun {
		return confirmNever, nil
	}
	if in.Confirm {
		if !in.StdinTTY || !in.StderrTTY {
			return confirmNever, errors.New("--confirm needs a terminal to answer on (stdin and stderr); use --force to run without confirmation")
		}
		return confirmAlways, nil
	}
	if in.Force || in.CI || !in.StdinTTY || !in.StderrTTY {
		return confirmNever, nil
	}
	return confirmAuto, nil
}

// errNotConfirmed is returned when the user does not confirm the run
var errNotConfirmed = errors.New("the run was not confirmed, so nothing was changed")

// confirmRequest describes what a run is about to change
type confirmRequest struct {
	// Manifest is the display name of the manifest
	Manifest string
	// Host is the address of the session
	Host string
	// Targets are the tenants the manifest is applied to (none when only
	// the tenants section runs)
	Targets []Target
	// ChildTenants is the number of child tenants the tenants section
	// creates or updates first (0 when the section does not run)
	ChildTenants int
	// Sections are the sections given with --only (empty for all)
	Sections []string
}

// changesOtherTenants reports whether the run changes other tenants than
// the current one
func (r confirmRequest) changesOtherTenants() bool {
	if r.ChildTenants > 0 {
		return true
	}
	for _, target := range r.Targets {
		if !target.Current {
			return true
		}
	}
	return false
}

// confirmListLimit is the number of tenants the prompt lists (all with
// --verbose)
const confirmListLimit = 8

// prompter asks the user to confirm a run, in the style of the go-c8y-cli
// confirmations. It reads the answer from in and writes to out, which is the
// terminal itself: the masked output only passes on complete lines.
type prompter struct {
	in      io.Reader
	out     io.Writer
	mode    confirmMode
	color   bool
	verbose bool
}

// Confirm asks whether to go ahead with the run. It returns nil when the
// user answers yes or no confirmation is needed, errNotConfirmed for any
// other answer, and the context error when the run is cancelled (Ctrl+C)
// while it waits.
func (p *prompter) Confirm(ctx context.Context, req confirmRequest) error {
	if p == nil || p.mode == confirmNever {
		return nil
	}
	if p.mode == confirmAuto && !req.changesOtherTenants() {
		return nil
	}
	fmt.Fprint(p.out, p.message(req))

	answer := make(chan string, 1)
	go func() {
		line, _ := bufio.NewReader(p.in).ReadString('\n')
		answer <- line
	}()
	select {
	case <-ctx.Done():
		fmt.Fprintln(p.out)
		return ctx.Err()
	case line := <-answer:
		fmt.Fprintln(p.out)
		switch strings.ToLower(strings.TrimSpace(line)) {
		case "y", "yes":
			return nil
		}
		return errNotConfirmed
	}
}

// message is the prompt text, ending with the question for the answer
func (p *prompter) message(req confirmRequest) string {
	style := func(code, text string) string {
		if !p.color {
			return text
		}
		return "\x1b[" + code + "m" + text + "\x1b[0m"
	}
	var b strings.Builder
	b.WriteString(style("1;32", "?") + " " + style("1", "Confirm (tenant-sync)") + "\n")

	scope := ""
	if req.Host != "" {
		scope = " on " + req.Host
	}
	if len(req.Targets) > 0 {
		fmt.Fprintf(&b, "Apply %s to %d %s%s\n", req.Manifest, len(req.Targets), plural(len(req.Targets), "tenant", "tenants"), scope)
	} else {
		fmt.Fprintf(&b, "Apply the tenants section of %s%s\n", req.Manifest, scope)
	}

	shown := req.Targets
	if !p.verbose && len(shown) > confirmListLimit {
		shown = shown[:confirmListLimit]
	}
	idWidth := 0
	for _, target := range shown {
		idWidth = max(idWidth, len(target.Label()))
	}
	for _, target := range shown {
		if target.TenantID == "" {
			// The current tenant when no targets are configured: its ID is
			// not looked up
			b.WriteString("  the tenant of the session\n")
			continue
		}
		line := fmt.Sprintf("%-*s", idWidth, target.Label())
		if detail := target.shortDetail(); detail != "" {
			line += "  " + detail
		}
		line = strings.TrimRight(line, " ")
		if target.Current {
			line += "  " + style("2", "(current tenant)")
		}
		b.WriteString("  " + line + "\n")
	}
	if hidden := len(req.Targets) - len(shown); hidden > 0 {
		b.WriteString("  " + style("2", fmt.Sprintf("… and %d more (--verbose lists all)", hidden)) + "\n")
	}

	if req.ChildTenants > 0 {
		verb := "Creates or updates"
		if len(req.Targets) > 0 {
			verb += " first"
		}
		fmt.Fprintf(&b, "%s %d child %s of the tenants section\n", verb, req.ChildTenants, plural(req.ChildTenants, "tenant", "tenants"))
	}
	if len(req.Sections) > 0 {
		fmt.Fprintf(&b, "Sections: %s\n", strings.Join(req.Sections, ", "))
	} else {
		b.WriteString("Sections: all\n")
	}
	b.WriteString(style("2", `[y] Yes  [n] No  (default is "n")`) + ": ")
	return b.String()
}

// confirmRun asks for the confirmation of the run (see Syncer.Confirm). The
// targets are resolved for it before anything is changed. When the tenants
// section runs first, the first attempt resolves them again, since the
// section may create tenants which the targets select.
func (s *Syncer) confirmRun(ctx context.Context, manifest *Manifest, only []string) error {
	if s.Confirm == nil || s.DryRun {
		return nil
	}
	childTenants := 0
	if sectionEnabled(only, SectionTenants) {
		childTenants = len(manifest.Tenants)
	}
	var targets []Target
	if !onlySections(only, SectionTenants) {
		spec := s.Targets
		if spec == nil {
			spec = manifest.Targets
		}
		resolved, err := s.resolveTargets(ctx, spec)
		if err != nil {
			return err
		}
		targets = resolved
		if childTenants == 0 {
			s.confirmedTargets = resolved
		}
	}
	return s.Confirm(ctx, targets, childTenants)
}
