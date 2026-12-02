package main

import (
	"archive/zip"
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"

	"github.com/invopop/jsonschema"
	"gopkg.in/yaml.v3"
)

// MicroserviceManifestSpec overrides fields of the cumulocity.json shipped in
// a microservice zip. The overrides are written into a copy of the zip before
// it is uploaded, so each environment can set its own size, scaling and roles
// without a new build.
type MicroserviceManifestSpec struct {
	Description         string             `yaml:"description" json:"description,omitempty" jsonschema:"description=Description of the microservice,minLength=1"`
	Resources           *ManifestResources `yaml:"resources" json:"resources,omitempty" jsonschema:"description=Resource limits; each value set replaces the one of the shipped manifest"`
	RequestedResources  *ManifestResources `yaml:"requestedResources" json:"requestedResources,omitempty" jsonschema:"description=Requested resources; each value set replaces the one of the shipped manifest. A request may not be above its limit"`
	Replicas            *int               `yaml:"replicas" json:"replicas,omitempty" jsonschema:"description=Number of instances,minimum=1"`
	Scale               string             `yaml:"scale" json:"scale,omitempty" jsonschema:"description=Scaling policy,enum=NONE,enum=AUTO"`
	AppendRequiredRoles []string           `yaml:"appendRequiredRoles" json:"appendRequiredRoles,omitempty" jsonschema:"description=Roles added to the requiredRoles of the shipped manifest (roles are only added, never removed),example=ROLE_SMS_ADMIN"`
	LivenessProbe       *ProbeTimings      `yaml:"livenessProbe" json:"livenessProbe,omitempty" jsonschema:"description=Timings merged into the livenessProbe of the shipped manifest; its check (httpGet, exec or tcpSocket) stays as shipped"`
	ReadinessProbe      *ProbeTimings      `yaml:"readinessProbe" json:"readinessProbe,omitempty" jsonschema:"description=Timings merged into the readinessProbe of the shipped manifest; its check (httpGet, exec or tcpSocket) stays as shipped"`
}

// ManifestResources are the cpu and memory of resources or
// requestedResources, as Kubernetes quantities
type ManifestResources struct {
	CPU    Quantity `yaml:"cpu" json:"cpu,omitempty"`
	Memory Quantity `yaml:"memory" json:"memory,omitempty"`
}

// ProbeTimings are the timing values of a liveness or readiness probe
type ProbeTimings struct {
	InitialDelaySeconds *int64 `yaml:"initialDelaySeconds" json:"initialDelaySeconds,omitempty" jsonschema:"minimum=0,maximum=2147483647"`
	PeriodSeconds       *int64 `yaml:"periodSeconds" json:"periodSeconds,omitempty" jsonschema:"minimum=1,maximum=2147483647"`
	TimeoutSeconds      *int64 `yaml:"timeoutSeconds" json:"timeoutSeconds,omitempty" jsonschema:"minimum=1,maximum=2147483647"`
	FailureThreshold    *int64 `yaml:"failureThreshold" json:"failureThreshold,omitempty" jsonschema:"minimum=1,maximum=2147483647"`
	SuccessThreshold    *int64 `yaml:"successThreshold" json:"successThreshold,omitempty" jsonschema:"description=Readiness probe only (Kubernetes requires 1 for a liveness probe),minimum=1,maximum=2147483647"`
}

// Quantity is a Kubernetes quantity such as 500m, 2 or 4Gi. It is kept as
// written, and may be given as a string or a number.
type Quantity string

// UnmarshalYAML accepts a string or a number and keeps the text as written
func (q *Quantity) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind != yaml.ScalarNode {
		return fmt.Errorf("line %d: a quantity must be a string or a number, such as 500m or 2Gi", node.Line)
	}
	*q = Quantity(strings.TrimSpace(node.Value))
	return nil
}

// JSONSchema accepts a quantity as a string or a number above zero
func (Quantity) JSONSchema() *jsonschema.Schema {
	return &jsonschema.Schema{
		Description: "Kubernetes quantity above zero, such as 500m, 2 or 4Gi",
		AnyOf: []*jsonschema.Schema{
			{Type: "string", Pattern: "^" + quantityPattern + "$"},
			{Type: "number", ExclusiveMinimum: json.Number("0")},
		},
	}
}

