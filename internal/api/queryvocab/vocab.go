// Package queryvocab is the checked-in route -> query vocabulary for the
// versioned recommendation API.
//
// The gate (internal/api/middleware.QueryKeyGate) rejects a bracket query key a
// matched route does not list here, with a 400 naming the offending keys and the
// set the route accepts (#961). This package is the written-down contract that
// makes such a key observable.
//
// The table is authored, not derived. Handlers read keys four ways (filter
// mappers, bespoke parsers, shared helpers, and direct c.QueryParam /
// FirstFilter calls), so no single derivation rule covers the surface. It was
// produced from a per-handler AST inventory of the key literals reaching those
// read helpers and then reviewed. Two properties matter:
//
//   - Completeness in the accept direction: a key the code reads must not be
//     missing, or enforcement would reject a working request. The inventory
//     over-approximates by construction (a helper shared by two handlers
//     contributes its keys to both), which is the safe direction. The source
//     test in internal/api derives the reads from the handler call graph and
//     fails when a row omits a key, so this direction is checked, not asserted.
//   - Exactness in the reject direction is NOT proven. An entry may list a key
//     the handler ignores. That is deliberate: it keeps clients working, and
//     the docs say so rather than promising per-key semantics.
//
// Lookup misses fail open at request time: a route with no entry is not
// checked. The coverage test is what keeps the table in step with the router.
//
// Each row also declares its Grain — the RBAC dimension the route's data is
// bounded by (#1162 §5). That is a second, independent contract: not "what may
// a client send" but "which grant narrows what comes back". It is checked for
// completeness, never enforced, and it exists because the #1162 findings were
// not buggy helpers but undeclared decisions — each surface answered "does RBAC
// narrow me?" on its own, and several answered wrong.
package queryvocab

import (
	"sort"
	"strings"

	"github.com/redhatinsights/ros-ocp-backend/internal/api/queryparams"
)

// Grain is the RBAC dimension a route's served data must be bounded by. It is
// the written-down answer to "which grant narrows this route?" — the question
// #1162 found answered differently, or not at all, at each surface.
//
// The values are the lattice's dimensions, not the payload's columns:
//
//   - GrainCluster rows are one cluster or an aggregate over clusters; an
//     openshift.cluster grant narrows them.
//   - GrainNamespace rows carry a namespace (project); an openshift.project
//     grant narrows them. Container and workload rows are namespace grain
//     (#1020): openshift.node names nodes, not containers.
//   - GrainNode rows carry a node; an openshift.node grant narrows them.
//   - GrainOrg covers the org's own data that no OpenShift data grant narrows:
//     settings, capabilities, reference material scoped to the tenant.
//   - GrainNone serves no org data at all: the served spec, health probes,
//     static metadata.
//
// This is a declaration, not an enforcement input. The gate at request time
// still reads the vocabulary lists above; the grain is checked only for
// completeness (every registered route declares one) so that a new surface's
// grain is a reviewable decision rather than an accident of which helper it
// happened to call. The behavioral half is per-surface probes — no generic
// proof follows from the declaration.
type Grain string

const (
	GrainOrg       Grain = "org"
	GrainCluster   Grain = "cluster"
	GrainNamespace Grain = "namespace"
	GrainNode      Grain = "node"
	GrainNone      Grain = "none"
)

// Known reports whether g is one of the five declared grains.
func (g Grain) Known() bool {
	switch g {
	case GrainOrg, GrainCluster, GrainNamespace, GrainNode, GrainNone:
		return true
	}
	return false
}

// Rule is the query vocabulary of one route pattern.
type Rule struct {
	// Grain is the RBAC dimension the route's served data is bounded by.
	Grain Grain
	// Params are parameters read only as top-level query parameters: ?limit=10.
	Params []string
	// Filters are logical filter names. A name is accepted as ?<name>=,
	// ?filter[<name>]=, ?exclude[<name>]= and ?filter[exact:<name>]=, and its
	// aliases are accepted too (see FilterParamNames).
	Filters []string
	// GroupBy lists the fields accepted in ?group_by[<field>]. "tag:*" means
	// group_by[tag:<key>].
	GroupBy []string
	// Tags reports whether the tag family is accepted: filter[tag:<key>] and
	// tag=key:value. Tag keys are never validated against a registry
	// (ADR-0227, #807): an unmatched key is an empty result, not an error.
	Tags bool
	// TermFamily pins which settings family's term table the route resolves
	// (#1154, #1193). Handlers name their family as a literal argument to
	// engine.LoadTermConfigCached / DefaultTermsForPlugin,
	// queryparams.TermStorageName or resolveHourlyDays, so the pin is checkable
	// against the handler source rather than against a registry listing — a
	// listing cannot tell a pin that is wrong from one that is merely unusual
	// (#1193 found /namespaces pinned to the container family while its
	// handler loads the namespace table, and the registry check passed).
	//
	// Empty means the route resolves no settings family. That is the honest
	// value in two cases, and TermFamilySource tells them apart: the route
	// documents no filter[term] at all (both fields empty), or it documents one
	// the handler does not read (source "none", #1199).
	TermFamily string
	// TermFamilySource records how the pin above is provable, so a guard can
	// fail loudly instead of passing on a route it cannot see into:
	//
	//	"handler"  — the handler loads the family's table; the literal must
	//	             appear in the handler's reachable call graph
	//	"response" — the route only selects a term key the stored response
	//	             already carries and loads no table at all; the guard
	//	             asserts that no family literal is reachable
	//	"none"     — the route documents filter[term] and the gate accepts it,
	//	             but no handler reads it to narrow or select rows, so no
	//	             family describes it. This is a recorded inconsistency, not
	//	             a design: #1199 decides whether the key goes or the handler
	//	             starts honouring it. (The one other read, order_by's
	//	             cpu_variation/memory_variation alias, expands to a column
	//	             no route serves, so the request answers 400 instead.) The
	//	             guard asserts TermFamily is empty and no family literal is
	//	             reachable.
	TermFamilySource string
	// Note records why a route has no vocabulary, or a caveat the lists do not
	// show.
	Note string
}

