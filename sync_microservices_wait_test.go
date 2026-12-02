package main

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The uploaded binary b4 is created at this time, after the binary b3
const uploadedAt = "2026-12-02T10:00:00Z"

// fakeWaitService serves microservice 51 at version 1.0.0 (binary b3), whose
// upload activates the binary b4 and whose status objects come from status
// (called on every readiness check)
func fakeWaitService(t *testing.T, status func(check int) []map[string]any) *fakeC8y {
	f := newFakeC8y(t)
	f = fakeMicroserviceTenant(t, microservice(f.server.URL, map[string]any{
		"activeVersionId": "b3", "manifest": map[string]any{"version": "1.0.0"},
	}))
	var mu sync.Mutex
	active := "b3"
	app := func() map[string]any {
		mu.Lock()
		defer mu.Unlock()
		return microservice(f.server.URL, map[string]any{"activeVersionId": active, "manifest": map[string]any{"version": "1.0.0"}})
	}
	f.Handle("POST /application/applications/51/binaries", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		active = "b4"
		mu.Unlock()
		writeJSON(w, http.StatusCreated, map[string]any{"id": "51", "activeVersionId": "b4"})
	})
	f.Handle("GET /application/applications/51", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, app())
	})
	f.Handle("PUT /application/applications/51", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		active, _ = body["activeVersionId"].(string)
		mu.Unlock()
		writeJSON(w, http.StatusOK, app())
	})
	f.JSON("GET /application/applications/51/binaries", http.StatusOK, map[string]any{
		"attachments": []map[string]any{
			{"id": "b3", "created": "2026-12-01T10:00:00Z"},
			{"id": "b4", "created": uploadedAt},
		},
		"statistics": stats(),
	})
	fakeServiceStatus(f, status)
	return f
}

// fakeServiceStatus serves the status objects of the microservices
func fakeServiceStatus(f *fakeC8y, status func(check int) []map[string]any) {
	var mu sync.Mutex
	checks := 0
	f.Handle("GET /inventory/managedObjects", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		checks++
		check := checks
		mu.Unlock()
		writeJSON(w, http.StatusOK, map[string]any{"managedObjects": status(check), "statistics": stats()})
	})
}

// serviceStatus is a status object of a microservice as the platform writes
// it, with one instance per active instance
func serviceStatus(state string, active, desired int, updated string) map[string]any {
	instances := map[string]any{}
	for i := range active {
		instances["my-service-scope-t123-deployment-"+string(rune('a'+i))] = map[string]any{"restarts": 0, "scheduled": true}
	}
	return map[string]any{
		"id":   "900",
		"type": "c8y_Application_51",
		"c8y_Status": map[string]any{
			"status":      state,
			"details":     map[string]any{"active": active, "desired": desired, "restarts": 0},
			"instances":   instances,
			"lastUpdated": map[string]any{"date": map[string]any{"$date": updated}, "offset": 0},
		},
	}
}

func readyAfterUpload(int) []map[string]any {
	return []map[string]any{serviceStatus("Up", 2, 2, "2026-12-02T10:01:00Z")}
}

func waitingSyncer(t *testing.T, f *fakeC8y) *Syncer {
	s := newFakeSyncer(t, f)
	s.waitInterval = time.Millisecond
	return s
}

func waitingService(filename string, t *testing.T, wait *MicroserviceWaitSpec) MicroserviceSpec {
	return MicroserviceSpec{Name: "my-service", Source: &Source{Path: serviceZip(t, filename)}, Wait: wait}
}

func statusChecks(f *fakeC8y) []recordedRequest {
	return f.Requests(http.MethodGet, "/inventory/managedObjects")
}

func TestMicroserviceBlockingWaitUntilReady(t *testing.T) {
	f := fakeWaitService(t, func(check int) []map[string]any {
		if check < 3 {
			// Starting: the status of the previous binary, then no
			// instance ready yet
			if check == 1 {
				return []map[string]any{serviceStatus("Up", 2, 2, "2026-12-01T12:00:00Z")}
			}
			return []map[string]any{serviceStatus("Unavailable", 0, 2, "2026-12-02T10:00:30Z")}
		}
		return readyAfterUpload(check)
	})
	s := waitingSyncer(t, f)
	spec := waitingService("my-service-1.1.0.zip", t, &MicroserviceWaitSpec{Mode: WaitModeBlocking})
	require.NoError(t, s.SyncMicroservices(context.Background(), []MicroserviceSpec{spec}))

	r := firstResult(s, "my-service")
	assert.Equal(t, ActionUpdated, r.Action, r.Err)
	assert.Equal(t, "version 1.0.0 -> 1.1.0 (uploaded my-service-1.1.0.zip); ready (2/2 instances ready)", r.Detail)
	assert.Len(t, statusChecks(f), 3, "the status of the previous binary does not count")
	assert.Empty(t, f.Requests(http.MethodPut, "/application/applications/51"))
}

