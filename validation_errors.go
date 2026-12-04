package main

import (
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"gopkg.in/yaml.v3"
)

// ManifestError is the list of problems of a manifest. Its Error text is
// the same as before ("invalid manifest:\n  - ..."), so existing output and
// tests are unchanged
type ManifestError struct {
	Problems []string

	// merged marks problems found in the merged manifest (after all files
	// were loaded), and includes are the files which were included then
	merged   bool
	includes []string
}

func (e *ManifestError) Error() string {
	return "invalid manifest:\n  - " + strings.Join(e.Problems, "\n  - ")
}

// markMerged marks a ManifestError as found in the merged manifest
func markMerged(err error, includes []string) {
	var manifestErr *ManifestError
	if errors.As(err, &manifestErr) {
		manifestErr.merged = true
		manifestErr.includes = includes
	}
}

// manifestFileError names the file an error is in (label() in include.go).
// Source is the text the decoder parsed (expanded and decrypted). It is
// used only for the line-to-path lookup and never printed: it can hold
// expanded secrets
type manifestFileError struct {
	File   string // display name
	Source []byte
	Err    error
	// Prefix is put before the error text (the file name when the error is
	// labelled, empty otherwise)
	Prefix string
}

func (e *manifestFileError) Error() string {
	return e.Prefix + e.Err.Error()
}

func (e *manifestFileError) Unwrap() error {
	return e.Err
}

// Codes of validation problems
const (
	problemSyntax       = "syntax"
	problemUnknownField = "unknown_field"
	problemType         = "type"
	problemInvalid      = "invalid"
	problemSource       = "source"
	problemLoad         = "load"
	problemWarning      = "warning"
)

// ValidationProblem is an error or warning of validate -o json
type ValidationProblem struct {
	Code    string `json:"code"`
	File    string `json:"file,omitempty"`
	Line    int    `json:"line,omitempty"`
	Path    string `json:"path,omitempty"`
	Section string `json:"section,omitempty"`
	Message string `json:"message"`
	Hint    string `json:"hint,omitempty"`
	Schema  string `json:"schema,omitempty"`
}

// problemPathPattern matches a manifest path such as tenantOptions[0],
// applications[1].renamedFrom[0] or microservices "name"
const problemPathPattern = `[A-Za-z][A-Za-z0-9]*(?:\[\d+\]|\.[A-Za-z][A-Za-z0-9]*|\s"[^"]*")*`

var (
	// problemPathRegexp splits "PATH: message" and "PATH message" (the
	// latter only for a path with a dot, index or selector, or a message
	// which starts with "is required")
	problemPathRegexp = regexp.MustCompile(`(?s)^(` + problemPathPattern + `)(?::\s+(.*)|\s+(.*))$`)
	// decodeLineRegexp matches the "line N: " prefix of a decode error
	decodeLineRegexp = regexp.MustCompile(`(?s)^line (\d+): (.*)$`)
	// innerLineRegexp matches the problems of a nested decode error
	innerLineRegexp = regexp.MustCompile(`(?m)^\s*line (\d+): (.*)$`)
	// unknownFieldRegexp matches the message of an unknown field
	unknownFieldRegexp = regexp.MustCompile(`^field (\S+) not found in type (.+?)(?: \(.*\))?$`)
	// syntaxRegexp matches a YAML syntax error
	syntaxRegexp = regexp.MustCompile(`(?s)^yaml: line (\d+): (.*)$`)
	// valueInTypeErrorRegexp matches the value the decoder quotes in a
	// type error, such as !!str `secret`, which is dropped (it may be an
	// expanded secret)
	valueInTypeErrorRegexp = regexp.MustCompile("(!!\\w+) `[^`]*`")
)

// splitProblemPath splits a problem text into the manifest path it starts
// with and the message. The path is empty when the text does not start with
// one.
func splitProblemPath(text string) (path, message string) {
	match := problemPathRegexp.FindStringSubmatchIndex(text)
	if match == nil {
		return "", text
	}
	path = text[match[2]:match[3]]
	switch {
	case match[4] >= 0:
		return path, text[match[4]:match[5]]
	case match[6] >= 0:
		rest := text[match[6]:match[7]]
		if strings.ContainsAny(path, ".[\"") || strings.HasPrefix(rest, "is required") {
			return path, rest
		}
	}
	return "", text
}

// problemSection returns the top-level section of a path, or "" when the
// first segment is not a top-level manifest key
func problemSection(path string) string {
	end := strings.IndexAny(path, ".[ ")
	first := path
	if end >= 0 {
		first = path[:end]
	}
	if _, ok := manifestTopLevelKeys()[first]; ok {
		return first
	}
	return ""
}

