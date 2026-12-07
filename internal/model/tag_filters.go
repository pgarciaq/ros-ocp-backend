package model

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	database "github.com/redhatinsights/ros-ocp-backend/internal/db"
	"github.com/redhatinsights/ros-ocp-backend/internal/tags"
	"gorm.io/gorm"
)

// TagFiltersQueryKey stores parsed tag filters in the native list queryParams map.
const TagFiltersQueryKey = "__tag_filters__"

// TagFilter represents one tag key predicate. Multiple values use OR; multiple filters use AND.
// Exclude flips the predicate: rows carrying one of the values are dropped, while rows without
// the key at all are kept (koku's `exclude[tag:key]` contract).
type TagFilter struct {
	Key    string
	Values []string
	// Exclude marks an `exclude[tag:key]` predicate. Wildcard values are not
	// excludable (koku skips them), so an excluded "*" is a no-op.
	Exclude bool
}

// labelSummaryWindow returns the ADR-0353 month-snapped report-period window:
// periods whose report_period_start falls in [last_month_start,
// this_month_end] — the same window the api-mode push reads, so db mode and
// api mode see the same clusters. Period starts are month-aligned, so the
// half-open [lastMonthStart, nextMonthStart) is equivalent.
// Relocated to the tags package (#868): both this predicate and the db-mode
// tag catalog values consume it, and model imports tags (not the reverse).
func labelSummaryWindow() (time.Time, time.Time) {
	return tags.LabelSummaryWindow()
}

// tagFragmentBuilder builds SQL fragments with their bind arguments in one
// of two placeholder styles: gorm's "?" or pgx's "$N" (idx starts at the
// caller's next argument position).
type tagFragmentBuilder struct {
	args    []interface{}
	idx     int
	useGorm bool
}

func newGormTagFragmentBuilder() *tagFragmentBuilder {
	return &tagFragmentBuilder{useGorm: true}
}

// newPgxTagFragmentBuilder builds fragments for pgx's "$N" placeholders.
// nextPlaceholder is the position number the builder's FIRST placeholder
// must take (ph() pre-increments, so idx starts one below it).
func newPgxTagFragmentBuilder(nextPlaceholder int) *tagFragmentBuilder {
	return &tagFragmentBuilder{idx: nextPlaceholder - 1}
}

func (b *tagFragmentBuilder) ph() string {
	if b.useGorm {
		return "?"
	}
	b.idx++
	return fmt.Sprintf("$%d", b.idx)
}

func (b *tagFragmentBuilder) arg(v interface{}) {
	b.args = append(b.args, v)
}