// quantityPattern is the unsigned Kubernetes quantity grammar: a number with
// a binary or decimal SI suffix, or a decimal exponent of at most two digits
const quantityPattern = `([0-9]+(\.[0-9]*)?|\.[0-9]+)([eE][+-]?[0-9]{1,2}|[KMGTPE]i|[mkMGTPE])?`

var (
	quantityRegexp = regexp.MustCompile(`^([0-9]+(?:\.[0-9]*)?|\.[0-9]+)(?:[eE]([+-]?[0-9]{1,2})|([KMGTPE]i|[mkMGTPE]))?$`)
	roleRegexp     = regexp.MustCompile(`^ROLE_[A-Z0-9_]+$`)
)

var quantitySuffixes = map[string]*big.Rat{
	"m":  big.NewRat(1, 1000),
	"k":  big.NewRat(1e3, 1),
	"M":  big.NewRat(1e6, 1),
	"G":  big.NewRat(1e9, 1),
	"T":  big.NewRat(1e12, 1),
	"P":  big.NewRat(1e15, 1),
	"E":  big.NewRat(1e18, 1),
	"Ki": new(big.Rat).SetInt(new(big.Int).Lsh(big.NewInt(1), 10)),
	"Mi": new(big.Rat).SetInt(new(big.Int).Lsh(big.NewInt(1), 20)),
	"Gi": new(big.Rat).SetInt(new(big.Int).Lsh(big.NewInt(1), 30)),
	"Ti": new(big.Rat).SetInt(new(big.Int).Lsh(big.NewInt(1), 40)),
	"Pi": new(big.Rat).SetInt(new(big.Int).Lsh(big.NewInt(1), 50)),
	"Ei": new(big.Rat).SetInt(new(big.Int).Lsh(big.NewInt(1), 60)),
}

// quantityValue returns the amount a Kubernetes quantity stands for, or nil
// when the text is not a quantity
func quantityValue(text string) *big.Rat {
	match := quantityRegexp.FindStringSubmatch(text)
	if match == nil {
		return nil
	}
	value, ok := new(big.Rat).SetString(match[1])
	if !ok {
		return nil
	}
	if match[2] != "" {
		var exponent int
		_, _ = fmt.Sscan(match[2], &exponent)
		scale := new(big.Rat).SetInt(new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(abs(exponent))), nil))
		if exponent < 0 {
			scale.Inv(scale)
		}
		value.Mul(value, scale)
	}
	if suffix, ok := quantitySuffixes[match[3]]; ok {
		value.Mul(value, suffix)
	}
	return value
}

