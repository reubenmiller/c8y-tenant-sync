package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"time"
)

// forEachTarget calls fn for the indexes 0 to count-1, in order, with at
// most limit calls running at the same time.
//
// With a limit of 1 it is a plain loop which stops at the first error and
// returns it unchanged. With a higher limit, no further calls start once a
// call failed or ctx is done, the calls already running finish, and the
// errors of all failed calls are joined in index order (with the error of
// ctx when it stopped calls from starting).
//
// A panic in a call is recovered on its goroutine and raised again on the
// goroutine of the caller once the calls already running finished (the
// first panic, by index), as with a limit of 1, so the deferred calls of
// the caller (such as releasing the target credentials) still run. Calls
// do not start once a call panicked.
func forEachTarget(ctx context.Context, count, limit int, fn func(i int) error) error {
	if limit <= 1 || count <= 1 {
		for i := range count {
			if err := fn(i); err != nil {
				return err
			}
		}
		return nil
	}

	errs := make([]error, count)
	panics := make([]*targetPanic, count)
	var failed atomic.Bool
	var cancelled error
	slots := make(chan struct{}, limit)
	var wg sync.WaitGroup
	for i := range count {
		slots <- struct{}{}
		if failed.Load() {
			<-slots
			break
		}
		if err := ctx.Err(); err != nil {
			<-slots
			cancelled = err
			break
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-slots }()
			defer func() {
				if value := recover(); value != nil {
					panics[i] = &targetPanic{value: value, stack: debug.Stack()}
					failed.Store(true)
				}
			}()
			if err := fn(i); err != nil {
				errs[i] = err
				failed.Store(true)
			}
		}()
	}
	wg.Wait()
	for _, p := range panics {
		if p != nil {
			panic(p)
		}
	}
	err := errors.Join(errs...)
	if err == nil && cancelled != nil {
		return cancelled
	}
	return err
}

// targetPanic is a panic of a call of forEachTarget, raised again on the
// goroutine of the caller, with the stack of the goroutine which panicked
type targetPanic struct {
	value any
	stack []byte
}

// Error describes the panic with the stack where it happened
func (p *targetPanic) Error() string {
	return fmt.Sprintf("%v\n\ngoroutine stack of the target:\n%s", p.value, p.stack)
}

// Unwrap returns the panic value when it is an error
func (p *targetPanic) Unwrap() error {
	err, _ := p.value.(error)
	return err
}

// withTargetOutput runs fn, which applies a target through view, and
// reports its progress to the phase.
//
// When other targets are applied at the same time, the output of view is
// either buffered and printed as one block when the target ends, or with
// Verbose printed as it happens with each line prefixed with the tenant.
// With plain output, a one-line progress message is printed when the
// target starts and ends; the live view shows the running targets instead.
//
// Targets applied one after another print their output as it happens,
// except in GitHub Actions with plain output and several targets, where
// each block is buffered too, to wrap it in a group.
func (s *Syncer) withTargetOutput(view *Syncer, phase *targetPhase, fn func() error) error {
	target := view.activeTarget
	if target == nil {
		return fn()
	}
	view.progress = phase.start(target)
	live := s.live != nil
	concurrent := phase.concurrent()
	github := !live && s.GitHubActions && phase.targets() > 1 && !(concurrent && s.Verbose)
	if !concurrent && !github {
		err := fn()
		view.progress.finish(err)
		return err
	}

	st := s.state()
	name := target.ShortDescription()
	out := s.output()
	started := time.Now()
	if concurrent && !live {
		s.printProgress("▶ %s started\n", name)
	}

	if concurrent && s.Verbose {
		prefixed := &linePrefixWriter{w: out, mu: &st.outMu, prefix: "[" + target.Label() + "] "}
		view.out = prefixed
		err := fn()
		view.progress.finish(err)
		prefixed.Flush()
		if !live {
			s.printProgress("%s", targetStatusLine(name, time.Since(started), err))
		}
		return err
	}

	block := &lockedBuffer{}
	view.out = block
	err := fn()
	elapsed := time.Since(started)
	view.progress.finish(err)

	var printed []byte
	switch {
	case github:
		printed = githubGroup(name, elapsed, block.Bytes(), err)
	case live:
		printed = block.Bytes()
	default:
		printed = append([]byte(targetStatusLine(name, elapsed, err)), block.Bytes()...)
	}
	st.outMu.Lock()
	defer st.outMu.Unlock()
	_, _ = out.Write(printed)
	return err
}

// targetStatusLine is the line of plain output which tells that a target
// ended, e.g. "✓ t1 (acme.example.com) done (1.2s)"
func targetStatusLine(name string, elapsed time.Duration, err error) string {
	if err != nil {
		return fmt.Sprintf("✗ %s failed (%.1fs)\n", name, elapsed.Seconds())
	}
	return fmt.Sprintf("✓ %s done (%.1fs)\n", name, elapsed.Seconds())
}

