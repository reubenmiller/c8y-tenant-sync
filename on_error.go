package main

import (
	"fmt"
	"strings"
	"sync"
)

// Values of --on-error: what a run does after a target stops with an error
const (
	// OnErrorStop starts no further targets
	OnErrorStop = "stop"
	// OnErrorContinue applies the other targets too, and returns the errors
	// of all of them
	OnErrorContinue = "continue"
)

// OnErrorModes lists the values accepted by --on-error
var OnErrorModes = []string{OnErrorStop, OnErrorContinue}

// targetErrors is the error of a run with --on-error continue in which targets
// stopped with an error: the errors of all of them, each naming its tenant
type targetErrors struct {
	// total is the number of targets of the run
	total int
	errs  []error
}

// Error lists the errors of the targets (just the error when the run has
// only one target)
func (e *targetErrors) Error() string {
	if e.total == 1 && len(e.errs) == 1 {
		return e.errs[0].Error()
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%d of %d tenants stopped with an error:", len(e.errs), e.total)
	for _, err := range e.errs {
		b.WriteString("\n  - " + err.Error())
	}
	return b.String()
}

// Unwrap returns the errors of the targets
func (e *targetErrors) Unwrap() []error { return e.errs }

// targetFailures holds the last error of each target of a run with
// --on-error continue, over all its attempts: a target which a retry applies
// without an error is removed, and one which is not retried keeps its error.
// It is safe for concurrent use.
type targetFailures struct {
	mu sync.Mutex
	// order holds the labels of the targets in the order they are applied
	order []string
	known map[string]bool
	errs  map[string]error
}

// add registers the targets an attempt applies
func (f *targetFailures) add(targets []Target) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.known == nil {
		f.known = map[string]bool{}
		f.errs = map[string]error{}
	}
	for _, target := range targets {
		if label := target.Label(); !f.known[label] {
			f.known[label] = true
			f.order = append(f.order, label)
		}
	}
}

// set records how a target ended (nil: without an error)
func (f *targetFailures) set(label string, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err == nil {
		delete(f.errs, label)
		return
	}
	f.errs[label] = err
}

// get returns the error of a target (nil when it has none)
func (f *targetFailures) get(label string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.errs[label]
}

// err returns the errors of all targets as targetErrors, in the order of
// the targets, or nil when there are none
func (f *targetFailures) err() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.errs) == 0 {
		return nil
	}
	failed := &targetErrors{total: len(f.order)}
	for _, label := range f.order {
		if err := f.errs[label]; err != nil {
			failed.errs = append(failed.errs, err)
		}
	}
	return failed
}
