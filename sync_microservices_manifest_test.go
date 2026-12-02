package main

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

// shippedManifest is the cumulocity.json of the test microservice zips
func shippedManifest() map[string]any {
	return map[string]any{
		"apiVersion":         "v2",
		"name":               "my-service",
		"version":            "1.1.0",
		"provider":           map[string]any{"name": "acme"},
		"isolation":          "MULTI_TENANT",
		"resources":          map[string]any{"cpu": "1", "memory": "1Gi"},
		"requestedResources": map[string]any{"cpu": "100m", "memory": "256Mi"},
		"requiredRoles":      []any{"ROLE_INVENTORY_READ"},
		"livenessProbe":      map[string]any{"httpGet": map[string]any{"path": "/health", "port": 80}, "initialDelaySeconds": 60, "periodSeconds": 10},
	}
}

// manifestZip writes a microservice zip with the manifest and an image
func manifestZip(t *testing.T, filename string, manifest map[string]any) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), filename)
	out, err := os.Create(path)
	require.NoError(t, err)
	writer := zip.NewWriter(out)
	content, err := json.Marshal(manifest)
	require.NoError(t, err)
	entry, err := writer.Create("cumulocity.json")
	require.NoError(t, err)
	_, err = entry.Write(content)
	require.NoError(t, err)
	image, err := writer.CreateHeader(&zip.FileHeader{Name: "image.tar", Method: zip.Store})
	require.NoError(t, err)
	_, err = image.Write([]byte("image layers"))
	require.NoError(t, err)
	require.NoError(t, writer.Close())
	require.NoError(t, out.Close())
	return path
}

// uploadedManifest returns the cumulocity.json of the zip in a multipart
// upload request, and checks the image is uploaded unchanged
func uploadedManifest(t *testing.T, request recordedRequest) map[string]any {
	t.Helper()
	start := bytes.Index(request.RawBody, []byte("PK\x03\x04"))
	end := bytes.LastIndex(request.RawBody, []byte("PK\x05\x06"))
	require.True(t, start >= 0 && end > start, "the upload has a zip")
	data := request.RawBody[start : end+22]
	reader, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	require.NoError(t, err)

	files := map[string][]byte{}
	for _, file := range reader.File {
		content, err := file.Open()
		require.NoError(t, err)
		files[file.Name], err = io.ReadAll(content)
		require.NoError(t, err)
		content.Close()
	}
	assert.Equal(t, "image layers", string(files["image.tar"]))
	manifest := map[string]any{}
	require.NoError(t, json.Unmarshal(files["cumulocity.json"], &manifest))
	return manifest
}

func syncServiceWithManifest(t *testing.T, f *fakeC8y, path string, overrides *MicroserviceManifestSpec) ChangeResult {
	t.Helper()
	s := newFakeSyncer(t, f)
	require.NoError(t, s.SyncMicroservices(context.Background(), []MicroserviceSpec{{Name: "my-service", Source: &Source{Path: path}, Manifest: overrides}}))
	return firstResult(s, "my-service")
}

func int64Ptr(v int64) *int64 { return &v }

func sizeOverrides() *MicroserviceManifestSpec {
	return &MicroserviceManifestSpec{
		Resources:           &ManifestResources{CPU: "2", Memory: "4Gi"},
		RequestedResources:  &ManifestResources{CPU: "500m"},
		Replicas:            intPtr(2),
		Scale:               "NONE",
		AppendRequiredRoles: []string{"ROLE_SMS_ADMIN", "ROLE_INVENTORY_READ"},
		LivenessProbe:       &ProbeTimings{InitialDelaySeconds: int64Ptr(300)},
		Description:         "My service (large)",
	}
}

// storedManifest is the manifest of the microservice on the tenant, as JSON
// numbers are read back
func storedManifest(t *testing.T, manifest map[string]any) map[string]any {
	t.Helper()
	out, err := cloneJSON(manifest)
	require.NoError(t, err)
	return out
}

