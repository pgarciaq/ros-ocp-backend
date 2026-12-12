package api

import (
	"fmt"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/redhatinsights/ros-ocp-backend/internal/api/queryparams"
)

// TestOpenAPI_DocumentedFiltersAreReadByTheHandler is #1193's guard B: every
// filter the document teaches is a filter the route's handler actually reads.
//
// Guards A and B are deliberately separate directions. Guard A joins the
// document to the route vocabulary; this one joins the document to the handler
// source. Neither alone is enough:
//
//   - A alone would keep a documented key alive as long as the vocabulary also
//     lists it, and the vocabulary is authored too — two documents agreeing is
//     not evidence that the handler reads the key.
//   - B alone would let a handler read a key the vocabulary omits, which the gate
//     then rejects at runtime.
//
// The failure this test exists for: a handler stops reading `filter[engine]`
// while the document and the vocabulary both keep teaching it. Then B names the
// route and the key. Before #1193 the equivalent check compared the document with
// itself and could not fail that way.
//
// Mutation: delete the `engine` read from a list handler (for example the
// MapQueryParameters filter list) — this names every operation that documents
// filter[engine] and was served by it.
func TestOpenAPI_DocumentedFiltersAreReadByTheHandler(t *testing.T) {
	spec := loadSpellingSpec(t)
	src := buildRouteSource(t)

	// Index the registration census by shape: the document names a path
	// parameter {recommendation-id} where a plugin registers ":recommendation-id".
	byShape := map[string][]string{}
	for key, handlers := range src.routes {
		method, path, ok := strings.Cut(key, " ")
		if !ok {
			continue
		}
		byShape[routeShape(method+" "+path)] = handlers
	}

	checked, verified := 0, 0
	var violations []string
	paths := make([]string, 0, len(spec.Paths))
	for path := range spec.Paths {
		paths = append(paths, path)
	}
	sort.Strings(paths)

	for _, specPath := range paths {
		for _, method := range []string{"get", "put", "post", "delete"} {
			if _, ok := spec.Paths[specPath][method]; !ok {
				continue
			}
			if _, ok := vocabRuleByShape(methodUpper(method), specPath); !ok {
				continue // outside the gated vocabulary
			}
			checked++
			op := methodUpper(method) + " " + specPath

			shape := routeShape(methodUpper(method) + " " + "/api/cost-management/v1" + specPath)
			handlers := byShape[shape]
			if len(handlers) == 0 {
				violations = append(violations, op+" is in the route vocabulary but no source registers it")
				continue
			}
			reads := src.readsAll(handlers)

			for _, name := range spec.queryParameterNames(t, method, specPath) {
				var field, family string
				switch {
				case strings.HasPrefix(name, "filter["):
					field, family = bracketField(name), "filter"
				case strings.HasPrefix(name, "exclude["):
					field, family = bracketField(name), "exclude"
				}
				if family == "" {
					continue
				}
				verified++
				if !filterReadByHandler(field, reads.filters) {
					violations = append(violations, fmt.Sprintf(
						"%s documents %s[%s], but no handler it registers reads that key (handlers: %s; reads: %s)",
						op, family, field, strings.Join(handlers, ", "), joinSortedKeys(reads.filters)))
				}
			}

			for _, name := range spec.queryParameterNames(t, method, specPath) {
				if !strings.HasPrefix(name, "group_by[") {
					continue
				}
				field := bracketField(name)
				verified++
				if !groupByReadByHandler(field, reads.groupBy) {
					violations = append(violations, fmt.Sprintf(
						"%s documents group_by[%s], but no handler it registers groups by that field (handlers: %s; group_by: %s)",
						op, field, strings.Join(handlers, ", "), joinSortedKeys(reads.groupBy)))
				}
			}
		}
	}

	// A documented filter that no handler reads is a promise the route does not
	// keep. Three such keys exist today on two operations (#1198); they are
	// pinned here rather than dropped from the document because dropping them
	// from the vocabulary would turn a silent no-op into a 400 for a spelling
	// that answers 200 today. The allowance is self-cleaning: if a key stops
	// being ineffective the entry must go, and a new ineffective key fails.
	allowance := map[string]string{
		"GET /recommendations/openshift/container filter[engine]": "#1198: the compat list maps only cluster/project/workload/workload_type/container",
		"GET /recommendations/openshift/container filter[term]":   "#1198: same mapper; the native list reads term in MapNativeQueryParameters",
		"GET /recommendations/openshift/hcp filter[engine]":       "#1198: GetHCPRecommendationSetList never calls listResponseOptions",
		"GET /recommendations/openshift/hcp filter[term]":         "#1198: same; /hcp/{recommendation-id} does read both",

		// Over-declared vocabulary rows: the gate accepts a bracket key the
		// handler never reads, so a client gets 200 and unfiltered rows. Two
		// exist per operation on some of these. Dropping them from the
		// vocabulary is the honest fix, but it turns 200 into 400 and these
		// keys travel through the ROS UI's shared list plumbing, so the
		// contract change waits on #1199.
		"GET /recommendations/openshift/snapshots filter[engine]":               "#1199: GetSnapshotRecommendations reads classification/cluster/project/pvc_name/recommendation_type",
		"GET /recommendations/openshift/snapshots filter[term]":                 "#1199: same; the snapshot classifier has no term windows",
		"GET /recommendations/openshift/snapshots/summary filter[engine]":       "#1199: GetSnapshotSummary reads cluster/project/recommendation_type",
		"GET /recommendations/openshift/snapshots/summary filter[term]":         "#1199: same",
		"GET /recommendations/openshift/quality filter[term]":                   "#1199: GetRecommendationQuality reads engine but not term",
		"GET /recommendations/openshift/quality/containers filter[term]":        "#1199: same handler",
		"GET /recommendations/openshift/quality/gpu filter[term]":               "#1199: GetGPUMIGRecommendationQuality reads engine but not term",
		"GET /recommendations/openshift/quality/pvcs filter[term]":              "#1199: GetPVCRecommendationQuality reads engine but not term",
		"GET /recommendations/openshift/quality/snapshots filter[engine]":       "#1199: GetSnapshotRecommendationQuality reads cluster/snapshot_name",
		"GET /recommendations/openshift/quality/snapshots filter[term]":         "#1199: same",
		"GET /recommendations/openshift/quality/vms filter[term]":               "#1199: GetVMRecommendationQuality reads engine but not term",
		"GET /recommendations/openshift/pvcs filter[engine]":                    "#1199: GetPVCRecommendations loads the pvc term table but reads no engine",
		"GET /recommendations/openshift/gpu/mig filter[engine]":                 "#1199: GetGPUMIGRecommendations reads term but no engine",
		"GET /recommendations/openshift/gpu/timeslicing filter[engine]":         "#1199: GetNodeRecommendations reads term but no engine",
		"GET /recommendations/openshift/gpu/timeslicing/history filter[engine]": "#1199: reads term but no engine",
	}
	seen := map[string]bool{}
	kept := violations[:0]
	for _, violation := range violations {
		key, allowanceKey := ineffectiveKey(violation)
		if allowanceKey {
			if _, allowed := allowance[key]; allowed {
				seen[key] = true
				continue
			}
		}
		kept = append(kept, violation)
	}
	violations = kept
	allowed := make([]string, 0, len(allowance))
	for key := range allowance {
		allowed = append(allowed, key)
	}
	sort.Strings(allowed)
	for _, key := range allowed {
		if !seen[key] {
			violations = append(violations, fmt.Sprintf(
				"%s is no longer an ineffective filter, so its allowance entry must be deleted (%s)",
				key, allowance[key]))
		}
	}

	// An empty join must not read as a clean document.
	if checked < 40 {
		t.Fatalf("joined only %d documented operations against handler sources; the census collapsed", checked)
	}
	if verified < 150 {
		t.Fatalf("verified only %d documented filter/group_by keys against handler reads; the join collapsed", verified)
	}
	sort.Strings(violations)
	if len(violations) > 0 {
		t.Fatalf("%d documented filter(s) the handler does not read:\n  %s\n\n"+
			"A filter the handler does not read is documented but has no effect. Add the read to the "+
			"handler, or remove the parameter from openapi.json (#1193).",
			len(violations), strings.Join(violations, "\n  "))
	}
}

