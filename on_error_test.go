package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// failingHook is a pre hook which fails for the given tenants
func failingHook(tenants ...string) HooksSpec {
	if len(tenants) == 0 {
		tenants = []string{"none"}
	}
	return HooksSpec{Pre: []HookSpec{{Name: "gate", Run: fmt.Sprintf(`case "$C8Y_TENANT" in %s) exit 1;; esac`, strings.Join(tenants, "|"))}}}
}

// workManifest runs one command per target, after a pre hook which fails
// for the given tenants
func workManifest(failing ...string) *Manifest {
	return &Manifest{
		Hooks:    failingHook(failing...),
		Commands: []CommandGroupSpec{{Name: "work", Actions: []string{`echo "$C8Y_TENANT" >> applied.txt`}}},
	}
}

// executedIn returns the tenants in which a command ran
func executedIn(results []ChangeResult) []string {
	var tenants []string
	for _, result := range results {
		if result.Section == SectionCommands && result.Action == ActionExecuted {
			tenants = append(tenants, result.Tenant)
		}
	}
	return tenants
}

// Without --on-error continue no target starts after a failed one, one after
// another
func TestWithoutContinueOnErrorAFailureStopsTheRun(t *testing.T) {
	var out bytes.Buffer
	s, _ := targetsSyncer(t, 1, &out)
	err := s.applyTargets(context.Background(), workManifest("t2"), concurrentTargets(4), []string{SectionCommands})
	assert.ErrorAs(t, err, new(hookError))
	assert.False(t, errors.As(err, new(*targetErrors)))
	assert.Equal(t, []string{"t1"}, executedIn(s.Results))
	assert.NotContains(t, out.String(), "t3")
}

// With --on-error continue every target is attempted, and the error lists every
// failed target in the order of the targets
func TestContinueOnErrorAppliesEveryTarget(t *testing.T) {
	for _, workers := range []int{1, 3} {
		t.Run(fmt.Sprintf("workers=%d", workers), func(t *testing.T) {
			var out bytes.Buffer
			s, _ := targetsSyncer(t, workers, &out)
			s.ContinueOnError = true
			err := s.applyTargets(context.Background(), workManifest("t2", "t4"), concurrentTargets(5), []string{SectionCommands})
			require.Error(t, err)
			lines := strings.Split(err.Error(), "\n")
			require.Len(t, lines, 3, err.Error())
			assert.Equal(t, "2 of 5 tenants stopped with an error:", lines[0])
			assert.Contains(t, lines[1], "  - t2: pre hook failed")
			assert.Contains(t, lines[2], "  - t4: pre hook failed")
			assert.ErrorAs(t, err, new(hookError))
			assert.ElementsMatch(t, []string{"t1", "t3", "t5"}, executedIn(s.Results))
			assert.Contains(t, out.String(), "✗ Tenant stopped: pre hook failed", "the error is printed where it happened")
		})
	}
}

func TestContinueOnErrorWhenEveryTargetFails(t *testing.T) {
	for _, workers := range []int{1, 2} {
		t.Run(fmt.Sprintf("workers=%d", workers), func(t *testing.T) {
			var out bytes.Buffer
			s, _ := targetsSyncer(t, workers, &out)
			s.ContinueOnError = true
			err := s.applyTargets(context.Background(), workManifest("*"), concurrentTargets(3), []string{SectionCommands})
			assert.ErrorContains(t, err, "3 of 3 tenants stopped with an error:")
			for _, label := range []string{"t1", "t2", "t3"} {
				assert.ErrorContains(t, err, "- "+label+": ")
			}
			assert.Empty(t, executedIn(s.Results))
		})
	}
}

// A failed item is recorded, and stops neither its target nor the run
func TestContinueOnErrorFailedItemsAreNotTargetErrors(t *testing.T) {
	var out bytes.Buffer
	s, _ := targetsSyncer(t, 1, &out)
	s.ContinueOnError = true
	manifest := &Manifest{Commands: []CommandGroupSpec{{Name: "work", Actions: []string{"exit 1"}}}}
	require.NoError(t, s.applyTargets(context.Background(), manifest, concurrentTargets(2), []string{SectionCommands}))
	_, failures := s.Summary()
	assert.Len(t, failures, 2)
}

