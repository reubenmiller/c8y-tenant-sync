package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/reubenmiller/go-c8y/v2/pkg/c8y/api/authentication"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// concurrentTargets returns n targets t1 to tn with their own credentials,
// as the target credentials provide them
func concurrentTargets(n int) []Target {
	targets := make([]Target, n)
	for i := range targets {
		id := fmt.Sprintf("t%d", i+1)
		targets[i] = Target{TenantID: id, Auth: &authentication.AuthOptions{Tenant: id, Username: "service", Password: "secret"}}
	}
	return targets
}

// targetsSyncer returns a syncer which applies targets with the given
// concurrency and prints to out
func targetsSyncer(t *testing.T, concurrency int, out *bytes.Buffer) (*Syncer, string) {
	t.Helper()
	s, dir := newTestSyncer(t)
	s.multiTarget = true
	s.targetConcurrency = concurrency
	s.out = out
	return s, dir
}

// resultKeys returns the tenant, section, item and action of the results
func resultKeys(results []ChangeResult) []string {
	keys := make([]string, 0, len(results))
	for _, result := range results {
		keys = append(keys, strings.Join([]string{result.Tenant, result.Section, result.Item, string(result.Action)}, "|"))
	}
	return keys
}

func TestForEachTargetRunsInOrderWithALimitOfOne(t *testing.T) {
	var order []int
	err := forEachTarget(context.Background(), 4, 1, func(i int) error {
		order = append(order, i)
		if i == 2 {
			return errors.New("boom")
		}
		return nil
	})
	assert.EqualError(t, err, "boom", "the error is returned unchanged")
	assert.Equal(t, []int{0, 1, 2}, order)
}

func TestForEachTargetBoundsTheCallsRunning(t *testing.T) {
	var running, peak atomic.Int32
	err := forEachTarget(context.Background(), 12, 3, func(i int) error {
		n := running.Add(1)
		for {
			p := peak.Load()
			if n <= p || peak.CompareAndSwap(p, n) {
				break
			}
		}
		time.Sleep(10 * time.Millisecond)
		running.Add(-1)
		return nil
	})
	require.NoError(t, err)
	assert.Equal(t, int32(3), peak.Load())
}

// A panic in a call reaches the caller on its own goroutine, so the
// deferred calls of the caller (such as releasing the credentials) run
func TestForEachTargetRaisesAPanicOnTheCaller(t *testing.T) {
	var finished atomic.Int32
	released := false
	var recovered any
	func() {
		defer func() { recovered = recover() }()
		defer func() { released = true }()
		_ = forEachTarget(context.Background(), 6, 3, func(i int) error {
			if i == 1 {
				panic(errors.New("unexpected payload"))
			}
			time.Sleep(10 * time.Millisecond)
			finished.Add(1)
			return nil
		})
	}()
	require.NotNil(t, recovered, "the panic reaches the caller")
	assert.True(t, released, "the deferred calls of the caller run")
	p, ok := recovered.(*targetPanic)
	require.True(t, ok)
	assert.EqualError(t, errors.Unwrap(p), "unexpected payload")
	assert.Contains(t, p.Error(), "goroutine stack of the target")
	assert.GreaterOrEqual(t, finished.Load(), int32(2), "the calls already running finish")
	assert.Less(t, finished.Load(), int32(5), "no further calls start")
}

func TestForEachTargetStopsStartingWhenCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	var started atomic.Int32
	err := forEachTarget(ctx, 10, 2, func(i int) error {
		started.Add(1)
		cancel()
		return nil
	})
	assert.ErrorIs(t, err, context.Canceled)
	assert.LessOrEqual(t, started.Load(), int32(2))
}