func TestMicroserviceIsCreatedWithManifestOverrides(t *testing.T) {
	f := fakeMicroserviceTenant(t)
	r := syncServiceWithManifest(t, f, manifestZip(t, "my-service-1.1.0.zip", shippedManifest()), sizeOverrides())

	assert.Equal(t, ActionCreated, r.Action, r.Err)
	assert.Equal(t, "created and uploaded my-service-1.1.0.zip with manifest overrides", r.Detail)
	uploads := f.Requests(http.MethodPost, "/application/applications/50/binaries")
	require.Len(t, uploads, 1)

	manifest := uploadedManifest(t, uploads[0])
	assert.Equal(t, map[string]any{"cpu": "2", "memory": "4Gi"}, manifest["resources"])
	assert.Equal(t, map[string]any{"cpu": "500m", "memory": "256Mi"}, manifest["requestedResources"], "values the overrides don't set stay as shipped")
	assert.EqualValues(t, 2, manifest["replicas"])
	assert.Equal(t, "NONE", manifest["scale"])
	assert.Equal(t, "My service (large)", manifest["description"])
	assert.Equal(t, []any{"ROLE_INVENTORY_READ", "ROLE_SMS_ADMIN"}, manifest["requiredRoles"], "roles are added without duplicates")
	assert.Equal(t, map[string]any{"httpGet": map[string]any{"path": "/health", "port": float64(80)}, "initialDelaySeconds": float64(300), "periodSeconds": float64(10)}, manifest["livenessProbe"])
	assert.Equal(t, "1.1.0", manifest["version"], "other fields are kept")
	assert.Equal(t, "MULTI_TENANT", manifest["isolation"])
}

func TestMicroserviceWithMatchingManifestIsUnchanged(t *testing.T) {
	desired, err := applyManifestOverrides(shippedManifest(), sizeOverrides())
	require.NoError(t, err)
	f := newFakeC8y(t)
	f = fakeMicroserviceTenant(t, microservice(f.server.URL, map[string]any{
		"activeVersionId": "9", "manifest": storedManifest(t, desired),
	}))
	r := syncServiceWithManifest(t, f, manifestZip(t, "my-service-1.1.0.zip", shippedManifest()), sizeOverrides())

	assert.Equal(t, ActionUnchanged, r.Action, r.Err)
	assert.Equal(t, "version 1.1.0 already active with the manifest overrides", r.Detail)
	assert.Empty(t, f.Requests(http.MethodPost, "/application/applications/51/binaries"))
}

func TestMicroserviceManifestDriftIsUploadedAtTheSameVersion(t *testing.T) {
	f := newFakeC8y(t)
	f = fakeMicroserviceTenant(t, microservice(f.server.URL, map[string]any{
		"activeVersionId": "9", "manifest": storedManifest(t, shippedManifest()),
	}))
	r := syncServiceWithManifest(t, f, manifestZip(t, "my-service-1.1.0.zip", shippedManifest()), &MicroserviceManifestSpec{
		Resources: &ManifestResources{Memory: "2Gi"},
		Replicas:  intPtr(3),
	})

	assert.Equal(t, ActionUpdated, r.Action, r.Err)
	assert.Equal(t, "manifest: resources, replicas differs (re-uploaded my-service-1.1.0.zip with manifest overrides)", r.Detail)
	uploads := f.Requests(http.MethodPost, "/application/applications/51/binaries")
	require.Len(t, uploads, 1)
	manifest := uploadedManifest(t, uploads[0])
	assert.Equal(t, map[string]any{"cpu": "1", "memory": "2Gi"}, manifest["resources"])
	assert.EqualValues(t, 3, manifest["replicas"])
}