// The error of a single target reads as without the flag
func TestContinueOnErrorWithTheCurrentTenant(t *testing.T) {
	s, _ := newTestSyncer(t)
	s.ContinueOnError = true
	err := s.ApplyWithRetries(context.Background(), workManifest("*"), []string{SectionCommands})
	assert.EqualError(t, err, hookError{stage: "pre", run: workManifest("*").Hooks.Pre[0].Run}.Error())
}

// Cancelling the run stops new targets, also with --on-error continue
func TestContinueOnErrorStopsWhenCancelled(t *testing.T) {
	for _, workers := range []int{1, 2} {
		t.Run(fmt.Sprintf("workers=%d", workers), func(t *testing.T) {
			var out bytes.Buffer
			s, dir := targetsSyncer(t, workers, &out)
			s.ContinueOnError = true
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			// t1 fails, then t2 is running when the run is cancelled
			started := filepath.Join(dir, "started")
			manifest := workManifest()
			manifest.Hooks.Pre[0].Run = fmt.Sprintf(`case "$C8Y_TENANT" in t1) exit 1;; esac; touch %q; exec sleep 30`, started)
			go func() {
				for ctx.Err() == nil {
					if _, err := os.Stat(started); err == nil {
						cancel()
					}
					time.Sleep(5 * time.Millisecond)
				}
			}()
			err := s.applyTargets(ctx, manifest, concurrentTargets(9), []string{SectionCommands})
			assert.ErrorIs(t, err, context.Canceled)
			assert.ErrorContains(t, err, "t1: pre hook failed", "the failures so far are still reported")
			assert.NotContains(t, out.String(), "t4")
			assert.Empty(t, executedIn(s.Results))
		})
	}
}

// panicWriter panics when the output of a tenant is written
type panicWriter struct{ tenant string }

func (w panicWriter) Write(p []byte) (int, error) {
	if bytes.Contains(p, []byte("Tenant: "+w.tenant)) {
		panic("unexpected payload")
	}
	return len(p), nil
}

func TestContinueOnErrorRaisesAPanic(t *testing.T) {
	s, dir := newTestSyncer(t)
	s.multiTarget, s.targetConcurrency, s.ContinueOnError = true, 1, true
	s.out = panicWriter{tenant: "t2"}
	assert.Panics(t, func() {
		_ = s.applyTargets(context.Background(), workManifest(), concurrentTargets(3), []string{SectionCommands})
	})
	assert.Equal(t, []string{"t1"}, readLines(t, filepath.Join(dir, "applied.txt")), "no target starts after a panic")
}

// continueSyncer returns a syncer with the targets t1 (the current tenant)
// to t4, which have go-c8y-cli sessions except those in withoutSession
func continueSyncer(t *testing.T, workers int, withoutSession ...string) *Syncer {
	t.Helper()
	f := newFakeC8y(t)
	f.JSON("GET /tenant/currentTenant", http.StatusOK, map[string]any{"name": "t1", "domainName": "t1.example.com"})
	sessions := t.TempDir()
	for _, id := range []string{"t2", "t3", "t4"} {
		f.JSON("GET /tenant/tenants/"+id, http.StatusOK, map[string]any{"id": id, "domain": id + ".example.com"})
		if !strings.Contains(strings.Join(withoutSession, ","), id) {
			writeSessionFile(t, sessions, id+".json", fmt.Sprintf(`{"tenant": %q, "username": "u", "password": "p"}`, id))
		}
	}
	t.Setenv("C8Y_TENANT", "t1")
	s := newFakeSyncer(t, f)
	s.ContinueOnError = true
	s.Targets = &TargetsSpec{
		Tenants:     []string{"t1", "t2", "t3", "t4"},
		Workers:     intPtr(workers),
		Credentials: &TargetCredentials{Mode: CredentialsModeSessions, SessionHome: sessions},
	}
	return s
}