// N targets applied N at a time give the results of a sequential run
func TestConcurrentTargetsMatchSequentialResults(t *testing.T) {
	// The first group of each target waits until the given number of targets
	// arrived, so with more than one it only ends when the targets run at
	// the same time
	manifest := func(meet int) *Manifest {
		arrive := fmt.Sprintf(`touch "arrived.$C8Y_TENANT"; while [ "$(ls arrived.* | wc -l)" -lt %d ]; do sleep 0.01; done`, meet)
		return &Manifest{
			Commands: []CommandGroupSpec{
				{Name: "first", Actions: []string{"echo a", arrive, "echo b"}},
				{Name: "second", Actions: []string{"echo c"}},
			},
		}
	}
	only := []string{SectionCommands}
	// Only ends the wait when the targets do not run at the same time
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	var sequentialOut bytes.Buffer
	sequential, _ := targetsSyncer(t, 1, &sequentialOut)
	require.NoError(t, sequential.applyTargets(ctx, manifest(1), concurrentTargets(4), only))

	var concurrentOut bytes.Buffer
	concurrent, _ := targetsSyncer(t, 4, &concurrentOut)
	require.NoError(t, concurrent.applyTargets(ctx, manifest(4), concurrentTargets(4), only))
	require.NoError(t, ctx.Err(), "the targets did not run at the same time")

	require.Len(t, concurrent.Results, 16)
	assert.ElementsMatch(t, resultKeys(sequential.Results), resultKeys(concurrent.Results))
	assert.NotContains(t, sequentialOut.String(), "started", "no progress lines one after another")
	assert.Contains(t, concurrentOut.String(), "▶ t1 started")

	// Each target has its timings
	timings := concurrent.Timings()
	require.Len(t, timings, 4)
	for _, timing := range timings {
		assert.Positive(t, timing.Duration)
		require.Len(t, timing.Sections, 1)
		assert.Equal(t, SectionCommands, timing.Sections[0].Section)
	}
}

// The lines of each target are printed as one block when it ends
func TestConcurrentTargetsGroupTheirOutput(t *testing.T) {
	var out bytes.Buffer
	s, _ := targetsSyncer(t, 3, &out)
	manifest := &Manifest{
		Commands: []CommandGroupSpec{
			{Name: "steps", Actions: []string{"sleep 0.02; echo one", "sleep 0.02; echo two", "sleep 0.02; echo three"}},
		},
	}
	require.NoError(t, s.applyTargets(context.Background(), manifest, concurrentTargets(3), []string{SectionCommands}))

	lines := strings.Split(out.String(), "\n")
	for _, label := range []string{"t1", "t2", "t3"} {
		assert.Contains(t, lines, "▶ "+label+" started")
		assert.Regexp(t, `✓ `+label+` done \(\d+\.\ds\)`, out.String())

		// The header and the result lines of the target are contiguous
		header := -1
		for i, line := range lines {
			if line == "🏢 Tenant: "+label {
				header = i
			}
		}
		require.NotEqual(t, -1, header, out.String())
		block := 0
		for _, line := range lines[header+1:] {
			if !strings.HasPrefix(line, "  ") && !strings.HasPrefix(line, "      ") {
				break
			}
			if strings.Contains(line, " "+label+": ") || strings.HasPrefix(line, "      ") {
				block++
				continue
			}
			t.Fatalf("line of another target in the block of %s: %q\n%s", label, line, out.String())
		}
		assert.Equal(t, 6, block, "three results and three output lines of %s:\n%s", label, out.String())
	}
}

// With --verbose the lines are printed as they happen, prefixed with the
// tenant
func TestConcurrentTargetsVerbosePrefixesLines(t *testing.T) {
	var out bytes.Buffer
	s, _ := targetsSyncer(t, 2, &out)
	s.Verbose = true
	manifest := &Manifest{Commands: []CommandGroupSpec{{Name: "steps", Actions: []string{"echo one"}}}}
	require.NoError(t, s.applyTargets(context.Background(), manifest, concurrentTargets(2), []string{SectionCommands}))

	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		switch {
		case strings.HasPrefix(line, "▶ "), strings.HasPrefix(line, "✓ "):
		case strings.HasPrefix(line, "[t1] "):
			assert.NotContains(t, line, "t2:")
		case strings.HasPrefix(line, "[t2] "):
			assert.NotContains(t, line, "t1:")
		default:
			t.Errorf("line without a tenant prefix: %q", line)
		}
	}
	assert.Contains(t, out.String(), "[t1]   ▸ [commands] t1: steps[0] (executed)")
	assert.NotContains(t, out.String(), "[t1] \n", "empty lines are left out")
	assert.Contains(t, out.String(), "[t2] 🏢 Tenant: t2")
}

