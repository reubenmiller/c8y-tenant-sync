package main

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/invopop/jsonschema"
	"gopkg.in/yaml.v3"
)

// List sync modes of a ManagedList
const (
	// ListModeAdditive (the default) adds and updates the listed items and
	// keeps the items which are not listed
	ListModeAdditive = "additive"
	// ListModeExact makes the list the complete set: items which are not
	// listed are removed
	ListModeExact = "exact"
)

// ListModes are the supported modes of a ManagedList
var ListModes = []string{ListModeAdditive, ListModeExact}

// ManagedList is a list in the manifest which also says how it is synced.
// In the manifest it is either the plain list (synced additively) or an
// object with mode and items:
//
//	permissions: [ROLE_A, ROLE_B]        # additive
//	permissions:
//	  mode: exact                        # the complete set
//	  items: [ROLE_A, ROLE_B]
//
// Every section uses the same two modes, so the plain list never removes
// anything and mode exact removes what is not listed. Each section decides
// what "removed" means and which safety checks apply (see its description).
type ManagedList[T any] struct {
	Mode  string `yaml:"mode" json:"mode,omitempty" jsonschema:"description=additive (default) adds and updates the listed items and keeps the items which are not listed; exact makes the list the complete set: items which are not listed are removed (an empty list removes all of them),enum=additive,enum=exact"`
	Items []T    `yaml:"items" json:"items,omitempty" jsonschema:"description=The items"`
}

// AdditiveList returns a list synced additively
func AdditiveList[T any](items ...T) ManagedList[T] {
	return ManagedList[T]{Items: items}
}

// ExactList returns a list which is the complete set
func ExactList[T any](items ...T) ManagedList[T] {
	return ManagedList[T]{Mode: ListModeExact, Items: items}
}

// Exact reports whether the items which are not listed are removed
func (l ManagedList[T]) Exact() bool {
	return strings.TrimSpace(l.Mode) == ListModeExact
}

// Len is the number of listed items
func (l ManagedList[T]) Len() int {
	return len(l.Items)
}

// IsZero reports whether the list has nothing to sync: no items and not
// exact (an empty exact list removes every item). It also omits the list
// when the manifest is written (json omitzero).
func (l ManagedList[T]) IsZero() bool {
	return len(l.Items) == 0 && !l.Exact()
}

// describeMode is appended to a planned change: what happens to the items
// which are not listed
func (l ManagedList[T]) describeMode(what string) string {
	if !l.Exact() {
		return ""
	}
	return "; mode exact: " + what + " which are not listed are removed"
}

// UnmarshalYAML accepts the plain list (additive) or an object with mode and
// items. Both are decoded strictly (unknown fields are errors), like the rest
// of the manifest.
func (l *ManagedList[T]) UnmarshalYAML(node *yaml.Node) error {
	decode := func(target any) error {
		decoder := yaml.NewDecoder(strings.NewReader(nodeYAML(node)))
		decoder.KnownFields(true)
		if err := decoder.Decode(target); err != nil {
			return fmt.Errorf("line %d: %w", node.Line, err)
		}
		return nil
	}
	switch {
	case node.Kind == yaml.SequenceNode:
		*l = ManagedList[T]{}
		return decode(&l.Items)
	case node.Kind == yaml.MappingNode:
		type managedListFields ManagedList[T]
		var value managedListFields
		if err := decode(&value); err != nil {
			return err
		}
		*l = ManagedList[T](value)
		return nil
	case node.Kind == yaml.ScalarNode && node.Tag == "!!null":
		*l = ManagedList[T]{}
		return nil
	default:
		return fmt.Errorf("line %d: must be a list or an object with mode (additive or exact) and items", node.Line)
	}
}

// MarshalJSON writes the plain list unless the mode is exact, so additive
// manifests (such as exports) keep the short form
func (l ManagedList[T]) MarshalJSON() ([]byte, error) {
	if !l.Exact() {
		return json.Marshal(l.Items)
	}
	type managedListFields ManagedList[T]
	return json.Marshal(managedListFields(l))
}

// UnmarshalJSON accepts the plain list or the object, like UnmarshalYAML
func (l *ManagedList[T]) UnmarshalJSON(data []byte) error {
	trimmed := strings.TrimSpace(string(data))
	switch {
	case trimmed == "null":
		*l = ManagedList[T]{}
		return nil
	case strings.HasPrefix(trimmed, "["):
		*l = ManagedList[T]{}
		return json.Unmarshal(data, &l.Items)
	default:
		type managedListFields ManagedList[T]
		var value managedListFields
		if err := json.Unmarshal(data, &value); err != nil {
			return err
		}
		*l = ManagedList[T](value)
		return nil
	}
}

// JSONSchemaExtend accepts the plain list or the object with mode and items
func (ManagedList[T]) JSONSchemaExtend(schema *jsonschema.Schema) {
	items, _ := schema.Properties.Get("items")
	object := *schema
	object.Description = "The list and how it is synced: mode exact makes it the complete set"
	list := *items
	list.Description = "The list, synced additively (the same as mode additive)"
	*schema = jsonschema.Schema{OneOf: []*jsonschema.Schema{&list, &object}}
}

// mergeManagedList merges a list of two manifests (includes): the items by
// key (the later file wins) and the mode of the later file when it sets one
func mergeManagedList[T any](base, over ManagedList[T], key func(T) string) ManagedList[T] {
	out := ManagedList[T]{Mode: base.Mode}
	if over.Mode != "" {
		out.Mode = over.Mode
	}
	out.Items = mergeByKey(base.Items, over.Items, key)
	return out
}

// validateMode checks the mode; path names the list in the error
func (l ManagedList[T]) validateMode(path string) []string {
	if l.Mode == "" || slices.Contains(ListModes, strings.TrimSpace(l.Mode)) {
		return nil
	}
	return []string{fmt.Sprintf("%s.mode: unknown mode %q: supported values are %s", path, l.Mode, strings.Join(ListModes, ", "))}
}

// itemPath is the path of the items in error messages: path[i] for the plain
// list and path.items[i] for the object
func (l ManagedList[T]) itemPath(path string, i int) string {
	if l.Mode != "" {
		return fmt.Sprintf("%s.items[%d]", path, i)
	}
	return fmt.Sprintf("%s[%d]", path, i)
}