// --retry-failed applies the failed targets again, but not those which
// succeeded or whose pre hook failed. The error of the latter is kept.
func TestContinueOnErrorWithRetryFailed(t *testing.T) {
	for _, workers := range []int{1, 4} {
		t.Run(fmt.Sprintf("workers=%d", workers), func(t *testing.T) {
			s := continueSyncer(t, workers)
			s.RetryFailed = 3
			manifest := &Manifest{
				Hooks: HooksSpec{Pre: []HookSpec{{Name: "gate", Run: `echo "$C8Y_TENANT" >> hooks.txt; [ "$C8Y_TENANT" != t2 ]`}}},
				Commands: []CommandGroupSpec{{Name: "work", Actions: []string{
					`[ "$C8Y_TENANT" != t3 ] || ` + failOnce("t3.marker"),
				}}},
			}
			var err error
			stdout, _ := captureStdio(t, func() {
				err = s.ApplyWithRetries(context.Background(), manifest, []string{SectionCommands})
			})
			assert.ErrorContains(t, err, "1 of 4 tenants stopped with an error:\n  - t2: pre hook failed", "the error of the first attempt is kept")
			assert.Equal(t, 1, strings.Count(stdout, "🔁 Retry"), "nothing is left to retry after the first one")
			assert.ElementsMatch(t, []string{"t1", "t2", "t3", "t4", "t3"}, readLines(t, filepath.Join(s.Resolver.BaseDir, "hooks.txt")))
			assert.ElementsMatch(t, []string{"t1", "t3", "t4"}, executedIn(s.Results))
		})
	}
}

// A target whose credentials can't be obtained fails on its own, and a retry
// obtains them again
func TestContinueOnErrorSkipsATargetWithoutCredentials(t *testing.T) {
	s := continueSyncer(t, 1, "t3")
	var err error
	captureStdio(t, func() {
		err = s.ApplyWithRetries(context.Background(), workManifest(), []string{SectionCommands})
	})
	assert.ErrorContains(t, err, "1 of 4 tenants stopped with an error:\n  - t3: no go-c8y-cli session found in")
	assert.Equal(t, []string{"t1", "t2", "t4"}, executedIn(s.Results))

	// The session is added while the retry waits (here: by the first run)
	s = continueSyncer(t, 1, "t3")
	s.RetryFailed = 1
	manifest := workManifest()
	manifest.Commands[0].Actions = append(manifest.Commands[0].Actions, fmt.Sprintf(
		`printf '{"tenant": "t3", "username": "u", "password": "p"}' > %q`, filepath.Join(s.Targets.Credentials.SessionHome, "t3.json")))
	captureStdio(t, func() {
		err = s.ApplyWithRetries(context.Background(), manifest, []string{SectionCommands})
	})
	require.NoError(t, err, "the error is dropped once the target succeeded")
	assert.Equal(t, []string{"t1", "t2", "t4", "t3"}, readLines(t, filepath.Join(s.Resolver.BaseDir, "applied.txt")))

	// Without the flag no target is applied
	s = continueSyncer(t, 1, "t3")
	s.ContinueOnError = false
	captureStdio(t, func() {
		err = s.ApplyWithRetries(context.Background(), workManifest(), []string{SectionCommands})
	})
	assert.ErrorContains(t, err, "for tenant(s): t3")
	assert.Empty(t, s.Results)
}

// A service user target which can't be subscribed is left out, and the
// credentials application is still released
func TestContinueOnErrorServiceUserCredentials(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(f *fakeC8y)
		err   string
	}{
		{"subscription refused", func(f *fakeC8y) {
			f.JSON("POST /tenant/tenants/t300/applications", http.StatusForbidden, map[string]any{"error": "forbidden"})
		}, "to tenant t300"},
		{"no service user", func(f *fakeC8y) {
			f.JSON("POST /tenant/tenants/t300/applications", http.StatusCreated, map[string]any{})
		}, "no service user available for tenant(s) t300"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			noServiceUserRetryDelay(t)
			f, state := newFakeServiceUsers(t, nil, nil)
			withTemporaryApplication(t, f, state)
			tc.setup(f)
			s := newFakeSyncer(t, f)
			s.ContinueOnError = true
			targets := serviceUserTargets()
			captureStdio(t, func() {
				release, err := s.resolveServiceUserCredentials(context.Background(), targets, &TargetsSpec{}, sectionServiceUserRoles["common"])
				require.NoError(t, err)
				require.NotNil(t, release)
				require.NoError(t, release(context.Background()))
			})
			assert.NotNil(t, targets[0].Auth)
			assert.Nil(t, targets[1].Auth)
			assert.ErrorContains(t, targets[1].credentialsErr, tc.err)
			assert.Len(t, f.Requests(http.MethodDelete, "/application/applications/100"), 1)
		})
	}
}