// newProblem creates a problem and fills in its section and schema command
func newProblem(code, file string, line int, path, message string) ValidationProblem {
	problem := ValidationProblem{Code: code, File: file, Line: line, Path: path, Message: message}
	problem.Section = problemSection(path)
	if problem.Section != "" {
		problem.Schema = commandPrefix + " schema --section " + problem.Section + " -o text"
	}
	return problem
}

// structureErrors turns the error of loading manifests into problems.
// manifests are the paths given on the command line.
func structureErrors(err error, manifests []string) []ValidationProblem {
	if err == nil {
		return nil
	}
	var fileErr *manifestFileError
	file := ""
	var source []byte
	inner := err
	if errors.As(err, &fileErr) {
		file, source, inner = fileErr.File, fileErr.Source, fileErr.Err
	}

	var manifestErr *ManifestError
	if errors.As(inner, &manifestErr) {
		if fileErr == nil && manifestErr.merged {
			// Found in the merged manifest: the file is only known when
			// there is a single file
			if len(manifests) == 1 && len(manifestErr.includes) == 0 {
				file = rootDisplayName(manifests[0])
			}
		}
		problems := make([]ValidationProblem, 0, len(manifestErr.Problems))
		for _, text := range manifestErr.Problems {
			path, message := splitProblemPath(text)
			problems = append(problems, newProblem(problemInvalid, file, 0, path, message))
		}
		return problems
	}

	text := strings.TrimPrefix(inner.Error(), "failed to parse manifest: ")
	var typeErr *yaml.TypeError
	if errors.As(inner, &typeErr) && strings.HasPrefix(text, "yaml: unmarshal errors:") {
		// A direct type error of the decoder: one problem per entry, with
		// lines of the parsed text
		var problems []ValidationProblem
		for _, entry := range typeErr.Errors {
			problems = append(problems, decodeProblem(entry, file, source))
		}
		return problems
	}
	if match := syntaxRegexp.FindStringSubmatch(text); match != nil {
		line, _ := strconv.Atoi(match[1])
		return []ValidationProblem{newProblem(problemSyntax, file, line, "", match[2])}
	}
	if decodeLineRegexp.MatchString(text) {
		return nestedDecodeProblems(text, file, source)
	}
	return []ValidationProblem{newProblem(problemLoad, file, 0, "", text)}
}

// decodeProblem classifies one "line N: ..." entry of a decode error whose
// line is a line of the parsed text
func decodeProblem(entry, file string, source []byte) ValidationProblem {
	match := decodeLineRegexp.FindStringSubmatch(entry)
	if match == nil {
		return newProblem(problemType, file, 0, "", cleanDecodeMessage(entry))
	}
	line, _ := strconv.Atoi(match[1])
	message := cleanDecodeMessage(match[2])
	if field := unknownFieldRegexp.FindStringSubmatch(message); field != nil {
		problem := newProblem(problemUnknownField, file, line, pathAtLine(source, line, field[1]), message)
		problem.Hint = unknownFieldHint(field[1], field[2])
		return problem
	}
	return newProblem(problemType, file, line, pathAtLine(source, line, ""), message)
}

// nestedDecodeProblems classifies a decode error of a custom unmarshaler:
// "line N: ...", where N is a line of the parsed text and the lines nested
// in the rest are relative to a re-encoded sub-node (not trusted)
func nestedDecodeProblems(text, file string, source []byte) []ValidationProblem {
	match := decodeLineRegexp.FindStringSubmatch(text)
	anchor, _ := strconv.Atoi(match[1])
	rest := match[2]

	// Strip the nested "line M: " prefixes and context words such as
	// "application extension: "
	var messages []string
	for _, inner := range innerLineRegexp.FindAllStringSubmatch(rest, -1) {
		message := inner[2]
		for {
			next := decodeLineRegexp.FindStringSubmatch(message)
			if next == nil {
				break
			}
			message = next[2]
		}
		if !strings.HasPrefix(message, "yaml: unmarshal errors:") && !strings.HasSuffix(message, "yaml: unmarshal errors:") {
			messages = append(messages, message)
		}
	}
	if len(messages) == 0 {
		messages = []string{rest}
	}

	var problems []ValidationProblem
	for _, message := range messages {
		message = cleanDecodeMessage(message)
		// A field error of a sub-node: find the key in the subtree of the
		// node at the outer line
		if index := strings.Index(message, "field "); index >= 0 {
			if field := unknownFieldRegexp.FindStringSubmatch(message[index:]); field != nil {
				message = message[index:]
				path := pathOfKeyInSubtree(source, anchor, field[1])
				problem := newProblem(problemUnknownField, file, anchor, path, message)
				problem.Hint = unknownFieldHint(field[1], field[2])
				problems = append(problems, problem)
				continue
			}
		}
		problems = append(problems, newProblem(problemType, file, anchor, pathOfNodeAtLine(source, anchor), message))
	}
	return problems
}

