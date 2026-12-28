package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// MaxRetryFailed is the highest accepted --retry-failed
const MaxRetryFailed = 10

// defaultRetryDelay is the default wait before the first retry of a run
// (--retry-failed-delay), doubled for each further retry up to maxRetryDelay
const (
	defaultRetryDelay = 30 * time.Second
	maxRetryDelay     = 5 * time.Minute
)

// retryPlan selects what a retry of a run applies again: the sections of
// each target which failed or were never reached. Sections compare the
// tenant with the manifest, so the items which succeeded before are found
// unchanged and only the failed ones change.
//
// A nil plan is the first attempt, which applies everything selected by
// --only.
type retryPlan struct {
	// tenants applies the tenants section again
	tenants bool
	// targets holds the sections to apply again by target label. nil
	// applies every target with the sections selected by --only (the
	// targets were never resolved).
	targets map[string][]string
	// commands holds, by target label, the command groups to run again
	// and the first action of each (the failed one). The actions which
	// succeeded are not run again. A target without an entry runs all
	// groups (its commands section was never reached).
	commands map[string]map[string]int
	// final holds the failed items which are never retried, by target
	// label and section/item key
	final map[string]map[string]bool
}

// appliesTenants reports whether the attempt applies the tenants section
func (p *retryPlan) appliesTenants(only []string) bool {
	if p == nil {
		return sectionEnabled(only, SectionTenants)
	}
	return p.tenants
}

// onlyTenants reports whether the attempt applies nothing but the tenants
// section, so the targets are not resolved
func (p *retryPlan) onlyTenants(only []string) bool {
	if p == nil {
		return onlySections(only, SectionTenants)
	}
	return p.targets != nil && len(p.targets) == 0
}

// selectTargets keeps the targets which the attempt applies again
func (p *retryPlan) selectTargets(targets []Target) []Target {
	if p == nil || p.targets == nil {
		return targets
	}
	var selected []Target
	for _, target := range targets {
		if _, ok := p.targets[target.Label()]; ok {
			selected = append(selected, target)
		}
	}
	return selected
}

// targetSections returns the sections the attempt applies to a target
func (p *retryPlan) targetSections(label string, only []string) []string {
	if p == nil || p.targets == nil {
		return only
	}
	return p.targets[label]
}

// sections returns every section the attempt applies to any target (used
// to scope the credentials of other tenants)
func (p *retryPlan) sections(only []string) []string {
	if p == nil || p.targets == nil {
		return only
	}
	var all []string
	for _, sections := range p.targets {
		for _, section := range sections {
			if !slices.Contains(all, section) {
				all = append(all, section)
			}
		}
	}
	return all
}

// commandStart returns the index of the first action of a command group
// which the attempt runs, and whether the group runs at all
func (p *retryPlan) commandStart(label, group string) (int, bool) {
	if p == nil || p.commands == nil {
		return 0, true
	}
	groups, ok := p.commands[label]
	if !ok {
		return 0, true
	}
	start, ok := groups[group]
	return start, ok
}

// isFinal reports whether an item failed in an earlier attempt in a way
// which is never retried
func (p *retryPlan) isFinal(label, section, item string) bool {
	return p != nil && p.final[label][section+"\x00"+item]
}

// attemptState records how far an attempt of a run got
type attemptState struct {
	// mu guards sections, which the targets of an attempt record into
	mu sync.Mutex

	// tenantsRan is set once the tenants section ran, and tenantsErr is the
	// error which stopped it
	tenantsRan bool
	tenantsErr error
	// resolved is set once the targets were resolved, and targets are the
	// labels of those the attempt applied, in order
	resolved bool
	targets  []string
	// sections holds, by target label, the sections which ran and the
	// error which stopped each (nil when it ran to the end)
	sections map[string]map[string]error
	// stopped is the error which stopped the attempt before the targets
	// (only set with ContinueOnError, where the errors of the targets are kept
	// apart)
	stopped error
}

func (a *attemptState) tenantsDone(err error) {
	if a != nil {
		a.tenantsRan, a.tenantsErr = true, err
	}
}

func (a *attemptState) targetsResolved(targets []Target) {
	if a == nil {
		return
	}
	a.resolved = true
	a.targets = a.targets[:0]
	for _, target := range targets {
		a.targets = append(a.targets, target.Label())
	}
}

func (a *attemptState) sectionDone(target *Target, section string, err error) {
	if a == nil || target == nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.sections == nil {
		a.sections = map[string]map[string]error{}
	}
	label := target.Label()
	if a.sections[label] == nil {
		a.sections[label] = map[string]error{}
	}
	a.sections[label][section] = err
}

