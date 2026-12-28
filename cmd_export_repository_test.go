package main

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var (
	fakeEqFilter    = regexp.MustCompile(`([\w.]+) eq '((?:[^']|'')*)'`)
	fakeGroupFilter = regexp.MustCompile(`bygroupid\((\d+)\)`)
)

// fakeExportRepository serves the software, firmware and configuration repository
// of a tenant. Its inventory applies the "eq" and bygroupid filters of the
// queries, so export and run see the same objects. Like the platform, a
// filter on a missing property matches nothing, also when it is empty.
func fakeExportRepository(t *testing.T) *fakeC8y {
	f := newFakeC8y(t)
	binaryURL := func(id string) string { return f.server.URL + "/inventory/binaries/" + id }
	version := func(id, parent, fragment, version, url string) map[string]any {
		return map[string]any{"id": id, "type": fragment + "Binary",
			fragment: map[string]any{"version": version, "url": url},
			"additionParents": map[string]any{"references": []any{
				map[string]any{"managedObject": map[string]any{"id": parent}}}}}
	}
	patch := version("29", "20", "c8y_Firmware", "2.0.1", "https://example.com/patch")
	patch["c8y_Patch"] = map[string]any{"dependency": "2.0.0"}

	objects := []map[string]any{
		// Software: a custom description, a device type, and items which a
		// run could not find again
		{"id": "10", "type": "c8y_Software", "name": "sensor-agent", "softwareType": "apt", "description": "Reads $HOME sensors"},
		version("11", "10", "c8y_Software", "1.0.0", "https://example.com/sensor-agent_1.0.0.deb?a=$1"),
		version("12", "10", "c8y_Software", "latest", ""),
		version("13", "10", "c8y_Software", "1.1.0", binaryURL("900")),
		version("14", "10", "c8y_Software", "1.0.0", "https://example.com/other.deb"),
		{"id": "15", "type": "c8y_Software", "name": "sensor-agent", "softwareType": "apt",
			"c8y_Filter": map[string]any{"type": "rpi"}},
		version("16", "15", "c8y_Software", "3.0.0", "https://example.com/sensor-agent_3.0.0.deb"),
		{"id": "17", "type": "c8y_Software", "name": "sensor-agent", "softwareType": "apt"},
		version("18", "17", "c8y_Software", "9.9.9", ""),
		{"id": "19", "type": "c8y_Software", "name": "untyped"},
		version("190", "19", "c8y_Software", "1.0.0", ""),
		{"id": "191", "type": "c8y_Software", "name": "empty", "softwareType": "apt"},
		// Firmware without a description, with a patch
		{"id": "20", "type": "c8y_Firmware", "name": "os-image", "c8y_Filter": map[string]any{"type": "rpi"}},
		version("21", "20", "c8y_Firmware", "2.0.0", "https://example.com/os-image_2.0.0.img.xz"),
		patch,
		version("22", "20", "c8y_Firmware", "2.1.0", binaryURL("901")),
		version("23", "20", "c8y_Firmware", "2.2.0", "not-a-url"),
		// Configuration
		{"id": "30", "type": "c8y_ConfigurationDump", "name": "agent", "configurationType": "agentConfig",
			"description": "Agent settings", "deviceType": "rpi", "url": "https://example.com/agent.json"},
		{"id": "31", "type": "c8y_ConfigurationDump", "name": "agent", "configurationType": "agentConfig", "url": "https://example.com/second.json"},
		{"id": "32", "type": "c8y_ConfigurationDump", "name": "mosquitto", "configurationType": "mosquitto.conf", "url": binaryURL("910")},
		{"id": "33", "type": "c8y_ConfigurationDump", "name": "no-file", "configurationType": "json"},
		{"id": "34", "type": "c8y_ConfigurationDump", "name": "archive", "configurationType": "tar", "url": binaryURL("911")},
		{"id": "35", "type": "c8y_ConfigurationDump", "name": "foreign", "configurationType": "json",
			"url": "https://t999.example.c8y.io/inventory/binaries/910"},
	}

	f.JSON("GET /tenant/currentTenant", http.StatusOK, map[string]any{"name": "t123", "domainName": "example.c8y.io"})
	f.Handle("GET /inventory/managedObjects", func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query().Get("query")
		matches := []any{}
		for _, object := range objects {
			if fakeQueryMatches(object, query) {
				matches = append(matches, object)
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"managedObjects": matches, "statistics": stats()})
	})
	for id, file := range map[string]struct{ name, content string }{
		"910": {"mosquitto.conf", fakeMosquittoConf},
		"911": {"archive.tar", "\x00\x01binary"},
	} {
		f.JSON("GET /inventory/managedObjects/"+id, http.StatusOK, map[string]any{"id": id, "name": file.name, "length": len(file.content)})
		f.Handle("GET /inventory/binaries/"+id, func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(file.content))
		})
	}
	return f
}

