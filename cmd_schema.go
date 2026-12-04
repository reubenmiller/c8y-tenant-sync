package main

import (
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"strings"

	"github.com/invopop/jsonschema"
	"github.com/spf13/cobra"
)

// SchemaID is the canonical URL of the published schema. Reference it from a
// manifest to get IDE completion and validation:
//
//	# yaml-language-server: $schema=<SchemaID>
const SchemaID = "https://raw.githubusercontent.com/reubenmiller/c8y-tenant-sync/main/tenant.schema.json"

// JSONSchemaExtend makes adminPass and adminPasswordFrom mutually exclusive,
// mirroring the manifest validation
func (ChildTenantSpec) JSONSchemaExtend(schema *jsonschema.Schema) {
	schema.Not = &jsonschema.Schema{Required: []string{"adminPass", "adminPasswordFrom"}}
}

// JSONSchemaExtend requires a userName or an email (the userName defaults to
// the email)
func (UserSpec) JSONSchemaExtend(schema *jsonschema.Schema) {
	schema.AnyOf = []*jsonschema.Schema{
		{Required: []string{"userName"}},
		{Required: []string{"email"}},
	}
}

// JSONSchemaExtend requires either a source or an explicit entry (name and
// version), mirroring the manifest validation
func (SoftwareSpec) JSONSchemaExtend(schema *jsonschema.Schema) {
	schema.OneOf = []*jsonschema.Schema{
		{Required: []string{"source"}, Not: &jsonschema.Schema{Required: []string{"name"}}},
		{Required: []string{"name", "version"}, Not: &jsonschema.Schema{Required: []string{"source"}}},
	}
}

// JSONSchemaExtend requires either a source or an explicit entry (name and
// version), mirroring the manifest validation
func (FirmwareSpec) JSONSchemaExtend(schema *jsonschema.Schema) {
	schema.OneOf = []*jsonschema.Schema{
		{Required: []string{"source"}},
		{Required: []string{"name", "version"}, Not: &jsonschema.Schema{
			AnyOf: []*jsonschema.Schema{{Required: []string{"source"}}, {Required: []string{"versionPattern"}}},
		}},
	}
}

// JSONSchemaExtend requires either a source or an explicit entry (name with
// a url, inline content or neither), mirroring the manifest validation
func (ConfigurationSpec) JSONSchemaExtend(schema *jsonschema.Schema) {
	schema.OneOf = []*jsonschema.Schema{
		{Required: []string{"source"}, Not: &jsonschema.Schema{
			AnyOf: []*jsonschema.Schema{{Required: []string{"url"}}, {Required: []string{"content"}}, {Required: []string{"filename"}}},
		}},
		{Required: []string{"name"}, Not: &jsonschema.Schema{
			AnyOf: []*jsonschema.Schema{{Required: []string{"source"}}, {Required: []string{"url", "content"}}},
		}},
	}
}

// JSONSchemaExtend enforces that exactly one source kind is set, mirroring
// Source.validate. parent is listed too because applications accept it; the
// other sections reject it in Source.Validate (the schema is shared)
func (Source) JSONSchemaExtend(schema *jsonschema.Schema) {
	// Exactly one of the source kinds
	kinds := []string{"path", "url", "github", "http", "cloudsmith", "parent"}
	schema.OneOf = nil
	for _, kind := range kinds {
		var others []*jsonschema.Schema
		for _, other := range kinds {
			if other != kind {
				others = append(others, &jsonschema.Schema{Required: []string{other}})
			}
		}
		schema.OneOf = append(schema.OneOf, &jsonschema.Schema{
			Required: []string{kind},
			Not:      &jsonschema.Schema{AnyOf: others},
		})
	}
}

// JSONSchemaExtend enforces that exactly one of value or valueFrom is set,
// mirroring the Manifest.Validate rules
func (TenantOptionSpec) JSONSchemaExtend(schema *jsonschema.Schema) {
	schema.OneOf = []*jsonschema.Schema{
		{Required: []string{"value"}, Not: &jsonschema.Schema{Required: []string{"valueFrom"}}},
		{Required: []string{"valueFrom"}, Not: &jsonschema.Schema{Required: []string{"value"}}},
	}
}

