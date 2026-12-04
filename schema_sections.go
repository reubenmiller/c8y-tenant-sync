package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"text/tabwriter"

	"github.com/invopop/jsonschema"
	"gopkg.in/yaml.v3"
)

// Limits of the text summary of a schema section
const (
	// schemaTextDepth is how deep nested object types are rendered (the
	// item type of the section is depth 1)
	schemaTextDepth = 3
	// schemaExampleMaxLines caps the example taken from tenant.example.yaml
	schemaExampleMaxLines = 80
	// exampleFileName names the annotated example manifest
	exampleFileName = "tenant.example.yaml"
)

// schemaSectionInfo describes a top-level manifest key (schema --list-sections)
type schemaSectionInfo struct {
	Name string `json:"name"`
	// Type is list (arrays and managed lists), object (objects and maps) or
	// the scalar type
	Type string `json:"type"`
	// Item names the type of the list items, the object or the map values
	Item        string `json:"item,omitempty"`
	ManagedList bool   `json:"managedList"`
	// RunSection marks the names accepted by run --only
	RunSection  bool   `json:"runSection"`
	HasExample  bool   `json:"hasExample"`
	Description string `json:"description"`
}

// schemaSectionNames returns the top-level keys of the manifest schema in
// schema order
func schemaSectionNames(root *jsonschema.Schema) []string {
	var names []string
	for pair := root.Properties.Oldest(); pair != nil; pair = pair.Next() {
		names = append(names, pair.Key)
	}
	return names
}

// describeSections lists the top-level keys of the manifest schema
func describeSections(root *jsonschema.Schema) []schemaSectionInfo {
	var sections []schemaSectionInfo
	for pair := root.Properties.Oldest(); pair != nil; pair = pair.Next() {
		info := schemaSectionInfo{
			Name:        pair.Key,
			RunSection:  slices.Contains(SectionOrder, pair.Key),
			HasExample:  len(exampleLines(pair.Key)) > 0,
			Description: firstSentence(pair.Value.Description),
		}
		info.Type, info.Item, info.ManagedList = sectionKind(root.Definitions, pair.Value)
		sections = append(sections, info)
	}
	return sections
}

// sectionKind classifies a top-level property for the section list
func sectionKind(defs jsonschema.Definitions, prop *jsonschema.Schema) (kind, item string, managed bool) {
	s := prop
	if name := refName(prop.Ref); name != "" {
		item = name
		s = defs[name]
		if s == nil {
			return "any", item, false
		}
	}
	if array := managedListArray(s); array != nil {
		return "list", itemName(array.Items), true
	}
	switch {
	case s.Type == "array":
		return "list", itemName(s.Items), false
	case s.Type == "object" || s.Properties != nil:
		if s.Properties == nil && !isEmptySchema(s.AdditionalProperties) {
			item = itemName(s.AdditionalProperties)
		}
		return "object", item, false
	case s.Type != "":
		return s.Type, "", false
	}
	return "any", item, false
}

// itemName names the type of a list item or map value: the definition name
// or the scalar type
func itemName(s *jsonschema.Schema) string {
	if s == nil {
		return ""
	}
	if name := refName(s.Ref); name != "" {
		return name
	}
	return s.Type
}

