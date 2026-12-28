package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	jsonschemavalidate "github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

// runSchemaCmd runs "schema" with args and returns stdout
func runSchemaCmd(t *testing.T, args ...string) (string, error) {
	t.Helper()
	var err error
	stdout, _ := captureStdio(t, func() {
		err = runRoot(t, append([]string{"schema"}, args...)...)
	})
	return stdout, err
}

// compileSectionSchema compiles a section schema on its own, with the
// metaschema check of the validator
func compileSectionSchema(t *testing.T, content string) *jsonschemavalidate.Schema {
	t.Helper()
	doc, err := jsonschemavalidate.UnmarshalJSON(strings.NewReader(content))
	require.NoError(t, err)
	compiler := jsonschemavalidate.NewCompiler()
	require.NoError(t, compiler.AddResource("section.schema.json", doc))
	schema, err := compiler.Compile("section.schema.json")
	require.NoError(t, err)
	return schema
}

func TestSchemaListSections(t *testing.T) {
	root := reflectSchema()
	names := schemaSectionNames(root)

	out, err := runSchemaCmd(t, "--list-sections")
	require.NoError(t, err)
	lines := strings.Split(out, "\n")
	require.True(t, strings.HasPrefix(lines[0], "SECTION"))
	var listed []string
	for _, line := range lines[1:] {
		if line == "" {
			break
		}
		listed = append(listed, strings.Fields(line)[0])
	}
	assert.Equal(t, names, listed, "every root property once, in schema order")

	out, err = runSchemaCmd(t, "--list-sections", "-o", "json")
	require.NoError(t, err)
	var sections []schemaSectionInfo
	require.NoError(t, json.Unmarshal([]byte(out), &sections))
	require.Len(t, sections, len(names))
	for i, section := range sections {
		assert.Equal(t, names[i], section.Name)
		assert.Equal(t, slices.Contains(SectionOrder, section.Name), section.RunSection, section.Name)
		assert.NotEmpty(t, section.Description, section.Name)
	}

	byName := map[string]schemaSectionInfo{}
	for _, section := range sections {
		byName[section.Name] = section
	}
	assert.Equal(t, schemaSectionInfo{Name: "software", Type: "list", Item: "SoftwareSpec", RunSection: true, HasExample: true,
		Description: "Software packages to sync into the software repository"}, byName["software"])
	// Managed lists are lists
	assert.Equal(t, "list", byName["alarmMapping"].Type)
	assert.True(t, byName["alarmMapping"].ManagedList)
	assert.Equal(t, "AlarmMappingSpec", byName["alarmMapping"].Item)
	assert.Equal(t, "object", byName["targets"].Type)
	assert.Equal(t, "TargetsSpec", byName["targets"].Item)
	assert.Equal(t, "NamedSourceSpec", byName["sources"].Item)
	assert.False(t, byName["targets"].RunSection)
	// Commented-out sections have an example too
	assert.True(t, byName["targets"].HasExample)
	assert.True(t, byName["include"].HasExample)
	assert.False(t, byName["sops"].HasExample)
}

func TestFirstSentence(t *testing.T) {
	assert.Equal(t, "Named sources (e.g. Artifactory) declared once", firstSentence("Named sources (e.g. Artifactory) declared once. Later files win"))
	assert.Equal(t, "Use e.g. a file", firstSentence("Use e.g. a file. Second"))
	assert.Equal(t, "A list (additive. or exact) of items", firstSentence("A list (additive. or exact) of items. More"))
	assert.Equal(t, "No period", firstSentence("No period"))
	assert.Equal(t, "Ends with a period", firstSentence("Ends with a period."))
	assert.Equal(t, "Version 1.2.0 is used", firstSentence("Version 1.2.0 is used"))
}