// JSONSchemaExtend enforces that exactly one lookup reference is set
func (TenantOptionValueFrom) JSONSchemaExtend(schema *jsonschema.Schema) {
	schema.OneOf = exactlyOneOf("application", "device", "env", "generate")
}

// JSONSchemaExtend requires exactly one of env and generate
func (SecretRef) JSONSchemaExtend(schema *jsonschema.Schema) {
	schema.OneOf = exactlyOneOf("env", "generate")
}

// schemaTypeName names the schema definition of a type: generic types such
// as ManagedList[main.AlarmMappingSpec] become ManagedListOfAlarmMappingSpec
// (the default name holds the package path and brackets)
func schemaTypeName(t reflect.Type) string {
	name := t.Name()
	base, args, generic := strings.Cut(name, "[")
	if !generic {
		return name
	}
	var parts []string
	for _, arg := range strings.Split(strings.TrimSuffix(args, "]"), ",") {
		arg = strings.TrimLeft(strings.TrimSpace(arg), "*[]")
		if i := strings.LastIndex(arg, "."); i >= 0 {
			arg = arg[i+1:]
		}
		if arg != "" {
			parts = append(parts, strings.ToUpper(arg[:1])+arg[1:])
		}
	}
	return base + "Of" + strings.Join(parts, "")
}

// exactlyOneOf returns oneOf alternatives which require exactly one of the
// properties
func exactlyOneOf(properties ...string) []*jsonschema.Schema {
	var alternatives []*jsonschema.Schema
	for _, property := range properties {
		var others []*jsonschema.Schema
		for _, other := range properties {
			if other != property {
				others = append(others, &jsonschema.Schema{Required: []string{other}})
			}
		}
		alternatives = append(alternatives, &jsonschema.Schema{
			Required: []string{property},
			Not:      &jsonschema.Schema{AnyOf: others},
		})
	}
	return alternatives
}

// reflectSchema builds the typed JSON schema of the manifest from the Go
// types (ordered properties and definitions)
func reflectSchema() *jsonschema.Schema {
	reflector := &jsonschema.Reflector{
		// Inline the Manifest type at the top level instead of a $ref
		ExpandedStruct: true,
		Namer:          schemaTypeName,
	}

	schema := reflector.Reflect(&Manifest{})
	// Allow the metadata which sops adds to encrypted manifests, so editors
	// accept them (tenant-sync decrypts them before parsing)
	schema.Properties.Set("sops", &jsonschema.Schema{
		Type:        "object",
		Description: "Metadata added by sops to encrypted manifests (tenant-sync decrypts the manifest with the sops CLI before applying it)",
	})
	schema.ID = SchemaID
	schema.Title = "tenant-sync manifest"
	schema.Description = "Declarative description of the desired state of a Cumulocity IoT tenant, applied with the c8y tenant-sync extension"
	return schema
}

// GenerateSchema builds the JSON schema for the manifest from the Go types
func GenerateSchema() ([]byte, error) {
	return marshalSchema(reflectSchema())
}

