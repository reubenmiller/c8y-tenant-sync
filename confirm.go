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

// errNotConfirmed is returned when the user confirms no part of the run
var errNotConfirmed = errors.New("the run was not confirmed, so nothing was changed")

// promptCancelledError is returned when the run is cancelled (Ctrl+C) while
// it waits for an answer. It reads like errNotConfirmed, since nothing was
// changed yet, and still matches the context error which caused it.
type promptCancelledError struct{ cause error }

func (e *promptCancelledError) Error() string { return errNotConfirmed.Error() }

func (e *promptCancelledError) Unwrap() []error { return []error{errNotConfirmed, e.cause} }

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
	// NewTargets are the domains of the child tenants which the tenants
	// section creates and the manifest is then applied to
	NewTargets []string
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

// confirmation holds the parts of a run the user did not confirm. The zero
// value confirms everything.
type confirmation struct {
	// skipTenants leaves out the tenants section
	skipTenants bool
	// skipTargets are the labels of the targets to leave out
	skipTargets map[string]bool
}

// selectTargets keeps the targets which were not declined. The tenants which
// the tenants section creates are confirmed together with that section.
func (c confirmation) selectTargets(targets []Target) []Target {
	if len(c.skipTargets) == 0 {
		return targets
	}
	var selected []Target
	for _, target := range targets {
		if !c.skipTargets[target.Label()] {
			selected = append(selected, target)
		}
	}
	return selected
}

// confirmListLimit is the number of tenants the prompt lists (all with
// --verbose)
const confirmListLimit = 8

// confirmAnswer is an answer to a prompt, with the go-c8y-cli meanings
type confirmAnswer int

const (
	// answerYes confirms the job
	answerYes confirmAnswer = iota + 1
	// answerYesToAll confirms the job and all remaining ones
	answerYesToAll
	// answerNo skips the job
	answerNo
	// answerNoToAll skips the job and all remaining ones
	answerNoToAll
)

// parseConfirmAnswer reads an answer, which is not case-sensitive. An empty
// answer is the default (yes). ok is false for an unknown answer.
func parseConfirmAnswer(text string) (answer confirmAnswer, ok bool) {
	switch strings.ToLower(strings.TrimSpace(text)) {
	case "", "y", "yes":
		return answerYes, true
	case "a", "yestoall":
		return answerYesToAll, true
	case "n", "no":
		return answerNo, true
	case "l", "notoall":
		return answerNoToAll, true
	}
	return 0, false
}

// prompter asks the user to confirm a run, with the same prompt and answers
// as the go-c8y-cli confirmations. It reads the answers from in and writes
// to out, which is the terminal itself: the masked output only passes on
// complete lines.
type prompter struct {
	in      io.Reader
	out     io.Writer
	mode    confirmMode
	color   bool
	verbose bool
}

// Confirm asks about each part (job) of the run: the tenants section, then
// each target. All questions are asked before anything is changed. It
// returns what to leave out, errNotConfirmed when no job is confirmed, and a
// promptCancelledError when the run is cancelled (Ctrl+C) while it waits.
func (p *prompter) Confirm(ctx context.Context, req confirmRequest) (confirmation, error) {
	result := confirmation{}
	if p == nil || p.mode == confirmNever {
		return result, nil
	}
	if p.mode == confirmAuto && !req.changesOtherTenants() {
		return result, nil
	}

	// skip leaves the job out of the run
	type job struct {
		question string
		skip     func()
	}
	var jobs []job
	if req.ChildTenants > 0 {
		jobs = append(jobs, job{
			question: tenantsQuestion(req),
			skip:     func() { result.skipTenants = true },
		})
	}
	result.skipTargets = map[string]bool{}
	for _, target := range req.Targets {
		label := target.Label()
		jobs = append(jobs, job{
			question: targetQuestion(req, target),
			skip:     func() { result.skipTargets[label] = true },
		})
	}

	if len(jobs) > 1 {
		fmt.Fprint(p.out, p.overview(req))
	}
	in := bufio.NewReader(p.in)
	confirmed := 0
	for i := range jobs {
		answer, err := p.ask(ctx, in, i+1, jobs[i].question)
		if err != nil {
			return confirmation{}, err
		}
		if answer == answerYesToAll {
			confirmed += len(jobs) - i
			break
		}
		if answer == answerNoToAll {
			for _, remaining := range jobs[i:] {
				remaining.skip()
			}
			break
		}
		if answer == answerNo {
			jobs[i].skip()
			continue
		}
		confirmed++
	}
	fmt.Fprintln(p.out)
	if confirmed == 0 {
		return confirmation{}, errNotConfirmed
	}
	if skipped := len(jobs) - confirmed; skipped > 0 {
		fmt.Fprintf(p.out, "Skipping %d of %d jobs which were not confirmed\n", skipped, len(jobs))
	}
	return result, nil
}

// ask prompts for one job until the answer is a known one. The end of the
// input without an answer (Ctrl+D) is a no to all.
func (p *prompter) ask(ctx context.Context, in *bufio.Reader, id int, question string) (confirmAnswer, error) {
	type input struct {
		line string
		err  error
	}
	for {
		fmt.Fprint(p.out, p.prompt(id, question))
		read := make(chan input, 1)
		go func() {
			line, err := in.ReadString('\n')
			read <- input{line, err}
		}()
		select {
		case <-ctx.Done():
			fmt.Fprintln(p.out)
			return 0, &promptCancelledError{cause: ctx.Err()}
		case got := <-read:
			if got.err != nil && strings.TrimSpace(got.line) == "" {
				fmt.Fprintln(p.out)
				return answerNoToAll, nil
			}
			if answer, ok := parseConfirmAnswer(got.line); ok {
				return answer, nil
			}
			fmt.Fprintf(p.out, "Unknown answer %q: enter y, a, n or l\n", strings.TrimSpace(got.line))
			if got.err != nil {
				return answerNoToAll, nil
			}
		}
	}
}