// ineffectiveKey renders a violation as "OP family[field]" so the allowance above
// can name the exact promise, and reports whether the violation is of that shape.
func ineffectiveKey(violation string) (string, bool) {
	op, rest, ok := strings.Cut(violation, " documents ")
	if !ok {
		return "", false
	}
	spelling, _, ok := strings.Cut(rest, ",")
	if !ok {
		return "", false
	}
	return op + " " + spelling, true
}

// filterReadByHandler reports whether a documented filter field is satisfied by
// one of the handler's reads. A read of a canonical name covers its aliases:
// queryparams.FilterParamNames maps cluster -> cluster_uuid and project ->
// namespace, and IncludeValues reads every alias, so documenting filter[namespace]
// on a handler that reads "project" is honest.
func filterReadByHandler(field string, reads map[string]bool) bool {
	if field == tagFamilyField {
		for read := range reads {
			if read == "tag" || strings.HasPrefix(read, "tag:") {
				return true
			}
		}
		return false
	}
	for read := range reads {
		if read == field || slices.Contains(queryparams.FilterParamNames(read), field) {
			return true
		}
	}
	return false
}

// groupByReadByHandler reports whether a documented group_by field is read.
// Group_by has no alias table: a handler groups by the field it names, except
// that any concrete tag key is served by the tag reader.
func groupByReadByHandler(field string, reads map[string]bool) bool {
	if field == tagFamilyField {
		return reads["tag:*"] || reads["tag"]
	}
	return reads[field]
}

// joinSortedKeys renders a read set deterministically for a failure message.
func joinSortedKeys(set map[string]bool) string {
	keys := make([]string, 0, len(set))
	for key := range set {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	if len(keys) == 0 {
		return "none"
	}
	return strings.Join(keys, ", ")
}