// labelSummaryTagMatch builds the #815 db-mode tag-match fragment for one
// filter, correlated on the caller's cluster and namespace SQL expressions
// (which must render text: e.g. "ock.cluster_uuid::text", "ock.namespace").
//
// Source: Koku's two label-summary tables (the Tags API's and ADR-0353's
// push source), joined through the report period for the cluster — NOT
// reporting_ocptags_values, whose cluster/namespace arrays are rebuilt per
// summarization run and hold only the last-summarized cluster for any
// shared key/value (#815). The month-snapped window mirrors the push's, so
// a cluster keeps matching while one of its periods is in the window.
//
// The enabledtagkeys EXISTS (folded per the owner's #815 comment) makes a
// disabled key stop matching immediately — today db mode keeps matching
// until the next summarization purges the label rows.
//
// A summary row's values are an array per (key, period, namespace, node);
// the namespace matches when any node's row in any window period carries a
// requested value — the same union-then-match the push performs.
func (b *tagFragmentBuilder) labelSummaryTagMatch(schema, clusterRef, nsRef string, f TagFilter) string {
	podTable := pgx.Identifier{schema, "reporting_ocpusagepodlabel_summary"}.Sanitize()
	volTable := pgx.Identifier{schema, "reporting_ocpstoragevolumelabel_summary"}.Sanitize()
	periodTable := pgx.Identifier{schema, "reporting_ocpusagereportperiod"}.Sanitize()
	etkTable := pgx.Identifier{schema, "reporting_enabledtagkeys"}.Sanitize()

	winStart, winEnd := labelSummaryWindow()

	// summaryPredicate emits its own placeholders and arguments for every
	// occurrence — gorm's "?" binds one argument per occurrence, so a
	// placeholder cannot be shared between the pod and storage EXISTS
	// (pgx's "$N" could repeat, but one style must serve both).
	summaryPredicate := func(table string) string {
		keyPH := b.ph()
		b.arg(f.Key)

		valueClause := ""
		if len(f.Values) != 1 || f.Values[0] != "*" {
			parts := make([]string, len(f.Values))
			for i, v := range f.Values {
				ph := b.ph()
				b.arg(v)
				parts[i] = fmt.Sprintf("%s = ANY(ls.values)", ph)
			}
			valueClause = "AND (" + strings.Join(parts, " OR ") + ")"
		}

		// Window bounds bind as DATE strings with explicit ::date casts —
		// comparing a bound timestamptz against the DATE column would shift
		// the boundary under a non-UTC session TimeZone (#815 review).
		winStartPH := b.ph()
		b.arg(winStart.Format("2006-01-02"))
		winEndPH := b.ph()
		b.arg(winEnd.Format("2006-01-02"))

		return fmt.Sprintf(`EXISTS (
				SELECT 1
				FROM %s ls
				JOIN %s rp ON rp.id = ls.report_period_id
				WHERE ls.key = %s
				  AND ls.namespace = %s
				  %s
				  AND rp.cluster_id = %s
				  AND rp.report_period_start >= %s::date
				  AND rp.report_period_start < %s::date
			)`, table, periodTable, keyPH, nsRef, valueClause, clusterRef, winStartPH, winEndPH)
	}

	// Build the summary predicates FIRST: the builder appends bind arguments
	// in placeholder order, and Go evaluates fmt.Sprintf's arguments (the
	// summaryPredicate calls) only when the return statement runs —
	// generating etk's placeholder before them would append its argument
	// first and scramble every bind after it.
	podPredicate := summaryPredicate(podTable)
	volPredicate := summaryPredicate(volTable)

	etkPH := b.ph()
	b.arg(f.Key)

	// provider_type scope (#815 review P2): Cost Management enables tag keys
	// per provider type — an OCP-disabled key with an AWS-enabled row of the
	// same name must not keep matching. Koku's own label-summary SQL and
	// ROS's DBTagProvider both scope the same way.
	etkTypePH := b.ph()
	b.arg("OCP")

	return fmt.Sprintf(`((%s OR %s) AND EXISTS (
			SELECT 1 FROM %s etk WHERE etk.key = %s AND etk.enabled AND etk.provider_type = %s
		))`,
		podPredicate, volPredicate, etkTable, etkPH, etkTypePH)
}

// ParseTagFilters parses repeated legacy ?tag= query values (key:value, key:*).
func ParseTagFilters(raw []string) ([]TagFilter, error) {
	filters := make([]TagFilter, 0, len(raw))
	for _, item := range raw {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		key, value, ok := parseLegacyTagFilter(item)
		if !ok {
			return nil, fmt.Errorf("invalid tag filter %q: expected key:value", item)
		}
		filters = append(filters, TagFilter{Key: key, Values: []string{value}})
	}
	return filters, nil
}

// tagFilterKeyForms lists the key spellings the query gate accepts (ADR-0227
// keeps the gate lenient about tag keys and their spellings) with the
// direction each carries. `exact:` does not change tag semantics — tag values
// are matched exactly already — so it folds into its base direction; only the
// `exclude[` family turns the predicate subtractive.
var tagFilterKeyForms = []struct {
	prefix  string
	exclude bool
}{
	{"filter[tag:", false},
	{"filter[exact:tag:", false},
	{"exclude[tag:", true},
	{"exclude[exact:tag:", true},
}

// splitTagFilterKey resolves one query key to its direction and tag key.
// ok is false for keys outside every accepted spelling.
func splitTagFilterKey(key string) (exclude bool, tagKey string, ok bool) {
	if !strings.HasSuffix(key, "]") {
		return false, "", false
	}
	inner := key[:len(key)-1]
	for _, form := range tagFilterKeyForms {
		if strings.HasPrefix(inner, form.prefix) {
			return form.exclude, strings.TrimSpace(inner[len(form.prefix):]), true
		}
	}
	return false, "", false
}