func abs(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

// manifestCompared are the fields of a stored microservice manifest which
// the overrides decide, and which are compared with the shipped manifest plus
// the overrides
var manifestCompared = []string{"description", "resources", "requestedResources", "requiredRoles", "scale", "replicas", "livenessProbe", "readinessProbe"}

// probeChecks are the checks a manifest probe takes
var probeChecks = []string{"httpGet", "exec", "tcpSocket"}

// Validate checks the overrides; the errors name the field below manifest
func (m *MicroserviceManifestSpec) Validate() []string {
	var errs []string
	for _, section := range []struct {
		name  string
		value *ManifestResources
	}{{"resources", m.Resources}, {"requestedResources", m.RequestedResources}} {
		if section.value == nil {
			continue
		}
		for _, field := range []struct {
			name  string
			value Quantity
		}{{"cpu", section.value.CPU}, {"memory", section.value.Memory}} {
			if field.value == "" {
				continue
			}
			amount := quantityValue(string(field.value))
			switch {
			case amount == nil:
				errs = append(errs, fmt.Sprintf("manifest.%s.%s: %q is not a quantity such as 500m or 2Gi", section.name, field.name, field.value))
			case amount.Sign() <= 0:
				errs = append(errs, fmt.Sprintf("manifest.%s.%s: must be greater than zero", section.name, field.name))
			}
		}
	}
	if m.Resources != nil && m.RequestedResources != nil {
		for _, field := range []struct {
			name           string
			request, limit Quantity
		}{{"cpu", m.RequestedResources.CPU, m.Resources.CPU}, {"memory", m.RequestedResources.Memory, m.Resources.Memory}} {
			if err := checkRequestWithinLimit(field.name, string(field.request), string(field.limit)); err != nil {
				errs = append(errs, "manifest."+err.Error())
			}
		}
	}
	if m.Replicas != nil && *m.Replicas < 1 {
		errs = append(errs, fmt.Sprintf("manifest.replicas: must be 1 or more, got %d", *m.Replicas))
	}
	if m.Scale != "" && m.Scale != "NONE" && m.Scale != "AUTO" {
		errs = append(errs, fmt.Sprintf("manifest.scale: must be NONE or AUTO, got %q", m.Scale))
	}
	for i, role := range m.AppendRequiredRoles {
		if !roleRegexp.MatchString(role) {
			errs = append(errs, fmt.Sprintf("manifest.appendRequiredRoles[%d]: %q is not a role name such as ROLE_SMS_ADMIN", i, role))
		}
	}
	errs = append(errs, m.LivenessProbe.validate("livenessProbe", false)...)
	errs = append(errs, m.ReadinessProbe.validate("readinessProbe", true)...)
	return errs
}

func (p *ProbeTimings) validate(name string, readiness bool) []string {
	if p == nil {
		return nil
	}
	var errs []string
	fields := p.fields()
	if len(fields) == 0 {
		errs = append(errs, fmt.Sprintf("manifest.%s: set at least one of initialDelaySeconds, periodSeconds, timeoutSeconds, failureThreshold or successThreshold", name))
	}
	for _, field := range fields {
		minimum := int64(1)
		if field.name == "initialDelaySeconds" {
			minimum = 0
		}
		if field.value < minimum || field.value > 2147483647 {
			errs = append(errs, fmt.Sprintf("manifest.%s.%s: must be between %d and 2147483647, got %d", name, field.name, minimum, field.value))
		}
	}
	if !readiness && p.SuccessThreshold != nil {
		errs = append(errs, fmt.Sprintf("manifest.%s.successThreshold: only a readinessProbe takes a successThreshold", name))
	}
	return errs
}

type probeField struct {
	name  string
	value int64
}

// fields returns the timing values which are set
func (p *ProbeTimings) fields() []probeField {
	var out []probeField
	for _, field := range []struct {
		name  string
		value *int64
	}{
		{"initialDelaySeconds", p.InitialDelaySeconds},
		{"periodSeconds", p.PeriodSeconds},
		{"timeoutSeconds", p.TimeoutSeconds},
		{"failureThreshold", p.FailureThreshold},
		{"successThreshold", p.SuccessThreshold},
	} {
		if field.value != nil {
			out = append(out, probeField{field.name, *field.value})
		}
	}
	return out
}

// checkRequestWithinLimit fails when a request is above its limit, which
// would keep the pod from starting
func checkRequestWithinLimit(field, request, limit string) error {
	requestValue, limitValue := quantityValue(request), quantityValue(limit)
	if requestValue != nil && limitValue != nil && limitValue.Sign() > 0 && requestValue.Cmp(limitValue) > 0 {
		return fmt.Errorf("requestedResources.%s (%s) is above resources.%s (%s)", field, request, field, limit)
	}
	return nil
}

// applyManifestOverrides returns a copy of the shipped manifest with the
// overrides applied
func applyManifestOverrides(shipped map[string]any, overrides *MicroserviceManifestSpec) (map[string]any, error) {
	out, err := cloneJSON(shipped)
	if err != nil {
		return nil, err
	}
	if overrides == nil {
		return out, nil
	}
	if overrides.Description != "" {
		out["description"] = overrides.Description
	}
	for _, section := range []struct {
		name  string
		value *ManifestResources
	}{{"resources", overrides.Resources}, {"requestedResources", overrides.RequestedResources}} {
		if section.value == nil || (section.value.CPU == "" && section.value.Memory == "") {
			continue
		}
		values, err := manifestObject(out, section.name)
		if err != nil {
			return nil, err
		}
		if section.value.CPU != "" {
			values["cpu"] = string(section.value.CPU)
		}
		if section.value.Memory != "" {
			values["memory"] = string(section.value.Memory)
		}
		out[section.name] = values
	}
	if overrides.Replicas != nil {
		out["replicas"] = *overrides.Replicas
	}
	if overrides.Scale != "" {
		out["scale"] = overrides.Scale
	}
	if len(overrides.AppendRequiredRoles) > 0 {
		var roles []any
		if existing, ok := out["requiredRoles"]; ok && existing != nil {
			list, ok := existing.([]any)
			if !ok {
				return nil, fmt.Errorf("the shipped manifest's requiredRoles is not a list")
			}
			roles = list
		}
		for _, role := range overrides.AppendRequiredRoles {
			if !slices.Contains(roles, any(role)) {
				roles = append(roles, role)
			}
		}
		out["requiredRoles"] = roles
	}
	for _, probe := range []struct {
		name  string
		value *ProbeTimings
	}{{"livenessProbe", overrides.LivenessProbe}, {"readinessProbe", overrides.ReadinessProbe}} {
		if probe.value == nil {
			continue
		}
		existing, ok := out[probe.name].(map[string]any)
		if !ok {
			return nil, fmt.Errorf("manifest.%s can only change a probe the shipped manifest defines, and it defines none", probe.name)
		}
		checks := 0
		for _, check := range probeChecks {
			if _, ok := existing[check]; ok {
				checks++
			}
		}
		if checks != 1 {
			return nil, fmt.Errorf("the shipped manifest's %s must have exactly one check (httpGet, exec or tcpSocket) to keep", probe.name)
		}
		for _, field := range probe.value.fields() {
			existing[field.name] = field.value
		}
	}

	// Lowering only a limit can put it below the shipped request
	requests, _ := out["requestedResources"].(map[string]any)
	limits, _ := out["resources"].(map[string]any)
	for _, field := range []string{"cpu", "memory"} {
		request, _ := requests[field].(string)
		limit, _ := limits[field].(string)
		if err := checkRequestWithinLimit(field, request, limit); err != nil {
			return nil, fmt.Errorf("the manifest with the overrides is invalid: %w", err)
		}
	}
	return cloneJSON(out)
}

// manifestObject returns the object field of the manifest (a new one when
// the manifest has none)
func manifestObject(manifest map[string]any, field string) (map[string]any, error) {
	value, ok := manifest[field]
	if !ok || value == nil {
		return map[string]any{}, nil
	}
	object, ok := value.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("the shipped manifest's %s is not an object", field)
	}
	return object, nil
}

