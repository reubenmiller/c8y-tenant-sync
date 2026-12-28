package main

import (
	"errors"
	"fmt"
	"regexp"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

func TestSplitProblemPath(t *testing.T) {
	// The path pattern compiles with RE2 (no lookahead)
	_, err := regexp.Compile(problemPathPattern)
	require.NoError(t, err)

	tests := []struct {
		text, path, message string
	}{
		{"tenantOptions[0]: category and key are required", "tenantOptions[0]", "category and key are required"},
		{"applications[1].renamedFrom[0]: must not be empty", "applications[1].renamedFrom[0]", "must not be empty"},
		{"certificateAuthority.enabled is required", "certificateAuthority.enabled", "is required"},
		{`microservices "my-ms": keepBinaries requires a source`, `microservices "my-ms"`, "keepBinaries requires a source"},
		{"wait.timeout must be a duration", "wait.timeout", "must be a duration"},
		{"hooks.sections.software.pre[0]: run is required", "hooks.sections.software.pre[0]", "run is required"},
		{"targets is required", "targets", "is required"},
		{"maximumAge must be at least 1", "", "maximumAge must be at least 1"},
		{"A sentence without a path.", "", "A sentence without a path."},
		{"line one: two\nthree", "", "line one: two\nthree"},
	}
	for _, tt := range tests {
		path, message := splitProblemPath(tt.text)
		assert.Equal(t, tt.path, path, tt.text)
		assert.Equal(t, tt.message, message, tt.text)
	}
}

func TestStructureErrors(t *testing.T) {
	// The text of a ManifestError is unchanged
	manifestErr := &ManifestError{Problems: []string{"a[0]: x", "b: y"}}
	assert.Equal(t, "invalid manifest:\n  - a[0]: x\n  - b: y", manifestErr.Error())

	source := []byte("alarmMapping:\n  - type: a\n  - type: b\n    bogus: 1\nsoftware:\n  - name: x\n")
	fileErr := func(err error) error {
		return &manifestFileError{File: "tenant.yaml", Source: source, Err: err, Prefix: "tenant.yaml: "}
	}

	t.Run("rule errors", func(t *testing.T) {
		problems := structureErrors(fileErr(&ManifestError{Problems: []string{
			"software[0]: version is required",
			"certificateAuthority.enabled is required",
			"no path here",
		}}), []string{"tenant.yaml"})
		require.Len(t, problems, 3)
		assert.Equal(t, ValidationProblem{
			Code: problemInvalid, File: "tenant.yaml", Path: "software[0]", Section: "software",
			Message: "version is required", Schema: "c8y tenant-sync schema --section software -o text",
		}, problems[0])
		assert.Equal(t, "certificateAuthority.enabled", problems[1].Path)
		assert.Equal(t, "certificateAuthority", problems[1].Section)
		assert.Equal(t, "is required", problems[1].Message)
		assert.Empty(t, problems[2].Path)
		assert.Empty(t, problems[2].Section)
		assert.Empty(t, problems[2].Schema)
	})

	t.Run("nested decode error uses the outer line", func(t *testing.T) {
		inner := fmt.Errorf("line 2: %w", errors.New("yaml: unmarshal errors:\n  line 3: field bogus not found in type main.AlarmMappingSpec"))
		problems := structureErrors(fileErr(fmt.Errorf("failed to parse manifest: %w", inner)), []string{"tenant.yaml"})
		require.Len(t, problems, 1)
		assert.Equal(t, problemUnknownField, problems[0].Code)
		assert.Equal(t, 2, problems[0].Line, "the inner line 3 is not trusted")
		assert.Equal(t, "alarmMapping[1].bogus", problems[0].Path)
		assert.Equal(t, "field bogus not found in type main.AlarmMappingSpec", problems[0].Message)
	})

	t.Run("syntax error", func(t *testing.T) {
		problems := structureErrors(fileErr(fmt.Errorf("failed to parse manifest: %w", errors.New("yaml: line 4: mapping values are not allowed in this context"))), nil)
		require.Len(t, problems, 1)
		assert.Equal(t, ValidationProblem{Code: problemSyntax, File: "tenant.yaml", Line: 4, Message: "mapping values are not allowed in this context"}, problems[0])
	})

	t.Run("type error drops the quoted value", func(t *testing.T) {
		typeErr := &yaml.TypeError{Errors: []string{"line 6: cannot unmarshal !!str `Secret-1` into int"}}
		problems := structureErrors(fileErr(fmt.Errorf("failed to parse manifest: %w", typeErr)), nil)
		require.Len(t, problems, 1)
		assert.Equal(t, problemType, problems[0].Code)
		assert.Equal(t, 6, problems[0].Line)
		assert.Equal(t, "software[0].name", problems[0].Path)
		assert.Equal(t, "cannot unmarshal !!str into int", problems[0].Message)
	})

	t.Run("load error", func(t *testing.T) {
		problems := structureErrors(errors.New("include cycle: a.yaml -> b.yaml -> a.yaml"), []string{"a.yaml"})
		require.Len(t, problems, 1)
		assert.Equal(t, ValidationProblem{Code: problemLoad, Message: "include cycle: a.yaml -> b.yaml -> a.yaml"}, problems[0])
	})

	t.Run("merged problems", func(t *testing.T) {
		err := &ManifestError{Problems: []string{"software[0]: x"}}
		markMerged(err, nil)
		assert.Equal(t, "a.yaml", structureErrors(err, []string{"dir/a.yaml"})[0].File, "one file without includes")
		err = &ManifestError{Problems: []string{"software[0]: x"}}
		markMerged(err, []string{"b.yaml"})
		assert.Empty(t, structureErrors(err, []string{"a.yaml"})[0].File, "with includes")
		assert.Empty(t, structureErrors(err, []string{"a.yaml", "c.yaml"})[0].File, "several files")
	})
}

func TestPathAtLine(t *testing.T) {
	source := []byte(`software:
  - name: x
    version: [a, b]
  - source:
      github:
        repo: owner/repo
users: [{email: a@example.com, bogus: 1}]
alarmMapping:
  mode: exact
  items:
    - type: a
`)
	tests := []struct {
		line int
		key  string
		path string
	}{
		{1, "", "software"},
		{2, "", "software[0].name"},
		{3, "", "software[0].version"},
		{4, "", "software[1].source"},
		{6, "", "software[1].source.github.repo"},
		{7, "bogus", "users[0].bogus"},
		{7, "email", "users[0].email"},
		{11, "", "alarmMapping.items[0].type"},
		{0, "", ""},
		{99, "", ""},
	}
	for _, tt := range tests {
		assert.Equal(t, tt.path, pathAtLine(source, tt.line, tt.key), "line %d key %q", tt.line, tt.key)
	}
	assert.Empty(t, pathAtLine([]byte("a: [\n"), 1, ""), "unparsable text")
	assert.Empty(t, pathAtLine(nil, 1, ""), "no text")

	// Anchored subtree search: the key at or after the line, inside the
	// node which starts at the line
	nested := []byte(`alarmMapping:
  - type: a
    bogus: 0
software:
  - name: x
  - name: y
    bogus: 1
`)
	assert.Equal(t, "software[1].bogus", pathOfKeyInSubtree(nested, 5, "bogus"), "not the earlier key of another section")
	assert.Equal(t, "alarmMapping[0].bogus", pathOfKeyInSubtree(nested, 2, "bogus"))
	assert.Empty(t, pathOfKeyInSubtree(nested, 5, "missing"))
	assert.Equal(t, "software", pathOfNodeAtLine(nested, 5))
}

func TestUnknownFieldHint(t *testing.T) {
	assert.Equal(t, `did you mean "source"? Valid fields: name, url, description, deviceType, namePrefix, type, typeMap, version, source`,
		unknownFieldHint("sourcee", "main.SoftwareSpec"))
	assert.Equal(t, `did you mean "items"? Valid fields: mode, items`,
		unknownFieldHint("itemz", "main.managedListFields[main.ApplicationExtensionSpec]"))
	assert.Equal(t, `did you mean "name"? Valid fields: name, version, installed`,
		unknownFieldHint("nme", "main.applicationExtensionFields"))
	assert.Equal(t, `did you mean "path"? Valid fields: path, github, manifest, sha256, optional`,
		unknownFieldHint("paht", "include"))
	// A shared prefix of 4 characters
	assert.Contains(t, unknownFieldHint("namePrefixes", "main.SoftwareSpec"), `did you mean "namePrefix"?`)
	// No suggestion
	assert.Equal(t, "Valid fields: name, url, description, deviceType, namePrefix, type, typeMap, version, source",
		unknownFieldHint("zzzzzz", "main.SoftwareSpec"))
	// An unknown type gives no hint
	assert.Empty(t, unknownFieldHint("x", "main.NoSuchType"))

	// Every top-level key is known
	for _, key := range []string{"include", "software", "targets", "hooks", "sources", "deploymentManager"} {
		assert.Contains(t, manifestTopLevelKeys(), key)
	}
}
