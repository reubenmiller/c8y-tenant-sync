package main

import (
	"bytes"
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// msdEnvFile is the env file of a typical microservice-deployer Helm chart
const msdEnvFile = `# credentials.env
HOST_NAME=https://test.cumulocity.com
USERNAME=t123/deployer
PASSWORD=tenant-password
RESOURCE_USER=ci
RESOURCE_PASSWORD=s3cret
RESOURCE_BASE_URL=https://artifacts.example.com/c8y/
MICROSERVICE_URLS_STRING=sag/oee/10.17.0.0.40/kubernetes-images/oee-bundle.zip, my-engine/my-engine-1.4.0.zip
APP_URLS_STRING=/sag/oee/10.17.0.0.40/webapps/oee.zip
UI_PLUGINS_URLS_STRING=plugins/widget-plugin-2.1.0.zip,plugins/widget-plugin-2-1.0.0.zip
UI_PLUGINS_AVAILABILITY=shared
UI_PLUGINS_INSTALLS=widget-plugin:oee,cockpit;widget-plugin-2:oee
UI_PLUGINS_TAGS=widget-plugin:latest,one;widget-plugin-2:one,two
UI_PLUGINS_ROLLING_TAGS=widget-plugin:stable,1018-stable
export MANIFEST_OVERRIDES='{"oee-bundle": {"resources": {"cpu": "2", "memory": "4Gi"}, "replicas": 2, "key": "oee-bundle-key", "appendRequiredRoles": ["ROLE_SMS_ADMIN"]}, "my-engine": [{"name": "my-engine-small", "resources": {"memory": 2}}, {"name": "my-engine-large", "resources": {"memory": "16Gi"}}], "oee": {"name": "OEE EU", "contextPath": "oee-eu"}}'
SKIP_SUBSCRIPTION=true
RETRY_NUMBER=3
`

func importMSDEnv(t *testing.T, content string) (*Manifest, []string) {
	t.Helper()
	vars, err := ParseEnvFile([]byte(content))
	require.NoError(t, err)
	manifest, warnings, err := ImportMSD(vars)
	require.NoError(t, err)
	return manifest, warnings
}

func TestParseEnvFile(t *testing.T) {
	t.Setenv("FROM_ENV", "env value")
	vars, err := ParseEnvFile([]byte("# comment\n\nA=1\nexport B = two words \nC=\"quoted\"\nD='single'\nE=a=b\nFROM_ENV\nUNSET_IN_ENV\nF=\r\n"))
	require.NoError(t, err)
	assert.Equal(t, map[string]string{
		"A": "1", "B": " two words", "C": "quoted", "D": "single", "E": "a=b", "FROM_ENV": "env value", "F": "",
	}, vars)

	_, err = ParseEnvFile([]byte("A=1\nnot a name=2\n"))
	assert.ErrorContains(t, err, "line 2")
}

func TestMSDEntityName(t *testing.T) {
	for filename, want := range map[string]string{
		"svc.zip":                   "svc",
		"svc-1.2.zip":               "svc",
		"svc_v1.2.3-SNAPSHOT.zip":   "svc",
		"svc (1).zip":               "svc",
		"my-engine-1.4.0.zip":       "my-engine",
		"widget-plugin-2-1.0.0.zip": "widget-plugin-2",
		"oee-bundle.zip":            "oee-bundle",
	} {
		assert.Equal(t, want, msdEntityName(filename), filename)
	}
}

func TestImportMSD(t *testing.T) {
	manifest, warnings := importMSDEnv(t, msdEnvFile)

	require.Len(t, manifest.Microservices, 3)
	bundle := manifest.Microservices[0]
	assert.Equal(t, "oee-bundle", bundle.Name)
	assert.Equal(t, "oee-bundle-key", bundle.Key)
	assert.Empty(t, bundle.ContextPath, "the shipped context path is kept")
	assert.Equal(t, &HTTPSource{From: "resources", Path: "sag/oee/10.17.0.0.40/kubernetes-images/oee-bundle.zip", Version: "10.17.0.0.40"}, bundle.Source.HTTP,
		"the version comes from the folder when the filename has none")
	require.NotNil(t, bundle.Manifest)
	assert.Equal(t, Quantity("2"), bundle.Manifest.Resources.CPU)
	assert.Equal(t, Quantity("4Gi"), bundle.Manifest.Resources.Memory)
	assert.Equal(t, 2, *bundle.Manifest.Replicas)
	assert.Equal(t, []string{"ROLE_SMS_ADMIN"}, bundle.Manifest.AppendRequiredRoles)

	small, large := manifest.Microservices[1], manifest.Microservices[2]
	assert.Equal(t, "my-engine-small", small.Name)
	assert.Equal(t, "my-engine-small", small.ContextPath, "subscribed variants need their own context path")
	assert.Equal(t, "my-engine-small-key", small.Key, "MSD's key of a renamed microservice")
	assert.Equal(t, Quantity("2"), small.Manifest.Resources.Memory, "a number is kept as written")
	assert.Equal(t, "my-engine-large", large.Name)
	assert.Equal(t, Quantity("16Gi"), large.Manifest.Resources.Memory)
	assert.Equal(t, small.Source, large.Source, "the variants share the source")
	assert.Empty(t, small.Source.HTTP.Version, "the version is in the filename")

	require.Len(t, manifest.Extensions, 2)
	widget := manifest.Extensions[0]
	assert.Equal(t, "widget-plugin", widget.Name)
	assert.Equal(t, "plugins/widget-plugin-2.1.0.zip", widget.Source.HTTP.Path)
	assert.Equal(t, []string{"latest", "one", "stable", "1018-stable"}, widget.Tags, "fixed and rolling tags")
	assert.Equal(t, ExtensionAvailabilityShared, widget.Availability)
	assert.True(t, widget.WebSdkStableTag)
	assert.Equal(t, "widget-plugin-2", manifest.Extensions[1].Name)
	assert.Equal(t, []string{"one", "two"}, manifest.Extensions[1].Tags)

	require.Len(t, manifest.Applications, 2)
	oee := manifest.Applications[0]
	assert.Equal(t, "OEE EU", oee.Name)
	assert.Equal(t, []string{"oee"}, oee.RenamedFrom, "a rename keeps the web application")
	assert.Equal(t, "oee-eu", oee.ContextPath)
	assert.Equal(t, "oee-eu-key", oee.Key, "MSD's key of a moved web application")
	assert.Equal(t, []ApplicationExtensionSpec{{Name: "widget-plugin"}, {Name: "widget-plugin-2"}}, oee.Extensions.Items)
	assert.Equal(t, "cockpit", manifest.Applications[1].Name)
	assert.Nil(t, manifest.Applications[1].Source)
	assert.Equal(t, []ApplicationExtensionSpec{{Name: "widget-plugin"}}, manifest.Applications[1].Extensions.Items)

	assert.Equal(t, map[string]NamedSourceSpec{"resources": {HTTP: &HTTPServerSpec{
		BaseURL:      "https://artifacts.example.com/c8y/",
		Username:     "${RESOURCE_USER}",
		PasswordFrom: &SecretRef{Env: "RESOURCE_PASSWORD"},
	}}}, manifest.Sources, "the credentials stay in the environment")

	text := strings.Join(warnings, "\n")
	assert.Contains(t, text, "SKIP_SUBSCRIPTION=true has no equivalent")
	assert.Contains(t, text, "RETRY_NUMBER is not imported: use --retries")
	assert.Contains(t, text, `"cockpit" gets extensions but has no source`)
	assert.Contains(t, text, "the version of sag/oee/10.17.0.0.40/kubernetes-images/oee-bundle.zip is taken from its folder (10.17.0.0.40)")
	assert.Contains(t, text, "extension names are taken from the filenames")
	assert.NotContains(t, text, "tenant-password")

	require.NoError(t, manifest.Validate())
}

func TestImportMSDRoundTrip(t *testing.T) {
	manifest, _ := importMSDEnv(t, msdEnvFile+"MICROSERVICE_URLS_STRING=a$b/svc-1.0.0.zip\n")
	content, err := marshalManifest(manifest, "test", "${RESOURCE_USER}")
	require.NoError(t, err)
	text := string(content)
	assert.Contains(t, text, "username: ${RESOURCE_USER}\n", "the reference is expanded when loaded")
	assert.Contains(t, text, "path: a$$b/svc-1.0.0.zip", "other values are escaped")
	assert.NotContains(t, text, "s3cret")
	assert.NotContains(t, text, "tenant-password")
	assert.NoError(t, validateYAML(t, compileSchema(t), content))

	t.Setenv("RESOURCE_USER", "ci")
	t.Setenv("RESOURCE_PASSWORD", "s3cret")
	path := filepath.Join(t.TempDir(), "tenant.yaml")
	require.NoError(t, os.WriteFile(path, content, 0o644))
	loaded, err := LoadManifest(path)
	require.NoError(t, err)
	assert.Equal(t, "ci", loaded.Sources["resources"].HTTP.Username)
	assert.Equal(t, "a$b/svc-1.0.0.zip", loaded.Microservices[0].Source.HTTP.Path)
}

func TestImportMSDSources(t *testing.T) {
	t.Run("github latest release", func(t *testing.T) {
		manifest, warnings := importMSDEnv(t, "RESOURCE_BASE_URL=https://api.github.com/repos/\nMICROSERVICE_URLS_STRING=acme/my-service/releases/latest\nRESOURCE_USER=ci\n")
		require.Len(t, manifest.Microservices, 1)
		assert.Equal(t, "my-service", manifest.Microservices[0].Name)
		assert.Equal(t, &GitHubSource{Repo: "acme/my-service", Assets: []string{"*.zip"}}, manifest.Microservices[0].Source.GitHub)
		assert.Nil(t, manifest.Sources, "GitHub is read without the resource credentials")
		assert.Contains(t, strings.Join(warnings, "\n"), `"my-service" is named after the repository acme/my-service`)
	})

	t.Run("local files", func(t *testing.T) {
		manifest, warnings := importMSDEnv(t, "RESOURCE_BASE_URL=file:///localfs/\nRESOURCE_USER=junk\nAPP_URLS_STRING=component1/cool-webapp-1.0.0.zip\nMICROSERVICE_URLS_STRING=component2/svc.zip\n")
		assert.Equal(t, "component1/cool-webapp-1.0.0.zip", manifest.Applications[0].Source.Path)
		assert.Equal(t, "cool-webapp", manifest.Applications[0].Name)
		assert.Equal(t, "svc", manifest.Microservices[0].Name)
		assert.Nil(t, manifest.Sources)
		text := strings.Join(warnings, "\n")
		assert.Contains(t, text, "read relative to the directory of the manifest")
		assert.Contains(t, text, "file:///localfs/component2/svc.zip has no version in its filename")
	})

	t.Run("no version", func(t *testing.T) {
		manifest, warnings := importMSDEnv(t, "RESOURCE_BASE_URL=https://example.com\nMICROSERVICE_URLS_STRING=svc.zip\nUI_PLUGINS_URLS_STRING=plugin.zip\n")
		assert.Empty(t, manifest.Microservices[0].Source.HTTP.Version)
		text := strings.Join(warnings, "\n")
		assert.Contains(t, text, "svc.zip has no version in its path")
		assert.NotContains(t, text, "plugin.zip has no version", "the version of an extension is read from its archive")
		assert.Nil(t, manifest.Sources["resources"].HTTP.PasswordFrom)
		assert.Empty(t, manifest.Sources["resources"].HTTP.Username, "no credentials without RESOURCE_USER")
	})

	for name, tc := range map[string]struct{ env, err string }{
		"missing base":    {"MICROSERVICE_URLS_STRING=svc.zip\n", "RESOURCE_BASE_URL is required"},
		"local outside":   {"RESOURCE_BASE_URL=file:///tmp\nMICROSERVICE_URLS_STRING=svc.zip\n", "local files must be in the form file:///localfs/"},
		"local parent":    {"RESOURCE_BASE_URL=file:///localfs\nMICROSERVICE_URLS_STRING=a/../svc.zip\n", "without /../"},
		"other scheme":    {"RESOURCE_BASE_URL=ftp://example.com\nMICROSERVICE_URLS_STRING=svc.zip\n", "only http(s) URLs"},
		"bad github":      {"RESOURCE_BASE_URL=https://api.github.com/repos\nMICROSERVICE_URLS_STRING=acme/releases/latest\n", "not a GitHub latest release URL"},
		"availability":    {"RESOURCE_BASE_URL=https://e.com\nUI_PLUGINS_AVAILABILITY=PUBLIC\n", "UI_PLUGINS_AVAILABILITY must be"},
		"duplicate tags":  {"UI_PLUGINS_TAGS=a:x,x\n", `"x" is listed twice for "a"`},
		"duplicate name":  {"UI_PLUGINS_INSTALLS=a:x;a:y\n", `"a" is listed twice`},
		"pair":            {"UI_PLUGINS_TAGS=a\n", "must be <name>:<item>"},
		"delivered twice": {"RESOURCE_BASE_URL=https://e.com\nMICROSERVICE_URLS_STRING=a/svc-1.0.0.zip,b/svc-2.0.0.zip\n", `"svc" is delivered twice`},
	} {
		t.Run(name, func(t *testing.T) {
			vars, err := ParseEnvFile([]byte(tc.env))
			require.NoError(t, err)
			_, _, err = ImportMSD(vars)
			assert.ErrorContains(t, err, tc.err)
		})
	}
}

func TestImportMSDExtensions(t *testing.T) {
	manifest, warnings := importMSDEnv(t, "RESOURCE_BASE_URL=https://e.com\nUI_PLUGINS_URLS_STRING=p/plugin-1.0.0.zip\nUI_PLUGINS_NO_WEBSDK_STABLE_TAG=true\nUI_PLUGINS_TAGS=other:x\nUI_PLUGINS_ROLLING_TAGS=Plugin:stable\n")
	ext := manifest.Extensions[0]
	assert.False(t, ext.WebSdkStableTag)
	assert.Empty(t, ext.Availability, "left as it is when not set")
	assert.Equal(t, []string{"latest", "stable"}, ext.Tags, "latest unless UI_PLUGINS_TAGS names the plugin; names are matched ignoring case")
	assert.Contains(t, strings.Join(warnings, "\n"), `UI_PLUGINS_TAGS: "other" is not one of the imported extensions`)

	manifest, _ = importMSDEnv(t, "RESOURCE_BASE_URL=https://e.com\nUI_PLUGINS_URLS_STRING=p/plugin-1.0.0.zip\n")
	assert.Nil(t, manifest.Extensions[0].Tags, "the default tags")
}

func TestImportMSDOverrides(t *testing.T) {
	base := "RESOURCE_BASE_URL=https://e.com\nMICROSERVICE_URLS_STRING=svc-1.0.0.zip\nAPP_URLS_STRING=app-1.0.0.zip\nUI_PLUGINS_URLS_STRING=plugin-1.0.0.zip\n"

	t.Run("rename", func(t *testing.T) {
		manifest, warnings := importMSDEnv(t, base+`MANIFEST_OVERRIDES={"svc": {"name": "svc-eu", "contextPath": "x", "description": "EU"}, "app": {"name": "App EU", "description": "EU", "replicas": 2}, "plugin": {"key": "k"}, "unknown": {"key": "k"}}`+"\n")
		ms := manifest.Microservices[0]
		assert.Equal(t, "svc-eu", ms.Name)
		assert.Empty(t, ms.ContextPath, "a renamed microservice keeps its context path")
		assert.Equal(t, "svc-eu-key", ms.Key)
		assert.Equal(t, &MicroserviceManifestSpec{Description: "EU"}, ms.Manifest)
		app := manifest.Applications[0]
		assert.Equal(t, "App EU", app.Name)
		assert.Equal(t, []string{"app"}, app.RenamedFrom)
		assert.Equal(t, "EU", app.Description)
		assert.Empty(t, app.Key)
		text := strings.Join(warnings, "\n")
		assert.Contains(t, text, `"svc": contextPath can't be overridden for a microservice`)
		assert.Contains(t, text, `"app": only name, key, contextPath and description apply to a web application`)
		assert.Contains(t, text, `"plugin" is an extension, which can't be overridden`)
		assert.Contains(t, text, `"unknown" is not one of the imported microservices or web applications`)
	})

	t.Run("list of a web application", func(t *testing.T) {
		manifest, _ := importMSDEnv(t, base+`MANIFEST_OVERRIDES={"app": [{"name": "App A", "contextPath": "app-a"}, {"name": "App B", "contextPath": "app-b", "key": "b"}]}`+"\n")
		require.Len(t, manifest.Applications, 2)
		assert.Equal(t, "App A", manifest.Applications[0].Name)
		assert.Empty(t, manifest.Applications[0].RenamedFrom, "the items of a list are new applications")
		assert.Equal(t, "app-a-key", manifest.Applications[0].Key)
		assert.Equal(t, "b", manifest.Applications[1].Key)
	})

	t.Run("empty", func(t *testing.T) {
		manifest, _ := importMSDEnv(t, base+"MANIFEST_OVERRIDES={}\n")
		assert.Nil(t, manifest.Microservices[0].Manifest)
	})

	for name, tc := range map[string]struct{ overrides, err string }{
		"not an object":   {`[1]`, "must be a JSON object"},
		"invalid json":    {`{"svc": `, "MANIFEST_OVERRIDES"},
		"unknown field":   {`{"svc": {"isolation": "PER_TENANT"}}`, "field isolation not found"},
		"empty list":      {`{"svc": []}`, "must not be empty"},
		"scalar":          {`{"svc": 1}`, "must be an object or a list of objects"},
		"same name twice": {`{"svc": [{"name": "a"}, {"name": "a"}]}`, `"a" is used twice`},
	} {
		t.Run(name, func(t *testing.T) {
			vars, err := ParseEnvFile([]byte(base + "MANIFEST_OVERRIDES=" + tc.overrides + "\n"))
			require.NoError(t, err)
			_, _, err = ImportMSD(vars)
			assert.ErrorContains(t, err, tc.err)
		})
	}
}

func TestImportMSDCommand(t *testing.T) {
	dir := t.TempDir()
	envFile := filepath.Join(dir, "credentials.env")
	require.NoError(t, os.WriteFile(envFile, []byte(msdEnvFile), 0o600))
	output := filepath.Join(dir, "tenant.yaml")

	var stdout, stderr bytes.Buffer
	opts := &importMSDOptions{envFiles: []string{envFile}, output: output}
	require.NoError(t, runImportMSD(opts, &stdout, &stderr))
	assert.Empty(t, stdout.String())
	assert.Contains(t, stderr.String(), "⚠ SKIP_SUBSCRIPTION=true has no equivalent")
	assert.Contains(t, stderr.String(), "✓ Wrote "+output)

	content, err := os.ReadFile(output)
	require.NoError(t, err)
	text := string(content)
	assert.Contains(t, text, "# Imported from the microservice-deployer configuration of credentials.env on ")
	assert.Contains(t, text, "# Set RESOURCE_USER and RESOURCE_PASSWORD in the environment of the run.\n")
	assert.Contains(t, text, "# - SKIP_SUBSCRIPTION=true has no equivalent")
	assert.NotContains(t, text, "# \n", "no trailing spaces")
	assert.NotContains(t, text, "s3cret")

	err = runImportMSD(opts, &stdout, &stderr)
	assert.ErrorContains(t, err, "already exists (use --force to overwrite)")
	opts.force = true
	assert.NoError(t, runImportMSD(opts, &stdout, &stderr))

	t.Run("from the environment", func(t *testing.T) {
		t.Setenv("RESOURCE_BASE_URL", "https://e.com")
		t.Setenv("MICROSERVICE_URLS_STRING", "svc-1.0.0.zip")
		var stdout, stderr bytes.Buffer
		require.NoError(t, runImportMSD(&importMSDOptions{}, &stdout, &stderr))
		assert.Contains(t, stdout.String(), "# Imported from the microservice-deployer configuration of the environment on ")
		assert.Contains(t, stdout.String(), "  - name: svc\n")
	})

	t.Run("nothing to import", func(t *testing.T) {
		empty := filepath.Join(dir, "empty.env")
		require.NoError(t, os.WriteFile(empty, []byte("RESOURCE_BASE_URL=https://e.com\n"), 0o600))
		err := runImportMSD(&importMSDOptions{envFiles: []string{empty}}, &stdout, &stderr)
		assert.ErrorContains(t, err, "nothing to import: empty.env sets none of MICROSERVICE_URLS_STRING")
	})

	t.Run("invalid manifest", func(t *testing.T) {
		invalid := filepath.Join(dir, "invalid.env")
		require.NoError(t, os.WriteFile(invalid, []byte("RESOURCE_BASE_URL=https://e.com\nMICROSERVICE_URLS_STRING=svc-1.0.0.zip\nMANIFEST_OVERRIDES={\"svc\": {\"replicas\": 0}}\n"), 0o600))
		err := runImportMSD(&importMSDOptions{envFiles: []string{invalid}}, &stdout, &stderr)
		assert.ErrorContains(t, err, "the imported manifest is invalid")
	})
}

// TestImportedMSDManifestDeploys applies an imported manifest: the
// microservice is downloaded from the resource server with the credentials
// of the environment and uploaded
func TestImportedMSDManifestDeploys(t *testing.T) {
	server := newFileServer(t, map[string]string{"/c8y/my-service/my-service-1.4.0.zip": "zip"})
	dir := t.TempDir()
	envFile := filepath.Join(dir, "credentials.env")
	require.NoError(t, os.WriteFile(envFile, []byte("RESOURCE_BASE_URL="+server.URL+"/c8y\nRESOURCE_USER=ci\nRESOURCE_PASSWORD=s3cret\nMICROSERVICE_URLS_STRING=my-service/my-service-1.4.0.zip\n"), 0o600))
	output := filepath.Join(dir, "tenant.yaml")
	var stdout, stderr bytes.Buffer
	require.NoError(t, runImportMSD(&importMSDOptions{envFiles: []string{envFile}, output: output}, &stdout, &stderr))

	t.Setenv("RESOURCE_USER", "ci")
	t.Setenv("RESOURCE_PASSWORD", "s3cret")
	manifest, err := LoadManifest(output)
	require.NoError(t, err)

	f := newFakeC8y(t)
	f = fakeMicroserviceTenant(t, microservice(f.server.URL, map[string]any{
		"activeVersionId": "9", "manifest": map[string]any{"version": "1.3.2"},
	}))
	s := newFakeSyncer(t, f)
	s.Resolver = NewSourceResolver(dir, t.TempDir(), false).withSources(manifest.Sources)
	require.NoError(t, s.SyncMicroservices(context.Background(), manifest.Microservices))

	r := firstResult(s, "my-service")
	assert.Equal(t, ActionUpdated, r.Action, r.Err)
	assert.Equal(t, "version 1.3.2 -> 1.4.0 (uploaded my-service-1.4.0.zip)", r.Detail)
	assert.Len(t, f.Requests(http.MethodPost, "/application/applications/51/binaries"), 1)
	assert.Equal(t, "ci:s3cret", server.auth["/c8y/my-service/my-service-1.4.0.zip"])
}