// cleanDecodeMessage drops the values quoted in a type error
func cleanDecodeMessage(message string) string {
	return valueInTypeErrorRegexp.ReplaceAllString(strings.TrimSpace(message), "$1")
}

// structureWarnings turns warnings of the merged manifest into problems;
// file is the file name when there is a single file
func structureWarnings(warnings []string, file string) []ValidationProblem {
	problems := make([]ValidationProblem, 0, len(warnings))
	for _, warning := range warnings {
		path, message := splitProblemPath(warning)
		problem := newProblem(problemWarning, file, 0, path, message)
		problem.Schema = ""
		problems = append(problems, problem)
	}
	return problems
}

// yamlEntry is a mapping key or sequence item of a parsed manifest
type yamlEntry struct {
	path  string
	line  int
	key   string // the mapping key (empty for sequence items)
	node  *yaml.Node
	depth int
}

// yamlEntries lists the mapping keys and sequence items of a parsed text in
// document order
func yamlEntries(source []byte) []yamlEntry {
	if len(source) == 0 {
		return nil
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(source, &doc); err != nil {
		return nil
	}
	var entries []yamlEntry
	var walk func(node *yaml.Node, path string, depth int)
	walk = func(node *yaml.Node, path string, depth int) {
		switch node.Kind {
		case yaml.DocumentNode:
			for _, child := range node.Content {
				walk(child, path, depth)
			}
		case yaml.MappingNode:
			for i := 0; i+1 < len(node.Content); i += 2 {
				key, value := node.Content[i], node.Content[i+1]
				childPath := key.Value
				if path != "" {
					childPath = path + "." + key.Value
				}
				entries = append(entries, yamlEntry{path: childPath, line: key.Line, key: key.Value, node: value, depth: depth + 1})
				walk(value, childPath, depth+1)
			}
		case yaml.SequenceNode:
			for i, item := range node.Content {
				childPath := fmt.Sprintf("%s[%d]", path, i)
				entries = append(entries, yamlEntry{path: childPath, line: item.Line, node: item, depth: depth + 1})
				walk(item, childPath, depth+1)
			}
		}
	}
	walk(&doc, "", 0)
	return entries
}

// pathAtLine returns the path of the deepest mapping key or sequence item on
// a line of the parsed text. When key is set and a mapping key of that name
// is on the line (flow style), its path is returned.
//
// Otherwise the deepest mapping key on the line wins (version for
// "version: [a]", not version[0]), then the deepest sequence item.
func pathAtLine(source []byte, line int, key string) string {
	bestKey, bestKeyDepth := "", -1
	bestItem, bestItemDepth := "", -1
	for _, entry := range yamlEntries(source) {
		if entry.line != line {
			continue
		}
		if key != "" && entry.key == key {
			return entry.path
		}
		if entry.key != "" && entry.depth >= bestKeyDepth {
			bestKey, bestKeyDepth = entry.path, entry.depth
		}
		if entry.key == "" && entry.depth >= bestItemDepth {
			bestItem, bestItemDepth = entry.path, entry.depth
		}
	}
	if bestKey != "" {
		return bestKey
	}
	return bestItem
}

// rootDisplayName is the name of a manifest given on the command line as
// the loader names it in errors: relative to its own directory (the file
// name), or the URL, or - for stdin
func rootDisplayName(path string) string {
	if isRemoteManifest(path) || isStdinManifest(path) {
		return manifestDisplayName(path)
	}
	return filepath.Base(path)
}

// anchorEntry returns the outermost entry whose value node starts at line
func anchorEntry(entries []yamlEntry, line int) (yamlEntry, bool) {
	for _, entry := range entries {
		if entry.node.Line == line && (entry.node.Kind == yaml.MappingNode || entry.node.Kind == yaml.SequenceNode) {
			return entry, true
		}
	}
	return yamlEntry{}, false
}

// pathOfNodeAtLine returns the path of the outermost list or mapping which
// starts at line (the node a custom unmarshaler reported), else the path at
// the line
func pathOfNodeAtLine(source []byte, line int) string {
	if entry, ok := anchorEntry(yamlEntries(source), line); ok {
		return entry.path
	}
	return pathAtLine(source, line, "")
}

// pathOfKeyInSubtree returns the path of the first mapping key named key at
// or after line in the subtree of the node which starts at line (the whole
// document when there is no such node)
func pathOfKeyInSubtree(source []byte, line int, key string) string {
	entries := yamlEntries(source)
	prefix := ""
	if anchor, ok := anchorEntry(entries, line); ok {
		prefix = anchor.path
	}
	for _, entry := range entries {
		if entry.key != key || entry.line < line {
			continue
		}
		if prefix != "" && !strings.HasPrefix(entry.path, prefix+".") && !strings.HasPrefix(entry.path, prefix+"[") {
			continue
		}
		return entry.path
	}
	return ""
}

var (
	fieldsOnce   sync.Once
	fieldsByType map[string][]string
	topLevelKeys map[string]struct{}
)

// loadTypeFields walks the Manifest type once and records the YAML field
// names of every struct type
func loadTypeFields() {
	fieldsOnce.Do(func() {
		fieldsByType = map[string][]string{}
		var visit func(t reflect.Type)
		visit = func(t reflect.Type) {
			for t.Kind() == reflect.Pointer || t.Kind() == reflect.Slice || t.Kind() == reflect.Array || t.Kind() == reflect.Map {
				if t.Kind() == reflect.Map {
					visit(t.Key())
				}
				t = t.Elem()
			}
			if t.Kind() != reflect.Struct {
				return
			}
			name := t.Name()
			if name == "" {
				structYAMLFields(t, visit)
				return
			}
			if _, seen := fieldsByType[name]; seen {
				return
			}
			fieldsByType[name] = nil
			fieldsByType[name] = structYAMLFields(t, visit)
		}
		visit(reflect.TypeOf(Manifest{}))
		visit(reflect.TypeOf(IncludeSpec{}))

		topLevelKeys = map[string]struct{}{}
		for _, field := range fieldsByType["Manifest"] {
			topLevelKeys[field] = struct{}{}
		}
	})
}

// structYAMLFields returns the YAML names of the fields of a struct (with
// inline fields expanded) and visits the field types
func structYAMLFields(t reflect.Type, visit func(reflect.Type)) []string {
	var names []string
	for i := 0; i < t.NumField(); i++ {
		field := t.Field(i)
		if !field.IsExported() {
			continue
		}
		tag := field.Tag.Get("yaml")
		name, options, _ := strings.Cut(tag, ",")
		if name == "-" {
			continue
		}
		visit(field.Type)
		if strings.Contains(","+options+",", ",inline,") {
			inner := field.Type
			for inner.Kind() == reflect.Pointer {
				inner = inner.Elem()
			}
			if inner.Kind() == reflect.Struct {
				names = append(names, structYAMLFields(inner, visit)...)
			}
			continue
		}
		if name == "" {
			name = strings.ToLower(field.Name)
		}
		names = append(names, name)
	}
	return names
}

// manifestTopLevelKeys returns the top-level keys of a manifest
func manifestTopLevelKeys() map[string]struct{} {
	loadTypeFields()
	return topLevelKeys
}

// fieldsOfType returns the YAML field names of a type named in a decode
// error, such as main.SoftwareSpec, the local types of the custom
// unmarshalers or include
func fieldsOfType(name string) []string {
	loadTypeFields()
	name = strings.TrimPrefix(strings.TrimSpace(name), "main.")
	switch {
	case strings.HasPrefix(name, "managedListFields[") || strings.HasPrefix(name, "ManagedList["):
		return []string{"mode", "items"}
	case name == "applicationExtensionFields":
		name = "ApplicationExtensionSpec"
	case name == "include":
		name = "IncludeSpec"
	}
	return fieldsByType[name]
}

// unknownFieldHint suggests the closest valid field of the type (at most 2
// edits, or the same first 4 characters) and lists the valid fields
func unknownFieldHint(field, typeName string) string {
	fields := fieldsOfType(typeName)
	if len(fields) == 0 {
		return ""
	}
	best, bestDistance := "", 3
	for _, candidate := range fields {
		distance := editDistance(field, candidate)
		if distance < bestDistance {
			best, bestDistance = candidate, distance
		}
	}
	if best == "" {
		for _, candidate := range fields {
			if len(field) >= 4 && len(candidate) >= 4 && strings.EqualFold(field[:4], candidate[:4]) {
				best = candidate
				break
			}
		}
	}
	valid := "Valid fields: " + strings.Join(fields, ", ")
	if best == "" {
		return valid
	}
	return fmt.Sprintf("did you mean %q? %s", best, valid)
}
