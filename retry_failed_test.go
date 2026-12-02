package main

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// failOnce is a shell action which fails the first time it runs (per marker
// file) and succeeds afterwards
func failOnce(marker string) string {
	return "test -f " + marker + " || { touch " + marker + "; exit 1; }"
}

func TestRetryFailedRunsOnlyTheFailedCommands(t *testing.T) {
	syncer, dir := newTestSyncer(t)
	syncer.RetryFailed = 2

	manifest := &Manifest{
		Commands: []CommandGroupSpec{
			{Name: "flaky", Actions: []string{
				"echo flaky-a >> out.txt",
				failOnce("flaky.marker"),
				"echo flaky-c >> out.txt",
			}},
		},
	}
	require.NoError(t, syncer.ApplyWithRetries(context.Background(), manifest, []string{SectionCommands}))

	// The action which succeeded the first time ran once
	assert.Equal(t, []string{"flaky-a", "flaky-c"}, readLines(t, filepath.Join(dir, "out.txt")))

	require.Len(t, syncer.Results, 3)
	assert.Equal(t, ActionExecuted, syncer.Results[0].Action)
	assert.Equal(t, 0, syncer.Results[0].Attempts)
	assert.Equal(t, ActionExecuted, syncer.Results[1].Action)
	assert.Equal(t, 2, syncer.Results[1].Attempts)
	// Skipped after the failure, then run by the retry
	assert.Equal(t, ActionExecuted, syncer.Results[2].Action)
	assert.Equal(t, 2, syncer.Results[2].Attempts)
	_, failures := syncer.Summary()
	assert.Empty(t, failures)
}

func TestRetryFailedSkipsGroupsWhichSucceeded(t *testing.T) {
	syncer, dir := newTestSyncer(t)
	syncer.RetryFailed = 1

	manifest := &Manifest{
		Commands: []CommandGroupSpec{
			{Name: "ok", Actions: []string{"echo ok >> ok.txt"}},
			{Name: "flaky", Actions: []string{failOnce("flaky.marker")}},
		},
	}
	require.NoError(t, syncer.ApplyWithRetries(context.Background(), manifest, []string{SectionCommands}))
	assert.Equal(t, []string{"ok"}, readLines(t, filepath.Join(dir, "ok.txt")))
	require.Len(t, syncer.Results, 2)
}

func TestRetryFailedGivesUpAfterTheLastRetry(t *testing.T) {
	syncer, dir := newTestSyncer(t)
	syncer.RetryFailed = 2

	manifest := &Manifest{
		Commands: []CommandGroupSpec{
			{Name: "broken", Actions: []string{"echo try >> tries.txt; exit 1"}},
		},
	}
	require.NoError(t, syncer.ApplyWithRetries(context.Background(), manifest, []string{SectionCommands}))

	assert.Len(t, readLines(t, filepath.Join(dir, "tries.txt")), 3)
	require.Len(t, syncer.Results, 1)
	assert.Equal(t, ActionFailed, syncer.Results[0].Action)
	assert.Equal(t, 3, syncer.Results[0].Attempts)
}

func TestRetryFailedOffRunsOnce(t *testing.T) {
	syncer, dir := newTestSyncer(t)

	manifest := &Manifest{
		Commands: []CommandGroupSpec{
			{Name: "broken", Actions: []string{"echo try >> tries.txt; exit 1"}},
		},
	}
	require.NoError(t, syncer.ApplyWithRetries(context.Background(), manifest, []string{SectionCommands}))
	assert.Len(t, readLines(t, filepath.Join(dir, "tries.txt")), 1)
	assert.Equal(t, 0, syncer.Results[0].Attempts)
}