// ParseKokuTagFilterParams parses the tag family in every spelling the gate
// accepts: ?filter[tag:key]=value1,value2 (include), ?filter[exact:tag:key]=…
// (same, equality is the tag matcher's only mode), and their ?exclude[
// counterparts. Reading only `filter[tag:` made exclude and exact parameters
// pass the gate and filter nothing (#1120) — the #1030 failure mode.
func ParseKokuTagFilterParams(queryParams map[string][]string) ([]TagFilter, error) {
	filters := make([]TagFilter, 0)
	for key, values := range queryParams {
		exclude, tagKey, ok := splitTagFilterKey(key)
		if !ok {
			continue
		}
		if tagKey == "" {
			return nil, fmt.Errorf("invalid tag filter key %q", key)
		}
		var tagValues []string
		for _, rawValue := range values {
			for _, part := range strings.Split(rawValue, ",") {
				part = strings.TrimSpace(part)
				if part != "" {
					tagValues = append(tagValues, part)
				}
			}
		}
		if len(tagValues) == 0 {
			return nil, fmt.Errorf("tag filter %q requires at least one value", key)
		}
		filters = append(filters, TagFilter{Key: tagKey, Values: tagValues, Exclude: exclude})
	}
	return filters, nil
}

// MergeTagFilters combines filters with the same key and direction by
// unioning values. An exclude never merges into an include: the two carry
// opposite predicates.
func MergeTagFilters(filters []TagFilter) []TagFilter {
	if len(filters) == 0 {
		return nil
	}
	type mergeKey struct {
		key     string
		exclude bool
	}
	merged := make(map[mergeKey][]string, len(filters))
	order := make([]mergeKey, 0, len(filters))
	for _, filter := range filters {
		if filter.Key == "" || len(filter.Values) == 0 {
			continue
		}
		mk := mergeKey{key: filter.Key, exclude: filter.Exclude}
		if _, ok := merged[mk]; !ok {
			order = append(order, mk)
		}
		merged[mk] = appendUnique(merged[mk], filter.Values...)
	}
	out := make([]TagFilter, 0, len(order))
	for _, mk := range order {
		out = append(out, TagFilter{Key: mk.key, Values: merged[mk], Exclude: mk.exclude})
	}
	return out
}

// splitTagFilterDirections separates the two predicate polarities every apply
// site needs. Wildcard excludes are dropped: koku skips them, because "exclude
// every row carrying the key" has no defined meaning there.
func splitTagFilterDirections(filters []TagFilter) (include, exclude []TagFilter) {
	for _, f := range filters {
		if f.Key == "" || len(f.Values) == 0 {
			continue
		}
		if !f.Exclude {
			include = append(include, f)
			continue
		}
		if len(f.Values) == 1 && f.Values[0] == "*" {
			continue
		}
		exclude = append(exclude, f)
	}
	return include, exclude
}

func appendUnique(existing []string, values ...string) []string {
	seen := make(map[string]struct{}, len(existing))
	for _, value := range existing {
		seen[value] = struct{}{}
	}
	for _, value := range values {
		if _, ok := seen[value]; ok {
			continue
		}
		seen[value] = struct{}{}
		existing = append(existing, value)
	}
	return existing
}

func parseLegacyTagFilter(raw string) (key, value string, ok bool) {
	idx := strings.Index(raw, ":")
	if idx <= 0 {
		return "", "", false
	}
	key = strings.TrimSpace(raw[:idx])
	value = strings.TrimSpace(raw[idx+1:])
	if key == "" {
		return "", "", false
	}
	return key, value, true
}

// TagFiltersFromParams returns tag filters when the feature is enabled; otherwise nil.
func TagFiltersFromParams(queryParams map[string]interface{}) []TagFilter {
	if !config.TagsFeatureEnabled() {
		return nil
	}
	raw, ok := queryParams[TagFiltersQueryKey]
	if !ok {
		return nil
	}
	filters, ok := raw.([]TagFilter)
	if !ok {
		return nil
	}
	return filters
}

// ApplyTagFiltersToKeys adds tag predicates on org_container_keys.
// API source filters resolved_tags (push sync); DB source joins Koku tag summary tables at query time.
func ApplyTagFiltersToKeys(query *gorm.DB, orgID string, filters []TagFilter) *gorm.DB {
	if config.TagsSource() == "api" {
		return applyAPITagFiltersToKeys(query, filters)
	}
	return applyDBTagFiltersToKeys(query, orgID, filters)
}