func TestMicroserviceBlockingWaitBeforeTheNextEntry(t *testing.T) {
	f := fakeWaitService(t, readyAfterUpload)
	s := waitingSyncer(t, f)
	specs := []MicroserviceSpec{
		waitingService("my-service-1.1.0.zip", t, &MicroserviceWaitSpec{Mode: WaitModeBlocking}),
		{Name: "other-service"},
	}
	require.NoError(t, s.SyncMicroservices(context.Background(), specs))

	var order []string
	for _, r := range s.Results {
		order = append(order, r.Item+": "+r.Detail)
	}
	require.Len(t, s.Results, 3, "%v", order)
	assert.Equal(t, "my-service", s.Results[0].Item)
	assert.Contains(t, s.Results[0].Detail, "; ready (2/2 instances ready)")
	assert.Equal(t, "my-service", s.Results[1].Item, "subscribed, then waited for")
	assert.Equal(t, "other-service", s.Results[2].Item)
}

func TestMicroserviceDeferredWaitAfterTheLastSection(t *testing.T) {
	f := fakeWaitService(t, readyAfterUpload)
	s := waitingSyncer(t, f)
	spec := waitingService("my-service-1.1.0.zip", t, &MicroserviceWaitSpec{Mode: WaitModeDeferred})
	require.NoError(t, s.SyncMicroservices(context.Background(), []MicroserviceSpec{spec}))

	assert.Empty(t, statusChecks(f), "the section does not wait")
	assert.Equal(t, "version 1.0.0 -> 1.1.0 (uploaded my-service-1.1.0.zip)", firstResult(s, "my-service").Detail)

	s.WaitForMicroservices(context.Background())

	r := firstResult(s, "my-service")
	assert.Equal(t, ActionUpdated, r.Action, r.Err)
	assert.Equal(t, "version 1.0.0 -> 1.1.0 (uploaded my-service-1.1.0.zip); ready (2/2 instances ready)", r.Detail)
	assert.Len(t, s.Results, 2, "the outcome amends the upload result")

	s.WaitForMicroservices(context.Background())
	assert.Len(t, statusChecks(f), 1, "a microservice is waited for once")
}

func TestApplyWaitsForDeferredMicroservices(t *testing.T) {
	f := fakeWaitService(t, readyAfterUpload)
	s := waitingSyncer(t, f)
	manifest := &Manifest{Microservices: []MicroserviceSpec{
		waitingService("my-service-1.1.0.zip", t, &MicroserviceWaitSpec{Mode: WaitModeDeferred}),
	}}
	require.NoError(t, s.Apply(context.Background(), manifest, []string{SectionMicroservices}))

	assert.Contains(t, firstResult(s, "my-service").Detail, "; ready (2/2 instances ready)")
}

func TestMicroserviceWaitDefaultFromTheRun(t *testing.T) {
	f := fakeWaitService(t, readyAfterUpload)
	s := waitingSyncer(t, f)
	s.WaitMode = WaitModeBlocking
	require.NoError(t, s.SyncMicroservices(context.Background(), []MicroserviceSpec{waitingService("my-service-1.1.0.zip", t, nil)}))

	assert.Contains(t, firstResult(s, "my-service").Detail, "; ready (2/2 instances ready)")
}

func TestMicroserviceWaitModeOfTheEntryWins(t *testing.T) {
	f := fakeWaitService(t, readyAfterUpload)
	s := waitingSyncer(t, f)
	s.WaitMode = WaitModeBlocking
	spec := waitingService("my-service-1.1.0.zip", t, &MicroserviceWaitSpec{Mode: WaitModeNone})
	require.NoError(t, s.SyncMicroservices(context.Background(), []MicroserviceSpec{spec}))
	s.WaitForMicroservices(context.Background())

	assert.Empty(t, statusChecks(f))
	assert.Equal(t, "version 1.0.0 -> 1.1.0 (uploaded my-service-1.1.0.zip)", firstResult(s, "my-service").Detail)
}