func TestRetryFailedNothingToRetry(t *testing.T) {
	syncer, dir := newTestSyncer(t)
	syncer.RetryFailed = 3

	manifest := &Manifest{
		Commands: []CommandGroupSpec{{Name: "ok", Actions: []string{"echo ok >> ok.txt"}}},
		Hooks:    HooksSpec{Pre: []HookSpec{{Run: "echo pre >> hooks.txt"}}},
	}
	require.NoError(t, syncer.ApplyWithRetries(context.Background(), manifest, []string{SectionCommands}))
	assert.Equal(t, []string{"ok"}, readLines(t, filepath.Join(dir, "ok.txt")))
	assert.Equal(t, []string{"pre"}, readLines(t, filepath.Join(dir, "hooks.txt")))
}

func TestRetryFailedRunsHooksAroundTheRetriedSection(t *testing.T) {
	syncer, dir := newTestSyncer(t)
	syncer.RetryFailed = 1

	manifest := &Manifest{
		Commands: []CommandGroupSpec{{Name: "flaky", Actions: []string{failOnce("flaky.marker")}}},
		Hooks: HooksSpec{
			Pre:  []HookSpec{{Run: "echo pre >> hooks.txt"}},
			Post: []HookSpec{{Run: "echo post >> hooks.txt"}},
			Sections: map[string]SectionHooksSpec{
				SectionCommands: {Pre: []HookSpec{{Run: "echo section-pre >> hooks.txt"}}},
			},
		},
	}
	require.NoError(t, syncer.ApplyWithRetries(context.Background(), manifest, []string{SectionCommands}))
	assert.Equal(t, []string{"pre", "section-pre", "post", "pre", "section-pre", "post"}, readLines(t, filepath.Join(dir, "hooks.txt")))

	// The hooks are reported once each
	hooks := 0
	for _, result := range syncer.Results {
		if result.Section == "hooks" {
			hooks++
		}
	}
	assert.Equal(t, 3, hooks)
}

func TestRetryFailedNeverRetriesAFailingPreHook(t *testing.T) {
	syncer, dir := newTestSyncer(t)
	syncer.RetryFailed = 3

	manifest := &Manifest{
		Commands: []CommandGroupSpec{{Name: "work", Actions: []string{"echo work >> out.txt"}}},
		Hooks:    HooksSpec{Pre: []HookSpec{{Run: "echo pre >> hooks.txt; exit 1"}}},
	}
	err := syncer.ApplyWithRetries(context.Background(), manifest, []string{SectionCommands})
	require.Error(t, err)
	assert.Equal(t, []string{"pre"}, readLines(t, filepath.Join(dir, "hooks.txt")))
	assert.NoFileExists(t, filepath.Join(dir, "out.txt"))
}

func TestRetryFailedStopsWhenCancelled(t *testing.T) {
	syncer, dir := newTestSyncer(t)
	syncer.RetryFailed = 3
	syncer.RetryDelay = time.Hour

	manifest := &Manifest{
		Commands: []CommandGroupSpec{{Name: "broken", Actions: []string{"echo try >> tries.txt; exit 1"}}},
	}
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(200 * time.Millisecond)
		cancel()
	}()
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = syncer.ApplyWithRetries(ctx, manifest, []string{SectionCommands})
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the retry delay was not interrupted")
	}
	assert.Len(t, readLines(t, filepath.Join(dir, "tries.txt")), 1)
}

func TestRetryFailedNotInDryRun(t *testing.T) {
	syncer, _ := newTestSyncer(t)
	syncer.DryRun = true
	syncer.RetryFailed = 3

	// Nothing changes in a dry run, so it never runs again
	manifest := &Manifest{
		Commands:      []CommandGroupSpec{{Name: "work", Actions: []string{"true"}}},
		Microservices: []MicroserviceSpec{{Name: "svc", Source: &Source{Path: "missing-*.zip"}}},
	}
	require.NoError(t, syncer.ApplyWithRetries(context.Background(), manifest, []string{SectionCommands, SectionMicroservices}))
	// Each planned item is reported once
	planned := 0
	for _, result := range syncer.Results {
		if result.Action == ActionPlanned {
			planned++
		}
	}
	assert.Equal(t, 2, planned)
}

