package api_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/redhatinsights/ros-ocp-backend/internal/plugin"
	_ "github.com/redhatinsights/ros-ocp-backend/internal/plugins" // register the production term providers
)

// termFamilyByRoute pins which settings family's term table each documented
// operation resolves (#1154). openapi.json advertises `filter[term]` (or a
// top-level `term`) on every surface below; a route can add the parameter and
// ship without wiring anything, and no test noticed. This map makes the family
// a decision a reviewer reads instead of an accident.
//
// The map forces a decision; it does not prove the handler reads the parameter.
// For families with integration tests the window is proven there — node
// (`TestGetNodeHourlyUtilization_TermSetsWindowWidth`), VM
// (`TestGetVMHourlyActivity_*`), container (`TestGetTermSettings_*`), PVC and
// GPU — and the remaining surfaces (HCP, clusters, history) only select a term
// key from the response, so no window is computed.
var termFamilyByRoute = map[string]string{
	// Container recommendations and everything that selects one of their terms.
	"GET /recommendations/openshift":                         "container",
	"GET /recommendations/openshift/container":               "container",
	"GET /recommendations/openshift/{recommendation-id}":     "container",
	"GET /recommendations/openshift/history":                 "container",
	"GET /recommendations/openshift/namespaces":              "container", // namespace derives from the container family (ADR-0346)
	"GET /recommendations/openshift/clusters":                "container",
	"GET /recommendations/openshift/clusters/{cluster}":      "container",
	"GET /recommendations/openshift/hcp":                     "container",
	"GET /recommendations/openshift/hcp/{recommendation-id}": "container",

	// GPU: its own settings family, same default table as the container family.
	"GET /recommendations/openshift/gpu/timeslicing":         "gpu",
	"GET /recommendations/openshift/gpu/timeslicing/history": "gpu",
	"GET /recommendations/openshift/gpu/timeslicing/{node}":  "gpu",

	// VM: 7 / 15 / 30 by default (the rationale for the longer table is on #1152).
	"GET /recommendations/openshift/vm":                    "vm",
	"GET /recommendations/openshift/vms/{vm_name}/history": "vm",
	"GET /recommendations/openshift/vm/hourly-activity":    "vm",

	// Node: the container-family table read through /settings/node/terms.
	"GET /recommendations/openshift/nodes":                             "node",
	"GET /recommendations/openshift/nodes/utilization":                 "node", // deprecated alias
	"GET /recommendations/openshift/nodes/{node}":                      "node",
	"GET /recommendations/openshift/node/{node-id}/hourly-utilization": "node",
	"GET /recommendations/openshift/fleet-heatmap":                     "node",

	// PVC: 7 / 30 / 90 with no decay.
	"GET /recommendations/openshift/pvcs": "pvc",
}

// termSpec is the slice of openapi.json these guards read: each operation's
// parameters, with $refs resolved against components.parameters.
type termSpec struct {
	Paths map[string]map[string]struct {
		Parameters []struct {
			Name string `json:"name"`
			In   string `json:"in"`
			Ref  string `json:"$ref"`
		} `json:"parameters"`
	} `json:"paths"`
	Components struct {
		Parameters map[string]struct {
			Name string `json:"name"`
			In   string `json:"in"`
		} `json:"parameters"`
	} `json:"components"`
}

func loadTermSpec(t *testing.T) termSpec {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "openapi.json"))
	if err != nil {
		t.Fatalf("read openapi.json: %v", err)
	}
	var spec termSpec
	if err := json.Unmarshal(raw, &spec); err != nil {
		t.Fatalf("parse openapi.json: %v", err)
	}
	if len(spec.Paths) == 0 {
		t.Fatal("openapi.json has no paths")
	}
	return spec
}

// documentedTermOperations lists every operation that advertises `filter[term]`
// or a top-level `term`, as "METHOD path". An unresolvable $ref fails the test:
// silently skipping one would hide a documented parameter from the guard.
func documentedTermOperations(t *testing.T, spec termSpec) map[string]bool {
	t.Helper()
	const refPrefix = "#/components/parameters/"
	ops := map[string]bool{}
	for specPath, methods := range spec.Paths {
		for method, op := range methods {
			for _, p := range op.Parameters {
				name, in := p.Name, p.In
				if p.Ref != "" {
					shared, ok := spec.Components.Parameters[strings.TrimPrefix(p.Ref, refPrefix)]
					if !ok {
						t.Fatalf("%s %s documents an unresolvable $ref %q", strings.ToUpper(method), specPath, p.Ref)
					}
					name, in = shared.Name, shared.In
				}
				if in != "" && in != "query" {
					continue
				}
				if name == "term" || name == "filter[term]" {
					ops[strings.ToUpper(method)+" "+specPath] = true
					break
				}
			}
		}
	}
	if len(ops) == 0 {
		t.Fatal("openapi.json advertises no term parameter — the guard would pass vacuously")
	}
	return ops
}

// TestOpenAPI_TermOperationsPinTheirFamily is #1154's second half: every
// documented term operation names the settings family it resolves, and the map
// cannot keep describing a route that is gone.
//
// Mutation: add `filter[term]` to an operation in openapi.json and leave the map
// alone — this names the route. Remove the parameter from a pinned route — the
// second loop names the stale entry.
func TestOpenAPI_TermOperationsPinTheirFamily(t *testing.T) {
	spec := loadTermSpec(t)
	ops := documentedTermOperations(t, spec)

	documented := make([]string, 0, len(ops))
	for route := range ops {
		documented = append(documented, route)
	}
	sort.Strings(documented)
	for _, route := range documented {
		if _, ok := termFamilyByRoute[route]; !ok {
			t.Errorf("%s documents filter[term]/term but has no entry in termFamilyByRoute — decide which settings family it reads (#1154)", route)
		}
	}

	pinned := make([]string, 0, len(termFamilyByRoute))
	for route := range termFamilyByRoute {
		pinned = append(pinned, route)
	}
	sort.Strings(pinned)
	for _, route := range pinned {
		if !ops[route] {
			t.Errorf("termFamilyByRoute pins %s, which no longer documents filter[term]/term — drop the entry so the map does not describe a route that is gone", route)
		}
	}
}

// TestOpenAPI_TermFamiliesAreTermProviders keeps the pinned families honest: a
// name that is not a registered TermProvider has no term table to read, so the
// map would describe settings the service does not expose.
func TestOpenAPI_TermFamiliesAreTermProviders(t *testing.T) {
	all := plugin.All()
	if len(all) == 0 {
		t.Fatal("no plugins registered — the blank import of internal/plugins is missing, so this guard would pass vacuously")
	}
	families := map[string]bool{}
	for _, p := range all {
		if _, ok := p.(plugin.TermProvider); ok {
			families[p.Name()] = true
		}
	}
	known := make([]string, 0, len(families))
	for name := range families {
		known = append(known, name)
	}
	sort.Strings(known)
	if len(known) == 0 {
		t.Fatal("no plugin implements TermProvider — the guard has nothing to check")
	}

	routes := make([]string, 0, len(termFamilyByRoute))
	for route := range termFamilyByRoute {
		routes = append(routes, route)
	}
	sort.Strings(routes)
	for _, route := range routes {
		family := termFamilyByRoute[route]
		if !families[family] {
			t.Errorf("%s pins family %q, which no plugin serves (TermProviders: %s)", route, family, strings.Join(known, ", "))
		}
	}
}