// cloneJSON copies a JSON object, so that numbers have the same types as in
// a manifest read from JSON
func cloneJSON(value map[string]any) (map[string]any, error) {
	raw, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	out := map[string]any{}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// manifestDrift returns the fields the overrides decide which differ between
// the stored manifest and the desired one (the shipped manifest plus the
// overrides). requiredRoles are compared as a set, since the platform need
// not keep their order.
func manifestDrift(stored, desired map[string]any) []string {
	var drift []string
	for _, field := range manifestCompared {
		a, b := stored[field], desired[field]
		if field == "requiredRoles" {
			a, b = roleSet(a), roleSet(b)
		}
		if !reflect.DeepEqual(a, b) {
			drift = append(drift, field)
		}
	}
	return drift
}

// roleSet returns the roles sorted and without duplicates (nil for none)
func roleSet(value any) any {
	list, ok := value.([]any)
	if !ok {
		return value
	}
	var roles []string
	for _, role := range list {
		text, ok := role.(string)
		if !ok {
			return value
		}
		roles = append(roles, text)
	}
	slices.Sort(roles)
	roles = slices.Compact(roles)
	if len(roles) == 0 {
		return nil
	}
	return roles
}

// microserviceManifestFile is the manifest in a microservice zip
const microserviceManifestFile = "cumulocity.json"

// readZipManifest reads the cumulocity.json of a microservice zip
func readZipManifest(path string) (map[string]any, error) {
	reader, err := zip.OpenReader(path)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", filepath.Base(path), err)
	}
	defer reader.Close()

	var found *zip.File
	for _, file := range reader.File {
		if file.Name != microserviceManifestFile {
			continue
		}
		if found != nil {
			return nil, fmt.Errorf("%s has more than one %s", filepath.Base(path), microserviceManifestFile)
		}
		found = file
	}
	if found == nil {
		return nil, fmt.Errorf("%s has no %s", filepath.Base(path), microserviceManifestFile)
	}
	content, err := found.Open()
	if err != nil {
		return nil, fmt.Errorf("read %s from %s: %w", microserviceManifestFile, filepath.Base(path), err)
	}
	defer content.Close()
	manifest := map[string]any{}
	if err := json.NewDecoder(content).Decode(&manifest); err != nil {
		return nil, fmt.Errorf("read %s from %s: %w", microserviceManifestFile, filepath.Base(path), err)
	}
	return manifest, nil
}