// AcceptsParam reports whether name is an accepted top-level parameter.
func (r Rule) AcceptsParam(name string) bool { return contains(r.Params, name) }

// AcceptsFilter reports whether key is an accepted bracket or flat filter key,
// including the resolver's aliases (cluster_uuid for cluster, namespace for
// project, node_name for node).
func (r Rule) AcceptsFilter(key string) bool {
	for _, name := range r.Filters {
		for _, alias := range queryparams.FilterParamNames(name) {
			if alias == key {
				return true
			}
		}
	}
	return false
}

// AcceptsGroupBy reports whether field is an accepted group_by field.
func (r Rule) AcceptsGroupBy(field string) bool {
	if (field == "tag" || strings.HasPrefix(field, "tag:")) && contains(r.GroupBy, "tag:*") {
		return true
	}
	return contains(r.GroupBy, field)
}

// RouteKey is the canonical map key for a method and matched path pattern.
func RouteKey(method, path string) string { return method + " " + path }

// Routes is the vocabulary, keyed by "METHOD /path/pattern" using the Echo
// pattern (":recommendation-id"), not a request path.
var Routes = map[string]Rule{
	"GET /api/cost-management/v1/recommendations/openshift": {
		Grain:            GrainNamespace,
		Params:           []string{"after", "cpu-unit", "end_date", "format", "limit", "memory-unit", "offset", "order_by", "order_how", "start_date", "true-units"},
		Filters:          []string{"category", "cluster", "container", "engine", "gpu_classification", "gpu_idle_state", "gpu_model", "has_gpu", "idle_state", "project", "stale", "term", "workload", "workload_type"},
		Tags:             true,
		TermFamily:       "container",
		TermFamilySource: "handler",
	},
	"GET /api/cost-management/v1/recommendations/openshift/container": {
		Grain:            GrainNamespace,
		Params:           []string{"cpu-unit", "end_date", "format", "limit", "memory-unit", "offset", "order_by", "order_how", "start_date", "true-units"},
		Filters:          []string{"cluster", "container", "engine", "project", "stale", "term", "workload", "workload_type"},
		TermFamily:       "container",
		TermFamilySource: "response",
	},
	"GET /api/cost-management/v1/recommendations/openshift/:recommendation-id": {
		Grain:            GrainNamespace,
		Params:           []string{"cpu-unit", "include", "memory-unit", "true-units"},
		Filters:          []string{"engine", "term"},
		Note:             "term selects which term's percentile bands the response carries and engine selects the engine; neither filters rows",
		TermFamily:       "container",
		TermFamilySource: "handler",
	},
	"GET /api/cost-management/v1/recommendations/openshift/container/:recommendation-id": {
		Grain:  GrainNamespace,
		Params: []string{"cpu-unit", "memory-unit", "true-units"},
	},
	"GET /api/cost-management/v1/recommendations/openshift/namespaces": {
		Grain:            GrainNamespace,
		Params:           []string{"after", "cpu-unit", "end_date", "format", "limit", "memory-unit", "offset", "order_by", "order_how", "start_date", "true-units"},
		Filters:          []string{"category", "cluster", "engine", "idle_state", "project", "stale", "term"},
		Tags:             true,
		TermFamily:       "namespace",
		TermFamilySource: "handler",
	},
	"GET /api/cost-management/v1/recommendations/openshift/namespace": {
		Grain:            GrainNamespace,
		Params:           []string{"after", "cpu-unit", "end_date", "format", "limit", "memory-unit", "offset", "order_by", "order_how", "start_date", "true-units"},
		Filters:          []string{"category", "cluster", "engine", "idle_state", "project", "stale", "term"},
		Tags:             true,
		TermFamily:       "namespace",
		TermFamilySource: "handler",
	},
	"GET /api/cost-management/v1/openshift/namespace/recommendations": {
		Grain:            GrainNamespace,
		Params:           []string{"after", "cpu-unit", "end_date", "format", "limit", "memory-unit", "offset", "order_by", "order_how", "start_date", "true-units"},
		Filters:          []string{"category", "cluster", "engine", "idle_state", "project", "stale", "term"},
		Tags:             true,
		TermFamily:       "namespace",
		TermFamilySource: "handler",
	},
	"GET /api/cost-management/v1/recommendations/openshift/namespaces/:recommendation-id": {
		Grain:            GrainNamespace,
		Params:           []string{"cpu-unit", "include", "memory-unit", "true-units"},
		Filters:          []string{"engine", "term"},
		Note:             "term selects which term's percentile bands the response carries and engine selects the engine; neither filters rows",
		TermFamily:       "namespace",
		TermFamilySource: "handler",
	},
	"GET /api/cost-management/v1/recommendations/openshift/namespace/:recommendation-id": {
		Grain:            GrainNamespace,
		Params:           []string{"cpu-unit", "include", "memory-unit", "true-units"},
		Filters:          []string{"engine", "term"},
		Note:             "term selects which term's percentile bands the response carries and engine selects the engine; neither filters rows",
		TermFamily:       "namespace",
		TermFamilySource: "handler",
	},
	"GET /api/cost-management/v1/recommendations/openshift/namespaces/:recommendation-id/history": {
		Grain:            GrainNamespace,
		Params:           []string{"limit"},
		Filters:          []string{"engine", "term"},
		TermFamily:       "namespace",
		TermFamilySource: "response",
	},
	"GET /api/cost-management/v1/recommendations/openshift/history": {
		Grain:            GrainNamespace,
		Params:           []string{"end_date", "format", "limit", "offset", "order_by", "order_how", "start_date"},
		Filters:          []string{"cluster", "container", "engine", "hosted_cluster_id", "project", "term", "workload"},
		Tags:             true,
		TermFamily:       "container",
		TermFamilySource: "response",
	},
	"GET /api/cost-management/v1/recommendations/openshift/quality": {
		Grain:   GrainNamespace,
		Params:  []string{"end_date", "format", "limit", "offset", "order_by", "order_how", "start_date"},
		Filters: []string{"cluster", "container", "engine", "project", "term", "workload"},
		// #1199: the document advertises filter[term] here and the gate
		// accepts it, but no handler reads it to narrow or select rows, so no
		// settings family describes it.
		TermFamilySource: "none",
	},
	"GET /api/cost-management/v1/recommendations/openshift/quality/containers": {
		Grain:   GrainNamespace,
		Params:  []string{"end_date", "format", "limit", "offset", "order_by", "order_how", "start_date"},
		Filters: []string{"cluster", "container", "engine", "project", "term", "workload"},
		// #1199: the document advertises filter[term] here and the gate
		// accepts it, but no handler reads it to narrow or select rows, so no
		// settings family describes it.
		TermFamilySource: "none",
	},
	// Fleet/period aggregate for the dashboard header (#1039). It reads the same
	// filters as the containers list but no pagination, ordering or format.
	"GET /api/cost-management/v1/recommendations/openshift/quality/summary": {
		Grain:   GrainNamespace,
		Params:  []string{"end_date", "start_date"},
		Filters: []string{"cluster", "container", "engine", "project", "workload"},
	},
	"GET /api/cost-management/v1/recommendations/openshift/quality/pvcs": {
		Grain:   GrainNamespace,
		Params:  []string{"end_date", "format", "limit", "offset", "order_by", "order_how", "start_date"},
		Filters: []string{"cluster", "engine", "project", "pvc_name", "term"},
		// #1199: the document advertises filter[term] here and the gate
		// accepts it, but no handler reads it to narrow or select rows, so no
		// settings family describes it.
		TermFamilySource: "none",
	},
	"GET /api/cost-management/v1/recommendations/openshift/quality/vms": {
		Grain:   GrainNamespace,
		Params:  []string{"end_date", "format", "limit", "offset", "order_by", "order_how", "start_date"},
		Filters: []string{"cluster", "engine", "project", "term", "vm_name"},
		// #1199: the document advertises filter[term] here and the gate
		// accepts it, but no handler reads it to narrow or select rows, so no
		// settings family describes it.
		TermFamilySource: "none",
	},
	"GET /api/cost-management/v1/recommendations/openshift/quality/gpu": {
		Grain:   GrainNamespace,
		Params:  []string{"end_date", "format", "limit", "offset", "order_by", "order_how", "start_date"},
		Filters: []string{"cluster", "container_name", "engine", "project", "term", "workload"},
		// #1199: the document advertises filter[term] here and the gate
		// accepts it, but no handler reads it to narrow or select rows, so no
		// settings family describes it.
		TermFamilySource: "none",
	},
	"GET /api/cost-management/v1/recommendations/openshift/quality/snapshots": {
		Grain:   GrainCluster,
		Params:  []string{"end_date", "format", "limit", "offset", "order_by", "order_how", "start_date"},
		Filters: []string{"cluster", "engine", "snapshot_name", "term"},
		// #1199: the document advertises filter[term] here and the gate
		// accepts it, but no handler reads it to narrow or select rows, so no
		// settings family describes it.
		TermFamilySource: "none",
	},
	"GET /api/cost-management/v1/recommendations/openshift/workload-types": {
		Grain: GrainNamespace,
		Note:  "data-derived from org_container_keys and namespace-scoped (#1162); no query parameters are read",
	},
	"GET /api/cost-management/v1/recommendations/openshift/notification-codes": {
		Grain:   GrainNone,
		Filters: []string{"plugin"},
		Note:    "reference table served before the identity middleware; filter[plugin] narrows by plugin",
	},
	"GET /api/cost-management/v1/recommendations/openshift/openapi.json": {
		Grain: GrainNone,
		Note:  "serves the OpenAPI document; no query parameters are read",
	},
	"GET /api/cost-management/v1/recommendations/openshift/fleet-summary": {
		Grain: GrainNamespace,
		Note:  "fleet aggregate, RBAC-scoped; no query parameters are read",
	},
	"GET /api/cost-management/v1/recommendations/openshift/savings-summary": {
		Grain:            GrainNamespace,
		Params:           []string{"format"},
		Filters:          []string{"cluster", "engine", "project", "term"},
		GroupBy:          []string{"idle_state", "tag:*"},
		TermFamily:       "vm",
		TermFamilySource: "response",
	},
	"GET /api/cost-management/v1/recommendations/openshift/clusters": {
		Grain:            GrainCluster,
		Params:           []string{"after", "format", "limit", "offset", "order_by", "order_how"},
		Filters:          []string{"category", "cluster", "cluster_uuid", "engine", "idle_state", "stale", "term"},
		Tags:             true,
		TermFamily:       "container",
		TermFamilySource: "response",
	},
	"GET /api/cost-management/v1/recommendations/openshift/clusters/:cluster": {
		Grain: GrainCluster,
		// No limit/offset/order_by: the row is one object and namespaces[] is a
		// fixed savings-desc slice sized by namespaces_limit. Declaring paging
		// keys here would accept them and ignore them.
		Params:           []string{"end_date", "format", "namespaces_limit", "start_date"},
		Filters:          []string{"category", "cluster", "cluster_uuid", "engine", "idle_state", "project", "stale", "term"},
		Tags:             true,
		Note:             "filter[cluster] resolves the path identity (include), so a second, different cluster is an ambiguous request (400); the namespaces[] slice narrows by the same namespace filters as /namespaces",
		TermFamily:       "namespace",
		TermFamilySource: "handler",
	},
	"GET /api/cost-management/v1/recommendations/openshift/fleet-heatmap": {
		Grain:            GrainCluster,
		Params:           []string{"metric"},
		Filters:          []string{"cluster", "engine", "term"},
		TermFamily:       "node",
		TermFamilySource: "handler",
	},
	"GET /api/cost-management/v1/recommendations/openshift/settings/capabilities": {
		Grain: GrainOrg,
		Note:  "static capability metadata; no query parameters are read",
	},
	"GET /api/cost-management/v1/recommendations/openshift/containers/:recommendation-id/oom-timeline": {
		Grain:  GrainNamespace,
		Params: []string{"end_date", "start_date"},
	},
	"GET /api/cost-management/v1/recommendations/openshift/quota/:quota-id/trend": {
		Grain:  GrainNamespace,
		Params: []string{"end_date", "start_date"},
	},
	"GET /api/cost-management/v1/recommendations/openshift/settings/terms": {
		Grain:  GrainOrg,
		Params: []string{"recommendation_type"},
	},
	"GET /api/cost-management/v1/recommendations/openshift/settings/idle-detection": {
		Grain: GrainOrg,
		Note:  "settings reader: path parameters only, no query parameters",
	},
	"GET /api/cost-management/v1/recommendations/openshift/settings/quota": {
		Grain: GrainOrg,
		Note:  "settings reader: path parameters only, no query parameters",
	},
	"GET /api/cost-management/v1/recommendations/openshift/settings/cluster-quota": {
		Grain: GrainOrg,
		Note:  "settings reader: path parameters only, no query parameters",
	},
	"GET /api/cost-management/v1/recommendations/openshift/settings/vm": {
		Grain: GrainOrg,
		Note:  "settings reader: path parameters only, no query parameters",
	},
	"GET /api/cost-management/v1/recommendations/openshift/settings/vm/terms": {
		Grain: GrainOrg,
		Note:  "settings reader: path parameters only, no query parameters",
	},
	"GET /api/cost-management/v1/recommendations/openshift/settings/hcp-correlation": {
		Grain: GrainOrg,
		Note:  "settings reader: path parameters only, no query parameters",
	},
	"GET /api/cost-management/v1/recommendations/openshift/settings/thresholds": {
		Grain:  GrainOrg,
		Params: []string{"recommendation_type"},
	},
	"GET /api/cost-management/v1/recommendations/openshift/settings/snapshot": {
		Grain: GrainOrg,
		Note:  "settings reader: path parameters only, no query parameters",
	},
	"GET /api/cost-management/v1/recommendations/openshift/settings/container": {
		Grain: GrainOrg,
		Note:  "settings reader: path parameters only, no query parameters",
	},
	"GET /api/cost-management/v1/recommendations/openshift/settings/namespace": {
		Grain: GrainOrg,
		Note:  "settings reader: path parameters only, no query parameters",
	},
	"GET /api/cost-management/v1/recommendations/openshift/settings/node": {
		Grain: GrainOrg,
		Note:  "settings reader: path parameters only, no query parameters",
	},
	"GET /api/cost-management/v1/recommendations/openshift/settings/gpu": {
		Grain: GrainOrg,
		Note:  "settings reader: path parameters only, no query parameters",
	},
	"GET /api/cost-management/v1/recommendations/openshift/settings/pvc": {
		Grain: GrainOrg,
		Note:  "settings reader: path parameters only, no query parameters",
	},
	"GET /api/cost-management/v1/recommendations/openshift/settings/business-hours": {
		Grain: GrainOrg,
		Note:  "settings reader: path parameters only, no query parameters",
	},
	"GET /api/cost-management/v1/recommendations/openshift/settings/business-hours/effective": {
		Grain:  GrainOrg,
		Params: []string{"cluster_id", "namespace"},
	},
	"GET /api/cost-management/v1/recommendations/openshift/settings/business-hours/clusters/:cluster_id": {
		Grain: GrainOrg,
		Note:  "settings reader: path parameters only, no query parameters",
	},
	"GET /api/cost-management/v1/recommendations/openshift/settings/business-hours/clusters/:cluster_id/namespaces/:namespace": {
		Grain: GrainOrg,
		Note:  "settings reader: path parameters only, no query parameters",
	},
	"GET /api/cost-management/v1/recommendations/openshift/nodes": {
		Grain:            GrainNode,
		Params:           []string{"after", "format", "limit", "offset", "order_by", "order_how"},
		Filters:          []string{"category", "cluster", "engine", "instance_type", "machineset_name", "node", "term"},
		GroupBy:          []string{"cluster"},
		Tags:             true,
		TermFamily:       "node",
		TermFamilySource: "handler",
	},
	"GET /api/cost-management/v1/recommendations/openshift/nodes/utilization": {
		Grain:            GrainNode,
		Params:           []string{"after", "format", "limit", "offset", "order_by", "order_how"},
		Filters:          []string{"category", "cluster", "engine", "instance_type", "machineset_name", "node", "term"},
		GroupBy:          []string{"cluster"},
		Tags:             true,
		TermFamily:       "node",
		TermFamilySource: "handler",
	},
	"GET /api/cost-management/v1/recommendations/openshift/nodes/:node": {
		Grain:            GrainNode,
		Params:           []string{"cluster", "cluster_uuid", "end_date", "include", "start_date"},
		Filters:          []string{"cluster", "cluster_uuid", "engine", "term"},
		TermFamily:       "node",
		TermFamilySource: "handler",
	},
	"GET /api/cost-management/v1/recommendations/openshift/machinesets": {
		Grain:            GrainCluster,
		Params:           []string{"after", "cluster_uuid", "format", "limit", "machineset_name", "offset", "term"},
		Filters:          []string{"cluster", "machineset_name", "term"},
		TermFamily:       "node",
		TermFamilySource: "response",
	},
	"GET /api/cost-management/v1/recommendations/openshift/node/:id/hourly-utilization": {
		Grain:            GrainNode,
		Params:           []string{"cluster", "cluster_uuid", "days", "term"},
		Filters:          []string{"cluster", "cluster_uuid", "days", "term"},
		TermFamily:       "node",
		TermFamilySource: "handler",
	},
	"GET /api/cost-management/v1/recommendations/openshift/gpu": {
		Grain: GrainCluster,
		Note:  "fleet-wide GPU summary; no query parameters are read",
	},
	"GET /api/cost-management/v1/recommendations/openshift/gpu/timeslicing": {
		Grain:            GrainNode,
		Params:           []string{"after", "format", "include", "limit", "offset", "order_by", "order_how"},
		Filters:          []string{"cluster", "engine", "gpu_model", "node", "term"},
		GroupBy:          []string{"cluster"},
		Tags:             true,
		TermFamily:       "gpu",
		TermFamilySource: "handler",
	},
	"GET /api/cost-management/v1/recommendations/openshift/gpu/timeslicing/history": {
		Grain:            GrainNode,
		Params:           []string{"cluster", "cluster_id", "cluster_uuid", "gpu_model", "limit", "node_name", "offset", "order_by", "order_how", "term"},
		Filters:          []string{"cluster", "cluster_uuid", "engine", "gpu_model", "node", "term"},
		TermFamily:       "gpu",
		TermFamilySource: "response",
	},
	"GET /api/cost-management/v1/recommendations/openshift/gpu/timeslicing/:node": {
		Grain:            GrainNode,
		Params:           []string{"cluster", "cluster_uuid", "include"},
		Filters:          []string{"cluster", "cluster_uuid", "gpu_model", "term"},
		Tags:             true,
		TermFamily:       "gpu",
		TermFamilySource: "handler",
	},
	"GET /api/cost-management/v1/recommendations/openshift/gpu/mig": {
		Grain:            GrainNamespace,
		Params:           []string{"after", "format", "limit", "offset", "order_by", "order_how"},
		Filters:          []string{"cluster", "engine", "gpu_idle_state", "project", "term", "workload"},
		GroupBy:          []string{"cluster", "namespace", "project"},
		Tags:             true,
		TermFamily:       "gpu",
		TermFamilySource: "response",
	},
	"GET /api/cost-management/v1/recommendations/openshift/pvcs": {
		Grain:            GrainNamespace,
		Params:           []string{"after", "format", "limit", "offset", "order_by", "order_how", "persistentvolumeclaim"},
		Filters:          []string{"classification", "cluster", "engine", "project", "pvc_name", "recommendation_type", "storageclass", "term"},
		GroupBy:          []string{"cluster", "namespace", "project"},
		Tags:             true,
		TermFamily:       "pvc",
		TermFamilySource: "handler",
	},
	"GET /api/cost-management/v1/recommendations/openshift/pvcs/detail": {
		Grain:   GrainNamespace,
		Params:  []string{"cluster", "cluster_uuid", "include", "namespace", "persistentvolumeclaim", "pvc_name"},
		Filters: []string{"cluster", "cluster_uuid", "project"},
	},
	"GET /api/cost-management/v1/recommendations/openshift/quota": {
		Grain:            GrainNamespace,
		Params:           []string{"after", "format", "limit", "offset", "order_by", "order_how"},
		Filters:          []string{"cluster", "engine", "project", "quota_name", "recommendation_type", "resource_quota_name", "risk_level", "term"},
		GroupBy:          []string{"cluster", "project"},
		Tags:             true,
		TermFamily:       "container",
		TermFamilySource: "response",
	},
	"GET /api/cost-management/v1/recommendations/openshift/quota/detail": {
		Grain:            GrainNamespace,
		Params:           []string{"cluster", "cluster_uuid", "include", "namespace", "quota_name"},
		Filters:          []string{"cluster", "cluster_uuid", "engine", "project", "quota_name", "resource_quota_name", "term"},
		TermFamily:       "container",
		TermFamilySource: "response",
	},
	"GET /api/cost-management/v1/recommendations/openshift/cluster-quota": {
		Grain:            GrainCluster,
		Params:           []string{"after", "format", "limit", "offset", "order_by", "order_how"},
		Filters:          []string{"cluster", "cluster_quota_name", "cluster_resource_quota", "crq", "engine", "project", "recommendation_type", "risk_level", "term"},
		GroupBy:          []string{"cluster"},
		Tags:             true,
		TermFamily:       "container",
		TermFamilySource: "response",
	},
	"GET /api/cost-management/v1/recommendations/openshift/cluster-quota/detail": {
		Grain:            GrainCluster,
		Params:           []string{"cluster", "cluster_quota_name", "cluster_uuid", "include"},
		Filters:          []string{"cluster", "cluster_quota_name", "cluster_resource_quota", "cluster_uuid", "crq", "engine", "term"},
		TermFamily:       "container",
		TermFamilySource: "response",
	},
	"GET /api/cost-management/v1/recommendations/openshift/snapshots": {
		Grain:   GrainNamespace,
		Params:  []string{"after", "format", "include", "limit", "offset", "order_by", "order_how", "source_pvc_name"},
		Filters: []string{"classification", "cluster", "engine", "project", "pvc_name", "recommendation_type", "term"},
		GroupBy: []string{"cluster", "namespace", "project"},
		// #1199: the document advertises filter[term] here and the gate
		// accepts it, but no handler reads it to narrow or select rows, so no
		// settings family describes it.
		TermFamilySource: "none",
	},
	"GET /api/cost-management/v1/recommendations/openshift/snapshots/summary": {
		Grain:   GrainNamespace,
		Params:  []string{"limit", "offset", "order_by", "order_how"},
		Filters: []string{"cluster", "engine", "project", "recommendation_type", "term"},
		GroupBy: []string{"cluster", "namespace", "project"},
		// #1199: the document advertises filter[term] here and the gate
		// accepts it, but no handler reads it to narrow or select rows, so no
		// settings family describes it.
		TermFamilySource: "none",
	},
	"GET /api/cost-management/v1/recommendations/openshift/snapshots/age-distribution": {
		Grain:  GrainNamespace,
		Params: []string{"bucket_boundaries"},
	},
	"GET /api/cost-management/v1/recommendations/openshift/snapshots/cost-by-type": {
		Grain: GrainNamespace,
		Note:  "aggregate over the caller's snapshots; no query parameters are read",
	},
	"GET /api/cost-management/v1/recommendations/openshift/vm": {
		Grain:  GrainNamespace,
		Params: []string{"after", "format", "limit", "offset", "order_by", "order_how"},
		Filters: []string{
			"category", "cluster", "confidence", "engine", "guest_agent_detected",
			"gpu_classification", "guest_os", "has_gpu", "is_abandoned", "is_idle",
			"is_network_bound", "is_oversized", "is_power_off_candidate", "node", "project",
			"term", "vm_name",
		},
		GroupBy:          []string{"cluster", "namespace", "project"},
		Tags:             true,
		TermFamily:       "vm",
		TermFamilySource: "handler",
	},
	"GET /api/cost-management/v1/recommendations/openshift/vm/detail": {
		Grain:            GrainNamespace,
		Params:           []string{"cluster", "cluster_uuid", "engine", "include", "namespace", "vm_name"},
		Filters:          []string{"cluster", "cluster_uuid", "term"},
		TermFamily:       "vm",
		TermFamilySource: "handler",
	},
	"GET /api/cost-management/v1/recommendations/openshift/vms/:vm_name/history": {
		Grain:            GrainNamespace,
		Params:           []string{"cluster", "cluster_id", "cluster_uuid", "engine", "format", "limit", "namespace", "offset", "vm_name"},
		Filters:          []string{"cluster", "cluster_uuid", "project", "term"},
		TermFamily:       "vm",
		TermFamilySource: "handler",
	},
	"GET /api/cost-management/v1/recommendations/openshift/instance-types": {
		Grain: GrainCluster,
		// #979: the catalog is cluster-grain, so this is a one-cluster surface —
		// the identity spellings plus the three filter modes (see
		// query-parameters.md#cluster-filter).
		Params:  []string{"cluster", "cluster_uuid"},
		Filters: []string{"cluster", "cluster_uuid"},
	},
	"GET /api/cost-management/v1/recommendations/openshift/vm/hourly-activity": {
		Grain:            GrainNamespace,
		Params:           []string{"cluster", "cluster_uuid", "days", "namespace", "term", "vm_name"},
		Filters:          []string{"cluster", "cluster_uuid", "days", "project", "term", "vm_name"},
		TermFamily:       "vm",
		TermFamilySource: "handler",
	},
	"GET /api/cost-management/v1/recommendations/openshift/hcp": {
		Grain:            GrainCluster,
		Params:           []string{"cpu-unit", "end_date", "format", "limit", "memory-unit", "offset", "order_by", "order_how", "start_date", "true-units"},
		Filters:          []string{"cluster", "container", "engine", "hosted_cluster_id", "project", "scope", "stale", "term", "workload", "workload_type"},
		GroupBy:          []string{"hosted_cluster_id", "namespace"},
		TermFamily:       "container",
		TermFamilySource: "response",
	},
	"GET /api/cost-management/v1/recommendations/openshift/hcp/fleet-capacity": {
		Grain:   GrainCluster,
		Params:  []string{"cluster", "cluster_uuid"},
		Filters: []string{"cluster", "cluster_uuid"},
	},
	"GET /api/cost-management/v1/recommendations/openshift/hcp/fleet-capacity/history": {
		Grain:   GrainCluster,
		Params:  []string{"cluster", "cluster_uuid", "limit", "offset"},
		Filters: []string{"cluster", "cluster_uuid"},
	},
	"GET /api/cost-management/v1/recommendations/openshift/hcp/advisories": {
		Grain: GrainCluster,
		Note:  "advisory catalog; no query parameters are read",
	},
	"GET /api/cost-management/v1/recommendations/openshift/hcp/:recommendation-id": {
		Grain:            GrainCluster,
		Params:           []string{"cpu-unit", "include", "memory-unit", "true-units"},
		Filters:          []string{"engine", "scope", "term"},
		Note:             "term and engine shape the response; scope selects the HCP scope of the lookup",
		TermFamily:       "container",
		TermFamilySource: "handler",
	},
	"PUT /api/cost-management/v1/recommendations/openshift/settings/terms": {
		Grain:  GrainOrg,
		Params: []string{"recommendation_type"},
	},
	"PUT /api/cost-management/v1/recommendations/openshift/settings/idle-detection": {
		Grain: GrainOrg,
		Note:  "settings mutation: request body, no query parameters",
	},
	"PUT /api/cost-management/v1/recommendations/openshift/settings/quota": {
		Grain: GrainOrg,
		Note:  "settings mutation: request body, no query parameters",
	},
	"PUT /api/cost-management/v1/recommendations/openshift/settings/cluster-quota": {
		Grain: GrainOrg,
		Note:  "settings mutation: request body, no query parameters",
	},
	"PUT /api/cost-management/v1/recommendations/openshift/settings/vm": {
		Grain: GrainOrg,
		Note:  "settings mutation: request body, no query parameters",
	},
	"PUT /api/cost-management/v1/recommendations/openshift/settings/vm/terms": {
		Grain: GrainOrg,
		Note:  "settings mutation: request body, no query parameters",
	},
	"PUT /api/cost-management/v1/recommendations/openshift/settings/hcp-correlation": {
		Grain: GrainOrg,
		Note:  "settings mutation: request body, no query parameters",
	},
	"PUT /api/cost-management/v1/recommendations/openshift/settings/thresholds": {
		Grain:  GrainOrg,
		Params: []string{"recommendation_type"},
	},
	"PUT /api/cost-management/v1/recommendations/openshift/settings/snapshot": {
		Grain: GrainOrg,
		Note:  "settings mutation: request body, no query parameters",
	},
	"PUT /api/cost-management/v1/recommendations/openshift/settings/business-hours": {
		Grain: GrainOrg,
		Note:  "settings mutation: request body, no query parameters",
	},
	"PUT /api/cost-management/v1/recommendations/openshift/settings/business-hours/clusters/:cluster_id": {
		Grain: GrainOrg,
		Note:  "settings mutation: request body, no query parameters",
	},
	"PUT /api/cost-management/v1/recommendations/openshift/settings/business-hours/clusters/:cluster_id/namespaces/:namespace": {
		Grain: GrainOrg,
		Note:  "settings mutation: request body, no query parameters",
	},
	"PUT /api/cost-management/v1/recommendations/openshift/settings/container": {
		Grain: GrainOrg,
		Note:  "settings mutation: request body, no query parameters",
	},
	"PUT /api/cost-management/v1/recommendations/openshift/settings/namespace": {
		Grain: GrainOrg,
		Note:  "settings mutation: request body, no query parameters",
	},
	"PUT /api/cost-management/v1/recommendations/openshift/settings/node": {
		Grain: GrainOrg,
		Note:  "settings mutation: request body, no query parameters",
	},
	"PUT /api/cost-management/v1/recommendations/openshift/settings/gpu": {
		Grain: GrainOrg,
		Note:  "settings mutation: request body, no query parameters",
	},
	"PUT /api/cost-management/v1/recommendations/openshift/settings/pvc": {
		Grain: GrainOrg,
		Note:  "settings mutation: request body, no query parameters",
	},
	"DELETE /api/cost-management/v1/recommendations/openshift/settings/terms": {
		Grain:  GrainOrg,
		Params: []string{"recommendation_type"},
	},
	"DELETE /api/cost-management/v1/recommendations/openshift/settings/idle-detection": {
		Grain: GrainOrg,
		Note:  "settings mutation: request body, no query parameters",
	},
	"DELETE /api/cost-management/v1/recommendations/openshift/settings/quota": {
		Grain: GrainOrg,
		Note:  "settings mutation: request body, no query parameters",
	},
	"DELETE /api/cost-management/v1/recommendations/openshift/settings/cluster-quota": {
		Grain: GrainOrg,
		Note:  "settings mutation: request body, no query parameters",
	},
	"DELETE /api/cost-management/v1/recommendations/openshift/settings/vm": {
		Grain: GrainOrg,
		Note:  "settings mutation: request body, no query parameters",
	},
	"DELETE /api/cost-management/v1/recommendations/openshift/settings/vm/terms": {
		Grain: GrainOrg,
		Note:  "settings mutation: request body, no query parameters",
	},
	"DELETE /api/cost-management/v1/recommendations/openshift/settings/hcp-correlation": {
		Grain: GrainOrg,
		Note:  "settings mutation: request body, no query parameters",
	},
	"DELETE /api/cost-management/v1/recommendations/openshift/settings/thresholds": {
		Grain:  GrainOrg,
		Params: []string{"recommendation_type"},
	},
	"DELETE /api/cost-management/v1/recommendations/openshift/settings/snapshot": {
		Grain: GrainOrg,
		Note:  "settings mutation: request body, no query parameters",
	},
	"DELETE /api/cost-management/v1/recommendations/openshift/settings/snapshot/cost-rate": {
		Grain: GrainOrg,
		Note:  "settings mutation: request body, no query parameters",
	},
	"DELETE /api/cost-management/v1/recommendations/openshift/settings/business-hours": {
		Grain: GrainOrg,
		Note:  "settings mutation: request body, no query parameters",
	},
	"DELETE /api/cost-management/v1/recommendations/openshift/settings/business-hours/clusters/:cluster_id": {
		Grain: GrainOrg,
		Note:  "settings mutation: request body, no query parameters",
	},
	"DELETE /api/cost-management/v1/recommendations/openshift/settings/business-hours/clusters/:cluster_id/namespaces/:namespace": {
		Grain: GrainOrg,
		Note:  "settings mutation: request body, no query parameters",
	},
	"DELETE /api/cost-management/v1/recommendations/openshift/settings/container": {
		Grain: GrainOrg,
		Note:  "settings mutation: request body, no query parameters",
	},
	"DELETE /api/cost-management/v1/recommendations/openshift/settings/namespace": {
		Grain: GrainOrg,
		Note:  "settings mutation: request body, no query parameters",
	},
	"DELETE /api/cost-management/v1/recommendations/openshift/settings/node": {
		Grain: GrainOrg,
		Note:  "settings mutation: request body, no query parameters",
	},
	"DELETE /api/cost-management/v1/recommendations/openshift/settings/gpu": {
		Grain: GrainOrg,
		Note:  "settings mutation: request body, no query parameters",
	},
	"DELETE /api/cost-management/v1/recommendations/openshift/settings/pvc": {
		Grain: GrainOrg,
		Note:  "settings mutation: request body, no query parameters",
	},
}

// Lookup returns the vocabulary for a matched route pattern.
func Lookup(method, path string) (Rule, bool) {
	r, ok := Routes[RouteKey(method, path)]
	return r, ok
}

// Keys returns every route pattern in the table, sorted.
func Keys() []string {
	out := make([]string, 0, len(Routes))
	for k := range Routes {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func contains(haystack []string, needle string) bool {
	for _, h := range haystack {
		if h == needle {
			return true
		}
	}
	return false
}