// printProgress prints a progress message of the targets applied at the
// same time to the output of the run, under the output lock
func (s *Syncer) printProgress(format string, args ...any) {
	st := s.state()
	st.outMu.Lock()
	defer st.outMu.Unlock()
	fmt.Fprintf(s.output(), format, args...)
}

// lockedBuffer is a buffer which is safe for concurrent writes, which
// collects the output of one target
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

// Write appends p to the buffer
func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

// Bytes returns a copy of the buffered output
func (b *lockedBuffer) Bytes() []byte {
	b.mu.Lock()
	defer b.mu.Unlock()
	return bytes.Clone(b.buf.Bytes())
}

// linePrefixWriter writes complete lines to w, each prefixed with prefix,
// holding mu (shared by the writers of all targets) while it writes, so the
// lines of different targets never mix. Empty lines are left out. A line
// without its newline yet is kept until it is complete (or Flush is
// called).
type linePrefixWriter struct {
	w      io.Writer
	mu     *sync.Mutex
	prefix string

	// pending holds the start of an incomplete line (guarded by lineMu)
	lineMu  sync.Mutex
	pending []byte
}

// Write writes the complete lines of p, prefixed
func (p *linePrefixWriter) Write(data []byte) (int, error) {
	p.lineMu.Lock()
	defer p.lineMu.Unlock()
	p.pending = append(p.pending, data...)
	var out []byte
	for {
		i := bytes.IndexByte(p.pending, '\n')
		if i < 0 {
			break
		}
		if i > 0 {
			// Empty lines separate the blocks of a sequential run, which
			// mean nothing between the lines of several targets
			out = append(out, p.prefix...)
			out = append(out, p.pending[:i+1]...)
		}
		p.pending = p.pending[i+1:]
	}
	if len(out) > 0 {
		p.mu.Lock()
		_, err := p.w.Write(out)
		p.mu.Unlock()
		if err != nil {
			return 0, err
		}
	}
	return len(data), nil
}

// Flush writes an incomplete last line, if any, with a newline
func (p *linePrefixWriter) Flush() {
	p.lineMu.Lock()
	defer p.lineMu.Unlock()
	if len(p.pending) == 0 {
		return
	}
	line := append([]byte(p.prefix), p.pending...)
	line = append(line, '\n')
	p.pending = nil
	p.mu.Lock()
	defer p.mu.Unlock()
	_, _ = p.w.Write(line)
}

// TargetTiming is the elapsed time of a target and of each of its
// sections, summed over the attempts of the run
type TargetTiming struct {
	// Target is the label of the target ("" for the sections which run
	// once per run, such as tenants)
	Target   string
	Duration time.Duration
	// Sections are the elapsed times by section, in the order the sections
	// first ran
	Sections []SectionTiming
}

// SectionTiming is the elapsed time of a section of a target
type SectionTiming struct {
	Section  string
	Duration time.Duration
}

// timingLocked returns the timing of a target, adding it when new (the run
// lock is held)
func (st *runState) timingLocked(target string) *TargetTiming {
	for _, timing := range st.timings {
		if timing.Target == target {
			return timing
		}
	}
	timing := &TargetTiming{Target: target}
	st.timings = append(st.timings, timing)
	return timing
}

// recordTargetTime adds the elapsed time of a target. It is safe for
// concurrent use.
func (s *Syncer) recordTargetTime(target string, elapsed time.Duration) {
	st := s.state()
	st.mu.Lock()
	defer st.mu.Unlock()
	st.timingLocked(target).Duration += elapsed
}

// recordSectionTime adds the elapsed time of a section of a target ("" for
// a section which runs once per run). It is safe for concurrent use.
func (s *Syncer) recordSectionTime(target, section string, elapsed time.Duration) {
	st := s.state()
	st.mu.Lock()
	defer st.mu.Unlock()
	timing := st.timingLocked(target)
	for i := range timing.Sections {
		if timing.Sections[i].Section == section {
			timing.Sections[i].Duration += elapsed
			return
		}
	}
	timing.Sections = append(timing.Sections, SectionTiming{Section: section, Duration: elapsed})
}

// Timings returns a copy of the elapsed times of the targets and their
// sections, in the order the targets started
func (s *Syncer) Timings() []TargetTiming {
	st := s.state()
	st.mu.Lock()
	defer st.mu.Unlock()
	timings := make([]TargetTiming, 0, len(st.timings))
	for _, timing := range st.timings {
		copied := *timing
		copied.Sections = append([]SectionTiming(nil), timing.Sections...)
		timings = append(timings, copied)
	}
	return timings
}

// prefetchConcurrency bounds the number of sources resolved at the same
// time before the first target
const prefetchConcurrency = 8