// writePatchedZip writes a copy of the zip at src to dst with its
// cumulocity.json replaced by the manifest. The other entries keep their
// compressed bytes, so a large image is not compressed again.
func writePatchedZip(src, dst string, manifest map[string]any) (err error) {
	reader, err := zip.OpenReader(src)
	if err != nil {
		return err
	}
	defer reader.Close()

	content, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return err
	}

	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := out.Close(); err == nil {
			err = closeErr
		}
	}()
	writer := zip.NewWriter(out)
	for _, file := range reader.File {
		if file.Name != microserviceManifestFile {
			if err := writer.Copy(file); err != nil {
				return err
			}
			continue
		}
		header := file.FileHeader
		header.Method = zip.Deflate
		entry, err := writer.CreateHeader(&header)
		if err != nil {
			return err
		}
		if _, err := io.Copy(entry, strings.NewReader(string(content))); err != nil {
			return err
		}
	}
	return writer.Close()
}

// mergeMicroservice combines two entries of the same microservice from
// different files field by field: the fields over sets replace those of
// base, and the manifest overrides are merged per value
func mergeMicroservice(base, over MicroserviceSpec) MicroserviceSpec {
	out := base
	if over.Subscribed != nil {
		out.Subscribed = over.Subscribed
	}
	if over.Key != "" {
		out.Key = over.Key
	}
	if over.ContextPath != "" {
		out.ContextPath = over.ContextPath
	}
	if over.Source != nil {
		out.Source = over.Source
	}
	if over.KeepBinaries != 0 {
		out.KeepBinaries = over.KeepBinaries
	}
	out.Wait = mergeMicroserviceWait(base.Wait, over.Wait)
	out.Manifest = mergeMicroserviceManifest(base.Manifest, over.Manifest)
	return out
}

// mergeMicroserviceWait merges the wait settings: the values over sets
// replace those of base
func mergeMicroserviceWait(base, over *MicroserviceWaitSpec) *MicroserviceWaitSpec {
	if base == nil || over == nil {
		return cmp.Or(over, base)
	}
	out := *base
	out.Mode = cmp.Or(over.Mode, base.Mode)
	out.Timeout = cmp.Or(over.Timeout, base.Timeout)
	out.OnFailure = cmp.Or(over.OnFailure, base.OnFailure)
	return &out
}

// mergeMicroserviceManifest merges manifest overrides: the values over sets
// replace those of base, and the roles of both are added
func mergeMicroserviceManifest(base, over *MicroserviceManifestSpec) *MicroserviceManifestSpec {
	if base == nil {
		return over
	}
	if over == nil {
		return base
	}
	out := *base
	if over.Description != "" {
		out.Description = over.Description
	}
	out.Resources = mergeResources(base.Resources, over.Resources)
	out.RequestedResources = mergeResources(base.RequestedResources, over.RequestedResources)
	if over.Replicas != nil {
		out.Replicas = over.Replicas
	}
	if over.Scale != "" {
		out.Scale = over.Scale
	}
	out.AppendRequiredRoles = slices.Clone(base.AppendRequiredRoles)
	for _, role := range over.AppendRequiredRoles {
		if !slices.Contains(out.AppendRequiredRoles, role) {
			out.AppendRequiredRoles = append(out.AppendRequiredRoles, role)
		}
	}
	out.LivenessProbe = mergeProbe(base.LivenessProbe, over.LivenessProbe)
	out.ReadinessProbe = mergeProbe(base.ReadinessProbe, over.ReadinessProbe)
	return &out
}

func mergeResources(base, over *ManifestResources) *ManifestResources {
	if base == nil {
		return over
	}
	if over == nil {
		return base
	}
	out := *base
	if over.CPU != "" {
		out.CPU = over.CPU
	}
	if over.Memory != "" {
		out.Memory = over.Memory
	}
	return &out
}

func mergeProbe(base, over *ProbeTimings) *ProbeTimings {
	if base == nil {
		return over
	}
	if over == nil {
		return base
	}
	out := *base
	for _, pair := range []struct{ dst, src **int64 }{
		{&out.InitialDelaySeconds, &over.InitialDelaySeconds},
		{&out.PeriodSeconds, &over.PeriodSeconds},
		{&out.TimeoutSeconds, &over.TimeoutSeconds},
		{&out.FailureThreshold, &over.FailureThreshold},
		{&out.SuccessThreshold, &over.SuccessThreshold},
	} {
		if *pair.src != nil {
			*pair.dst = *pair.src
		}
	}
	return &out
}