// tagValueContainmentGorm builds the #814 D2 any-of predicate for one
// filter in both storage shapes: for each requested value v of key k,
// (tags @> {"k":["v"]}) OR (tags @> {"k":"v"}) — the array arm is jsonb
// containment ("v" ∈ the stored array, the post-#814 storage); the scalar
// arm matches legacy rows (the pre-#814 storage, until each org's next
// push — the D4 transition tolerance). column is the qualified jsonb
// column ("ock.resolved_tags" / "onk.resolved_tags"). Returns "" when no
// value survived marshaling.
func tagValueContainmentGorm(column string, f TagFilter) (string, []interface{}) {
	var clauses []string
	var args []interface{}
	for _, v := range f.Values {
		arrayPayload, err := json.Marshal(map[string][]string{f.Key: {v}})
		if err != nil {
			log.Warnf("tagValueContainmentGorm: skipping value %q: %v", v, err)
			continue
		}
		scalarPayload, err := json.Marshal(map[string]string{f.Key: v})
		if err != nil {
			log.Warnf("tagValueContainmentGorm: skipping value %q: %v", v, err)
			continue
		}
		clauses = append(clauses, "("+column+" @> ? OR "+column+" @> ?)")
		args = append(args, string(arrayPayload), string(scalarPayload))
	}
	if len(clauses) == 0 {
		return "", nil
	}
	return "(" + strings.Join(clauses, " OR ") + ")", args
}

// tagKeyExistsGorm builds the api-mode wildcard predicate: "this tag key is
// present on the row, whatever its value". It MUST be the function form.
// gorm treats every "?" in a predicate string as a bind placeholder, so the
// jsonb key-existence operator cannot be spelled here: "column ? ?" makes
// gorm bind the operator's left operand and leave the second "?" literal,
// rendering "column $2 ?" — a statement that fails at execution time (#872).
//
// jsonb_exists(col, ?) is the function form of that operator: same meaning,
// one bind, and no character gorm can mistake for a placeholder. It has no
// GIN path of its own (the operator does), which costs nothing here — every
// caller is already org-scoped by the primary-key prefix, and the wildcard
// arm is non-selective by definition (#872 measured the org index winning
// either way).
//
// column is the qualified jsonb column ("ock.resolved_tags" /
// "onk.resolved_tags").
func tagKeyExistsGorm(column string) string {
	return "jsonb_exists(" + column + ", ?)"
}

// applyAPITagFiltersToKeys applies api-mode (resolved_tags) filters.
// #814: values are stored as sorted arrays; see tagValueContainmentGorm
// for the both-shapes match.
func applyAPITagFiltersToKeys(query *gorm.DB, filters []TagFilter) *gorm.DB {
	include, exclude := splitTagFilterDirections(filters)
	for _, f := range include {
		if len(f.Values) == 1 && f.Values[0] == "*" {
			query = query.Where(tagKeyExistsGorm("ock.resolved_tags"), f.Key)
			continue
		}
		pred, args := tagValueContainmentGorm("ock.resolved_tags", f)
		if pred == "" {
			continue
		}
		query = query.Where(pred, args...)
	}
	for _, f := range exclude {
		pred, args := tagValueContainmentGorm("ock.resolved_tags", f)
		if pred == "" {
			continue
		}
		// COALESCE keeps rows whose resolved_tags is NULL (nothing pushed yet):
		// NOT (NULL) is NULL, and a WHERE NULL drops the row.
		query = query.Where("NOT COALESCE("+pred+", false)", args...)
	}
	return query
}

func applyDBTagFiltersToKeys(query *gorm.DB, orgID string, filters []TagFilter) *gorm.DB {
	schema, err := tags.TenantSchema(orgID)
	if err != nil {
		log.Warnf("ApplyTagFiltersToKeys: invalid org_id %q: %v", orgID, err)
		return query
	}

	include, exclude := splitTagFilterDirections(filters)
	for _, f := range include {
		b := newGormTagFragmentBuilder()
		fragment := b.labelSummaryTagMatch(schema, "ock.cluster_uuid::text", "ock.namespace", f)
		query = query.Where(fragment, b.args...)
	}
	for _, f := range exclude {
		b := newGormTagFragmentBuilder()
		fragment := b.labelSummaryTagMatch(schema, "ock.cluster_uuid::text", "ock.namespace", f)
		// labelSummaryTagMatch is an EXISTS (never NULL), so plain negation
		// keeps the namespaces that carry no row for the key.
		query = query.Where("NOT "+fragment, b.args...)
	}
	return query
}