func TestMicroserviceRemovedOverrideIsReverted(t *testing.T) {
	// Uploaded earlier with replicas: 2 and an extra role
	earlier, err := applyManifestOverrides(shippedManifest(), &MicroserviceManifestSpec{Replicas: intPtr(2), AppendRequiredRoles: []string{"ROLE_SMS_ADMIN"}})
	require.NoError(t, err)
	f := newFakeC8y(t)
	f = fakeMicroserviceTenant(t, microservice(f.server.URL, map[string]any{
		"activeVersionId": "9", "manifest": storedManifest(t, earlier),
	}))

	// The replicas override is removed: the shipped value comes back
	r := syncServiceWithManifest(t, f, manifestZip(t, "my-service-1.1.0.zip", shippedManifest()), &MicroserviceManifestSpec{AppendRequiredRoles: []string{"ROLE_SMS_ADMIN"}})
	assert.Equal(t, ActionUpdated, r.Action, r.Err)
	assert.Equal(t, "manifest: replicas differs (re-uploaded my-service-1.1.0.zip with manifest overrides)", r.Detail)
	uploads := f.Requests(http.MethodPost, "/application/applications/51/binaries")
	require.Len(t, uploads, 1)
	manifest := uploadedManifest(t, uploads[0])
	assert.NotContains(t, manifest, "replicas")

	// An empty manifest reverts every override
	r = syncServiceWithManifest(t, f, manifestZip(t, "my-service-1.1.0.zip", shippedManifest()), &MicroserviceManifestSpec{})
	assert.Equal(t, ActionUpdated, r.Action, r.Err)
	assert.Equal(t, "manifest: requiredRoles, replicas differs (re-uploaded my-service-1.1.0.zip with manifest overrides)", r.Detail)
}

func TestMicroserviceManifestRolesAreComparedAsASet(t *testing.T) {
	stored := shippedManifest()
	stored["requiredRoles"] = []any{"ROLE_SMS_ADMIN", "ROLE_INVENTORY_READ", "ROLE_SMS_ADMIN"}
	assert.Empty(t, manifestDrift(storedManifest(t, stored), mustApply(t, shippedManifest(), &MicroserviceManifestSpec{AppendRequiredRoles: []string{"ROLE_SMS_ADMIN"}})))

	// No roles and an empty list are the same
	empty := shippedManifest()
	delete(empty, "requiredRoles")
	withEmpty := shippedManifest()
	withEmpty["requiredRoles"] = []any{}
	assert.Empty(t, manifestDrift(storedManifest(t, withEmpty), storedManifest(t, empty)))
}

func mustApply(t *testing.T, shipped map[string]any, overrides *MicroserviceManifestSpec) map[string]any {
	t.Helper()
	out, err := applyManifestOverrides(shipped, overrides)
	require.NoError(t, err)
	return out
}

func TestMicroserviceNewVersionIsUploadedWithManifestOverrides(t *testing.T) {
	f := newFakeC8y(t)
	f = fakeMicroserviceTenant(t, microservice(f.server.URL, map[string]any{
		"activeVersionId": "9", "manifest": map[string]any{"version": "1.0.0"},
	}))
	r := syncServiceWithManifest(t, f, manifestZip(t, "my-service-1.1.0.zip", shippedManifest()), &MicroserviceManifestSpec{Scale: "AUTO"})

	assert.Equal(t, ActionUpdated, r.Action, r.Err)
	assert.Equal(t, "version 1.0.0 -> 1.1.0 (uploaded my-service-1.1.0.zip with manifest overrides)", r.Detail)
	uploads := f.Requests(http.MethodPost, "/application/applications/51/binaries")
	require.Len(t, uploads, 1)
	assert.Equal(t, "AUTO", uploadedManifest(t, uploads[0])["scale"])
}

func TestMicroserviceManifestDriftChecksHostingBeforeUploading(t *testing.T) {
	f := newFakeC8y(t)
	f = fakeHostingTenant(t, false, microservice(f.server.URL, map[string]any{
		"activeVersionId": "9", "manifest": storedManifest(t, shippedManifest()),
	}))

	// Nothing differs: no upload, so no hosting check
	r := syncServiceWithManifest(t, f, manifestZip(t, "my-service-1.1.0.zip", shippedManifest()), &MicroserviceManifestSpec{})
	assert.Equal(t, ActionUnchanged, r.Action, r.Err)

	r = syncServiceWithManifest(t, f, manifestZip(t, "my-service-1.1.0.zip", shippedManifest()), &MicroserviceManifestSpec{Replicas: intPtr(2)})
	assert.Equal(t, ActionFailed, r.Action)
	assert.ErrorContains(t, r.Err, "can't host microservices")
	assert.Empty(t, f.Requests(http.MethodPost, "/application/applications/51/binaries"))
}

