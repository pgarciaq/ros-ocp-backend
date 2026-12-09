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
package queryvocab

import (
	"sort"
	"strings"

	"github.com/redhatinsights/ros-ocp-backend/internal/api/queryparams"
)

// Rule is the query vocabulary of one route pattern.
type Rule struct {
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
		Params:  []string{"after", "cpu-unit", "end_date", "format", "limit", "memory-unit", "offset", "order_by", "order_how", "start_date", "true-units"},
		Filters: []string{"category", "cluster", "container", "engine", "gpu_classification", "gpu_idle_state", "gpu_model", "has_gpu", "idle_state", "project", "stale", "term", "workload", "workload_type"},
		Tags:    true,
	},
	"GET /api/cost-management/v1/recommendations/openshift/container": {
		Params:  []string{"cpu-unit", "end_date", "format", "limit", "memory-unit", "offset", "order_by", "order_how", "start_date", "true-units"},
		Filters: []string{"cluster", "container", "engine", "project", "stale", "term", "workload", "workload_type"},
	},
	"GET /api/cost-management/v1/recommendations/openshift/:recommendation-id": {
		Params:  []string{"cpu-unit", "include", "memory-unit", "true-units"},
		Filters: []string{"engine", "term"},
		Note:    "term selects which term's percentile bands the response carries and engine selects the engine; neither filters rows",
	},
	"GET /api/cost-management/v1/recommendations/openshift/container/:recommendation-id": {
		Params: []string{"cpu-unit", "memory-unit", "true-units"},
	},
	"GET /api/cost-management/v1/recommendations/openshift/namespaces": {
		Params:  []string{"after", "cpu-unit", "end_date", "format", "limit", "memory-unit", "offset", "order_by", "order_how", "start_date", "true-units"},
		Filters: []string{"category", "cluster", "engine", "idle_state", "project", "stale", "term"},
		Tags:    true,
	},
	"GET /api/cost-management/v1/recommendations/openshift/namespace": {
		Params:  []string{"after", "cpu-unit", "end_date", "format", "limit", "memory-unit", "offset", "order_by", "order_how", "start_date", "true-units"},
		Filters: []string{"category", "cluster", "engine", "idle_state", "project", "stale", "term"},
		Tags:    true,
	},
	"GET /api/cost-management/v1/openshift/namespace/recommendations": {
		Params:  []string{"after", "cpu-unit", "end_date", "format", "limit", "memory-unit", "offset", "order_by", "order_how", "start_date", "true-units"},
		Filters: []string{"category", "cluster", "engine", "idle_state", "project", "stale", "term"},
		Tags:    true,
	},
	"GET /api/cost-management/v1/recommendations/openshift/namespaces/:recommendation-id": {
		Params:  []string{"cpu-unit", "include", "memory-unit", "true-units"},
		Filters: []string{"engine", "term"},
		Note:    "term selects which term's percentile bands the response carries and engine selects the engine; neither filters rows",
	},
	"GET /api/cost-management/v1/recommendations/openshift/namespace/:recommendation-id": {
		Params:  []string{"cpu-unit", "include", "memory-unit", "true-units"},
		Filters: []string{"engine", "term"},
		Note:    "term selects which term's percentile bands the response carries and engine selects the engine; neither filters rows",
	},
	"GET /api/cost-management/v1/recommendations/openshift/namespaces/:recommendation-id/history": {
		Params:  []string{"limit"},
		Filters: []string{"engine", "term"},
	},
	"GET /api/cost-management/v1/recommendations/openshift/history": {
		Params:  []string{"end_date", "format", "limit", "offset", "order_by", "order_how", "start_date"},
		Filters: []string{"cluster", "container", "engine", "hosted_cluster_id", "project", "term", "workload"},
		Tags:    true,
	},
	"GET /api/cost-management/v1/recommendations/openshift/quality": {
		Params:  []string{"end_date", "format", "limit", "offset", "order_by", "order_how", "start_date"},
		Filters: []string{"cluster", "container", "engine", "project", "term", "workload"},
	},
	"GET /api/cost-management/v1/recommendations/openshift/quality/containers": {
		Params:  []string{"end_date", "format", "limit", "offset", "order_by", "order_how", "start_date"},
		Filters: []string{"cluster", "container", "engine", "project", "term", "workload"},
	},
	// Fleet/period aggregate for the dashboard header (#1039). It reads the same
	// filters as the containers list but no pagination, ordering or format.
	"GET /api/cost-management/v1/recommendations/openshift/quality/summary": {
		Params:  []string{"end_date", "start_date"},
		Filters: []string{"cluster", "container", "engine", "project", "workload"},
	},
	"GET /api/cost-management/v1/recommendations/openshift/quality/pvcs": {
		Params:  []string{"end_date", "format", "limit", "offset", "order_by", "order_how", "start_date"},
		Filters: []string{"cluster", "engine", "project", "pvc_name", "term"},
	},
	"GET /api/cost-management/v1/recommendations/openshift/quality/vms": {
		Params:  []string{"end_date", "format", "limit", "offset", "order_by", "order_how", "start_date"},
		Filters: []string{"cluster", "engine", "project", "term", "vm_name"},
	},
	"GET /api/cost-management/v1/recommendations/openshift/quality/gpu": {
		Params:  []string{"end_date", "format", "limit", "offset", "order_by", "order_how", "start_date"},
		Filters: []string{"cluster", "container_name", "engine", "project", "term", "workload"},
	},
	"GET /api/cost-management/v1/recommendations/openshift/quality/snapshots": {
		Params:  []string{"end_date", "format", "limit", "offset", "order_by", "order_how", "start_date"},
		Filters: []string{"cluster", "engine", "snapshot_name", "term"},
	},
	"GET /api/cost-management/v1/recommendations/openshift/workload-types": {Note: "static metadata; no query parameters are read"},
	"GET /api/cost-management/v1/recommendations/openshift/notification-codes": {
		Filters: []string{"plugin"},
		Note:    "reference table served before the identity middleware; filter[plugin] narrows by plugin",
	},
	"GET /api/cost-management/v1/recommendations/openshift/openapi.json": {
		Note: "serves the OpenAPI document; no query parameters are read",
	},
	"GET /api/cost-management/v1/recommendations/openshift/fleet-summary": {Note: "fleet aggregate, RBAC-scoped; no query parameters are read"},
	"GET /api/cost-management/v1/recommendations/openshift/savings-summary": {
		Params:  []string{"format"},
		Filters: []string{"cluster", "engine", "project", "term"},
		GroupBy: []string{"idle_state", "tag:*"},
	},
	"GET /api/cost-management/v1/recommendations/openshift/clusters": {
		Params:  []string{"after", "format", "limit", "offset", "order_by", "order_how"},
		Filters: []string{"category", "cluster", "cluster_uuid", "engine", "idle_state", "stale", "term"},
		Tags:    true,
	},
	"GET /api/cost-management/v1/recommendations/openshift/clusters/:cluster": {
		// No limit/offset/order_by: the row is one object and namespaces[] is a
		// fixed savings-desc slice sized by namespaces_limit. Declaring paging
		// keys here would accept them and ignore them.
		Params:  []string{"end_date", "format", "namespaces_limit", "start_date"},
		Filters: []string{"category", "cluster", "cluster_uuid", "engine", "idle_state", "project", "stale", "term"},
		Tags:    true,
		Note:    "filter[cluster] resolves the path identity (include), so a second, different cluster is an ambiguous request (400); the namespaces[] slice narrows by the same namespace filters as /namespaces",
	},
	"GET /api/cost-management/v1/recommendations/openshift/fleet-heatmap": {
		Params:  []string{"metric"},
		Filters: []string{"cluster", "engine", "term"},
	},
	"GET /api/cost-management/v1/recommendations/openshift/settings/capabilities": {Note: "static capability metadata; no query parameters are read"},
	"GET /api/cost-management/v1/recommendations/openshift/containers/:recommendation-id/oom-timeline": {
		Params: []string{"end_date", "start_date"},
	},
	"GET /api/cost-management/v1/recommendations/openshift/quota/:quota-id/trend": {
		Params: []string{"end_date", "start_date"},
	},
	"GET /api/cost-management/v1/recommendations/openshift/settings/terms": {
		Params: []string{"recommendation_type"},
	},
	"GET /api/cost-management/v1/recommendations/openshift/settings/idle-detection":  {Note: "settings reader: path parameters only, no query parameters"},
	"GET /api/cost-management/v1/recommendations/openshift/settings/quota":           {Note: "settings reader: path parameters only, no query parameters"},
	"GET /api/cost-management/v1/recommendations/openshift/settings/cluster-quota":   {Note: "settings reader: path parameters only, no query parameters"},
	"GET /api/cost-management/v1/recommendations/openshift/settings/vm":              {Note: "settings reader: path parameters only, no query parameters"},
	"GET /api/cost-management/v1/recommendations/openshift/settings/vm/terms":        {Note: "settings reader: path parameters only, no query parameters"},
	"GET /api/cost-management/v1/recommendations/openshift/settings/hcp-correlation": {Note: "settings reader: path parameters only, no query parameters"},
	"GET /api/cost-management/v1/recommendations/openshift/settings/thresholds": {
		Params: []string{"recommendation_type"},
	},
	"GET /api/cost-management/v1/recommendations/openshift/settings/snapshot":       {Note: "settings reader: path parameters only, no query parameters"},
	"GET /api/cost-management/v1/recommendations/openshift/settings/container":      {Note: "settings reader: path parameters only, no query parameters"},
	"GET /api/cost-management/v1/recommendations/openshift/settings/namespace":      {Note: "settings reader: path parameters only, no query parameters"},
	"GET /api/cost-management/v1/recommendations/openshift/settings/node":           {Note: "settings reader: path parameters only, no query parameters"},
	"GET /api/cost-management/v1/recommendations/openshift/settings/gpu":            {Note: "settings reader: path parameters only, no query parameters"},
	"GET /api/cost-management/v1/recommendations/openshift/settings/pvc":            {Note: "settings reader: path parameters only, no query parameters"},
	"GET /api/cost-management/v1/recommendations/openshift/settings/business-hours": {Note: "settings reader: path parameters only, no query parameters"},
	"GET /api/cost-management/v1/recommendations/openshift/settings/business-hours/effective": {
		Params: []string{"cluster_id", "namespace"},
	},
	"GET /api/cost-management/v1/recommendations/openshift/settings/business-hours/clusters/:cluster_id":                       {Note: "settings reader: path parameters only, no query parameters"},
	"GET /api/cost-management/v1/recommendations/openshift/settings/business-hours/clusters/:cluster_id/namespaces/:namespace": {Note: "settings reader: path parameters only, no query parameters"},
	"GET /api/cost-management/v1/recommendations/openshift/nodes": {
		Params:  []string{"after", "format", "limit", "offset", "order_by", "order_how"},
		Filters: []string{"category", "cluster", "engine", "instance_type", "machineset_name", "node", "term"},
		GroupBy: []string{"cluster"},
		Tags:    true,
	},
	"GET /api/cost-management/v1/recommendations/openshift/nodes/utilization": {
		Params:  []string{"after", "format", "limit", "offset", "order_by", "order_how"},
		Filters: []string{"category", "cluster", "engine", "instance_type", "machineset_name", "node", "term"},
		GroupBy: []string{"cluster"},
		Tags:    true,
	},
	"GET /api/cost-management/v1/recommendations/openshift/nodes/:node": {
		Params:  []string{"cluster", "cluster_uuid", "end_date", "include", "start_date"},
		Filters: []string{"cluster", "cluster_uuid", "engine", "term"},
	},
	"GET /api/cost-management/v1/recommendations/openshift/machinesets": {
		Params:  []string{"after", "cluster_uuid", "format", "limit", "machineset_name", "offset", "term"},
		Filters: []string{"cluster", "machineset_name", "term"},
	},
	"GET /api/cost-management/v1/recommendations/openshift/node/:id/hourly-utilization": {
		Params:  []string{"cluster", "cluster_uuid", "days", "term"},
		Filters: []string{"cluster", "cluster_uuid", "days", "term"},
	},
	"GET /api/cost-management/v1/recommendations/openshift/gpu": {Note: "fleet-wide GPU summary; no query parameters are read"},
	"GET /api/cost-management/v1/recommendations/openshift/gpu/timeslicing": {
		Params:  []string{"after", "format", "include", "limit", "offset", "order_by", "order_how"},
		Filters: []string{"cluster", "engine", "gpu_model", "node", "term"},
		GroupBy: []string{"cluster"},
		Tags:    true,
	},
	"GET /api/cost-management/v1/recommendations/openshift/gpu/timeslicing/history": {
		Params:  []string{"cluster", "cluster_id", "cluster_uuid", "gpu_model", "limit", "node_name", "offset", "order_by", "order_how", "term"},
		Filters: []string{"cluster", "cluster_uuid", "engine", "gpu_model", "node", "term"},
	},
	"GET /api/cost-management/v1/recommendations/openshift/gpu/timeslicing/:node": {
		Params:  []string{"cluster", "cluster_uuid", "include"},
		Filters: []string{"cluster", "cluster_uuid", "gpu_model", "term"},
		Tags:    true,
	},
	"GET /api/cost-management/v1/recommendations/openshift/gpu/mig": {
		Params:  []string{"after", "format", "limit", "offset", "order_by", "order_how"},
		Filters: []string{"cluster", "engine", "gpu_idle_state", "project", "term", "workload"},
		GroupBy: []string{"cluster", "namespace", "project"},
		Tags:    true,
	},
	"GET /api/cost-management/v1/recommendations/openshift/pvcs": {
		Params:  []string{"after", "format", "limit", "offset", "order_by", "order_how", "persistentvolumeclaim"},
		Filters: []string{"classification", "cluster", "engine", "project", "pvc_name", "recommendation_type", "storageclass", "term"},
		GroupBy: []string{"cluster", "namespace", "project"},
		Tags:    true,
	},
	"GET /api/cost-management/v1/recommendations/openshift/pvcs/detail": {
		Params:  []string{"cluster", "cluster_uuid", "include", "namespace", "persistentvolumeclaim", "pvc_name"},
		Filters: []string{"cluster", "cluster_uuid", "project"},
	},
	"GET /api/cost-management/v1/recommendations/openshift/quota": {
		Params:  []string{"after", "format", "limit", "offset", "order_by", "order_how"},
		Filters: []string{"cluster", "engine", "project", "quota_name", "recommendation_type", "resource_quota_name", "risk_level", "term"},
		GroupBy: []string{"cluster", "project"},
		Tags:    true,
	},
	"GET /api/cost-management/v1/recommendations/openshift/quota/detail": {
		Params:  []string{"cluster", "cluster_uuid", "include", "namespace", "quota_name"},
		Filters: []string{"cluster", "cluster_uuid", "engine", "project", "quota_name", "resource_quota_name", "term"},
	},
	"GET /api/cost-management/v1/recommendations/openshift/cluster-quota": {
		Params:  []string{"after", "format", "limit", "offset", "order_by", "order_how"},
		Filters: []string{"cluster", "cluster_quota_name", "cluster_resource_quota", "crq", "engine", "project", "recommendation_type", "risk_level", "term"},
		GroupBy: []string{"cluster"},
		Tags:    true,
	},
	"GET /api/cost-management/v1/recommendations/openshift/cluster-quota/detail": {
		Params:  []string{"cluster", "cluster_quota_name", "cluster_uuid", "include"},
		Filters: []string{"cluster", "cluster_quota_name", "cluster_resource_quota", "cluster_uuid", "crq", "engine", "term"},
	},
	"GET /api/cost-management/v1/recommendations/openshift/snapshots": {
		Params:  []string{"after", "format", "include", "limit", "offset", "order_by", "order_how", "source_pvc_name"},
		Filters: []string{"classification", "cluster", "engine", "project", "pvc_name", "recommendation_type", "term"},
		GroupBy: []string{"cluster", "namespace", "project"},
	},
	"GET /api/cost-management/v1/recommendations/openshift/snapshots/summary": {
		Params:  []string{"limit", "offset", "order_by", "order_how"},
		Filters: []string{"cluster", "engine", "project", "recommendation_type", "term"},
		GroupBy: []string{"cluster", "namespace", "project"},
	},
	"GET /api/cost-management/v1/recommendations/openshift/snapshots/age-distribution": {
		Params: []string{"bucket_boundaries"},
	},
	"GET /api/cost-management/v1/recommendations/openshift/snapshots/cost-by-type": {Note: "aggregate over the caller's snapshots; no query parameters are read"},
	"GET /api/cost-management/v1/recommendations/openshift/vm": {
		Params: []string{"after", "format", "limit", "offset", "order_by", "order_how"},
		Filters: []string{
			"category", "cluster", "confidence", "engine", "guest_agent_detected",
			"gpu_classification", "guest_os", "has_gpu", "is_abandoned", "is_idle",
			"is_network_bound", "is_oversized", "is_power_off_candidate", "node", "project",
			"term", "vm_name",
		},
		GroupBy: []string{"cluster", "namespace", "project"},
		Tags:    true,
	},
	"GET /api/cost-management/v1/recommendations/openshift/vm/detail": {
		Params:  []string{"cluster", "cluster_uuid", "engine", "include", "namespace", "vm_name"},
		Filters: []string{"cluster", "cluster_uuid", "term"},
	},
	"GET /api/cost-management/v1/recommendations/openshift/vms/:vm_name/history": {
		Params:  []string{"cluster", "cluster_id", "cluster_uuid", "engine", "format", "limit", "namespace", "offset", "vm_name"},
		Filters: []string{"cluster", "cluster_uuid", "project", "term"},
	},
	"GET /api/cost-management/v1/recommendations/openshift/instance-types": {
		// #979: the catalog is cluster-grain, so this is a one-cluster surface —
		// the identity spellings plus the three filter modes (see
		// query-parameters.md#cluster-filter).
		Params:  []string{"cluster", "cluster_uuid"},
		Filters: []string{"cluster", "cluster_uuid"},
	},
	"GET /api/cost-management/v1/recommendations/openshift/vm/hourly-activity": {
		Params:  []string{"cluster", "cluster_uuid", "days", "namespace", "term", "vm_name"},
		Filters: []string{"cluster", "cluster_uuid", "days", "project", "term", "vm_name"},
	},
	"GET /api/cost-management/v1/recommendations/openshift/hcp": {
		Params:  []string{"cpu-unit", "end_date", "format", "limit", "memory-unit", "offset", "order_by", "order_how", "start_date", "true-units"},
		Filters: []string{"cluster", "container", "engine", "hosted_cluster_id", "project", "scope", "stale", "term", "workload", "workload_type"},
		GroupBy: []string{"hosted_cluster_id", "namespace"},
	},
	"GET /api/cost-management/v1/recommendations/openshift/hcp/fleet-capacity": {
		Params:  []string{"cluster", "cluster_uuid"},
		Filters: []string{"cluster", "cluster_uuid"},
	},
	"GET /api/cost-management/v1/recommendations/openshift/hcp/fleet-capacity/history": {
		Params:  []string{"cluster", "cluster_uuid", "limit", "offset"},
		Filters: []string{"cluster", "cluster_uuid"},
	},
	"GET /api/cost-management/v1/recommendations/openshift/hcp/advisories": {Note: "advisory catalog; no query parameters are read"},
	"GET /api/cost-management/v1/recommendations/openshift/hcp/:recommendation-id": {
		Params:  []string{"cpu-unit", "include", "memory-unit", "true-units"},
		Filters: []string{"engine", "scope", "term"},
		Note:    "term and engine shape the response; scope selects the HCP scope of the lookup",
	},
	"PUT /api/cost-management/v1/recommendations/openshift/settings/terms": {
		Params: []string{"recommendation_type"},
	},
	"PUT /api/cost-management/v1/recommendations/openshift/settings/idle-detection":  {Note: "settings mutation: request body, no query parameters"},
	"PUT /api/cost-management/v1/recommendations/openshift/settings/quota":           {Note: "settings mutation: request body, no query parameters"},
	"PUT /api/cost-management/v1/recommendations/openshift/settings/cluster-quota":   {Note: "settings mutation: request body, no query parameters"},
	"PUT /api/cost-management/v1/recommendations/openshift/settings/vm":              {Note: "settings mutation: request body, no query parameters"},
	"PUT /api/cost-management/v1/recommendations/openshift/settings/vm/terms":        {Note: "settings mutation: request body, no query parameters"},
	"PUT /api/cost-management/v1/recommendations/openshift/settings/hcp-correlation": {Note: "settings mutation: request body, no query parameters"},
	"PUT /api/cost-management/v1/recommendations/openshift/settings/thresholds": {
		Params: []string{"recommendation_type"},
	},
	"PUT /api/cost-management/v1/recommendations/openshift/settings/snapshot":                                                  {Note: "settings mutation: request body, no query parameters"},
	"PUT /api/cost-management/v1/recommendations/openshift/settings/business-hours":                                            {Note: "settings mutation: request body, no query parameters"},
	"PUT /api/cost-management/v1/recommendations/openshift/settings/business-hours/clusters/:cluster_id":                       {Note: "settings mutation: request body, no query parameters"},
	"PUT /api/cost-management/v1/recommendations/openshift/settings/business-hours/clusters/:cluster_id/namespaces/:namespace": {Note: "settings mutation: request body, no query parameters"},
	"PUT /api/cost-management/v1/recommendations/openshift/settings/container":                                                 {Note: "settings mutation: request body, no query parameters"},
	"PUT /api/cost-management/v1/recommendations/openshift/settings/namespace":                                                 {Note: "settings mutation: request body, no query parameters"},
	"PUT /api/cost-management/v1/recommendations/openshift/settings/node":                                                      {Note: "settings mutation: request body, no query parameters"},
	"PUT /api/cost-management/v1/recommendations/openshift/settings/gpu":                                                       {Note: "settings mutation: request body, no query parameters"},
	"PUT /api/cost-management/v1/recommendations/openshift/settings/pvc":                                                       {Note: "settings mutation: request body, no query parameters"},
	"DELETE /api/cost-management/v1/recommendations/openshift/settings/terms": {
		Params: []string{"recommendation_type"},
	},
	"DELETE /api/cost-management/v1/recommendations/openshift/settings/idle-detection":  {Note: "settings mutation: request body, no query parameters"},
	"DELETE /api/cost-management/v1/recommendations/openshift/settings/quota":           {Note: "settings mutation: request body, no query parameters"},
	"DELETE /api/cost-management/v1/recommendations/openshift/settings/cluster-quota":   {Note: "settings mutation: request body, no query parameters"},
	"DELETE /api/cost-management/v1/recommendations/openshift/settings/vm":              {Note: "settings mutation: request body, no query parameters"},
	"DELETE /api/cost-management/v1/recommendations/openshift/settings/vm/terms":        {Note: "settings mutation: request body, no query parameters"},
	"DELETE /api/cost-management/v1/recommendations/openshift/settings/hcp-correlation": {Note: "settings mutation: request body, no query parameters"},
	"DELETE /api/cost-management/v1/recommendations/openshift/settings/thresholds": {
		Params: []string{"recommendation_type"},
	},
	"DELETE /api/cost-management/v1/recommendations/openshift/settings/snapshot":                                                  {Note: "settings mutation: request body, no query parameters"},
	"DELETE /api/cost-management/v1/recommendations/openshift/settings/snapshot/cost-rate":                                        {Note: "settings mutation: request body, no query parameters"},
	"DELETE /api/cost-management/v1/recommendations/openshift/settings/business-hours":                                            {Note: "settings mutation: request body, no query parameters"},
	"DELETE /api/cost-management/v1/recommendations/openshift/settings/business-hours/clusters/:cluster_id":                       {Note: "settings mutation: request body, no query parameters"},
	"DELETE /api/cost-management/v1/recommendations/openshift/settings/business-hours/clusters/:cluster_id/namespaces/:namespace": {Note: "settings mutation: request body, no query parameters"},
	"DELETE /api/cost-management/v1/recommendations/openshift/settings/container":                                                 {Note: "settings mutation: request body, no query parameters"},
	"DELETE /api/cost-management/v1/recommendations/openshift/settings/namespace":                                                 {Note: "settings mutation: request body, no query parameters"},
	"DELETE /api/cost-management/v1/recommendations/openshift/settings/node":                                                      {Note: "settings mutation: request body, no query parameters"},
	"DELETE /api/cost-management/v1/recommendations/openshift/settings/gpu":                                                       {Note: "settings mutation: request body, no query parameters"},
	"DELETE /api/cost-management/v1/recommendations/openshift/settings/pvc":                                                       {Note: "settings mutation: request body, no query parameters"},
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