func TestRetryDelayDoubles(t *testing.T) {
	s := &Syncer{RetryDelay: 30 * time.Second}
	assert.Equal(t, 30*time.Second, s.retryDelay(1))
	assert.Equal(t, time.Minute, s.retryDelay(2))
	assert.Equal(t, 2*time.Minute, s.retryDelay(3))
	assert.Equal(t, maxRetryDelay, s.retryDelay(10))
	assert.Equal(t, time.Duration(0), (&Syncer{}).retryDelay(3))
}

// nextRetryAfter builds the plan after an attempt with the given state and
// results
func nextRetryAfter(prev *retryPlan, attempt *attemptState, results []ChangeResult, only []string, runErr error) *retryPlan {
	s := &Syncer{retry: prev, attempt: attempt, lastAttempt: results}
	return s.nextRetry(only, runErr)
}

func TestNextRetrySectionErrorRetriesItAndTheSectionsAfterIt(t *testing.T) {
	attempt := &attemptState{
		resolved: true,
		targets:  []string{"t1", "t2"},
		sections: map[string]map[string]error{
			"t1": {SectionMicroservices: nil, SectionApplications: errors.New("listing failed")},
		},
	}
	plan := nextRetryAfter(nil, attempt, nil, []string{SectionMicroservices, SectionApplications, SectionUsers}, errors.New("applications: listing failed"))
	require.NotNil(t, plan)
	assert.Equal(t, map[string][]string{
		// microservices ran without failures
		"t1": {SectionApplications, SectionUsers},
		// never reached
		"t2": {SectionMicroservices, SectionApplications, SectionUsers},
	}, plan.targets)
}

func TestNextRetryOnlyTargetsWithFailures(t *testing.T) {
	attempt := &attemptState{
		resolved: true,
		targets:  []string{"t1", "t2"},
		sections: map[string]map[string]error{
			"t1": {SectionMicroservices: nil, SectionUsers: nil},
			"t2": {SectionMicroservices: nil, SectionUsers: nil},
		},
	}
	results := []ChangeResult{
		{target: "t1", Section: SectionMicroservices, Item: "a", Action: ActionCreated},
		{target: "t2", Section: SectionUsers, Item: "bob", Action: ActionFailed},
		{target: "t2", Section: SectionMicroservices, Item: "a", Action: ActionUnchanged},
	}
	plan := nextRetryAfter(nil, attempt, results, []string{SectionMicroservices, SectionUsers}, nil)
	require.NotNil(t, plan)
	assert.Equal(t, map[string][]string{"t2": {SectionUsers}}, plan.targets)
	assert.False(t, plan.tenants)
}

func TestNextRetryFinalFailuresAreNotRetried(t *testing.T) {
	attempt := &attemptState{
		resolved: true,
		targets:  []string{"current"},
		sections: map[string]map[string]error{"current": {SectionMicroservices: nil}},
	}
	results := []ChangeResult{
		{target: "current", Section: SectionMicroservices, Item: "svc", Action: ActionFailed, final: true},
		{target: "current", Section: "hooks", Item: "post[0]", Action: ActionFailed},
	}
	assert.Nil(t, nextRetryAfter(nil, attempt, results, []string{SectionMicroservices}, nil))

	// With another failure in the section, the section runs again but the
	// microservice which didn't become ready is left out
	results = append(results, ChangeResult{target: "current", Section: SectionMicroservices, Item: "other", Action: ActionFailed})
	plan := nextRetryAfter(nil, attempt, results, []string{SectionMicroservices}, nil)
	require.NotNil(t, plan)
	assert.Equal(t, map[string][]string{"current": {SectionMicroservices}}, plan.targets)
	assert.True(t, plan.isFinal("current", SectionMicroservices, "svc"))
	assert.False(t, plan.isFinal("current", SectionMicroservices, "other"))

	// Final failures are remembered by later retries
	attempt2 := &attemptState{
		resolved: true,
		targets:  []string{"current"},
		sections: map[string]map[string]error{"current": {SectionMicroservices: nil}},
	}
	results2 := []ChangeResult{{target: "current", Section: SectionMicroservices, Item: "other", Action: ActionFailed}}
	plan2 := nextRetryAfter(plan, attempt2, results2, []string{SectionMicroservices}, nil)
	require.NotNil(t, plan2)
	assert.True(t, plan2.isFinal("current", SectionMicroservices, "svc"))
}