// A failing target stops only itself: no further targets start, the
// targets already running finish, and the error names the tenant
func TestConcurrentTargetsFailureStopsNewTargets(t *testing.T) {
	var out bytes.Buffer
	s, dir := targetsSyncer(t, 2, &out)
	marker := filepath.Join(dir, "t2.failed")
	manifest := &Manifest{
		Hooks: HooksSpec{Pre: []HookSpec{{Name: "gate", Run: fmt.Sprintf(
			// t2 fails at once; the others wait until it did, so t1 is
			// still running when t2 fails
			`if [ "$C8Y_TENANT" = t2 ]; then touch %q; exit 1; fi; while [ ! -f %q ]; do sleep 0.01; done; sleep 0.3`, marker, marker)}}},
		Commands: []CommandGroupSpec{{Name: "work", Actions: []string{"echo done"}}},
	}

	err := s.applyTargets(context.Background(), manifest, concurrentTargets(5), []string{SectionCommands})
	require.Error(t, err)
	assert.ErrorContains(t, err, "t2: ")
	assert.ErrorAs(t, err, new(hookError))

	tenants := map[string]bool{}
	for _, result := range s.Results {
		tenants[result.Tenant] = true
	}
	assert.Equal(t, map[string]bool{"t1": true, "t2": true}, tenants, "no target started after the failure")
	executed := false
	for _, result := range s.Results {
		if result.Tenant == "t1" && result.Section == SectionCommands {
			executed = result.Action == ActionExecuted
		}
	}
	assert.True(t, executed, "the running target finished")
	assert.Contains(t, out.String(), "✗ t2 failed")
	assert.Contains(t, out.String(), "✓ t1 done")
	assert.NotContains(t, out.String(), "t3")
}

// A microservice used by all targets is created and uploaded once, and the
// targets are subscribed to it concurrently
func TestConcurrentTargetsUploadASharedMicroserviceOnce(t *testing.T) {
	f := fakeMicroserviceTenant(t)
	targets := []Target{{TenantID: "t200"}, {TenantID: "t300"}, {TenantID: "t400"}}
	var subscribing, peak atomic.Int32
	for _, target := range targets {
		f.JSON("GET /tenant/tenants/"+target.TenantID+"/applications", http.StatusOK, map[string]any{"references": []any{}, "statistics": stats()})
		f.Handle("POST /tenant/tenants/"+target.TenantID+"/applications", func(w http.ResponseWriter, r *http.Request) {
			n := subscribing.Add(1)
			defer subscribing.Add(-1)
			for {
				p := peak.Load()
				if n <= p || peak.CompareAndSwap(p, n) {
					break
				}
			}
			time.Sleep(50 * time.Millisecond)
			writeJSON(w, http.StatusCreated, map[string]any{})
		})
	}
	// The upload takes a while, so the other targets have to wait for it
	f.Handle("POST /application/applications/50/binaries", func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(50 * time.Millisecond)
		writeJSON(w, http.StatusCreated, map[string]any{"id": "50"})
	})

	var out bytes.Buffer
	s := newFakeSyncer(t, f)
	s.multiTarget = true
	s.targetConcurrency = 3
	s.out = &out
	source := Source{Path: serviceZip(t, "my-service-1.1.0.zip")}
	manifest := &Manifest{Microservices: []MicroserviceSpec{{Name: "my-service", Source: &source}}}

	require.NoError(t, s.applyMicroservicesFirst(context.Background(), manifest, targets, nil))

	assert.Len(t, exactRequests(f, http.MethodPost, "/application/applications"), 1, "created once")
	assert.Len(t, f.Requests(http.MethodPost, "/application/applications/50/binaries"), 1, "uploaded once")
	for _, target := range targets {
		assert.Len(t, f.Requests(http.MethodPost, "/tenant/tenants/"+target.TenantID+"/applications"), 1)
		assert.True(t, s.microservicesApplied[target.TenantID])
	}
	assert.Greater(t, peak.Load(), int32(1), "the targets were subscribed at the same time")
	_, failures := s.Summary()
	assert.Empty(t, failures)
}

