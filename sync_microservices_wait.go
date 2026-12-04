package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

// defaultWaitInterval is the time between two readiness checks of an
// uploaded microservice
const defaultWaitInterval = 5 * time.Second

// microserviceWait is a microservice whose uploaded binary is waited for
type microserviceWait struct {
	section, name string
	mode          string
	timeout       time.Duration
	rollback      bool

	appID    string
	binaryID string // the uploaded binary (empty: unknown)
	version  string // the uploaded version, or the file name without one

	// previousID is the binary which was active before the upload (empty
	// for a new microservice), and previousVersion its version
	previousID      string
	previousVersion string

	// result is the index of the upload result in Syncer.Results, which the
	// outcome of the wait amends
	result int

	// started is set once the microservice is subscribed (it doesn't run
	// before), and done once it was waited for (both guarded by the run
	// lock)
	started, done bool
	// awaited is closed once a blocking wait ended, so other targets which
	// subscribe the microservice at the same time wait for it too (nil for
	// a deferred wait)
	awaited chan struct{}
}

// waitMode returns the wait mode of an entry: its own, else the default of
// the run (--wait), else none
func (s *Syncer) waitMode(entry appEntry) string {
	if entry.section != SectionMicroservices {
		return WaitModeNone
	}
	mode := ""
	if entry.wait != nil {
		mode = entry.wait.Mode
	}
	return cmp.Or(mode, s.WaitMode, WaitModeNone)
}

// plannedWait describes the wait of an entry in a dry run
func (s *Syncer) plannedWait(entry appEntry) string {
	mode := s.waitMode(entry)
	if mode == WaitModeNone {
		return ""
	}
	detail := fmt.Sprintf("; after an upload, wait until ready (%s, timeout %s", mode, shortDuration(entry.wait.timeout()))
	if entry.wait.rollback() {
		detail += ", roll back on failure"
	}
	return detail + ")"
}

// registerWait records an uploaded microservice to wait for, when its entry
// waits. The upload result is the last result recorded by s.
func (s *Syncer) registerWait(entry appEntry, w microserviceWait) {
	mode := s.waitMode(entry)
	if mode == WaitModeNone {
		return
	}
	w.section, w.name, w.mode = entry.section, entry.name, mode
	w.timeout = entry.wait.timeout()
	w.rollback = entry.wait.rollback()

	s.locked(func(root *Syncer) {
		w.result = s.lastResult
		if root.microserviceWaits == nil {
			root.microserviceWaits = map[string]*microserviceWait{}
		}
		root.microserviceWaits[entry.name] = &w
	})
}

// startWait is called once a microservice is subscribed: a blocking wait
// happens now, a deferred one after the last section (WaitForMicroservices)
func (s *Syncer) startWait(ctx context.Context, name string) {
	st := s.state()
	st.mu.Lock()
	w := st.root.microserviceWaits[name]
	if w == nil {
		st.mu.Unlock()
		return
	}
	if w.started {
		// Another target subscribed it first: a blocking wait which is
		// still running is waited for here too
		awaited := w.awaited
		st.mu.Unlock()
		if awaited != nil {
			select {
			case <-awaited:
			case <-ctx.Done():
			}
		}
		return
	}
	w.started = true
	blocking := w.mode == WaitModeBlocking
	if blocking {
		w.awaited = make(chan struct{})
	}
	st.mu.Unlock()
	if blocking {
		defer close(w.awaited)
		s.awaitMicroservice(ctx, w)
	}
}

// WaitForMicroservices waits for the deferred microservices uploaded in the
// run, all at the same time, and records their outcome
func (s *Syncer) WaitForMicroservices(ctx context.Context) {
	var deferred []*microserviceWait
	s.locked(func(root *Syncer) {
		for _, w := range root.microserviceWaits {
			if w.started && !w.done {
				deferred = append(deferred, w)
			}
		}
	})
	var wg sync.WaitGroup
	for _, w := range deferred {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s.awaitMicroservice(ctx, w)
		}()
	}
	wg.Wait()
}

// awaitMicroservice polls the microservice until it is ready or its timeout
// passes, rolls it back when asked to, and amends its upload result
func (s *Syncer) awaitMicroservice(ctx context.Context, w *microserviceWait) {
	s.locked(func(*Syncer) { w.done = true })
	waitCtx, cancel := context.WithTimeout(ctx, w.timeout)
	defer cancel()

	// A status written before the binary was uploaded is about the previous
	// binary. The binary's creation time comes from the platform, like the
	// time of the status, so the clocks agree.
	since := s.binaryCreated(waitCtx, w)
	interval := cmp.Or(s.waitInterval, defaultWaitInterval)

	progress := "no status reported yet"
	for {
		ready, state := s.microserviceReadiness(waitCtx, w, since)
		if state != "" {
			progress = state
		}
		if ready {
			s.amendResult(w.result, "; ready ("+progress+")", nil)
			return
		}
		select {
		case <-waitCtx.Done():
		case <-time.After(interval):
			continue
		}
		break
	}

	var err error
	if ctx.Err() != nil {
		err = fmt.Errorf("version %s: waiting until it is ready was interrupted (%s)", w.version, progress)
	} else {
		err = fmt.Errorf("version %s not ready after %s (%s)", w.version, shortDuration(w.timeout), progress)
	}
	note := ""
	if w.rollback {
		var rollbackErr error
		note, rollbackErr = s.rollbackMicroservice(context.WithoutCancel(ctx), w)
		err = errors.Join(err, rollbackErr)
	}
	s.amendResult(w.result, note, err)
}