// fakeMosquittoConf has everything which is easily lost in YAML: variables,
// CRLF, trailing spaces, tabs, blank lines and leading indentation
const fakeMosquittoConf = "  listener 1883\r\npassword_file ${HOME}/$$x \n\n\tkey: \"a\" # ü\n\n"

func fakeQueryMatches(object map[string]any, query string) bool {
	for _, match := range fakeEqFilter.FindAllStringSubmatch(query, -1) {
		var value any = object
		for _, key := range strings.Split(match[1], ".") {
			fields, _ := value.(map[string]any)
			value = fields[key]
		}
		if value != strings.ReplaceAll(match[2], "''", "'") {
			return false
		}
	}
	if match := fakeGroupFilter.FindStringSubmatch(query); match != nil {
		return strings.Contains(fmt.Sprint(object["additionParents"]), "id:"+match[1]+"]")
	}
	return true
}

func exportRepository(t *testing.T, f *fakeC8y, content bool, sections ...string) *Manifest {
	t.Helper()
	exporter := &Exporter{Client: f.Client(), Sections: sections, ConfigurationContent: content}
	manifest, _, err := exporter.Export(context.Background())
	require.NoError(t, err)
	return manifest
}

func TestExportSoftware(t *testing.T) {
	f := fakeExportRepository(t)
	assert.Equal(t, []SoftwareSpec{
		{Name: "sensor-agent", Version: "1.0.0", Type: "apt", Description: "Reads $HOME sensors", URL: "https://example.com/sensor-agent_1.0.0.deb?a=$1"},
		{Name: "sensor-agent", Version: "latest", Type: "apt", Description: "Reads $HOME sensors"},
		{Name: "sensor-agent", Version: "3.0.0", Type: "apt", DeviceType: "rpi", URL: "https://example.com/sensor-agent_3.0.0.deb"},
	}, exportRepository(t, f, false, SectionSoftware).Software)
	assert.Len(t, f.Requests(http.MethodGet, "/inventory"), 2, "one request for the items and one for all versions")
}

func TestExportFirmware(t *testing.T) {
	f := fakeExportRepository(t)
	assert.Equal(t, []FirmwareSpec{
		{Name: "os-image", Version: "2.0.0", DeviceType: "rpi", URL: "https://example.com/os-image_2.0.0.img.xz"},
	}, exportRepository(t, f, false, SectionFirmware).Firmware)
}

func TestExportConfiguration(t *testing.T) {
	f := fakeExportRepository(t)
	linked := ConfigurationSpec{Name: "agent", ConfigurationType: "agentConfig", Description: "Agent settings",
		DeviceType: "rpi", URL: "https://example.com/agent.json"}
	noFile := ConfigurationSpec{Name: "no-file", ConfigurationType: "json"}

	assert.Equal(t, []ConfigurationSpec{linked, noFile}, exportRepository(t, f, false, SectionConfiguration).Configuration)
	assert.Empty(t, f.Requests(http.MethodGet, "/inventory/binaries"), "files are only downloaded with --configuration-content")

	assert.Equal(t, []ConfigurationSpec{linked,
		{Name: "mosquitto", ConfigurationType: "mosquitto.conf", Content: fakeMosquittoConf, Filename: "mosquitto.conf"},
		noFile,
	}, exportRepository(t, f, true, SectionConfiguration).Configuration, "without the binary file and the file of another tenant")
}