// ApplyTagFiltersToClusterNamespace restricts rows to cluster/namespace pairs that match tag predicates.
// clusterColumn and namespaceColumn must be safe SQL identifiers (e.g. "nr.cluster_uuid", "pvc.namespace").
func ApplyTagFiltersToClusterNamespace(query *gorm.DB, orgID string, filters []TagFilter, clusterColumn, namespaceColumn string) *gorm.DB {
	if len(filters) == 0 {
		return query
	}
	if config.TagsSource() == "api" {
		include, exclude := splitTagFilterDirections(filters)
		if len(include) > 0 {
			subq := database.GetDB().Table("org_container_keys ock").
				Select("1").
				Where("ock.org_id = ?", orgID).
				Where(clusterColumn + " = ock.cluster_uuid").
				Where(namespaceColumn + " = ock.namespace")
			subq = applyAPITagFiltersToKeys(subq, include)
			query = query.Where("EXISTS (?)", subq)
		}
		if len(exclude) > 0 {
			// A separate negated block: the include rows are already narrowed,
			// and folding the negation into the same EXISTS would ask for a row
			// that both matches and does not. The block itself must match
			// POSITIVELY — the single negation is the NOT EXISTS — so the
			// sub-filters go in with Exclude cleared.
			positive := make([]TagFilter, len(exclude))
			for i, f := range exclude {
				f.Exclude = false
				positive[i] = f
			}
			excludeSubq := database.GetDB().Table("org_container_keys ock").
				Select("1").
				Where("ock.org_id = ?", orgID).
				Where(clusterColumn + " = ock.cluster_uuid").
				Where(namespaceColumn + " = ock.namespace")
			excludeSubq = applyAPITagFiltersToKeys(excludeSubq, positive)
			query = query.Where("NOT EXISTS (?)", excludeSubq)
		}
		return query
	}
	return applyDBTagFiltersToClusterNamespace(query, orgID, filters, clusterColumn, namespaceColumn)
}

func applyDBTagFiltersToClusterNamespace(
	query *gorm.DB,
	orgID string,
	filters []TagFilter,
	clusterColumn, namespaceColumn string,
) *gorm.DB {
	schema, err := tags.TenantSchema(orgID)
	if err != nil {
		log.Warnf("ApplyTagFiltersToClusterNamespace: invalid org_id %q: %v", orgID, err)
		return query
	}

	include, exclude := splitTagFilterDirections(filters)
	for _, f := range include {
		b := newGormTagFragmentBuilder()
		fragment := b.labelSummaryTagMatch(schema, clusterColumn+"::text", namespaceColumn, f)
		query = query.Where(fragment, b.args...)
	}
	for _, f := range exclude {
		b := newGormTagFragmentBuilder()
		fragment := b.labelSummaryTagMatch(schema, clusterColumn+"::text", namespaceColumn, f)
		query = query.Where("NOT "+fragment, b.args...)
	}
	return query
}

// TagFilterExistsClause builds a parameterized EXISTS subquery for pgx handlers.
// nextArg is the next $N index (1-based). Returns empty clause when filters are disabled or empty.
func TagFilterExistsClause(orgID, clusterExpr, namespaceExpr string, filters []TagFilter, nextArg int) (clause string, args []interface{}, next int) {
	if len(filters) == 0 || !config.TagsFeatureEnabled() {
		return "", nil, nextArg
	}
	return composeExistsClauses(filters, nextArg, func(fs []TagFilter, next int) (string, []interface{}, int) {
		if config.TagsSource() == "api" {
			return tagFilterAPIExistsClause(orgID, clusterExpr, namespaceExpr, fs, next)
		}
		return tagFilterDBExistsClause(orgID, clusterExpr, namespaceExpr, fs, next)
	})
}

// existsBlockBuilder builds one EXISTS block for a filter direction.
type existsBlockBuilder func(filters []TagFilter, nextArg int) (string, []interface{}, int)

// composeExistsClauses ANDs one positive block with one negated block, each
// over its own filter direction. The negation must apply to the whole EXISTS:
// negating a column predicate inside it would evaluate NULL for rows that
// never carried the key and drop them — the opposite of what exclude means
// (koku keeps the no-key rows).
func composeExistsClauses(filters []TagFilter, nextArg int, build existsBlockBuilder) (string, []interface{}, int) {
	include, exclude := splitTagFilterDirections(filters)

	var blocks []string
	var args []interface{}
	idx := nextArg
	for _, dir := range []struct {
		filters []TagFilter
		negate  bool
	}{
		{filters: include},
		{filters: exclude, negate: true},
	} {
		if len(dir.filters) == 0 {
			continue
		}
		clause, blockArgs, next := build(dir.filters, idx)
		if clause == "" {
			continue
		}
		if dir.negate {
			clause = "NOT " + clause
		}
		blocks = append(blocks, clause)
		args = append(args, blockArgs...)
		idx = next
	}
	if len(blocks) == 0 {
		return "", nil, nextArg
	}
	return "(" + strings.Join(blocks, " AND ") + ")", args, idx
}