func TestMicroserviceManifestOverrideFailures(t *testing.T) {
	tests := []struct {
		name      string
		shipped   func(map[string]any)
		overrides *MicroserviceManifestSpec
		err       string
	}{
		{
			name:      "probe not shipped",
			overrides: &MicroserviceManifestSpec{ReadinessProbe: &ProbeTimings{PeriodSeconds: int64Ptr(5)}},
			err:       "manifest.readinessProbe can only change a probe the shipped manifest defines, and it defines none",
		},
		{
			name:      "limit below the shipped request",
			overrides: &MicroserviceManifestSpec{Resources: &ManifestResources{Memory: "128Mi"}},
			err:       "the manifest with the overrides is invalid: requestedResources.memory (256Mi) is above resources.memory (128Mi)",
		},
		{
			name:      "probe without a check",
			shipped:   func(m map[string]any) { m["livenessProbe"] = map[string]any{"periodSeconds": 10} },
			overrides: &MicroserviceManifestSpec{LivenessProbe: &ProbeTimings{PeriodSeconds: int64Ptr(5)}},
			err:       "the shipped manifest's livenessProbe must have exactly one check (httpGet, exec or tcpSocket) to keep",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			shipped := shippedManifest()
			if tt.shipped != nil {
				tt.shipped(shipped)
			}
			f := fakeMicroserviceTenant(t)
			r := syncServiceWithManifest(t, f, manifestZip(t, "my-service-1.1.0.zip", shipped), tt.overrides)
			assert.Equal(t, ActionFailed, r.Action)
			assert.EqualError(t, r.Err, tt.err)
			assert.Empty(t, exactRequests(f, http.MethodPost, "/application/applications"), "nothing is created")
		})
	}

	t.Run("no manifest in the zip", func(t *testing.T) {
		f := fakeMicroserviceTenant(t)
		r := syncServiceWithManifest(t, f, serviceZip(t, "my-service-1.1.0.zip"), &MicroserviceManifestSpec{Scale: "AUTO"})
		assert.Equal(t, ActionFailed, r.Action)
		assert.Equal(t, "read the shipped manifest", r.Detail)
	})
}

func TestMicroserviceManifestDryRun(t *testing.T) {
	f := fakeMicroserviceTenant(t)
	s := newFakeSyncer(t, f)
	s.DryRun = true
	require.NoError(t, s.SyncMicroservices(context.Background(), []MicroserviceSpec{{Name: "my-service", Source: &Source{Path: "my-service.zip"}, Manifest: &MicroserviceManifestSpec{Scale: "AUTO"}}}))
	r := firstResult(s, "my-service")
	assert.Equal(t, ActionPlanned, r.Action)
	assert.Equal(t, "create/upload if missing or its manifest differs from the shipped manifest plus the overrides, then subscribe", r.Detail)
}

func TestMicroserviceManifestValidation(t *testing.T) {
	valid := sizeOverrides()
	assert.Empty(t, valid.Validate())

	invalid := &MicroserviceManifestSpec{
		Resources:           &ManifestResources{CPU: "two", Memory: "0"},
		RequestedResources:  &ManifestResources{Memory: "8Gi"},
		Replicas:            intPtr(0),
		Scale:               "SOMETIMES",
		AppendRequiredRoles: []string{"role_admin"},
		LivenessProbe:       &ProbeTimings{SuccessThreshold: int64Ptr(2), InitialDelaySeconds: int64Ptr(-1)},
		ReadinessProbe:      &ProbeTimings{},
	}
	assert.Equal(t, []string{
		`manifest.resources.cpu: "two" is not a quantity such as 500m or 2Gi`,
		`manifest.resources.memory: must be greater than zero`,
		`manifest.replicas: must be 1 or more, got 0`,
		`manifest.scale: must be NONE or AUTO, got "SOMETIMES"`,
		`manifest.appendRequiredRoles[0]: "role_admin" is not a role name such as ROLE_SMS_ADMIN`,
		`manifest.livenessProbe.initialDelaySeconds: must be between 0 and 2147483647, got -1`,
		`manifest.livenessProbe.successThreshold: only a readinessProbe takes a successThreshold`,
		`manifest.readinessProbe: set at least one of initialDelaySeconds, periodSeconds, timeoutSeconds, failureThreshold or successThreshold`,
	}, invalid.Validate())

	// The request is checked against the limit when both are set
	above := &MicroserviceManifestSpec{
		Resources:          &ManifestResources{CPU: "500m"},
		RequestedResources: &ManifestResources{CPU: "1"},
	}
	assert.Equal(t, []string{"manifest.requestedResources.cpu (1) is above resources.cpu (500m)"}, above.Validate())
}