// listSchemaSections renders the section list as a table or JSON
func listSchemaSections(root *jsonschema.Schema, format string) ([]byte, error) {
	sections := describeSections(root)
	if format == schemaOutputJSON {
		out, err := json.MarshalIndent(sections, "", "  ")
		if err != nil {
			return nil, err
		}
		return append(out, '\n'), nil
	}

	var buf bytes.Buffer
	w := tabwriter.NewWriter(&buf, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "SECTION\tTYPE\tRUN\tDESCRIPTION")
	for _, section := range sections {
		run := ""
		if section.RunSection {
			run = "yes"
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", section.Name, section.Type, run, section.Description)
	}
	if err := w.Flush(); err != nil {
		return nil, err
	}
	fmt.Fprintf(&buf, "\nMore: %s schema --section <name> -o text\n", commandPrefix)
	return buf.Bytes(), nil
}

// firstSentence returns the text up to the first sentence end (a period
// followed by a space, outside parentheses), not counting abbreviations
// such as "e.g."
func firstSentence(text string) string {
	depth := 0
	for i := 0; i < len(text); i++ {
		switch text[i] {
		case '(':
			depth++
		case ')':
			depth--
		}
		if text[i] != '.' || depth > 0 || i+1 < len(text) && text[i+1] != ' ' {
			continue
		}
		before := strings.ToLower(text[:i+1])
		if strings.HasSuffix(before, "e.g.") || strings.HasSuffix(before, "i.e.") {
			continue
		}
		return text[:i]
	}
	return strings.TrimSuffix(text, ".")
}

// schemaSection renders one section or field of the manifest schema as a
// self-contained JSON schema or as a text summary
func schemaSection(root *jsonschema.Schema, path, format string) ([]byte, error) {
	node, pointer, err := resolveSchemaPath(root, path)
	if err != nil {
		return nil, err
	}
	if format == schemaOutputText {
		return []byte(renderSectionText(root.Definitions, path, node)), nil
	}

	section := *node
	section.Version = jsonschema.Version
	section.ID = ""
	section.Comments = fmt.Sprintf("Section %s of %s (%s)", path, SchemaID, pointer)
	section.Title = path
	defs := jsonschema.Definitions{}
	collectDefinitions(root.Definitions, node, defs)
	if len(defs) > 0 {
		section.Definitions = defs
	} else {
		section.Definitions = nil
	}
	return marshalSchema(&section)
}

// resolveSchemaPath finds the schema of a dotted path (software.source):
// the first segment is a top-level key, the others are fields of the items
// (arrays and managed lists are stepped into automatically), object or map
// values. It returns the schema and its JSON pointer in the full schema
func resolveSchemaPath(root *jsonschema.Schema, path string) (*jsonschema.Schema, string, error) {
	segments := strings.Split(path, ".")
	node, ok := root.Properties.Get(segments[0])
	if !ok || segments[0] == "" {
		return nil, "", fmt.Errorf("unknown section %q. Valid sections: %s", segments[0], strings.Join(schemaSectionNames(root), ", "))
	}
	pointer := "#/properties/" + segments[0]

	for i, segment := range segments[1:] {
		parent := strings.Join(segments[:i+1], ".")
		container, containerPointer := schemaContainer(root.Definitions, node, pointer)
		names, lookup := schemaFields(container, containerPointer)
		if len(names) == 0 {
			return nil, "", fmt.Errorf("%s has no fields (it is %s)", parent, newSchemaRenderer(root.Definitions).label(node, parent, 0))
		}
		field, ok := lookup[segment]
		if !ok || segment == "" {
			return nil, "", fmt.Errorf("unknown field %q in %s. Valid fields: %s", segment, parent, strings.Join(names, ", "))
		}
		node, pointer = field.schema, field.pointer
	}
	return node, pointer, nil
}

// schemaField is a property found by schemaFields
type schemaField struct {
	schema  *jsonschema.Schema
	pointer string
}

// schemaContainer steps from a property to the schema which holds the
// fields of its value: through $ref, array items, the array alternative of
// managed lists and map values
func schemaContainer(defs jsonschema.Definitions, s *jsonschema.Schema, pointer string) (*jsonschema.Schema, string) {
	for range 16 {
		switch {
		case s == nil:
			return nil, pointer
		case s.Ref != "":
			name := refName(s.Ref)
			def := defs[name]
			if def == nil {
				return nil, pointer
			}
			s, pointer = def, "#/$defs/"+name
		case s.Items != nil:
			s, pointer = s.Items, pointer+"/items"
		case managedListArray(s) != nil:
			for i, alt := range s.OneOf {
				if alt.Type == "array" {
					s, pointer = alt.Items, fmt.Sprintf("%s/oneOf/%d/items", pointer, i)
					break
				}
			}
		case s.Properties == nil && !isEmptySchema(s.AdditionalProperties):
			s, pointer = s.AdditionalProperties, pointer+"/additionalProperties"
		default:
			return s, pointer
		}
	}
	return s, pointer
}

// schemaFields returns the names (in schema order) and schemas of the
// properties of an object schema, including the properties of its oneOf
// and anyOf alternatives (types which accept a string or an object)
func schemaFields(s *jsonschema.Schema, pointer string) ([]string, map[string]schemaField) {
	var names []string
	lookup := map[string]schemaField{}
	add := func(props *jsonschema.Schema, base string) {
		if props == nil || props.Properties == nil {
			return
		}
		for pair := props.Properties.Oldest(); pair != nil; pair = pair.Next() {
			if _, seen := lookup[pair.Key]; seen {
				continue
			}
			names = append(names, pair.Key)
			lookup[pair.Key] = schemaField{schema: pair.Value, pointer: base + "/properties/" + pair.Key}
		}
	}
	if s == nil {
		return nil, lookup
	}
	add(s, pointer)
	for i, alt := range s.OneOf {
		add(alt, fmt.Sprintf("%s/oneOf/%d", pointer, i))
	}
	for i, alt := range s.AnyOf {
		add(alt, fmt.Sprintf("%s/anyOf/%d", pointer, i))
	}
	return names, lookup
}

// collectDefinitions adds every definition which s references, transitively
func collectDefinitions(defs jsonschema.Definitions, s *jsonschema.Schema, out jsonschema.Definitions) {
	if s == nil {
		return
	}
	if name := refName(s.Ref); name != "" {
		if _, seen := out[name]; !seen {
			if def := defs[name]; def != nil {
				out[name] = def
				collectDefinitions(defs, def, out)
			}
		}
	}
	if s.Properties != nil {
		for pair := s.Properties.Oldest(); pair != nil; pair = pair.Next() {
			collectDefinitions(defs, pair.Value, out)
		}
	}
	for _, child := range []*jsonschema.Schema{s.Items, s.AdditionalProperties, s.Not, s.If, s.Then, s.Else, s.Contains, s.PropertyNames, s.ContentSchema} {
		collectDefinitions(defs, child, out)
	}
	for _, list := range [][]*jsonschema.Schema{s.OneOf, s.AnyOf, s.AllOf, s.PrefixItems} {
		for _, child := range list {
			collectDefinitions(defs, child, out)
		}
	}
	for _, m := range []map[string]*jsonschema.Schema{s.PatternProperties, s.DependentSchemas} {
		for _, child := range m {
			collectDefinitions(defs, child, out)
		}
	}
}

// refName returns the definition name of a local $ref (#/$defs/Name)
func refName(ref string) string {
	return strings.TrimPrefix(ref, "#/$defs/")
}

// isEmptySchema reports whether s constrains nothing worth stepping into:
// nil, true or false
func isEmptySchema(s *jsonschema.Schema) bool {
	return s == nil || s == jsonschema.TrueSchema || s == jsonschema.FalseSchema ||
		s.Ref == "" && s.Type == "" && s.Properties == nil && s.Items == nil && s.OneOf == nil && s.AnyOf == nil && s.AdditionalProperties == nil
}

// managedListArray returns the array alternative of a managed list (a list,
// or {mode, items}), nil for other schemas
func managedListArray(s *jsonschema.Schema) *jsonschema.Schema {
	if s == nil || len(s.OneOf) != 2 {
		return nil
	}
	var array *jsonschema.Schema
	var object bool
	for _, alt := range s.OneOf {
		switch {
		case alt.Type == "array" && alt.Items != nil:
			array = alt
		case alt.Properties != nil:
			_, hasMode := alt.Properties.Get("mode")
			_, hasItems := alt.Properties.Get("items")
			object = hasMode && hasItems
		}
	}
	if !object {
		return nil
	}
	return array
}

// schemaRenderer renders the text summary of a schema section
type schemaRenderer struct {
	defs   jsonschema.Definitions
	queued map[string]bool
	queue  []schemaTypeBlock
}

// schemaTypeBlock is an object type to render, once
type schemaTypeBlock struct {
	name   string
	schema *jsonschema.Schema
	depth  int
}

func newSchemaRenderer(defs jsonschema.Definitions) *schemaRenderer {
	return &schemaRenderer{defs: defs, queued: map[string]bool{}}
}

// enqueue schedules an object type for rendering, unless it is already
// scheduled or too deep
func (r *schemaRenderer) enqueue(name string, s *jsonschema.Schema, depth int) {
	if r.queued[name] || depth > schemaTextDepth {
		return
	}
	r.queued[name] = true
	r.queue = append(r.queue, schemaTypeBlock{name: name, schema: s, depth: depth})
}

// hasObjectForm reports whether s is an object with properties, directly or
// as one of its alternatives
func hasObjectForm(s *jsonschema.Schema) bool {
	if s == nil {
		return false
	}
	if s.Properties != nil {
		return true
	}
	for _, alt := range append(slices.Clone(s.OneOf), s.AnyOf...) {
		if alt.Properties != nil {
			return true
		}
	}
	return false
}

// label renders the type of a schema: string, list of SoftwareSpec, map
// of string, string or ApplicationExtensionSpec. Object types with fields
// are queued for rendering; owner names inline objects
func (r *schemaRenderer) label(s *jsonschema.Schema, owner string, depth int) string {
	if s == nil || s == jsonschema.TrueSchema {
		return "any"
	}
	if name := refName(s.Ref); name != "" {
		def := r.defs[name]
		if def == nil {
			return name
		}
		if array := managedListArray(def); array != nil {
			return "list of " + r.label(array.Items, owner, depth) + ", or {mode: additive|exact, items: [...]}"
		}
		if hasObjectForm(def) {
			r.enqueue(name, def, depth+1)
			if def.Properties == nil {
				// A string or an object, as ApplicationExtensionSpec
				return r.alternatives(def, name, depth)
			}
			return name
		}
		return r.label(def, name, depth)
	}
	if array := managedListArray(s); array != nil {
		return "list of " + r.label(array.Items, owner, depth) + ", or {mode: additive|exact, items: [...]}"
	}
	switch {
	case s.Type == "array":
		return "list of " + r.label(s.Items, owner, depth)
	case s.Properties != nil:
		r.enqueue(owner, s, depth+1)
		return owner
	case s.Type == "object" && !isEmptySchema(s.AdditionalProperties):
		return "map of " + r.label(s.AdditionalProperties, owner, depth)
	case len(s.OneOf) > 0 || len(s.AnyOf) > 0:
		if label := r.alternatives(s, owner, depth); label != "" {
			return label
		}
	}
	if s.Type == "" {
		return "any"
	}
	if len(s.Enum) > 0 {
		values := make([]string, 0, len(s.Enum))
		for _, value := range s.Enum {
			values = append(values, fmt.Sprint(value))
		}
		return s.Type + " (" + strings.Join(values, "|") + ")"
	}
	return s.Type
}

// alternatives renders a oneOf or anyOf of types (string or number). An
// object alternative with fields is named after owner. Alternatives which
// only differ in their constraints are shown once (the most specific one)
func (r *schemaRenderer) alternatives(s *jsonschema.Schema, owner string, depth int) string {
	alts := s.OneOf
	if len(alts) == 0 {
		alts = s.AnyOf
	}
	var labels []string
	byType := map[string]int{}
	for _, alt := range alts {
		if alt.Type == "" && alt.Ref == "" && alt.Properties == nil {
			// A rule (required fields), not a type
			continue
		}
		var label string
		if alt.Properties != nil {
			r.enqueue(owner, s, depth+1)
			label = owner
		} else {
			label = r.label(alt, owner, depth)
		}
		key := alt.Type
		if key == "" || alt.Properties != nil {
			key = label
		}
		if i, ok := byType[key]; ok {
			if len(label) > len(labels[i]) {
				labels[i] = label
			}
			continue
		}
		byType[key] = len(labels)
		labels = append(labels, label)
	}
	return strings.Join(labels, " or ")
}

// objectForm returns the schema which holds the fields of an object type:
// the type itself or its object alternative
func objectForm(s *jsonschema.Schema) *jsonschema.Schema {
	if s.Properties != nil {
		return s
	}
	for _, alt := range append(slices.Clone(s.OneOf), s.AnyOf...) {
		if alt.Properties != nil {
			return alt
		}
	}
	return s
}

// rulesText renders the required-field rules of an object type:
// exactly one of [source] | [name, version] (without source)
func rulesText(s *jsonschema.Schema) []string {
	var rules []string
	if rule := alternativesRule("exactly one of", s.OneOf); rule != "" {
		rules = append(rules, rule)
	}
	if rule := alternativesRule("at least one of", s.AnyOf); rule != "" {
		rules = append(rules, rule)
	}
	if s.Not != nil && len(s.Not.Required) > 0 {
		rules = append(rules, "not together: ["+strings.Join(s.Not.Required, ", ")+"]")
	}
	return rules
}

// alternativesRule renders oneOf or anyOf alternatives which require
// fields. The exclusions of an alternative (not.required, not.anyOf) are
// shown unless every alternative simply excludes the fields of the others
func alternativesRule(kind string, alts []*jsonschema.Schema) string {
	var required [][]string
	var exclusions [][]string
	for _, alt := range alts {
		if len(alt.Required) == 0 || alt.Type != "" || alt.Ref != "" || alt.Properties != nil {
			return ""
		}
		required = append(required, alt.Required)
		var excluded []string
		if alt.Not != nil {
			if len(alt.Not.Required) > 0 {
				excluded = append(excluded, strings.Join(alt.Not.Required, "+"))
			}
			for _, other := range alt.Not.AnyOf {
				excluded = append(excluded, strings.Join(other.Required, "+"))
			}
		}
		exclusions = append(exclusions, excluded)
	}
	if len(required) == 0 {
		return ""
	}

	// Plain "exactly one": each alternative excludes the fields of all the
	// others (or none of them say anything)
	plain := true
	for i := range required {
		var others []string
		for j, fields := range required {
			if j != i {
				for _, field := range fields {
					if !slices.Contains(others, field) {
						others = append(others, field)
					}
				}
			}
		}
		excluded := slices.Clone(exclusions[i])
		slices.Sort(excluded)
		slices.Sort(others)
		if len(exclusions[i]) > 0 && !slices.Equal(excluded, others) {
			plain = false
		}
	}

	parts := make([]string, 0, len(required))
	for i, fields := range required {
		part := "[" + strings.Join(fields, ", ") + "]"
		if !plain && len(exclusions[i]) > 0 {
			part += " (without " + strings.Join(exclusions[i], ", ") + ")"
		}
		parts = append(parts, part)
	}
	return kind + " " + strings.Join(parts, " | ")
}

// renderBlock renders the fields of one object type
func (r *schemaRenderer) renderBlock(buf *bytes.Buffer, block schemaTypeBlock) {
	form := objectForm(block.schema)
	heading := block.name
	if form != block.schema {
		var others []string
		for _, alt := range append(slices.Clone(block.schema.OneOf), block.schema.AnyOf...) {
			if alt != form && (alt.Type != "" || alt.Ref != "") {
				others = append(others, r.label(alt, block.name, block.depth))
			}
		}
		if len(others) > 0 {
			heading += " (object form; or " + strings.Join(others, " or ") + ")"
		}
	}
	fmt.Fprintln(buf, heading)
	rules := rulesText(block.schema)
	if form != block.schema {
		rules = append(rules, rulesText(form)...)
	}
	for _, rule := range rules {
		fmt.Fprintf(buf, "  Rules: %s\n", rule)
	}

	w := tabwriter.NewWriter(buf, 0, 0, 2, ' ', 0)
	for pair := form.Properties.Oldest(); pair != nil; pair = pair.Next() {
		prop := pair.Value
		label := r.label(prop, block.name+"."+pair.Key, block.depth)
		var notes []string
		if slices.Contains(form.Required, pair.Key) {
			notes = append(notes, "required")
		}
		if prop.Default != nil {
			notes = append(notes, fmt.Sprintf("default %v", prop.Default))
		}
		description := prop.Description
		if description == "" && prop.Ref != "" {
			if def := r.defs[refName(prop.Ref)]; def != nil {
				description = def.Description
			}
		}
		if block.depth > 1 {
			description = firstSentence(description)
		}
		fmt.Fprintf(w, "  %s\t%s\t%s\t%s\n", pair.Key, label, strings.Join(notes, ", "), description)
	}
	_ = w.Flush()
}

// renderSectionText renders the text summary of a section or field: its
// type and description, the fields of the object types it uses (to depth
// 3, each once) and an example from tenant.example.yaml
func renderSectionText(defs jsonschema.Definitions, path string, node *jsonschema.Schema) string {
	r := newSchemaRenderer(defs)
	name := path[strings.LastIndex(path, ".")+1:]
	owner := strings.ToUpper(name[:1]) + name[1:]
	label := r.label(node, owner, 0)

	var buf bytes.Buffer
	fmt.Fprintf(&buf, "%s: %s\n", path, label)
	description := node.Description
	if description == "" && node.Ref != "" {
		if def := defs[refName(node.Ref)]; def != nil {
			description = def.Description
		}
	}
	if description != "" {
		fmt.Fprintf(&buf, "  %s\n", description)
	}

	for i := 0; i < len(r.queue); i++ {
		buf.WriteString("\n")
		r.renderBlock(&buf, r.queue[i])
	}

	buf.WriteString("\n")
	if lines := exampleLines(path); len(lines) > 0 {
		fmt.Fprintf(&buf, "Example (%s):\n", exampleFileName)
		for _, line := range lines {
			if line == "" {
				buf.WriteString("\n")
				continue
			}
			fmt.Fprintf(&buf, "  %s\n", line)
		}
	} else {
		fmt.Fprintf(&buf, "Example: none in %s\n", exampleFileName)
	}
	fmt.Fprintf(&buf, "\nMore: %s schema --section %s (JSON schema)\n", commandPrefix, path)
	return buf.String()
}

// exampleCache holds the parsed tenant.example.yaml
var exampleCache struct {
	once  sync.Once
	lines []string
	doc   *yaml.Node
}

// exampleDocument returns the lines and the parsed root mapping of the
// embedded example manifest
func exampleDocument() ([]string, *yaml.Node) {
	exampleCache.once.Do(func() {
		exampleCache.lines = strings.Split(manifestTemplate, "\n")
		var doc yaml.Node
		if err := yaml.Unmarshal([]byte(manifestTemplate), &doc); err == nil && len(doc.Content) > 0 && doc.Content[0].Kind == yaml.MappingNode {
			exampleCache.doc = doc.Content[0]
		}
	})
	return exampleCache.lines, exampleCache.doc
}

// exampleLines returns the example of a section or dotted path from the
// embedded tenant.example.yaml, capped at schemaExampleMaxLines (nil when
// there is none). A top-level key gives the whole section with comments; a
// key which is commented out in the file gives its commented block; a
// dotted path gives the matching values of every list item
func exampleLines(path string) []string {
	segments := strings.Split(path, ".")
	text, source, node := exampleSection(segments[0])
	if text == nil {
		return nil
	}
	lines := text
	if len(segments) > 1 {
		lines = exampleSubPath(source, node, segments[1:])
	}
	return capExampleLines(lines, schemaExampleMaxLines)
}

// capExampleLines keeps the first limit lines and notes how many were left out
func capExampleLines(lines []string, limit int) []string {
	if len(lines) <= limit {
		return lines
	}
	more := len(lines) - limit
	return append(slices.Clone(lines[:limit]),
		fmt.Sprintf("... %d more lines (%s init --full shows the whole file)", more, commandPrefix))
}

// exampleSection returns the lines of a top-level key of the example
// manifest, the source lines which the line numbers of the parsed nodes
// refer to and the value node of the key
func exampleSection(key string) (section, source []string, value *yaml.Node) {
	lines, doc := exampleDocument()
	if doc != nil {
		for i := 0; i+1 < len(doc.Content); i += 2 {
			if doc.Content[i].Value != key {
				continue
			}
			start := doc.Content[i].Line - 1
			end := len(lines)
			if i+2 < len(doc.Content) {
				end = doc.Content[i+2].Line - 1
			}
			section := lines[start:end]
			// The comments above the next key belong to it
			for len(section) > 0 {
				last := section[len(section)-1]
				if strings.TrimSpace(last) != "" && !strings.HasPrefix(last, "#") {
					break
				}
				section = section[:len(section)-1]
			}
			return section, lines, doc.Content[i+1]
		}
	}
	block, value := commentedExample(lines, key)
	return block, block, value
}

// commentedExample returns the commented-out block of a key (a contiguous
// comment block which starts with "# <key>:" at column 0) without the "# "
// prefix, and its parsed value
func commentedExample(lines []string, key string) ([]string, *yaml.Node) {
	prefix := "# " + key + ":"
	for i, line := range lines {
		if !strings.HasPrefix(line, prefix) {
			continue
		}
		rest := strings.TrimSpace(strings.TrimPrefix(line, prefix))
		if rest != "" && !strings.HasPrefix(rest, "#") && !strings.HasPrefix(rest, "[") && !strings.HasPrefix(rest, "{") {
			// Prose which mentions the key, not a commented-out section.
			// Scalar values are not expected for the commented sections
			continue
		}
		var block []string
		for _, next := range lines[i:] {
			if !strings.HasPrefix(next, "#") {
				break
			}
			if next == "#" {
				block = append(block, "")
				continue
			}
			block = append(block, strings.TrimPrefix(strings.TrimPrefix(next, "#"), " "))
		}
		var doc yaml.Node
		var value *yaml.Node
		if err := yaml.Unmarshal([]byte(strings.Join(block, "\n")), &doc); err == nil && len(doc.Content) > 0 {
			if root := doc.Content[0]; root.Kind == yaml.MappingNode && len(root.Content) >= 2 {
				value = root.Content[1]
			}
		}
		return block, value
	}
	return nil, nil
}

// exampleSubPath renders the values of a dotted path below a section of
// the example: every matching field of every list item, deduplicated
func exampleSubPath(lines []string, node *yaml.Node, segments []string) []string {
	if node == nil {
		return nil
	}
	type match struct{ key, value *yaml.Node }
	current := []*yaml.Node{node}
	var matches []match
	for _, segment := range segments {
		matches = nil
		for _, n := range current {
			for _, item := range exampleItems(n) {
				if item.Kind != yaml.MappingNode {
					continue
				}
				for i := 0; i+1 < len(item.Content); i += 2 {
					if item.Content[i].Value == segment {
						matches = append(matches, match{key: item.Content[i], value: item.Content[i+1]})
					}
				}
			}
		}
		current = current[:0]
		for _, m := range matches {
			current = append(current, m.value)
		}
	}

	var out []string
	seen := map[string]bool{}
	for _, m := range matches {
		block := exampleNodeLines(lines, m.key)
		rendered := strings.Join(block, "\n")
		if len(block) == 0 || seen[rendered] {
			continue
		}
		seen[rendered] = true
		if len(out) > 0 {
			out = append(out, "")
		}
		out = append(out, block...)
	}
	return out
}

// exampleNodeLines returns the source lines of a mapping key and its value,
// dedented to the key: from the key line while the lines are blank or
// indented deeper than the key, without trailing blank and comment lines
func exampleNodeLines(lines []string, key *yaml.Node) []string {
	start, column := key.Line-1, key.Column-1
	if start < 0 || start >= len(lines) || column > len(lines[start]) {
		return nil
	}
	block := []string{lines[start][column:]}
	for _, line := range lines[start+1:] {
		trimmed := strings.TrimLeft(line, " ")
		if trimmed != "" && len(line)-len(trimmed) <= column {
			break
		}
		block = append(block, line)
	}
	for len(block) > 1 {
		last := strings.TrimSpace(block[len(block)-1])
		if last != "" && !strings.HasPrefix(last, "#") {
			break
		}
		block = block[:len(block)-1]
	}
	for i := 1; i < len(block); i++ {
		if len(block[i]) >= column {
			block[i] = block[i][column:]
		} else {
			block[i] = ""
		}
	}
	return block
}

// exampleItems steps into lists and managed lists ({mode, items}) of the
// example
func exampleItems(n *yaml.Node) []*yaml.Node {
	switch n.Kind {
	case yaml.SequenceNode:
		return n.Content
	case yaml.MappingNode:
		var mode, items *yaml.Node
		for i := 0; i+1 < len(n.Content); i += 2 {
			switch n.Content[i].Value {
			case "mode":
				mode = n.Content[i+1]
			case "items":
				items = n.Content[i+1]
			}
		}
		if mode != nil && items != nil && items.Kind == yaml.SequenceNode {
			return items.Content
		}
	}
	return []*yaml.Node{n}
}