func TestSchemaSectionCompiles(t *testing.T) {
	root := reflectSchema()
	for _, name := range schemaSectionNames(root) {
		t.Run(name, func(t *testing.T) {
			out, err := runSchemaCmd(t, "--section", name)
			require.NoError(t, err)
			compileSectionSchema(t, out)

			var doc map[string]any
			require.NoError(t, json.Unmarshal([]byte(out), &doc))
			assert.NotContains(t, doc, "$id")
			assert.Equal(t, name, doc["title"])
			assert.Contains(t, doc["$comment"], "#/properties/"+name)

			// Every definition is referenced
			defs, _ := doc["$defs"].(map[string]any)
			for def := range defs {
				assert.Contains(t, out, `"$ref": "#/$defs/`+def+`"`, "unreferenced definition %s", def)
			}
		})
	}

	out, err := runSchemaCmd(t, "--section", "software")
	require.NoError(t, err)
	var doc struct {
		Defs map[string]any `json:"$defs"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &doc))
	assert.Contains(t, doc.Defs, "SoftwareSpec")
	assert.Contains(t, doc.Defs, "Source")
	assert.Contains(t, doc.Defs, "GitHubSource")
	assert.NotContains(t, doc.Defs, "UserSpec")
}

func TestSchemaSectionValidatesExample(t *testing.T) {
	var example map[string]any
	require.NoError(t, yaml.Unmarshal([]byte(manifestTemplate), &example))
	require.NotEmpty(t, example)

	for name, value := range example {
		t.Run(name, func(t *testing.T) {
			out, err := runSchemaCmd(t, "--section", name)
			require.NoError(t, err)
			schema := compileSectionSchema(t, out)

			asJSON, err := json.Marshal(value)
			require.NoError(t, err)
			instance, err := jsonschemavalidate.UnmarshalJSON(bytes.NewReader(asJSON))
			require.NoError(t, err)
			assert.NoError(t, schema.Validate(instance))
		})
	}

	// A wrong value is rejected by the section schema
	out, err := runSchemaCmd(t, "--section", "software")
	require.NoError(t, err)
	instance, err := jsonschemavalidate.UnmarshalJSON(strings.NewReader(`[{"source": {"path": "a", "url": "b"}}]`))
	require.NoError(t, err)
	assert.Error(t, compileSectionSchema(t, out).Validate(instance))
}

func TestSchemaSectionPath(t *testing.T) {
	testCases := []struct {
		path    string
		ref     string
		typ     string
		pointer string
	}{
		{path: "software.source", ref: "#/$defs/Source", pointer: "#/$defs/SoftwareSpec/properties/source"},
		{path: "targets.credentials", ref: "#/$defs/TargetCredentials", pointer: "#/$defs/TargetsSpec/properties/credentials"},
		{path: "applications.extensions", ref: "#/$defs/ManagedListOfApplicationExtensionSpec", pointer: "#/$defs/ApplicationSpec/properties/extensions"},
		{path: "applications.extensions.version", typ: "string", pointer: "#/$defs/ApplicationExtensionSpec/oneOf/1/properties/version"},
		{path: "alarmMapping.type", typ: "string", pointer: "#/$defs/AlarmMappingSpec/properties/type"},
		{path: "users.globalRoles", ref: "#/$defs/ManagedListOfString", pointer: "#/$defs/UserSpec/properties/globalRoles"},
		{path: "sources.http.baseUrl", typ: "string", pointer: "#/$defs/HTTPServerSpec/properties/baseUrl"},
		{path: "include.github.repo", typ: "string", pointer: "#/$defs/IncludeSpec/oneOf/1/properties/github/properties/repo"},
	}
	for _, tc := range testCases {
		t.Run(tc.path, func(t *testing.T) {
			out, err := runSchemaCmd(t, "--section", tc.path)
			require.NoError(t, err)
			compileSectionSchema(t, out)

			var doc map[string]any
			require.NoError(t, json.Unmarshal([]byte(out), &doc))
			if tc.ref != "" {
				assert.Equal(t, tc.ref, doc["$ref"])
			}
			if tc.typ != "" {
				assert.Equal(t, tc.typ, doc["type"])
			}
			assert.Equal(t, "Section "+tc.path+" of "+SchemaID+" ("+tc.pointer+")", doc["$comment"])
		})
	}

	_, err := runSchemaCmd(t, "--section", "software.nope")
	require.Error(t, err)
	assert.Contains(t, err.Error(), `unknown field "nope" in software`)
	assert.Contains(t, err.Error(), "name, url, description, deviceType, namePrefix")
	assert.Contains(t, err.Error(), "source")

	_, err = runSchemaCmd(t, "--section", "nope")
	require.Error(t, err)
	assert.Contains(t, err.Error(), `unknown section "nope"`)
	assert.Contains(t, err.Error(), "software")
	assert.Contains(t, err.Error(), "targets")

	_, err = runSchemaCmd(t, "--section", "software.name.x")
	assert.ErrorContains(t, err, "software.name has no fields")

	_, err = runSchemaCmd(t, "--section", "software.")
	assert.ErrorContains(t, err, `unknown field ""`)
}

func TestSchemaSectionText(t *testing.T) {
	root := reflectSchema()
	sections := map[string]schemaSectionInfo{}
	for _, section := range describeSections(root) {
		sections[section.Name] = section
	}

	for _, name := range schemaSectionNames(root) {
		t.Run(name, func(t *testing.T) {
			out, err := runSchemaCmd(t, "--section", name, "-o", "text")
			require.NoError(t, err)
			assert.Less(t, len(out), 16*1024)
			assert.True(t, strings.HasPrefix(out, name+": "), out)

			// Every field of the item type is named
			node, _ := root.Properties.Get(name)
			container, pointer := schemaContainer(root.Definitions, node, "#/properties/"+name)
			fields, _ := schemaFields(container, pointer)
			for _, field := range fields {
				assert.Contains(t, out, "\n  "+field+" ", "field %s", field)
			}

			if sections[name].HasExample {
				assert.Contains(t, out, "Example ("+exampleFileName+"):\n  "+name+":")
			} else {
				assert.Contains(t, out, "Example: none in "+exampleFileName)
			}
			assert.Contains(t, out, "More: "+commandPrefix+" schema --section "+name)
		})
	}

	// The whole section is shown: firmware has a url variant
	out, err := runSchemaCmd(t, "--section", "firmware", "-o", "text")
	require.NoError(t, err)
	assert.Contains(t, out, "url: https://")

	// Commented-out sections take the commented block, without the "# "
	out, err = runSchemaCmd(t, "--section", "targets", "-o", "text")
	require.NoError(t, err)
	assert.Contains(t, out, "Example ("+exampleFileName+"):\n  targets:\n    current: false")
	out, err = runSchemaCmd(t, "--section", "include", "-o", "text")
	require.NoError(t, err)
	assert.Contains(t, out, "\n  include:\n    - base/common.yaml")

	// Managed lists render the {mode, items} alternative
	out, err = runSchemaCmd(t, "--section", "alarmMapping", "-o", "text")
	require.NoError(t, err)
	assert.Contains(t, out, "alarmMapping: list of AlarmMappingSpec, or {mode: additive|exact, items: [...]}")
	assert.Contains(t, out, "severity     string (CRITICAL|MAJOR|MINOR|WARNING|NONE)")

	// A dotted path shows the field from every list item, deduplicated
	out, err = runSchemaCmd(t, "--section", "alarmMapping.type", "-o", "text")
	require.NoError(t, err)
	assert.Contains(t, out, "alarmMapping.type: string\n")
	assert.Contains(t, out, "  type: c8y_NoisyAlarm\n\n  type: c8y_UnavailabilityAlarm")

	// A dotted path into a commented-out section
	out, err = runSchemaCmd(t, "--section", "targets.credentials", "-o", "text")
	require.NoError(t, err)
	assert.Contains(t, out, "targets.credentials: TargetCredentials")
	assert.Contains(t, out, "\n  credentials:\n    mode: serviceUser")

	// A string or an object
	out, err = runSchemaCmd(t, "--section", "applications.extensions", "-o", "text")
	require.NoError(t, err)
	assert.Contains(t, out, "list of string or ApplicationExtensionSpec, or {mode: additive|exact, items: [...]}")
	assert.Contains(t, out, "ApplicationExtensionSpec (object form; or string)")

	// Source.parent keeps its context in the description
	out, err = runSchemaCmd(t, "--section", "software.source", "-o", "text")
	require.NoError(t, err)
	assert.Regexp(t, `\n  parent +ParentApplicationSource +Web applications only`, out)
}

func TestCapExampleLines(t *testing.T) {
	lines := make([]string, 100)
	for i := range lines {
		lines[i] = "line"
	}
	capped := capExampleLines(lines, schemaExampleMaxLines)
	require.Len(t, capped, schemaExampleMaxLines+1)
	assert.Equal(t, "... 20 more lines ("+commandPrefix+" init --full shows the whole file)", capped[schemaExampleMaxLines])
	assert.Len(t, lines, 100, "the input is not changed")
	assert.Equal(t, lines[:10], capExampleLines(lines[:10], schemaExampleMaxLines))

	// The examples of every section stay within the cap
	for _, name := range schemaSectionNames(reflectSchema()) {
		assert.LessOrEqual(t, len(exampleLines(name)), schemaExampleMaxLines+1, name)
	}
}

func TestSchemaRulesText(t *testing.T) {
	defs := reflectSchema().Definitions
	testCases := []struct {
		def   string
		rules []string
	}{
		{def: "SoftwareSpec", rules: []string{"exactly one of [source] (without name) | [name, version] (without source)"}},
		{def: "Source", rules: []string{"exactly one of [path] | [url] | [github] | [http] | [cloudsmith] | [parent]"}},
		{def: "FirmwareSpec", rules: []string{"exactly one of [source] | [name, version] (without source, versionPattern)"}},
		{def: "ConfigurationSpec", rules: []string{"exactly one of [source] (without url, content, filename) | [name] (without source, url+content)"}},
		{def: "TenantOptionSpec", rules: []string{"exactly one of [value] | [valueFrom]"}},
		{def: "UserSpec", rules: []string{"at least one of [userName] | [email]"}},
		{def: "ChildTenantSpec", rules: []string{"not together: [adminPass, adminPasswordFrom]"}},
	}
	for _, tc := range testCases {
		t.Run(tc.def, func(t *testing.T) {
			require.Contains(t, defs, tc.def)
			assert.Equal(t, tc.rules, rulesText(defs[tc.def]))
		})
	}

	out, err := runSchemaCmd(t, "--section", "firmware", "-o", "text")
	require.NoError(t, err)
	assert.Contains(t, out, "\nFirmwareSpec\n  Rules: exactly one of [source] | [name, version] (without source, versionPattern)\n")
}

func TestSchemaFlagConflicts(t *testing.T) {
	_, err := runSchemaCmd(t, "--list-sections", "--section", "software")
	assert.ErrorContains(t, err, "--list-sections and --section can't be used together")

	_, err = runSchemaCmd(t, "-o", "text")
	assert.ErrorContains(t, err, "-o text needs --list-sections or --section")

	_, err = runSchemaCmd(t, "--section", "software", "-o", "yaml")
	assert.ErrorContains(t, err, `invalid output format "yaml": use json or text`)

	// -o json without a mode is the full schema
	out, err := runSchemaCmd(t, "-o", "json")
	require.NoError(t, err)
	full, err := GenerateSchema()
	require.NoError(t, err)
	assert.Equal(t, string(full), out)
}

func TestSchemaSectionOutputFile(t *testing.T) {
	for _, args := range [][]string{
		{"--section", "software"},
		{"--section", "software", "-o", "text"},
		{"--list-sections"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			stdout, err := runSchemaCmd(t, args...)
			require.NoError(t, err)

			file := filepath.Join(t.TempDir(), "section.json")
			_, err = runSchemaCmd(t, append(args, "--output-file", file)...)
			require.NoError(t, err)
			written, err := os.ReadFile(file)
			require.NoError(t, err)
			assert.Equal(t, stdout, string(written))
		})
	}
}