// prefetchSources resolves the sources of the sections the run applies
// (only selects them; empty: all), each distinct source once, before the
// first target is applied. A source which can't be resolved is printed as
// a warning here, before any target is changed; it is not recorded as a
// result, since the error is cached and every target whose sections use
// the source reports it as a failure of those entries.
func (s *Syncer) prefetchSources(ctx context.Context, manifest *Manifest, only []string) {
	if s.Resolver == nil {
		return
	}
	downloads, listings := manifest.prefetchSources(only)
	if len(downloads) == 0 && len(listings) == 0 {
		return
	}
	concurrency := min(max(s.targetConcurrency, 4), prefetchConcurrency)
	started := time.Now()
	total := len(downloads) + len(listings)
	done := s.live.step(fmt.Sprintf("Resolving %d %s", total, plural(total, "source", "sources")))
	var downloadFailures, listingFailures []PrefetchFailure
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		downloadFailures = s.Resolver.Prefetch(ctx, downloads, concurrency)
	}()
	go func() {
		defer wg.Done()
		// Microservices, extensions and web applications list their
		// source without downloading it first, and download it only when
		// the version is not in the tenant yet
		probe := *s.Resolver
		probe.SkipDownload = true
		listingFailures = probe.Prefetch(ctx, listings, concurrency)
	}()
	wg.Wait()
	failures := len(downloadFailures) + len(listingFailures)
	if failures > 0 {
		done("")
	} else {
		done(fmt.Sprintf("Resolved %d %s", total, plural(total, "source", "sources")))
	}
	out := s.output()
	for _, failure := range append(downloadFailures, listingFailures...) {
		fmt.Fprintf(out, "⚠️  Source can't be resolved, the entries which use it will fail: %s: %s\n", sourceLabel(failure.Source), failure.Err)
	}
	if s.Verbose && s.live == nil {
		fmt.Fprintf(out, "🔎 Resolved %d source(s) in %.1fs\n", len(downloads)+len(listings), time.Since(started).Seconds())
	}
}

// prefetchSources returns the sources the sections selected by only (empty:
// all) resolve, the same entries validate --check-sources checks: downloads
// are the sources the sections resolve with their files, listings those
// which are listed first (microservices, extensions and web applications).
// Explicit and inline entries have no source, and parent sources are read
// from the tenant.
func (m *Manifest) prefetchSources(only []string) (downloads, listings []Source) {
	if sectionEnabled(only, SectionSoftware) {
		for _, spec := range m.Software {
			if !spec.IsExplicit() {
				downloads = append(downloads, spec.Source)
			}
		}
	}
	if sectionEnabled(only, SectionFirmware) {
		for _, spec := range m.Firmware {
			if !spec.IsExplicit() {
				downloads = append(downloads, spec.resolvedSource())
			}
		}
	}
	if sectionEnabled(only, SectionConfiguration) {
		for _, spec := range m.Configuration {
			if !spec.IsExplicit() {
				downloads = append(downloads, spec.Source)
			}
		}
	}
	if sectionEnabled(only, SectionSmartRest) {
		for _, spec := range m.SmartRestTemplates {
			downloads = append(downloads, spec.resolvedSource())
		}
	}
	if sectionEnabled(only, SectionDigitalTwin) && m.DigitalTwin != nil {
		for _, key := range m.DigitalTwin.keys() {
			for _, entry := range key.specs {
				if entry.Source != nil {
					downloads = append(downloads, resolvedDigitalTwinSource(*entry.Source))
				}
			}
		}
	}
	if sectionEnabled(only, SectionDashboards) {
		for _, spec := range m.Dashboards {
			if spec.Absent() {
				continue
			}
			if spec.Source != nil {
				downloads = append(downloads, resolvedDashboardSource(*spec.Source))
			}
			for _, file := range spec.Files {
				downloads = append(downloads, file.Source)
			}
		}
	}
	if sectionEnabled(only, SectionSmartFunctions) {
		for _, spec := range m.SmartFunctions {
			if !spec.IsInline() {
				downloads = append(downloads, spec.resolvedSource())
			}
		}
	}
	if sectionEnabled(only, SectionTrustedCertificates) {
		for _, spec := range m.TrustedCertificates {
			downloads = append(downloads, spec.resolvedSource())
		}
	}
	if sectionEnabled(only, SectionCertificateRevocations) {
		for _, spec := range m.CertificateRevocationLists {
			downloads = append(downloads, spec.resolvedSource())
		}
	}
	if sectionEnabled(only, SectionMicroservices) {
		for _, spec := range m.Microservices {
			if spec.Source != nil {
				listings = append(listings, *spec.Source)
			}
		}
	}
	if sectionEnabled(only, SectionExtensions) {
		for _, spec := range m.Extensions {
			listings = append(listings, spec.Source)
		}
	}
	if sectionEnabled(only, SectionApplications) {
		for _, spec := range m.Applications {
			if spec.Source != nil && spec.Source.Parent == nil {
				listings = append(listings, *spec.Source)
			}
		}
	}
	return downloads, listings
}