// tagValueContainmentPgx is the numbered-placeholder twin of
// tagValueContainmentGorm for raw pgx sites: same #814 D2 both-shapes
// any-of predicate, with $n::jsonb placeholders starting at startIdx.
// Returns the number of args emitted (0 when no value survived
// marshaling).
func tagValueContainmentPgx(f TagFilter, startIdx int) (string, []interface{}, int) {
	const column = "ock.resolved_tags"
	var clauses []string
	var args []interface{}
	idx := startIdx
	for _, v := range f.Values {
		arrayPayload, err := json.Marshal(map[string][]string{f.Key: {v}})
		if err != nil {
			log.Warnf("tagValueContainmentPgx: skipping value %q: %v", v, err)
			continue
		}
		scalarPayload, err := json.Marshal(map[string]string{f.Key: v})
		if err != nil {
			log.Warnf("tagValueContainmentPgx: skipping value %q: %v", v, err)
			continue
		}
		clauses = append(clauses, fmt.Sprintf("(%s @> $%d::jsonb OR %s @> $%d::jsonb)", column, idx, column, idx+1))
		args = append(args, string(arrayPayload), string(scalarPayload))
		idx += 2
	}
	if len(clauses) == 0 {
		return "", nil, 0
	}
	return "(" + strings.Join(clauses, " OR ") + ")", args, len(args)
}

func tagFilterAPIExistsClause(orgID, clusterExpr, namespaceExpr string, filters []TagFilter, nextArg int) (string, []interface{}, int) {
	args := []interface{}{orgID}
	idx := nextArg + 1
	inner := fmt.Sprintf(`EXISTS (
		SELECT 1 FROM org_container_keys ock
		WHERE ock.org_id = $%d
		  AND %s = ock.cluster_uuid`, nextArg, clusterExpr)
	if namespaceExpr != "" {
		inner += fmt.Sprintf(" AND %s = ock.namespace", namespaceExpr)
	}
	for _, f := range filters {
		if f.Key == "" || len(f.Values) == 0 {
			continue
		}
		if len(f.Values) == 1 && f.Values[0] == "*" {
			inner += fmt.Sprintf(" AND ock.resolved_tags ? $%d", idx)
			args = append(args, f.Key)
			idx++
			continue
		}
		pred, predArgs, n := tagValueContainmentPgx(f, idx)
		if n == 0 {
			continue
		}
		inner += " AND " + pred
		args = append(args, predArgs...)
		idx += n
	}
	inner += ")"
	return inner, args, idx
}

func tagFilterDBExistsClause(orgID, clusterExpr, namespaceExpr string, filters []TagFilter, nextArg int) (string, []interface{}, int) {
	schema, err := tags.TenantSchema(orgID)
	if err != nil {
		log.Warnf("TagFilterExistsClause: invalid org_id %q: %v", orgID, err)
		return "", nil, nextArg
	}
	args := []interface{}{}
	idx := nextArg
	// The inner ock.org_id predicate is defence in depth, not observable
	// behaviour: the summary predicates below run against this org's tenant
	// schema and reference the row only through (cluster_uuid, namespace), so
	// a foreign org's row with the same pair satisfies the EXISTS exactly when
	// this org's own row does. Removing it is an equivalent mutation no
	// fixture can detect (#1054) — unlike the api-mode builders, which read
	// the row's resolved_tags and therefore leak without it.
	inner := fmt.Sprintf(`EXISTS (
		SELECT 1 FROM org_container_keys ock
		WHERE ock.org_id = $%d
		  AND %s = ock.cluster_uuid`, idx, clusterExpr)
	if namespaceExpr != "" {
		inner += fmt.Sprintf(" AND %s = ock.namespace", namespaceExpr)
	}
	inner += `
		  AND `
	args = append(args, orgID)
	idx++

	b := newPgxTagFragmentBuilder(idx)
	fragments := make([]string, 0, len(filters))
	for _, f := range filters {
		if f.Key == "" || len(f.Values) == 0 {
			continue
		}
		fragments = append(fragments, b.labelSummaryTagMatch(schema, "ock.cluster_uuid::text", "ock.namespace", f))
	}
	if len(fragments) == 0 {
		return "", nil, nextArg
	}
	args = append(args, b.args...)
	inner += strings.Join(fragments, "\n		  AND ") + ")"
	return inner, args, b.idx + 1
}