// The sources of the sections are resolved once before the first target:
// a GitHub source used by three targets sends one request in total
func TestApplyPrefetchesSourcesOnceForAllTargets(t *testing.T) {
	github := newCountingGitHub(t)
	s := &Syncer{
		DryRun:   true,
		Resolver: NewSourceResolver(t.TempDir(), t.TempDir(), true),
		Targets:  &TargetsSpec{Tenants: []string{"t1", "t2", "t3"}, Workers: intPtr(3)},
	}
	s.Resolver.HTTPClient = &http.Client{}
	s.Resolver.GitHubAPI = github.server.URL
	// The first output of the targets is their progress line: the source
	// was resolved before
	out := &firstWriteProbe{probe: github.total}
	s.out = out
	source := linkedGitHub("", "*.deb")
	manifest := &Manifest{Software: []SoftwareSpec{{Source: source}, {Source: source}}}

	require.NoError(t, s.Apply(context.Background(), manifest, nil))

	assert.Equal(t, 1, out.atFirstWrite, "resolved before the first target")
	assert.Equal(t, 1, github.total(), "one release request for all targets")
	tenants := map[string]int{}
	for _, result := range s.Results {
		require.NotEqual(t, ActionFailed, result.Action, result.Err)
		tenants[result.Tenant]++
	}
	assert.Len(t, tenants, 3)
}

// firstWriteProbe is a writer which calls probe on its first write
type firstWriteProbe struct {
	mu           sync.Mutex
	buf          bytes.Buffer
	probe        func() int
	atFirstWrite int
	written      bool
}

// Write records the value of probe on the first write
func (w *firstWriteProbe) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.written {
		w.written = true
		w.atFirstWrite = w.probe()
	}
	return w.buf.Write(p)
}

// --retry-failed sends a failed source lookup again
func TestRetryFailedForgetsFailedSourceLookups(t *testing.T) {
	t.Setenv("GITHUB_TOKEN", "")
	t.Setenv("GH_TOKEN", "")
	var requests atomic.Int32
	github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requests.Add(1) == 1 {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"tag_name": "v1.0.0",
			"assets":   []map[string]any{{"name": "tedge_1.0.0_arm64.deb", "browser_download_url": "https://example.com/tedge_1.0.0_arm64.deb"}},
		})
	}))
	t.Cleanup(github.Close)

	f := fakeSoftwareRepository(t, nil)
	s := newFakeSyncer(t, f)
	s.Resolver.HTTPClient = &http.Client{}
	s.Resolver.GitHubAPI = github.URL
	s.RetryFailed = 1
	manifest := &Manifest{Software: []SoftwareSpec{{Source: Source{GitHub: &GitHubSource{Repo: "acme/tedge", LinkOnly: boolPtr(true)}}}}}

	var err error
	captureStdio(t, func() {
		err = s.ApplyWithRetries(context.Background(), manifest, []string{SectionSoftware})
	})
	require.NoError(t, err)
	assert.Equal(t, int32(2), requests.Load(), "the lookup which failed was sent again")
	var created bool
	for _, result := range s.Results {
		created = created || (result.Section == SectionSoftware && result.Action == ActionCreated)
	}
	assert.True(t, created, "the retry resolved the source: %+v", s.Results)
}

func TestWorkersValidation(t *testing.T) {
	for _, value := range []int{0, 21, -1} {
		err := (&TargetsSpec{Workers: intPtr(value)}).Validate()
		assert.ErrorContains(t, err, "workers must be between 1 and 20", value)
	}
	for _, value := range []int{1, 4, 20} {
		assert.NoError(t, (&TargetsSpec{Workers: intPtr(value)}).Validate())
	}
	assert.Equal(t, 1, (*TargetsSpec)(nil).WorkerCount())
	assert.Equal(t, 1, (&TargetsSpec{}).WorkerCount())
	assert.Equal(t, 4, (&TargetsSpec{Workers: intPtr(4)}).WorkerCount())
}

