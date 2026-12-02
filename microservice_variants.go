package main

import (
	"encoding/json"
	"fmt"
	"strings"
)

// validateMicroserviceContextPaths rejects subscribed microservices which
// would share a context path. Variants of one microservice (entries with the
// same source) share the context path of the shipped manifest unless they set
// their own contextPath, so at most one subscribed variant may leave it out.
// Explicit context paths must differ from each other too.
func validateMicroserviceContextPaths(microservices []MicroserviceSpec) []string {
	var errs []string
	var order []string
	variants := map[string][]string{}
	contextPaths := map[string]string{}
	for _, ms := range microservices {
		if !ms.IsSubscribed() {
			continue
		}
		if ms.ContextPath != "" {
			if other, ok := contextPaths[ms.ContextPath]; ok {
				errs = append(errs, fmt.Sprintf("microservices %q and %q: both use contextPath %q (subscribed microservices need their own context path)", other, ms.Name, ms.ContextPath))
			} else {
				contextPaths[ms.ContextPath] = ms.Name
			}
			continue
		}
		if ms.Source == nil {
			continue
		}
		key := variantKey(*ms.Source)
		if _, ok := variants[key]; !ok {
			order = append(order, key)
		}
		variants[key] = append(variants[key], ms.Name)
	}
	for _, key := range order {
		names := variants[key]
		if len(names) < 2 {
			continue
		}
		errs = append(errs, fmt.Sprintf("microservices %s: variants of the same source share the context path of the shipped manifest; set a different contextPath on all but one of them", quoteNames(names)))
	}
	return errs
}

// variantKey identifies the source of a microservice: entries with the same
// key are variants of one microservice
func variantKey(source Source) string {
	source.Optional = false
	data, _ := json.Marshal(source)
	return string(data)
}

// quoteNames returns the names quoted and joined with commas
func quoteNames(names []string) string {
	quoted := make([]string, len(names))
	for i, name := range names {
		quoted[i] = fmt.Sprintf("%q", name)
	}
	return strings.Join(quoted, ", ")
}