// An error of the credentials application affects every target
func TestContinueOnErrorStopsWhenNoCredentialsCanBeObtained(t *testing.T) {
	f, _ := newFakeServiceUsers(t, nil, nil)
	f.JSON("POST /application/applications", http.StatusForbidden, map[string]any{"error": "forbidden"})
	s := newFakeSyncer(t, f)
	s.ContinueOnError = true
	captureStdio(t, func() {
		_, err := s.resolveServiceUserCredentials(context.Background(), serviceUserTargets(), &TargetsSpec{}, nil)
		assert.ErrorContains(t, err, "failed to create the temporary credentials application")
	})
}

func TestContinueOnErrorTenantAdminCredentials(t *testing.T) {
	noTenantAdminRetryDelay(t)
	f := newFakeC8y(t)
	fakeTenantAdminLogin(t, f, func() string { return "secret" })
	s := newFakeSyncer(t, f)
	s.ContinueOnError = true
	s.tenantSpecs = []ChildTenantSpec{
		{ID: "t456", AdminName: "admin", AdminPass: "secret"},
		{ID: "t500", AdminName: "admin", AdminPass: "changed-since"},
	}
	targets := []Target{{TenantID: "t500"}, {TenantID: "t456"}}
	require.NoError(t, s.resolveTenantAdminCredentials(context.Background(), targets))
	assert.ErrorContains(t, targets[0].credentialsErr, "were rejected")
	assert.NotNil(t, targets[1].Auth)
}

// The pre hook of a section which runs before the targets stops the run
func TestContinueOnErrorStopsBeforeTheTargets(t *testing.T) {
	s := continueSyncer(t, 1)
	s.RetryFailed = 2
	manifest := workManifest()
	manifest.Microservices = []MicroserviceSpec{{Name: "svc"}}
	manifest.Hooks.Sections = map[string]SectionHooksSpec{SectionMicroservices: {Pre: []HookSpec{{Run: "exit 1"}}}}
	var err error
	stdout, _ := captureStdio(t, func() {
		err = s.ApplyWithRetries(context.Background(), manifest, []string{SectionMicroservices, SectionCommands})
	})
	assert.ErrorAs(t, err, new(hookError))
	assert.False(t, errors.As(err, new(*targetErrors)))
	assert.Empty(t, executedIn(s.Results))
	assert.NotContains(t, stdout, "Retry")
}