// ApplyWithRetries applies the manifest, then applies the parts which failed
// again, up to RetryFailed times, waiting longer before each retry. Only the
// sections with failed items (or which an error stopped before they ran)
// run again, and only for the targets they failed in.
//
// Never retried: a run stopped by a failing pre hook or by cancellation,
// failed hooks, and microservices which didn't become ready (the retry would
// upload a version which just failed to start). Hooks around the sections
// which run again run again too. With ContinueOnError, a failing pre hook of a
// target only leaves out that target.
//
// Results holds one result per item: the result of its last attempt when
// it failed before (with the number of attempts), else its first result.
func (s *Syncer) ApplyWithRetries(ctx context.Context, manifest *Manifest, only []string) error {
	only, err := s.confirmRun(ctx, manifest, only)
	if err != nil {
		return err
	}
	err = s.applyAttempt(ctx, manifest, only, nil)
	for retry := 1; retry <= s.RetryFailed; retry++ {
		if s.DryRun || ctx.Err() != nil {
			break
		}
		plan := s.nextRetry(only, err)
		if plan == nil {
			break
		}
		delay := s.retryDelay(retry)
		fmt.Printf("\n🔁 Retry %d of %d in %s: %s\n", retry, s.RetryFailed, shortDuration(delay), plan.describe())
		select {
		case <-ctx.Done():
			return err
		case <-time.After(delay):
		}
		s.resetRunCaches()
		if s.Resolver != nil {
			// Failed source lookups are sent again (successful ones and a
			// rate limit still in force stay cached)
			s.Resolver.ForgetFailures()
		}
		err = s.applyAttempt(ctx, manifest, only, plan)
	}
	return err
}

// applyAttempt runs one attempt and merges its results into Results
func (s *Syncer) applyAttempt(ctx context.Context, manifest *Manifest, only []string, plan *retryPlan) error {
	earlier := s.Results
	s.Results = nil
	s.retry = plan
	s.attempt = &attemptState{}
	err := s.Apply(ctx, manifest, only)
	if s.ContinueOnError && !errors.As(err, new(*targetErrors)) {
		// The attempt did not get to the targets, or they all succeeded:
		// the errors of targets which were not retried are still reported
		s.attempt.stopped = err
		if failed := s.state().failures.err(); failed != nil {
			err = errors.Join(err, failed)
		}
	}
	s.lastAttempt = s.Results
	s.Results = mergeAttemptResults(earlier, s.Results)
	return err
}

// retryDelay is the wait before a retry (the first is 1): RetryDelay,
// doubled with each further retry up to maxRetryDelay (0: no wait)
func (s *Syncer) retryDelay(retry int) time.Duration {
	delay := max(s.RetryDelay, 0)
	for i := 1; i < retry && delay < maxRetryDelay; i++ {
		delay *= 2
	}
	return min(delay, maxRetryDelay)
}

// resetRunCaches drops what earlier attempts learned about the tenant, and
// the work marked as done once per run, so a retry reads the tenant again
func (s *Syncer) resetRunCaches() {
	st := s.state()
	st.mu.Lock()
	defer st.mu.Unlock()
	root := st.root
	root.extensionsDone = nil
	root.appExtensionsDone = nil
	root.extensionCache = nil
	root.subscriptionCache = nil
	root.featureOverrides = nil
	root.appOwners = nil
	root.microserviceWaits = nil
	st.catalogGeneration++
}