// style colors the text when colors are enabled
func (p *prompter) style(code, text string) string {
	if !p.color {
		return text
	}
	return "\x1b[" + code + "m" + text + "\x1b[0m"
}

// prompt is the text of one question, laid out like the go-c8y-cli prompt
func (p *prompter) prompt(id int, question string) string {
	return p.style("1;92", "?") + " " +
		p.style("1", fmt.Sprintf("Confirm (job: %d)", id)) + "\n" +
		p.style("1", question) + "\n" +
		p.style("2", "[y] Yes  [a] Yes to All  [n] No  [l] No to All") + " (y) "
}

// tenantsQuestion describes the job of the tenants section
func tenantsQuestion(req confirmRequest) string {
	question := fmt.Sprintf("Create or update %d child %s", req.ChildTenants, plural(req.ChildTenants, "tenant", "tenants"))
	if host := hostName(req.Host); host != "" {
		question += " on host " + host
	}
	if count := len(req.NewTargets); count > confirmListLimit {
		question += fmt.Sprintf(", then apply %s to %d new tenants", req.Manifest, count)
	} else if count > 0 {
		question += ", then apply " + req.Manifest + " to " + strings.Join(req.NewTargets, ", ")
	}
	return question
}

// targetQuestion describes the job of a target, naming the tenant like
// go-c8y-cli does: "on host <host> (tenant <id>)"
func targetQuestion(req confirmRequest, target Target) string {
	question := "Apply " + req.Manifest
	host := strings.TrimSpace(target.Domain)
	if host == "" && target.Current {
		host = hostName(req.Host)
	}
	switch {
	case host != "" && target.TenantID != "":
		return fmt.Sprintf("%s on host %s (tenant %s)", question, host, target.TenantID)
	case host != "":
		return question + " on host " + host
	case target.TenantID != "":
		return question + " on tenant " + target.TenantID
	}
	return question + " on the tenant of the session"
}

// hostName is the host of an address, without the scheme and path
func hostName(address string) string {
	if _, rest, ok := strings.Cut(address, "://"); ok {
		address = rest
	}
	host, _, _ := strings.Cut(address, "/")
	return host
}

// overview lists everything the run is about to change. It is shown once,
// before the first question, so "Yes to All" is an informed answer.
func (p *prompter) overview(req confirmRequest) string {
	var b strings.Builder
	scope := ""
	if req.Host != "" {
		scope = " on " + req.Host
	}
	if count := len(req.Targets) + len(req.NewTargets); count > 0 {
		fmt.Fprintf(&b, "Apply %s to %d %s%s\n", req.Manifest, count, plural(count, "tenant", "tenants"), scope)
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
			line += "  " + p.style("2", "(current tenant)")
		}
		b.WriteString("  " + line + "\n")
	}
	newTargets := req.NewTargets
	if !p.verbose {
		newTargets = newTargets[:min(len(newTargets), confirmListLimit-len(shown))]
	}
	for _, domain := range newTargets {
		b.WriteString("  " + domain + "  " + p.style("2", "(created by this run)") + "\n")
	}
	if hidden := len(req.Targets) - len(shown) + len(req.NewTargets) - len(newTargets); hidden > 0 {
		b.WriteString("  " + p.style("2", fmt.Sprintf("… and %d more (--verbose lists all)", hidden)) + "\n")
	}

	if req.ChildTenants > 0 {
		fmt.Fprintf(&b, "Creates or updates first %d child %s of the tenants section\n", req.ChildTenants, plural(req.ChildTenants, "tenant", "tenants"))
	}
	if len(req.Sections) > 0 {
		fmt.Fprintf(&b, "Sections: %s\n", strings.Join(req.Sections, ", "))
	} else {
		b.WriteString("Sections: all\n")
	}
	return b.String()
}

// confirmRun asks for the confirmation of the run (see Syncer.Confirm) and
// returns the sections to run: the only filter, without the tenants section
// when it was declined. Declined targets are left out by every attempt.
//
// The targets are resolved before anything is changed. When the tenants
// section runs first, the targets it creates are named by their domain, and
// the first attempt resolves the targets again.
func (s *Syncer) confirmRun(ctx context.Context, manifest *Manifest, only []string) ([]string, error) {
	if s.Confirm == nil || s.DryRun {
		return only, nil
	}
	var req confirmRequest
	var children []ChildTenantSpec
	if sectionEnabled(only, SectionTenants) {
		children = manifest.Tenants
	}
	req.ChildTenants = len(children)
	if !onlySections(only, SectionTenants) {
		spec := s.Targets
		if spec == nil {
			spec = manifest.Targets
		}
		var created []string
		for _, child := range children {
			created = append(created, child.Domain)
		}
		targets, err := s.resolveTargets(ctx, spec, created...)
		if err != nil {
			return nil, err
		}
		req.Targets = targets
		req.NewTargets = newTargetDomains(spec, children, targets)
		if len(req.Targets) == 0 && len(req.NewTargets) == 0 {
			return nil, errNoTargets
		}
	}
	confirmed, err := s.Confirm(ctx, req)
	if err != nil {
		return nil, err
	}
	s.confirmation = confirmed
	if confirmed.skipTenants {
		only = targetSections(only)
		s.declinedDomains = req.NewTargets
	}
	if confirmed.skipTenants || len(children) == 0 {
		s.confirmedTargets = req.Targets
	}
	return only, nil
}