func TestMicroserviceWithoutWaitIsNotChecked(t *testing.T) {
	f := fakeWaitService(t, readyAfterUpload)
	s := waitingSyncer(t, f)
	require.NoError(t, s.SyncMicroservices(context.Background(), []MicroserviceSpec{waitingService("my-service-1.1.0.zip", t, nil)}))
	s.WaitForMicroservices(context.Background())

	assert.Empty(t, statusChecks(f))
}

func TestMicroserviceWithoutUploadIsNotWaitedFor(t *testing.T) {
	f := fakeWaitService(t, readyAfterUpload)
	s := waitingSyncer(t, f)
	spec := waitingService("my-service-1.0.0.zip", t, &MicroserviceWaitSpec{Mode: WaitModeBlocking})
	require.NoError(t, s.SyncMicroservices(context.Background(), []MicroserviceSpec{spec}))

	assert.Equal(t, "version 1.0.0 already active", firstResult(s, "my-service").Detail)
	assert.Empty(t, statusChecks(f))
}

func TestMicroserviceNotReadyInTimeFails(t *testing.T) {
	f := fakeWaitService(t, func(int) []map[string]any {
		return []map[string]any{serviceStatus("Unavailable", 0, 2, "2026-12-02T10:00:30Z")}
	})
	s := waitingSyncer(t, f)
	spec := waitingService("my-service-1.1.0.zip", t, &MicroserviceWaitSpec{Mode: WaitModeBlocking, Timeout: "250ms"})
	require.NoError(t, s.SyncMicroservices(context.Background(), []MicroserviceSpec{spec}))

	r := firstResult(s, "my-service")
	assert.Equal(t, ActionFailed, r.Action)
	assert.Equal(t, "version 1.0.0 -> 1.1.0 (uploaded my-service-1.1.0.zip)", r.Detail)
	assert.EqualError(t, r.Err, "version 1.1.0 not ready after 250ms (0/2 instances ready, status Unavailable)")
	assert.Empty(t, f.Requests(http.MethodPut, "/application/applications/51"), "onFailure: fail keeps the new binary")
}

func TestMicroserviceWithoutStatusIsNotReady(t *testing.T) {
	f := fakeWaitService(t, func(int) []map[string]any { return []map[string]any{} })
	s := waitingSyncer(t, f)
	spec := waitingService("my-service-1.1.0.zip", t, &MicroserviceWaitSpec{Mode: WaitModeBlocking, Timeout: "200ms"})
	require.NoError(t, s.SyncMicroservices(context.Background(), []MicroserviceSpec{spec}))

	assert.EqualError(t, firstResult(s, "my-service").Err, "version 1.1.0 not ready after 200ms (no status reported yet)")
}

func TestMicroserviceWhileUpdatingIsNotReady(t *testing.T) {
	f := fakeWaitService(t, func(int) []map[string]any {
		// The new instance runs, but the previous one is still there
		status := serviceStatus("Up", 1, 1, "2026-12-02T10:00:30Z")
		status["c8y_Status"].(map[string]any)["instances"].(map[string]any)["my-service-scope-t123-deployment-old"] = map[string]any{}
		return []map[string]any{status}
	})
	s := waitingSyncer(t, f)
	spec := waitingService("my-service-1.1.0.zip", t, &MicroserviceWaitSpec{Mode: WaitModeBlocking, Timeout: "200ms"})
	require.NoError(t, s.SyncMicroservices(context.Background(), []MicroserviceSpec{spec}))

	assert.EqualError(t, firstResult(s, "my-service").Err, "version 1.1.0 not ready after 200ms (1/1 instances ready, 2 instances while updating)")
}

func TestMicroserviceWithStaleStatusIsNotReady(t *testing.T) {
	f := fakeWaitService(t, func(int) []map[string]any {
		return []map[string]any{serviceStatus("Up", 2, 2, "2026-12-01T12:00:00Z")}
	})
	s := waitingSyncer(t, f)
	spec := waitingService("my-service-1.1.0.zip", t, &MicroserviceWaitSpec{Mode: WaitModeBlocking, Timeout: "200ms"})
	require.NoError(t, s.SyncMicroservices(context.Background(), []MicroserviceSpec{spec}))

	assert.EqualError(t, firstResult(s, "my-service").Err, "version 1.1.0 not ready after 200ms (0/2 instances ready, no status since the upload)")
}