// TagFilterExistsClauseForCommaSeparatedNamespaces matches rows when any namespace listed in a
// comma-separated namespaces column matches the tag predicates (cluster-quota recommendations).
func TagFilterExistsClauseForCommaSeparatedNamespaces(
	orgID, clusterExpr, namespacesExpr string,
	filters []TagFilter,
	nextArg int,
) (clause string, args []interface{}, next int) {
	if len(filters) == 0 || !config.TagsFeatureEnabled() {
		return "", nil, nextArg
	}
	return composeExistsClauses(filters, nextArg, func(fs []TagFilter, next int) (string, []interface{}, int) {
		if config.TagsSource() == "api" {
			return tagFilterAPIExistsClauseCommaNamespaces(orgID, clusterExpr, namespacesExpr, fs, next)
		}
		return tagFilterDBExistsClauseCommaNamespaces(orgID, clusterExpr, namespacesExpr, fs, next)
	})
}

func tagFilterAPIExistsClauseCommaNamespaces(
	orgID, clusterExpr, namespacesExpr string,
	filters []TagFilter,
	nextArg int,
) (string, []interface{}, int) {
	args := []interface{}{orgID}
	idx := nextArg + 1
	inner := fmt.Sprintf(`EXISTS (
		SELECT 1
		FROM unnest(string_to_array(COALESCE(%s, ''), ',')) AS member(ns),
		     org_container_keys ock
		WHERE ock.org_id = $%d
		  AND %s = ock.cluster_uuid
		  AND trim(both ' ' from member.ns) = ock.namespace`, namespacesExpr, nextArg, clusterExpr)
	for _, f := range filters {
		if f.Key == "" || len(f.Values) == 0 {
			continue
		}
		if len(f.Values) == 1 && f.Values[0] == "*" {
			inner += fmt.Sprintf(" AND ock.resolved_tags ? $%d", idx)
			args = append(args, f.Key)
			idx++
			continue
		}
		pred, predArgs, n := tagValueContainmentPgx(f, idx)
		if n == 0 {
			continue
		}
		inner += " AND " + pred
		args = append(args, predArgs...)
		idx += n
	}
	inner += ")"
	return inner, args, idx
}

func tagFilterDBExistsClauseCommaNamespaces(
	orgID, clusterExpr, namespacesExpr string,
	filters []TagFilter,
	nextArg int,
) (string, []interface{}, int) {
	schema, err := tags.TenantSchema(orgID)
	if err != nil {
		log.Warnf("TagFilterExistsClauseForCommaSeparatedNamespaces: invalid org_id %q: %v", orgID, err)
		return "", nil, nextArg
	}
	args := []interface{}{orgID}
	idx := nextArg + 1
	// Same defence-in-depth note as tagFilterDBExistsClause: the fragment is
	// evaluated in this org's schema and correlated only by cluster/namespace,
	// so this predicate is not mutation-observable (#1054).
	inner := fmt.Sprintf(`EXISTS (
		SELECT 1
		FROM unnest(string_to_array(COALESCE(%s, ''), ',')) AS member(ns),
		     org_container_keys ock
		WHERE ock.org_id = $%d
		  AND %s = ock.cluster_uuid
		  AND trim(both ' ' from member.ns) = ock.namespace
		  AND `, namespacesExpr, nextArg, clusterExpr)

	b := newPgxTagFragmentBuilder(idx)
	fragments := make([]string, 0, len(filters))
	for _, f := range filters {
		if f.Key == "" || len(f.Values) == 0 {
			continue
		}
		fragments = append(fragments, b.labelSummaryTagMatch(schema, "ock.cluster_uuid::text", "ock.namespace", f))
	}
	if len(fragments) == 0 {
		return "", nil, nextArg
	}
	args = append(args, b.args...)
	inner += strings.Join(fragments, "\n		  AND ") + ")"
	return inner, args, b.idx + 1
}