// nextRetry works out what the next attempt applies from the last one, or
// returns nil when nothing is left to retry
func (s *Syncer) nextRetry(only []string, runErr error) *retryPlan {
	prev, attempt := s.retry, s.attempt
	stopErr := runErr
	if s.ContinueOnError {
		// The errors of the targets don't end the run
		stopErr = attempt.stopped
	}
	if errors.As(stopErr, new(hookError)) || errors.Is(runErr, context.Canceled) {
		return nil
	}

	next := &retryPlan{
		commands: map[string]map[string]int{},
		final:    map[string]map[string]bool{},
	}
	if prev != nil {
		for label, keys := range prev.final {
			next.final[label] = maps.Clone(keys)
		}
	}

	// failed holds, by target label, the sections with retryable failures
	failed := map[string]map[string]bool{}
	for _, result := range s.lastAttempt {
		if result.Action != ActionFailed || !isKnownSection(result.Section) {
			// Hooks are never retried on their own
			continue
		}
		if result.final {
			if next.final[result.target] == nil {
				next.final[result.target] = map[string]bool{}
			}
			next.final[result.target][result.Section+"\x00"+result.Item] = true
			continue
		}
		if failed[result.target] == nil {
			failed[result.target] = map[string]bool{}
		}
		failed[result.target][result.Section] = true
		if result.Section == SectionCommands {
			if group, index, ok := parseCommandItem(result.Item); ok {
				if next.commands[result.target] == nil {
					next.commands[result.target] = map[string]int{}
				}
				if start, seen := next.commands[result.target][group]; !seen || index < start {
					next.commands[result.target][group] = index
				}
			}
		}
	}

	if prev.appliesTenants(only) {
		next.tenants = !attempt.tenantsRan || attempt.tenantsErr != nil || failed[""][SectionTenants]
	}

	if !attempt.resolved {
		// The attempt stopped before the targets: they all run again
		if prev != nil && prev.targets != nil {
			next.targets = map[string][]string{}
			for label, sections := range prev.targets {
				next.targets[label] = slices.Clone(sections)
			}
		}
		if prev != nil && prev.commands != nil {
			next.commands = prev.commands
		} else {
			next.commands = nil
		}
		if next.targets == nil && len(targetSections(only)) == 0 && !next.tenants {
			return nil
		}
		return next
	}

	next.targets = map[string][]string{}
	for _, label := range attempt.targets {
		if s.ContinueOnError && errors.As(s.state().failures.get(label), new(hookError)) {
			// Its pre hook failed, which is never retried
			continue
		}
		planned := prev.targetSections(label, only)
		var again []string
		for _, section := range targetSections(planned) {
			sectionErr, ran := attempt.sections[label][section]
			if !ran || sectionErr != nil || failed[label][section] {
				again = append(again, section)
			}
		}
		if len(again) > 0 {
			next.targets[label] = again
		}
		// Commands which were never reached all run again
		if _, ran := attempt.sections[label][SectionCommands]; !ran {
			delete(next.commands, label)
		}
	}
	// Commands of targets which don't run again are irrelevant
	for label := range next.commands {
		if _, ok := next.targets[label]; !ok {
			delete(next.commands, label)
		}
	}

	if !next.tenants && len(next.targets) == 0 {
		return nil
	}
	return next
}

// targetSections lists the sections applied to a target, in order, from an
// --only filter (empty: all); the tenants section runs once, not per target
func targetSections(only []string) []string {
	var sections []string
	for _, section := range SectionOrder {
		if section != SectionTenants && sectionEnabled(only, section) {
			sections = append(sections, section)
		}
	}
	return sections
}

// describe summarizes what a retry applies again
func (p *retryPlan) describe() string {
	var parts []string
	if p.tenants {
		parts = append(parts, SectionTenants)
	}
	if p.targets == nil {
		parts = append(parts, "all targets")
	}
	labels := make([]string, 0, len(p.targets))
	for label := range p.targets {
		labels = append(labels, label)
	}
	slices.Sort(labels)
	for _, label := range labels {
		sections := strings.Join(p.targets[label], ", ")
		if len(p.targets) > 1 || label != "current" {
			sections = label + ": " + sections
		}
		parts = append(parts, sections)
	}
	return "applying " + strings.Join(parts, "; ") + " again"
}

// parseCommandItem splits a command item "group[index]" (see commandItem)
func parseCommandItem(item string) (group string, index int, ok bool) {
	open := strings.LastIndex(item, "[")
	if open < 0 || !strings.HasSuffix(item, "]") {
		return "", 0, false
	}
	index, err := strconv.Atoi(item[open+1 : len(item)-1])
	if err != nil {
		return "", 0, false
	}
	return item[:open], index, true
}

// mergeAttemptResults merges the results of a retry into those of the
// earlier attempts. An item which failed (or was skipped after a failure)
// before takes the result of the retry, counting the attempts; an item which
// succeeded before keeps that result, since the retry found nothing left to
// do. New items are added.
func mergeAttemptResults(earlier, latest []ChangeResult) []ChangeResult {
	if earlier == nil {
		return latest
	}
	key := func(r ChangeResult) string { return r.target + "\x00" + r.Section + "\x00" + r.Item }
	// Positions of the earlier results by key, matched in order so items
	// recorded more than once pair up one by one
	positions := map[string][]int{}
	for i, result := range earlier {
		positions[key(result)] = append(positions[key(result)], i)
	}
	merged := slices.Clone(earlier)
	for _, result := range latest {
		k := key(result)
		if len(positions[k]) == 0 {
			merged = append(merged, result)
			continue
		}
		i := positions[k][0]
		positions[k] = positions[k][1:]
		if merged[i].Action != ActionFailed && merged[i].Action != ActionSkipped {
			continue
		}
		result.Attempts = max(merged[i].Attempts, 1) + 1
		merged[i] = result
	}
	return merged
}