func TestMicroserviceRollbackWhenNotReady(t *testing.T) {
	f := fakeWaitService(t, func(int) []map[string]any {
		return []map[string]any{serviceStatus("Unavailable", 0, 2, "2026-12-02T10:00:30Z")}
	})
	s := waitingSyncer(t, f)
	spec := waitingService("my-service-1.1.0.zip", t, &MicroserviceWaitSpec{Mode: WaitModeDeferred, Timeout: "200ms", OnFailure: WaitOnFailureRollback})
	require.NoError(t, s.SyncMicroservices(context.Background(), []MicroserviceSpec{spec}))
	s.WaitForMicroservices(context.Background())

	r := firstResult(s, "my-service")
	assert.Equal(t, ActionFailed, r.Action)
	assert.Equal(t, "version 1.0.0 -> 1.1.0 (uploaded my-service-1.1.0.zip); rolled back to 1.0.0", r.Detail)
	assert.EqualError(t, r.Err, "version 1.1.0 not ready after 200ms (0/2 instances ready, status Unavailable)")
	puts := f.Requests(http.MethodPut, "/application/applications/51")
	require.Len(t, puts, 1)
	assert.Equal(t, map[string]any{"activeVersionId": "b3"}, puts[0].Body)
	statusChecksAfterRollback := len(statusChecks(f))
	s.WaitForMicroservices(context.Background())
	assert.Len(t, statusChecks(f), statusChecksAfterRollback, "the rolled back microservice is not waited for again")
}

func TestMicroserviceFailedRollbackIsReported(t *testing.T) {
	f := fakeWaitService(t, func(int) []map[string]any {
		return []map[string]any{serviceStatus("Unavailable", 0, 2, "2026-12-02T10:00:30Z")}
	})
	f.JSON("PUT /application/applications/51", http.StatusNotFound, map[string]any{"error": "applications/notFound", "message": "binary b3 not found"})
	s := waitingSyncer(t, f)
	spec := waitingService("my-service-1.1.0.zip", t, &MicroserviceWaitSpec{Mode: WaitModeBlocking, Timeout: "200ms", OnFailure: WaitOnFailureRollback})
	require.NoError(t, s.SyncMicroservices(context.Background(), []MicroserviceSpec{spec}))

	r := firstResult(s, "my-service")
	assert.Equal(t, ActionFailed, r.Action)
	assert.Equal(t, "version 1.0.0 -> 1.1.0 (uploaded my-service-1.1.0.zip); roll back to 1.0.0 failed", r.Detail)
	assert.ErrorContains(t, r.Err, "not ready after 200ms")
	assert.ErrorContains(t, r.Err, "roll back to 1.0.0: ")
}

func TestNewMicroserviceHasNothingToRollBackTo(t *testing.T) {
	f := fakeMicroserviceTenant(t)
	f.JSON("POST /application/applications/50/binaries", http.StatusCreated, map[string]any{"id": "50", "activeVersionId": "b1"})
	f.JSON("GET /application/applications/50", http.StatusOK, map[string]any{"id": "50", "name": "my-service", "activeVersionId": "b1"})
	fakeServiceStatus(f, func(int) []map[string]any {
		return []map[string]any{serviceStatus("Unavailable", 0, 1, "2026-12-02T10:00:30Z")}
	})
	s := waitingSyncer(t, f)
	spec := waitingService("my-service-1.1.0.zip", t, &MicroserviceWaitSpec{Mode: WaitModeBlocking, Timeout: "200ms", OnFailure: WaitOnFailureRollback})
	require.NoError(t, s.SyncMicroservices(context.Background(), []MicroserviceSpec{spec}))

	r := firstResult(s, "my-service")
	assert.Equal(t, ActionFailed, r.Action)
	assert.Equal(t, "created and uploaded my-service-1.1.0.zip; nothing to roll back to (no previous binary)", r.Detail)
	assert.EqualError(t, r.Err, "version 1.1.0 not ready after 200ms (0/1 instances ready, status Unavailable)")
	assert.Empty(t, f.Requests(http.MethodPut, "/application/applications/50"))
}

func TestMicroserviceWaitIsInterrupted(t *testing.T) {
	f := fakeWaitService(t, func(int) []map[string]any {
		return []map[string]any{serviceStatus("Unavailable", 0, 2, "2026-12-02T10:00:30Z")}
	})
	s := waitingSyncer(t, f)
	spec := waitingService("my-service-1.1.0.zip", t, &MicroserviceWaitSpec{Mode: WaitModeDeferred})
	require.NoError(t, s.SyncMicroservices(context.Background(), []MicroserviceSpec{spec}))

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	s.WaitForMicroservices(ctx)

	assert.EqualError(t, firstResult(s, "my-service").Err, "version 1.1.0: waiting until it is ready was interrupted (0/2 instances ready, status Unavailable)")
}

