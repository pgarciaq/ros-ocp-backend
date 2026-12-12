package api_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/redhatinsights/ros-ocp-backend/internal/api/queryvocab"
	"github.com/redhatinsights/ros-ocp-backend/internal/plugin"
	_ "github.com/redhatinsights/ros-ocp-backend/internal/plugins" // register the production term providers
)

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

// termFamilyPins maps each route that documents filter[term] to the settings
// family it resolves, read from the route vocabulary (#1193).
//
// The pins live in queryvocab.Rule.TermFamily rather than in a map in this
// file: one table then serves both this document-side check (the route still
// advertises a term) and the handler-side join in openapi_query_join_test.go
// (the handler really loads that family). A map here could not be read by the
// package that holds the AST derivation.
func termFamilyPins(t *testing.T) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, key := range queryvocab.Keys() {
		method, path, ok := strings.Cut(key, " ")
		if !ok {
			continue
		}
		rule, found := queryvocab.Lookup(method, path)
		// A rule is accounted for when it names a source: "handler" and
		// "response" pin a family, "none" records that the documented
		// filter[term] is inert (#1199). A rule with both fields empty is a
		// route that documents no term, which is not this guard's business.
		if !found || rule.TermFamilySource == "" {
			continue
		}
		path = strings.TrimPrefix(path, "/api/cost-management/v1")
		out[method+" "+termRouteShape(path)] = rule.TermFamily
	}
	return out
}

// termRouteShape collapses a path parameter to "{}" so a router pattern
// (`/node/:id/...`) and the documented path (`/node/{node-id}/...`) compare
// equal. The parameter names differ on purpose: Echo's pattern and the
// document's descriptor are allowed to name the same segment differently.
func termRouteShape(path string) string {
	segments := strings.Split(path, "/")
	for i, seg := range segments {
		if strings.HasPrefix(seg, ":") || (strings.HasPrefix(seg, "{") && strings.HasSuffix(seg, "}")) {
			segments[i] = "{}"
		}
	}
	return strings.Join(segments, "/")
}

// TestOpenAPI_TermOperationsPinTheirFamily is #1154's second half: every
// documented term operation names the settings family it resolves, and the
// vocabulary cannot keep describing a route that is gone.
//
// Mutation: add `filter[term]` to an operation in openapi.json and leave the pin
// alone — this names the route. Remove the parameter from a pinned route — the
// second loop names the stale entry.
func TestOpenAPI_TermOperationsPinTheirFamily(t *testing.T) {
	spec := loadTermSpec(t)
	ops := documentedTermOperations(t, spec)
	pins := termFamilyPins(t)

	// Compare on shapes: the document names a path parameter {node-id} where
	// the router names it :id.
	opShapes := make(map[string]bool, len(ops))
	for route := range ops {
		method, path, ok := strings.Cut(route, " ")
		if !ok {
			continue
		}
		opShapes[method+" "+termRouteShape(path)] = true
	}

	documented := make([]string, 0, len(opShapes))
	for route := range opShapes {
		documented = append(documented, route)
	}
	sort.Strings(documented)
	for _, route := range documented {
		if _, ok := pins[route]; !ok {
			t.Errorf("%s documents filter[term]/term but has no entry in queryvocab.Rule.TermFamily — decide which settings family it reads (#1154)", route)
		}
	}

	pinned := make([]string, 0, len(pins))
	for route := range pins {
		pinned = append(pinned, route)
	}
	sort.Strings(pinned)
	for _, route := range pinned {
		if !opShapes[route] {
			t.Errorf("queryvocab pins a term family for %s, which no longer documents filter[term]/term — drop the pin so the table does not describe a route that is gone", route)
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

	pins := termFamilyPins(t)
	routes := make([]string, 0, len(pins))
	for route := range pins {
		routes = append(routes, route)
	}
	sort.Strings(routes)
	for _, route := range routes {
		family := pins[route]
		if family == "" {
			// source "none": the route documents a term it does not resolve, so
			// naming a family would invent one (#1199).
			continue
		}
		if !families[family] {
			t.Errorf("%s pins family %q, which no plugin serves (TermProviders: %s)", route, family, strings.Join(known, ", "))
		}
	}
}