func TestQuantityValue(t *testing.T) {
	for text, want := range map[string]string{
		"500m": "1/2",
		"2":    "2",
		"1.5":  "3/2",
		"4Gi":  "4294967296",
		"1e3":  "1000",
		"1k":   "1000",
		"2Mi":  "2097152",
	} {
		got := quantityValue(text)
		if assert.NotNil(t, got, text) {
			assert.Equal(t, want, got.RatString(), text)
		}
	}
	for _, text := range []string{"", "two", "-1", "1Gb", "1e100"} {
		assert.Nil(t, quantityValue(text), text)
	}
}

func TestManifestOverridesFromYAML(t *testing.T) {
	var spec MicroserviceSpec
	require.NoError(t, yaml.Unmarshal([]byte(`
name: my-service
source: {path: my-service.zip}
manifest:
  resources: {cpu: 2, memory: 4Gi}
  requestedResources: {cpu: 0.5}
  replicas: 2
  livenessProbe: {initialDelaySeconds: 300}
`), &spec))
	require.NotNil(t, spec.Manifest)
	assert.Equal(t, Quantity("2"), spec.Manifest.Resources.CPU, "a number is kept as written")
	assert.Equal(t, Quantity("0.5"), spec.Manifest.RequestedResources.CPU)
	assert.Equal(t, 2, *spec.Manifest.Replicas)
	assert.Equal(t, int64(300), *spec.Manifest.LivenessProbe.InitialDelaySeconds)
	assert.Empty(t, spec.Manifest.Validate())

	schema := compileSchema(t)
	assert.NoError(t, validateYAML(t, schema, []byte(`microservices:
  - name: my-service
    source: {path: my-service.zip}
    manifest:
      resources: {cpu: 2, memory: 4Gi}
      requestedResources: {cpu: "500m"}
      scale: NONE
      appendRequiredRoles: [ROLE_SMS_ADMIN]
`)))
	assert.Error(t, validateYAML(t, schema, []byte(`microservices:
  - name: my-service
    manifest:
      resources: {cpu: 2Gb}
`)))
}

func TestIncludeMergesMicroserviceManifestOverrides(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "base.yaml", []byte(`microservices:
  - name: my-service
    source: {path: my-service-1.1.0.zip}
    manifest:
      resources: {cpu: "1", memory: 1Gi}
      appendRequiredRoles: [ROLE_INVENTORY_READ]
  - name: other-service
`))
	main := writeFile(t, dir, "prod.yaml", []byte(`include: [base.yaml]
microservices:
  - name: my-service
    manifest:
      resources: {memory: 4Gi}
      replicas: 2
      appendRequiredRoles: [ROLE_SMS_ADMIN]
`))
	manifest, err := LoadManifest(main)
	require.NoError(t, err)
	require.Len(t, manifest.Microservices, 2)
	ms := manifest.Microservices[0]
	assert.Equal(t, "my-service", ms.Name)
	require.NotNil(t, ms.Source, "the source of the base file is kept")
	assert.Equal(t, "my-service-1.1.0.zip", filepath.Base(ms.Source.Path))
	require.NotNil(t, ms.Manifest)
	assert.Equal(t, &ManifestResources{CPU: "1", Memory: "4Gi"}, ms.Manifest.Resources)
	assert.Equal(t, 2, *ms.Manifest.Replicas)
	assert.Equal(t, []string{"ROLE_INVENTORY_READ", "ROLE_SMS_ADMIN"}, ms.Manifest.AppendRequiredRoles)
	assert.Equal(t, "other-service", manifest.Microservices[1].Name)
}

func TestManifestOverridesRequireASource(t *testing.T) {
	dir := t.TempDir()
	main := writeFile(t, dir, "tenant.yaml", []byte(`microservices:
  - name: my-service
    manifest:
      replicas: 2
`))
	_, err := LoadManifest(main)
	assert.ErrorContains(t, err, `microservices "my-service": manifest overrides require a source`)
}