// marshalSchema renders a schema as indented JSON with a trailing newline
func marshalSchema(schema *jsonschema.Schema) ([]byte, error) {
	out, err := json.MarshalIndent(schema, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(out, '\n'), nil
}

// Output formats of the schema command
const (
	schemaOutputJSON = "json"
	schemaOutputText = "text"
)

// schemaOptions are the flags of the schema command
type schemaOptions struct {
	outputFile   string
	format       string
	section      string
	listSections bool
}

func newSchemaCmd() *cobra.Command {
	opts := schemaOptions{}
	cmd := &cobra.Command{
		Use:   "schema",
		Short: "Generate the JSON schema for the manifest file, or one section of it",
		Long: `Generate the JSON schema for the manifest file.

Reference the schema from a manifest for IDE completion (VS Code YAML extension, JetBrains):

  # yaml-language-server: $schema=` + SchemaID + `

The full schema is large. To read it in small pieces:

  --list-sections          List the top-level manifest keys with type and description
  --section <path>         Print the schema of one section or field (e.g. software,
                           software.source, targets.credentials). Arrays and managed
                           lists are stepped into automatically
  -o text                  With --section: a compact summary of the fields, types and
                           rules, with an example from the annotated example manifest

--section prints a self-contained JSON schema by default (only the definitions
it references), --list-sections prints a table by default.`,
		Example: formatExamples(
			example{"schema", "Print the JSON schema of the manifest"},
			example{"schema --output-file tenant.schema.json", "Write the JSON schema to a file, for IDE completion"},
			example{"schema --list-sections", "List the top-level sections of the manifest"},
			example{"schema --section software -o text", "Show the fields, rules and an example of the software section"},
			example{"schema --section software.source", "Print the JSON schema of the source field of software entries"},
			example{"schema --section targets", "Print the JSON schema of the targets section"},
		),
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runSchema(opts)
		},
	}
	cmd.Flags().StringVar(&opts.outputFile, "output-file", "", "Write the schema to a file instead of stdout")
	cmd.Flags().BoolVar(&opts.listSections, "list-sections", false, "List the top-level manifest sections with type and description")
	cmd.Flags().StringVar(&opts.section, "section", "", "Print the schema of one section or field, e.g. software, software.source or targets.credentials")
	cmd.Flags().StringVarP(&opts.format, "output", "o", "", "Output format: json or text (default: text for --list-sections, json otherwise). text needs --list-sections or --section")
	_ = cmd.RegisterFlagCompletionFunc("output-file", func(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
		return []string{"json"}, cobra.ShellCompDirectiveFilterFileExt
	})
	_ = cmd.RegisterFlagCompletionFunc("output", func(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
		return []string{schemaOutputJSON, schemaOutputText}, cobra.ShellCompDirectiveNoFileComp
	})
	_ = cmd.RegisterFlagCompletionFunc("section", func(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
		return schemaSectionNames(reflectSchema()), cobra.ShellCompDirectiveNoFileComp
	})
	return cmd
}

func runSchema(opts schemaOptions) error {
	format := opts.format
	switch format {
	case "", schemaOutputJSON, schemaOutputText:
	default:
		return fmt.Errorf("invalid output format %q: use %s or %s", format, schemaOutputJSON, schemaOutputText)
	}
	if opts.listSections && opts.section != "" {
		return fmt.Errorf("--list-sections and --section can't be used together")
	}

	var (
		content []byte
		err     error
	)
	switch {
	case opts.listSections:
		if format == "" {
			format = schemaOutputText
		}
		content, err = listSchemaSections(reflectSchema(), format)
	case opts.section != "":
		if format == "" {
			format = schemaOutputJSON
		}
		content, err = schemaSection(reflectSchema(), opts.section, format)
	default:
		if format == schemaOutputText {
			return fmt.Errorf("-o text needs --list-sections or --section")
		}
		content, err = GenerateSchema()
		if err != nil {
			err = fmt.Errorf("failed to generate schema: %w", err)
		}
	}
	if err != nil {
		return err
	}

	if opts.outputFile == "" {
		_, err := os.Stdout.Write(content)
		return err
	}

	if err := os.WriteFile(opts.outputFile, content, 0o644); err != nil {
		return fmt.Errorf("failed to write schema: %w", err)
	}
	fmt.Printf("✓ Wrote schema to %s\n", opts.outputFile)
	return nil
}

// JSONSchema describes an extension of a web application as
// "<name>[@<version or tag>]" or an object
func (ApplicationExtensionSpec) JSONSchema() *jsonschema.Schema {
	props := jsonschema.NewProperties()
	props.Set("name", &jsonschema.Schema{Type: "string", MinLength: ptrUint64(1), Description: "Extension name (or context path)"})
	props.Set("version", &jsonschema.Schema{Type: "string", Description: "Version or tag to install (defaults to latest)", Examples: []any{"latest", "1.2.0"}})
	props.Set("installed", &jsonschema.Schema{Type: "boolean", Description: "Desired state (defaults to true); false removes the extension from the application"})
	return &jsonschema.Schema{
		Description: "UI extension installed into the web application: \"<name>[@<version or tag>]\" or an object",
		OneOf: []*jsonschema.Schema{
			{Type: "string", Pattern: "^[^@]*[^@\\s][^@]*(@[^@\\s]+)?$", Examples: []any{"my-widget-plugin", "my-widget-plugin@1.2.0", "Cloud HTTP proxy"}},
			{Type: "object", Properties: props, Required: []string{"name"}, AdditionalProperties: jsonschema.FalseSchema},
		},
	}
}

func ptrUint64(v uint64) *uint64 { return &v }