// The run command exits with 1, lists the failed items of all tenants, and
// the reports hold the errors of all failed tenants
func TestRunContinueOnError(t *testing.T) {
	f := newFakeC8y(t)
	f.JSON("GET /tenant/currentTenant", http.StatusOK, map[string]any{"name": "t123", "domainName": "t123.example.com"})
	sessions := t.TempDir()
	for _, id := range []string{"t1", "t2", "t3", "t4"} {
		f.JSON("GET /tenant/tenants/"+id, http.StatusOK, map[string]any{"id": id, "domain": id + ".example.com"})
		writeSessionFile(t, sessions, id+".json", fmt.Sprintf(`{"tenant": %q, "username": "u", "password": "p"}`, id))
	}
	setupRunAgainst(t, f)
	t.Setenv("C8Y_SESSION_HOME", sessions)
	dir := t.TempDir()
	manifest := filepath.Join(dir, "tenant.yaml")
	require.NoError(t, os.WriteFile(manifest, []byte(`
hooks:
  pre:
    - name: gate
      run: case "$$C8Y_TENANT" in t1|t3) exit 1;; esac
commands:
  - name: work
    actions:
      - '[ "$$C8Y_TENANT" != t4 ]'
`), 0o600))
	jsonReport, markdownReport := filepath.Join(dir, "report.json"), filepath.Join(dir, "report.md")

	for _, workers := range []string{"1", "4"} {
		var err error
		stdout, _ := captureStdio(t, func() {
			err = runRoot(t, "run", manifest, "--target", "t1,t2,t3,t4", "--credentials-mode", "sessions", "--force", "--noProgress",
				"--workers", workers, "--on-error", "continue", "--fail-on-change", "--report", jsonReport, "--report", markdownReport)
		})
		assert.Equal(t, exitError, exitCode(err))
		for _, text := range []string{"2 of 4 tenants stopped with an error:", "t1: pre hook failed", "t3: pre hook failed"} {
			assert.ErrorContains(t, err, text)
		}
		assert.Contains(t, stdout, "❌ Failures:")
		assert.Contains(t, stdout, "• [commands] t4: work[0]", "the failed items of the other tenants are listed")

		raw, readErr := os.ReadFile(jsonReport)
		require.NoError(t, readErr)
		var report RunReport
		require.NoError(t, json.Unmarshal(raw, &report))
		assert.Equal(t, ReportStatusFailed, report.Summary.Status)
		assert.Equal(t, err.Error(), report.Error)
		assert.Len(t, report.Targets, 4)

		raw, readErr = os.ReadFile(markdownReport)
		require.NoError(t, readErr)
		assert.Contains(t, string(raw), "> **Run failed:** 2 of 4 tenants stopped with an error:<br>  - t1: ")
	}
}

// A dry run accepts the flag and changes nothing about its result
func TestRunContinueOnErrorDry(t *testing.T) {
	manifest := writeManifest(t, "commands:\n  - name: work\n    actions: [\"true\"]\n")
	t.Setenv("C8Y_SETTINGS_DEFAULTS_DRY", "true")
	var err error
	captureStdio(t, func() {
		err = runRoot(t, "run", manifest, "--target", "t1,t2", "--on-error", "continue", "--fail-on-change")
	})
	assert.Equal(t, exitChanges, exitCode(err))
}

// The live view counts the failed targets, and the ones after them
func TestContinueOnErrorLiveView(t *testing.T) {
	var out lockedBuffer
	s := liveSyncer(t, 1, 100, &out)
	s.ContinueOnError = true
	require.Error(t, s.applyTargets(context.Background(), workManifest("t1"), concurrentTargets(3), []string{SectionCommands}))
	assert.Contains(t, ansiPattern.ReplaceAllString(string(out.Bytes()), ""), "✗ 3 tenants (1 failed) in")
}

// A target which was not confirmed is neither applied nor counted
func TestContinueOnErrorWithADeclinedTarget(t *testing.T) {
	s := continueSyncer(t, 1)
	s.Confirm = func(context.Context, confirmRequest) (confirmation, error) {
		return confirmation{skipTargets: map[string]bool{"t3": true}}, nil
	}
	var err error
	captureStdio(t, func() {
		err = s.ApplyWithRetries(context.Background(), workManifest("t2"), []string{SectionCommands})
	})
	assert.ErrorContains(t, err, "1 of 3 tenants stopped with an error:")
	assert.Equal(t, []string{"t1", "t4"}, executedIn(s.Results))
}

func TestRunOnErrorValidation(t *testing.T) {
	manifest := writeManifest(t, "commands:\n  - name: work\n    actions: [\"true\"]\n")
	t.Setenv("C8Y_SETTINGS_DEFAULTS_DRY", "true")
	for _, value := range []string{"ignore", ""} {
		var err error
		captureStdio(t, func() { err = runRoot(t, "run", manifest, "--on-error", value) })
		assert.EqualError(t, err, fmt.Sprintf("invalid --on-error %q: use stop or continue", value))
	}
	for _, value := range []string{"stop", "Continue"} {
		var err error
		captureStdio(t, func() { err = runRoot(t, "run", manifest, "--on-error", value) })
		assert.NoError(t, err)
	}
	assert.Equal(t, OnErrorStop, newRunCmd().Flags().Lookup("on-error").DefValue)
}