func TestMicroserviceWaitDryRun(t *testing.T) {
	f := fakeMicroserviceTenant(t)
	s := newFakeSyncer(t, f)
	s.DryRun = true
	s.WaitMode = WaitModeDeferred
	specs := []MicroserviceSpec{
		{Name: "my-service", Source: &Source{Path: "my-service.zip"}, Wait: &MicroserviceWaitSpec{Timeout: "10m", OnFailure: WaitOnFailureRollback}},
		{Name: "other-service", Source: &Source{Path: "other-service.zip"}, Wait: &MicroserviceWaitSpec{Mode: WaitModeNone}},
	}
	require.NoError(t, s.SyncMicroservices(context.Background(), specs))

	assert.Equal(t, "create/upload if missing, then subscribe; after an upload, wait until ready (deferred, timeout 10m, roll back on failure)", firstResult(s, "my-service").Detail)
	assert.Equal(t, "create/upload if missing, then subscribe", firstResult(s, "other-service").Detail)
	s.WaitForMicroservices(context.Background())
	assert.Empty(t, statusChecks(f), "nothing is uploaded, so nothing is waited for")
}

func TestMicroserviceWaitValidation(t *testing.T) {
	err := (&Manifest{Microservices: []MicroserviceSpec{{
		Name: "my-service", Source: &Source{Path: "my-service.zip"},
		Wait: &MicroserviceWaitSpec{Mode: "later", Timeout: "soon", OnFailure: "retry"},
	}}}).Validate()
	assert.ErrorContains(t, err, `microservices[0]: wait.mode must be one of none, deferred, blocking, got "later"`)
	assert.ErrorContains(t, err, `microservices[0]: wait.timeout must be a positive duration such as 5m, got "soon"`)
	assert.ErrorContains(t, err, `microservices[0]: wait.onFailure must be fail or rollback, got "retry"`)

	dir := t.TempDir()
	main := writeFile(t, dir, "tenant.yaml", []byte(`microservices:
  - name: my-service
    wait: {mode: deferred}
`))
	_, err = LoadManifest(main)
	assert.ErrorContains(t, err, `microservices "my-service": wait requires a source`)
}

func TestMicroserviceRollbackWithOneKeptBinaryWarns(t *testing.T) {
	manifest := &Manifest{Microservices: []MicroserviceSpec{
		{Name: "my-service", Source: &Source{Path: "my-service.zip"}, KeepBinaries: 1, Wait: &MicroserviceWaitSpec{OnFailure: WaitOnFailureRollback}},
		{Name: "other-service", Source: &Source{Path: "other-service.zip"}, KeepBinaries: 2, Wait: &MicroserviceWaitSpec{OnFailure: WaitOnFailureRollback}},
	}}
	assert.Equal(t, []string{
		`microservices[0].wait.onFailure: rollback with keepBinaries: 1 keeps no previous binary of "my-service" to go back to (keep 2 or more)`,
	}, manifest.UserWarnings())
}

func TestIncludeMergesMicroserviceWait(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "base.yaml", []byte(`microservices:
  - name: my-service
    source: {path: my-service-1.1.0.zip}
    wait: {mode: deferred, timeout: 5m}
`))
	main := writeFile(t, dir, "prod.yaml", []byte(`include: [base.yaml]
microservices:
  - name: my-service
    wait: {timeout: 10m, onFailure: rollback}
`))
	manifest, err := LoadManifest(main)
	require.NoError(t, err)
	require.Len(t, manifest.Microservices, 1)
	assert.Equal(t, &MicroserviceWaitSpec{Mode: WaitModeDeferred, Timeout: "10m", OnFailure: WaitOnFailureRollback}, manifest.Microservices[0].Wait)
}

func TestRunRejectsAnUnknownWaitMode(t *testing.T) {
	dir := t.TempDir()
	manifest := writeFile(t, dir, "tenant.yaml", []byte("microservices: []\n"))
	t.Setenv("C8Y_SETTINGS_DEFAULTS_DRY", "true")

	assert.ErrorContains(t, runRoot(t, "run", manifest, "--wait", "later"), `invalid --wait "later": use none, deferred, blocking`)
}

func TestShortDuration(t *testing.T) {
	assert.Equal(t, "5m", shortDuration(5*time.Minute))
	assert.Equal(t, "1h", shortDuration(time.Hour))
	assert.Equal(t, "1h30m", shortDuration(90*time.Minute))
	assert.Equal(t, "1m30s", shortDuration(90*time.Second))
	assert.Equal(t, "50ms", shortDuration(50*time.Millisecond))
}