func TestNextRetryBeforeTheTargetsWereResolved(t *testing.T) {
	// The tenants section failed: it and every target run again
	attempt := &attemptState{tenantsRan: true, tenantsErr: errors.New("boom")}
	plan := nextRetryAfter(nil, attempt, nil, nil, errors.New("tenants: boom"))
	require.NotNil(t, plan)
	assert.True(t, plan.tenants)
	assert.Nil(t, plan.targets)

	// Failed items of the tenants section only: the tenants section runs
	// again, and the targets which succeeded don't
	attempt = &attemptState{
		tenantsRan: true,
		resolved:   true,
		targets:    []string{"current"},
		sections:   map[string]map[string]error{"current": {SectionUsers: nil}},
	}
	results := []ChangeResult{{Section: SectionTenants, Item: "child", Action: ActionFailed}}
	plan = nextRetryAfter(nil, attempt, results, []string{SectionTenants, SectionUsers}, nil)
	require.NotNil(t, plan)
	assert.True(t, plan.tenants)
	assert.Empty(t, plan.targets)
	assert.True(t, plan.onlyTenants(nil))
}

func TestNextRetryNeverAfterCancellationOrPreHook(t *testing.T) {
	attempt := &attemptState{resolved: true, targets: []string{"current"}}
	assert.Nil(t, nextRetryAfter(nil, attempt, nil, nil, context.Canceled))
	assert.Nil(t, nextRetryAfter(nil, attempt, nil, nil, hookError{stage: "pre", run: "false"}))
}

func TestMergeAttemptResults(t *testing.T) {
	earlier := []ChangeResult{
		{target: "t", Section: SectionUsers, Item: "alice", Action: ActionCreated},
		{target: "t", Section: SectionUsers, Item: "bob", Action: ActionFailed, Err: errors.New("x")},
	}
	latest := []ChangeResult{
		{target: "t", Section: SectionUsers, Item: "alice", Action: ActionUnchanged},
		{target: "t", Section: SectionUsers, Item: "bob", Action: ActionCreated},
		{target: "t", Section: SectionUsers, Item: "carol", Action: ActionCreated},
	}
	merged := mergeAttemptResults(earlier, latest)
	require.Len(t, merged, 3)
	// The change of the first attempt stands
	assert.Equal(t, ActionCreated, merged[0].Action)
	assert.Equal(t, 0, merged[0].Attempts)
	assert.Equal(t, ActionCreated, merged[1].Action)
	assert.NoError(t, merged[1].Err)
	assert.Equal(t, 2, merged[1].Attempts)
	assert.Equal(t, "carol", merged[2].Item)

	// A third attempt counts on
	merged[1].Action = ActionFailed
	again := mergeAttemptResults(merged, []ChangeResult{{target: "t", Section: SectionUsers, Item: "bob", Action: ActionFailed}})
	assert.Equal(t, 3, again[1].Attempts)
}

func TestReportIncludesAttempts(t *testing.T) {
	results := []ChangeResult{
		{Section: SectionUsers, Item: "bob", Action: ActionCreated, Attempts: 2},
		{Section: SectionUsers, Item: "alice", Action: ActionCreated},
	}
	report := BuildRunReport(results, nil, "tenant.yaml", "", time.Now(), time.Second, false, nil)
	raw, err := report.JSON()
	require.NoError(t, err)
	var decoded struct {
		Results []map[string]any `json:"results"`
	}
	require.NoError(t, json.Unmarshal(raw, &decoded))
	assert.EqualValues(t, 2, decoded.Results[0]["attempts"])
	assert.NotContains(t, decoded.Results[1], "attempts")
	assert.Contains(t, report.Markdown(), "| users | bob | created (2 attempts) |")
}