// rollbackMicroservice makes the previously active binary active again. It
// returns the note for the result detail.
func (s *Syncer) rollbackMicroservice(ctx context.Context, w *microserviceWait) (string, error) {
	if w.previousID == "" || w.previousID == w.binaryID {
		return "; nothing to roll back to (no previous binary)", nil
	}
	previous := "binary " + w.previousID
	if w.previousVersion != "" {
		previous = w.previousVersion
	}
	result := s.Client.Applications.Update(ctx, w.appID, map[string]any{"activeVersionId": w.previousID})
	if result.Err != nil {
		return "; roll back to " + previous + " failed", fmt.Errorf("roll back to %s: %w", previous, result.Err)
	}
	return "; rolled back to " + previous, nil
}

// binaryCreated returns the creation time of the uploaded binary (zero when
// it is unknown, which skips the check of the status time)
func (s *Syncer) binaryCreated(ctx context.Context, w *microserviceWait) time.Time {
	if w.binaryID == "" {
		return time.Time{}
	}
	result := s.Client.Applications.ListBinaries(ctx, w.appID)
	if result.Err != nil {
		return time.Time{}
	}
	for item, err := range result.Items() {
		if err != nil {
			break
		}
		if item.ID() == w.binaryID {
			return item.Get("created").Time()
		}
	}
	return time.Time{}
}

// microserviceReadiness reports whether the uploaded binary is the active
// one and the platform reports its instances as running and ready, as on
// the Status tab of the microservice in the Administration application: each
// status object of the microservice (type c8y_Application_<id>) is "Up",
// with as many active instances as desired, no instances beyond those (an
// update which still runs the previous instances), and was written after the
// upload. The text describes the progress.
func (s *Syncer) microserviceReadiness(ctx context.Context, w *microserviceWait, since time.Time) (bool, string) {
	app := s.Client.Applications.Get(ctx, w.appID)
	if app.Err != nil {
		return false, unreadable(ctx, "microservice", app.Err)
	}
	if active := app.Data.Get("activeVersionId").String(); w.binaryID != "" && active != "" && active != w.binaryID {
		return false, fmt.Sprintf("binary %s is active instead of the uploaded binary %s", active, w.binaryID)
	}

	statuses := s.Client.Microservices.GetStatus(ctx, w.appID)
	if statuses.Err != nil {
		return false, unreadable(ctx, "status", statuses.Err)
	}
	found, ready := 0, true
	active, desired := int64(0), int64(0)
	var problems []string
	for item, err := range statuses.Items() {
		if err != nil {
			return false, unreadable(ctx, "status", err)
		}
		status := item.Get("c8y_Status")
		if !status.Exists() {
			continue
		}
		found++
		want := status.Get("details.desired").Int()
		desired += want
		updated := status.Get("lastUpdated.date.$date").Time()
		if updated.IsZero() {
			updated = item.Get("lastUpdated").Time()
		}
		if !since.IsZero() && !updated.IsZero() && updated.Before(since) {
			// Still the status of the previous binary
			ready = false
			problems = append(problems, "no status since the upload")
			continue
		}
		running := status.Get("details.active").Int()
		active += running
		if state := status.Get("status").String(); !strings.EqualFold(state, "Up") {
			ready = false
			if state != "" {
				problems = append(problems, "status "+state)
			}
		}
		if want <= 0 || running < want {
			ready = false
		}
		if instances := len(status.Get("instances").Map()); int64(instances) > want {
			ready = false
			problems = append(problems, fmt.Sprintf("%d instances while updating", instances))
		}
	}
	if found == 0 {
		return false, "no status reported yet"
	}
	progress := fmt.Sprintf("%d/%d instances ready", active, desired)
	if len(problems) > 0 {
		progress += ", " + strings.Join(problems, ", ")
	}
	return ready, progress
}

// unreadable describes a failed readiness check. It is empty when the wait
// ended during the check, so the progress of the previous check is kept.
func unreadable(ctx context.Context, what string, err error) string {
	if ctx.Err() != nil {
		return ""
	}
	return what + " not readable: " + err.Error()
}

// amendResult adds the outcome of a wait to an earlier result, and prints
// the amended result
func (s *Syncer) amendResult(index int, note string, err error) {
	st := s.state()
	st.mu.Lock()
	defer st.mu.Unlock()
	if index < 0 || index >= len(st.root.Results) {
		return
	}
	result := &st.root.Results[index]
	result.Detail += note
	if err != nil {
		result.Action = ActionFailed
		result.Err = errors.Join(result.Err, err)
		// A retry would upload the version which just failed to start
		// again (or keep waiting for it)
		result.final = true
	}
	printResult(s.output(), *result)
}

// shortDuration formats a duration without zero units, e.g. 5m instead of
// 5m0s
func shortDuration(d time.Duration) string {
	text := d.String()
	if strings.HasSuffix(text, "m0s") {
		text = strings.TrimSuffix(text, "0s")
	}
	if strings.HasSuffix(text, "h0m") {
		text = strings.TrimSuffix(text, "0m")
	}
	return text
}