func TestWorkersFlagOverridesTheManifest(t *testing.T) {
	manifestSpec := &TargetsSpec{AllChildren: true, Workers: intPtr(2)}

	spec := mergeTargetOverrides(manifestSpec, nil, "", intPtr(5))
	require.NotNil(t, spec)
	assert.Equal(t, 5, spec.WorkerCount())
	assert.True(t, spec.AllChildren, "the selection of the manifest is kept")
	assert.Equal(t, 2, manifestSpec.WorkerCount(), "the manifest is not changed")

	spec = mergeTargetOverrides(manifestSpec, &TargetsSpec{Tenants: []string{"t1"}}, "", nil)
	assert.Equal(t, 2, spec.WorkerCount(), "a target flag keeps the manifest's workers")

	spec = mergeTargetOverrides(nil, nil, "", intPtr(3))
	assert.Equal(t, 3, spec.WorkerCount())
	assert.False(t, spec.HasRemoteSelection())
}

func TestRunWorkersFlagValidation(t *testing.T) {
	dir := t.TempDir()
	manifest := filepath.Join(dir, "tenant.yaml")
	invalid := filepath.Join(dir, "invalid.yaml")
	require.NoError(t, os.WriteFile(manifest, []byte("targets:\n  workers: 2\n"), 0o600))
	require.NoError(t, os.WriteFile(invalid, []byte("targets:\n  workers: 21\n"), 0o600))
	t.Setenv("C8Y_SETTINGS_DEFAULTS_DRY", "true")

	for _, value := range []string{"0", "21"} {
		var err error
		captureStdio(t, func() { err = runRoot(t, "run", manifest, "--workers", value) })
		assert.ErrorContains(t, err, "--workers must be between 1 and 20, got "+value)
	}

	var err error
	captureStdio(t, func() { err = runRoot(t, "run", invalid) })
	assert.ErrorContains(t, err, "workers must be between 1 and 20, got 21", "the manifest value is checked")

	captureStdio(t, func() { err = runRoot(t, "run", manifest, "--workers", "20") })
	assert.NoError(t, err)
}

func TestReportContainsTargetAndSectionDurations(t *testing.T) {
	s := &Syncer{}
	s.recordSectionTime("", SectionTenants, 1500*time.Millisecond)
	s.recordSectionTime("t1", SectionUsers, 2*time.Second)
	s.recordSectionTime("t1", SectionSoftware, 3*time.Second)
	s.recordSectionTime("t1", SectionUsers, time.Second) // a retry
	s.recordTargetTime("t1", 6*time.Second)
	s.recordSectionTime("t2", SectionUsers, 250*time.Millisecond)
	s.recordTargetTime("t2", 300*time.Millisecond)

	results := []ChangeResult{
		{Tenant: "t1", Section: SectionUsers, Item: "alice", Action: ActionCreated},
		{Tenant: "t2", Section: SectionUsers, Item: "alice", Action: ActionUnchanged},
	}
	report := BuildRunReport(results, nil, "tenant.yaml", "", time.Now(), time.Second, false, nil)
	report.AddTimings(s.Timings())

	assert.Equal(t, []ReportSectionTiming{{Section: SectionTenants, DurationSeconds: 1.5}}, report.Sections)
	assert.Equal(t, []ReportTargetTiming{
		{Tenant: "t1", DurationSeconds: 6, Sections: []ReportSectionTiming{
			{Section: SectionUsers, DurationSeconds: 3},
			{Section: SectionSoftware, DurationSeconds: 3},
		}},
		{Tenant: "t2", DurationSeconds: 0.3, Sections: []ReportSectionTiming{{Section: SectionUsers, DurationSeconds: 0.25}}},
	}, report.Targets)

	raw, err := report.JSON()
	require.NoError(t, err)
	assert.Contains(t, string(raw), `"targets": [`)
	assert.Contains(t, string(raw), `"durationSeconds": 0.25`)

	markdown := report.Markdown()
	assert.Contains(t, markdown, "### Tenant `t1`\n\nDuration: 6.0s\n")
	assert.Contains(t, markdown, "### Tenant `t2`\n\nDuration: 0.3s\n")
}