func TestExportConfigurationFileErrors(t *testing.T) {
	f := fakeExportRepository(t)
	f.JSON("GET /inventory/managedObjects/910", http.StatusOK, map[string]any{"id": "910", "name": "big.conf", "length": maxInlineConfigurationSize + 1})
	assert.Len(t, exportRepository(t, f, true, SectionConfiguration).Configuration, 2, "a large file is left out")

	f.JSON("GET /inventory/managedObjects/910", http.StatusNotFound, map[string]any{"error": "inventory/notFound"})
	assert.Len(t, exportRepository(t, f, true, SectionConfiguration).Configuration, 2, "a deleted file is left out")

	f.JSON("GET /inventory/managedObjects/910", http.StatusForbidden, map[string]any{"error": "security/Forbidden"})
	exporter := &Exporter{Client: f.Client(), Sections: []string{SectionConfiguration}, ConfigurationContent: true}
	_, _, err := exporter.Export(context.Background())
	assert.ErrorContains(t, err, "failed to export configuration: mosquitto (mosquitto.conf): get the uploaded file")
}

// TestExportedRepositoryRoundTrip applies an export to the tenant it came
// from: nothing may be created or changed
func TestExportedRepositoryRoundTrip(t *testing.T) {
	f := fakeExportRepository(t)
	manifest := exportRepository(t, f, true, SectionSoftware, SectionFirmware, SectionConfiguration)

	content, err := MarshalManifest(manifest, "test")
	require.NoError(t, err)
	path := filepath.Join(t.TempDir(), "tenant.yaml")
	require.NoError(t, os.WriteFile(path, content, 0o600))
	loaded, err := LoadManifest(path)
	require.NoError(t, err)
	assert.Equal(t, manifest, loaded, "every value survives the YAML file:\n%s", content)
	assert.NoError(t, validateYAML(t, compileSchema(t), content))

	s := newFakeSyncer(t, f)
	require.NoError(t, s.SyncSoftware(context.Background(), loaded.Software))
	require.NoError(t, s.SyncFirmware(context.Background(), loaded.Firmware))
	require.NoError(t, s.SyncConfiguration(context.Background(), loaded.Configuration))
	require.NotEmpty(t, s.Results)
	for _, r := range s.Results {
		assert.NoError(t, r.Err, r.Item)
		assert.Contains(t, []Action{ActionUnchanged, ActionSkipped}, r.Action, r.Item)
	}
	assert.Empty(t, f.Requests(http.MethodPost, "/inventory"))
	assert.Empty(t, f.Requests(http.MethodPut, "/inventory"))
}

func TestOmittedItemsMessages(t *testing.T) {
	omitted := newOmittedItems(SectionSoftware)
	for i := range 7 {
		omitted.add(omitNoVersions, fmt.Sprintf("item%d", i))
	}
	omitted.add(omitNoType, "other")
	assert.Equal(t, []string{
		"7 not exported (no versions): item0, item1, item2, item3, item4 and 2 more",
		"1 not exported (no softwareType; a run would create a second item): other",
	}, omitted.messages())
}

func TestExplicitSoftwareDescriptionAndDeviceType(t *testing.T) {
	f := fakeSoftwareRepository(t, nil)
	s := newFakeSyncer(t, f)
	require.NoError(t, s.SyncSoftware(context.Background(), []SoftwareSpec{
		{Name: "a", Version: "1", Type: "apt", Description: "My agent", DeviceType: "rpi"},
	}))
	created := f.Requests(http.MethodPost, "/inventory/managedObjects")
	require.NotEmpty(t, created)
	assert.Equal(t, "My agent", created[0].Body["description"])
	assert.Equal(t, map[string]any{"type": "rpi"}, created[0].Body["c8y_Filter"])

	// Without a description, a new item gets a generated one
	f = fakeSoftwareRepository(t, nil)
	s = newFakeSyncer(t, f)
	require.NoError(t, s.SyncSoftware(context.Background(), []SoftwareSpec{{Name: "a", Version: "1", Type: "apt"}}))
	created = f.Requests(http.MethodPost, "/inventory/managedObjects")
	require.NotEmpty(t, created)
	assert.Equal(t, "Software package: a", created[0].Body["description"])

	_, err := LoadManifest(writeManifest(t, "software:\n  - source: {path: ./packages}\n    deviceType: rpi\n"))
	assert.ErrorContains(t, err, "software[0]: description and deviceType require name")
}
