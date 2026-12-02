package main

import (
	"context"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeServiceBinaries serves the binaries of microservice 51 (oldest first)
// and accepts deleting any of them
func fakeServiceBinaries(f *fakeC8y, ids ...string) {
	attachments := []map[string]any{}
	for i, id := range ids {
		attachments = append(attachments, map[string]any{"id": id, "created": "2026-0" + string(rune('1'+i)) + "-01T00:00:00Z"})
		f.JSON("DELETE /application/applications/51/binaries/"+id, http.StatusNoContent, nil)
	}
	f.JSON("GET /application/applications/51/binaries", http.StatusOK, map[string]any{"attachments": attachments, "statistics": stats()})
}

func syncServiceKeeping(t *testing.T, f *fakeC8y, filename string, keep int) (*Syncer, ChangeResult) {
	s := newFakeSyncer(t, f)
	spec := MicroserviceSpec{Name: "my-service", Source: &Source{Path: serviceZip(t, filename)}, KeepBinaries: keep}
	require.NoError(t, s.SyncMicroservices(context.Background(), []MicroserviceSpec{spec}))
	return s, firstResult(s, "my-service")
}

func binaryDeletes(f *fakeC8y, id string) []recordedRequest {
	return f.Requests(http.MethodDelete, "/application/applications/51/binaries/"+id)
}

func TestMicroserviceUploadDeletesTheOldestBinaries(t *testing.T) {
	f := newFakeC8y(t)
	f = fakeMicroserviceTenant(t, microservice(f.server.URL, map[string]any{
		"activeVersionId": "b3", "manifest": map[string]any{"version": "1.0.0"},
	}))
	// The upload activates the new binary
	f.JSON("POST /application/applications/51/binaries", http.StatusCreated, map[string]any{"id": "51", "activeVersionId": "b4"})
	fakeServiceBinaries(f, "b1", "b2", "b3", "b4")

	_, r := syncServiceKeeping(t, f, "my-service-1.1.0.zip", 2)

	assert.Equal(t, ActionUpdated, r.Action, r.Err)
	assert.Equal(t, "version 1.0.0 -> 1.1.0 (uploaded my-service-1.1.0.zip); deleted 2 old binaries", r.Detail)
	assert.Len(t, binaryDeletes(f, "b1"), 1)
	assert.Len(t, binaryDeletes(f, "b2"), 1)
	assert.Empty(t, binaryDeletes(f, "b3"), "the previous binary is kept to go back to")
	assert.Empty(t, binaryDeletes(f, "b4"), "the uploaded binary is kept")
}

func TestMicroserviceAtSourceVersionDeletesLeftoverBinaries(t *testing.T) {
	f := newFakeC8y(t)
	f = fakeMicroserviceTenant(t, microservice(f.server.URL, map[string]any{
		"activeVersionId": "b3", "manifest": map[string]any{"version": "1.1.0"},
	}))
	fakeServiceBinaries(f, "b1", "b2", "b3")

	_, r := syncServiceKeeping(t, f, "my-service-1.1.0.zip", 1)

	assert.Equal(t, ActionUpdated, r.Action, r.Err)
	assert.Equal(t, "version 1.1.0 already active; deleted 2 old binaries", r.Detail)
	assert.Empty(t, f.Requests(http.MethodPost, "/application/applications/51/binaries"), "nothing is uploaded")
	assert.Len(t, binaryDeletes(f, "b1"), 1)
	assert.Len(t, binaryDeletes(f, "b2"), 1)
	assert.Empty(t, binaryDeletes(f, "b3"), "the active binary is kept")
}

func TestMicroserviceKeepsTheActiveBinaryWhenItIsTheOldest(t *testing.T) {
	f := newFakeC8y(t)
	f = fakeMicroserviceTenant(t, microservice(f.server.URL, map[string]any{
		"activeVersionId": "b1", "manifest": map[string]any{"version": "1.1.0"},
	}))
	fakeServiceBinaries(f, "b1", "b2", "b3")

	_, r := syncServiceKeeping(t, f, "my-service-1.1.0.zip", 2)

	assert.Equal(t, "version 1.1.0 already active; deleted 1 old binaries", r.Detail)
	assert.Empty(t, binaryDeletes(f, "b1"), "the active binary is kept even when it is the oldest")
	assert.Len(t, binaryDeletes(f, "b2"), 1)
	assert.Empty(t, binaryDeletes(f, "b3"))
}

func TestMicroserviceWithinKeepBinariesIsUnchanged(t *testing.T) {
	f := newFakeC8y(t)
	f = fakeMicroserviceTenant(t, microservice(f.server.URL, map[string]any{
		"activeVersionId": "b2", "manifest": map[string]any{"version": "1.1.0"},
	}))
	fakeServiceBinaries(f, "b1", "b2")

	_, r := syncServiceKeeping(t, f, "my-service-1.1.0.zip", 3)

	assert.Equal(t, ActionUnchanged, r.Action, r.Err)
	assert.Equal(t, "version 1.1.0 already active", r.Detail)
	assert.Empty(t, f.Requests(http.MethodDelete, "/application/applications/51/binaries/"))
}

func TestMicroserviceWithoutKeepBinariesKeepsEveryBinary(t *testing.T) {
	f := newFakeC8y(t)
	f = fakeMicroserviceTenant(t, microservice(f.server.URL, map[string]any{
		"activeVersionId": "b3", "manifest": map[string]any{"version": "1.0.0"},
	}))
	fakeServiceBinaries(f, "b1", "b2", "b3")

	_, r := syncServiceKeeping(t, f, "my-service-1.1.0.zip", 0)

	assert.Equal(t, ActionUpdated, r.Action, r.Err)
	assert.Empty(t, f.Requests(http.MethodGet, "/application/applications/51/binaries"), "the binaries are not even listed")
	assert.Empty(t, f.Requests(http.MethodDelete, "/application/applications/51/binaries/"))
}

func TestMicroserviceFailedBinaryDeletionIsReported(t *testing.T) {
	f := newFakeC8y(t)
	f = fakeMicroserviceTenant(t, microservice(f.server.URL, map[string]any{
		"activeVersionId": "b3", "manifest": map[string]any{"version": "1.1.0"},
	}))
	fakeServiceBinaries(f, "b1", "b2", "b3")
	f.JSON("DELETE /application/applications/51/binaries/b1", http.StatusInternalServerError, map[string]any{"error": "general/internalError", "message": "boom"})

	s, r := syncServiceKeeping(t, f, "my-service-1.1.0.zip", 1)

	assert.Equal(t, ActionFailed, r.Action)
	assert.Equal(t, "version 1.1.0 already active; deleted 1 old binaries; delete old binaries", r.Detail)
	assert.ErrorContains(t, r.Err, "b1")
	assert.Len(t, binaryDeletes(f, "b2"), 1, "the other binaries are still deleted")
	assert.Len(t, f.Requests(http.MethodPost, "/tenant/tenants/t123/applications"), 1, "the microservice is still subscribed")
	assert.Len(t, s.Results, 2)
}

func TestMicroserviceKeepBinariesDryRun(t *testing.T) {
	f := fakeMicroserviceTenant(t)
	s := newFakeSyncer(t, f)
	s.DryRun = true
	require.NoError(t, s.SyncMicroservices(context.Background(), []MicroserviceSpec{{Name: "my-service", Source: &Source{Path: "my-service.zip"}, KeepBinaries: 3}}))

	r := firstResult(s, "my-service")
	assert.Equal(t, ActionPlanned, r.Action)
	assert.Equal(t, "create/upload if missing, then subscribe; keep the newest 3 binaries", r.Detail)
}

func TestMicroserviceKeepBinariesValidation(t *testing.T) {
	err := (&Manifest{Microservices: []MicroserviceSpec{{Name: "my-service", Source: &Source{Path: "my-service.zip"}, KeepBinaries: -1}}}).Validate()
	assert.ErrorContains(t, err, "microservices[0]: keepBinaries must not be negative")

	dir := t.TempDir()
	main := writeFile(t, dir, "tenant.yaml", []byte(`microservices:
  - name: my-service
    keepBinaries: 2
`))
	_, err = LoadManifest(main)
	assert.ErrorContains(t, err, `microservices "my-service": keepBinaries requires a source`)
}

func TestIncludeMergesMicroserviceKeepBinaries(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "base.yaml", []byte(`microservices:
  - name: my-service
    source: {path: my-service-1.1.0.zip}
    keepBinaries: 5
`))
	main := writeFile(t, dir, "prod.yaml", []byte(`include: [base.yaml]
microservices:
  - name: my-service
    keepBinaries: 2
`))
	manifest, err := LoadManifest(main)
	require.NoError(t, err)
	require.Len(t, manifest.Microservices, 1)
	assert.Equal(t, 2, manifest.Microservices[0].KeepBinaries)
	require.NotNil(t, manifest.Microservices[0].Source, "the source of the base file is kept")
}