// A run records the time of each section it applies
func TestApplyRecordsSectionTimes(t *testing.T) {
	s, _ := newTestSyncer(t)
	manifest := &Manifest{Commands: []CommandGroupSpec{{Name: "x", Actions: []string{"true"}}}}
	captureStdio(t, func() {
		require.NoError(t, s.Apply(context.Background(), manifest, []string{SectionCommands}))
	})
	timings := s.Timings()
	require.Len(t, timings, 1)
	assert.Equal(t, "current", timings[0].Target)
	require.Len(t, timings[0].Sections, 1)
	assert.Equal(t, SectionCommands, timings[0].Sections[0].Section)
}

// linePrefixWriter keeps incomplete lines until they end
func TestLinePrefixWriter(t *testing.T) {
	var out bytes.Buffer
	var mu sync.Mutex
	w := &linePrefixWriter{w: &out, mu: &mu, prefix: "[t1] "}
	_, _ = w.Write([]byte("a\nb"))
	assert.Equal(t, "[t1] a\n", out.String())
	_, _ = w.Write([]byte("c\n"))
	_, _ = w.Write([]byte("d"))
	w.Flush()
	assert.Equal(t, "[t1] a\n[t1] bc\n[t1] d\n", out.String())
}

// --workers wins over the go-c8y-cli workers setting, which wins over the
// manifest. A setting above the maximum is capped, an invalid one fails.
func TestResolveWorkers(t *testing.T) {
	got, err := resolveWorkers(intPtr(3), "7")
	require.NoError(t, err)
	assert.Equal(t, 3, *got, "the flag wins over the setting")

	got, err = resolveWorkers(nil, "7")
	require.NoError(t, err)
	assert.Equal(t, 7, *got, "the setting applies without the flag")

	got, err = resolveWorkers(nil, "")
	require.NoError(t, err)
	assert.Nil(t, got, "the manifest applies without the flag and the setting")

	captureStdio(t, func() { got, err = resolveWorkers(nil, "50") })
	require.NoError(t, err)
	assert.Equal(t, MaxWorkers, *got, "a larger setting is capped")

	for _, value := range []string{"0", "-1", "four"} {
		_, err = resolveWorkers(nil, value)
		assert.ErrorContains(t, err, "invalid C8Y_SETTINGS_DEFAULTS_WORKERS", value)
	}
	_, err = resolveWorkers(intPtr(21), "")
	assert.ErrorContains(t, err, "--workers must be between 1 and 20, got 21")

	spec := mergeTargetOverrides(&TargetsSpec{AllChildren: true, Workers: intPtr(2)}, nil, "", intPtr(7))
	assert.Equal(t, 7, spec.WorkerCount(), "the setting overrides targets.workers")
}

// The go-c8y-cli workers setting is read from the environment and applied by
// the run command
func TestRunReadsTheWorkersSetting(t *testing.T) {
	assert.Equal(t, "4", runtimeFromLookup(func(key string) (string, bool) {
		if key == EnvWorkers {
			return " 4 ", true
		}
		return "", false
	}).Workers)

	dir := t.TempDir()
	manifest := filepath.Join(dir, "tenant.yaml")
	require.NoError(t, os.WriteFile(manifest, []byte("targets:\n  workers: 2\n"), 0o600))
	t.Setenv("C8Y_SETTINGS_DEFAULTS_DRY", "true")
	t.Setenv(EnvWorkers, "nope")

	var err error
	captureStdio(t, func() { err = runRoot(t, "run", manifest) })
	assert.ErrorContains(t, err, `invalid C8Y_SETTINGS_DEFAULTS_WORKERS "nope"`)

	captureStdio(t, func() { err = runRoot(t, "run", manifest, "--workers", "2") })
	assert.NoError(t, err, "the flag wins, so the setting is not read")
}
