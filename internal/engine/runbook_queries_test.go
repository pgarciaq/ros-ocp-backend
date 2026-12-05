package engine

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

// The runbook guard (#1080) checks the two things a copy/paste incident query
// depends on and that nothing else validates: the columns exist in the shipped
// schema, and the PromQL labels exist on the counters. Both defects it was
// written for shipped: `report_file_status.updated_at` does not exist, and two
// aggregations grouped by org/cluster labels the counters never carried.

var (
	fencedBlockRE   = regexp.MustCompile("(?ms)^\\s*```(\\w*)[ \t]*\\n(.*?)^\\s*```\\s*$")
	sqlCommentRE    = regexp.MustCompile(`--[^\n]*`)
	sqlStringLitRE  = regexp.MustCompile(`'(?:''|[^'])*'`)
	sqlCreateTagRE  = regexp.MustCompile(`(?is)\bCREATE\s+TABLE\b`)
	sqlTableRefRE   = regexp.MustCompile(`(?is)\b(?:FROM|JOIN|UPDATE|INSERT\s+INTO|DELETE\s+FROM)\s+(?:[a-z_][a-z0-9_]*\.)?([a-z_][a-z0-9_]*)`)
	sqlAliasRE      = regexp.MustCompile(`(?is)\bAS\s+([a-z_][a-z0-9_]*)`)
	sqlIdentRE      = regexp.MustCompile(`\b([a-z_][a-z0-9_]*)\b`)
	sqlCreateBodyRE = regexp.MustCompile(`(?is)\bCREATE\s+TABLE(?:\s+IF\s+NOT\s+EXISTS)?\s+(?:[a-z_][a-z0-9_]*\.)?([a-z_][a-z0-9_]*)\s*\(`)
	sqlAlterAddRE   = regexp.MustCompile(`(?is)\bALTER\s+TABLE\s+(?:IF\s+EXISTS\s+)?(?:[a-z_][a-z0-9_]*\.)?([a-z_][a-z0-9_]*)\s+([^;]+);`)
	sqlAddColumnRE  = regexp.MustCompile(`(?is)\bADD\s+COLUMN(?:\s+IF\s+NOT\s+EXISTS)?\s+([a-z_][a-z0-9_]*)`)
	sqlRenameColRE  = regexp.MustCompile(`(?is)\bRENAME\s+COLUMN\s+([a-z_][a-z0-9_]*)\s+TO\s+([a-z_][a-z0-9_]*)`)
	sqlColumnLineRE = regexp.MustCompile(`^\s*([a-z_][a-z0-9_]*)\s+`)
)

// sqlNonColumnWords are tokens that appear in a CREATE TABLE body but are not
// column names.
var sqlNonColumnWords = map[string]bool{
	"primary": true, "foreign": true, "unique": true, "constraint": true,
	"check": true, "exclude": true, "partition": true, "like": true,
	"using": true, "with": true,
}

// sqlKeywords are SQL syntax words the identifier scan must not treat as
// columns. Deliberately generous: a missing keyword is a false failure, a
// missing column is the bug this guard exists for.
var sqlKeywords = map[string]bool{}

func init() {
	for _, w := range strings.Fields(`
		select from where and or not in is null as on join left right inner outer full cross
		group by order desc asc limit offset count sum max min avg coalesce greatest least case
		when then else end distinct create table if exists partition of for values delete insert
		into update set returning true false like ilike between interval date time timestamp
		timestamptz numeric text integer bigint smallint boolean uuid jsonb json real double
		precision varchar character varying cascade drop schema primary key foreign references
		default constraint unique index concurrently using with without union all any some array
		exists function trigger returns begin declare language plpgsql do nothing conflict
		current_timestamp now to char current schema public pg_catalog lateral rows only window
		over filter rollback commit transaction analyze explain verbose select_prec upper lower
		round floor ceil length substring replace position cast trailing leading both extract
	`) {
		sqlKeywords[w] = true
	}
}

// runbookFiles are the operational runbooks whose queries an operator runs
// during an incident.
var runbookFiles = []string{
	"docs/operations/runbooks.md",
}

// schemaTables parses the up migrations into table → column set.
func schemaTables(t *testing.T) map[string]map[string]bool {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(testutil.MigrationsPath(), "*.up.sql"))
	require.NoError(t, err)
	require.NotEmpty(t, files)

	tables := map[string]map[string]bool{}
	addColumn := func(table, column string) {
		if tables[table] == nil {
			tables[table] = map[string]bool{}
		}
		tables[table][column] = true
	}

	for _, file := range files {
		raw, readErr := os.ReadFile(file) //nolint:gosec // G304: fixed migrations tree
		require.NoError(t, readErr)
		src := string(raw)

		for _, loc := range sqlCreateBodyRE.FindAllStringSubmatchIndex(src, -1) {
			table := strings.ToLower(src[loc[2]:loc[3]])
			body := parenBody(src, loc[1]-1)
			for _, line := range strings.Split(body, "\n") {
				m := sqlColumnLineRE.FindStringSubmatch(line)
				if m == nil || sqlNonColumnWords[m[1]] || sqlKeywords[m[1]] {
					continue
				}
				addColumn(table, m[1])
			}
		}
		for _, m := range sqlAlterAddRE.FindAllStringSubmatch(src, -1) {
			table := strings.ToLower(m[1])
			for _, add := range sqlAddColumnRE.FindAllStringSubmatch(m[2], -1) {
				addColumn(table, add[1])
			}
			for _, ren := range sqlRenameColRE.FindAllStringSubmatch(m[2], -1) {
				delete(tables[table], ren[1])
				addColumn(table, ren[2])
			}
		}
	}
	require.NotEmpty(t, tables, "no CREATE TABLE statements parsed from migrations")
	return tables
}

// parenBody returns the text inside the parenthesis starting at open.
func parenBody(src string, open int) string {
	depth := 0
	for i := open; i < len(src); i++ {
		switch src[i] {
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return src[open+1 : i]
			}
		}
	}
	return ""
}

// TestRunbookSQLIdentifiersResolve is the SQL half of #1080. Every identifier in
// a runbook query must be a column of a table the query names, unless the block
// targets a catalog view (information_schema, pg_stat_activity) or creates a
// table, where the shipped schema says nothing.
func TestRunbookSQLIdentifiersResolve(t *testing.T) {
	tables := schemaTables(t)

	checked := 0
	var violations []string
	for _, rel := range runbookFiles {
		raw, err := os.ReadFile(filepath.Join("..", "..", rel)) //nolint:gosec // G304: fixed docs tree
		require.NoError(t, err)
		for _, block := range fencedBlocks(string(raw), "sql") {
			if sqlCreateTagRE.MatchString(block.body) {
				continue
			}
			body := sqlStringLitRE.ReplaceAllString(sqlCommentRE.ReplaceAllString(block.body, " "), "''")
			// Catalog views describe the schema; the migrations say nothing
			// about their columns.
			if strings.Contains(body, "information_schema.") || strings.Contains(body, "pg_catalog.") {
				continue
			}
			refs := map[string]bool{}
			for _, m := range sqlTableRefRE.FindAllStringSubmatch(body, -1) {
				refs[m[1]] = true
			}
			if len(refs) == 0 || anyCatalogTable(refs) {
				continue
			}
			known := map[string]bool{}
			for table := range refs {
				for column := range tables[table] {
					known[column] = true
				}
			}
			// Aliases: `AS x` for projections and `FROM table alias` for
			// table references. Neither is a column.
			for _, m := range sqlAliasRE.FindAllStringSubmatch(body, -1) {
				known[m[1]] = true
			}
			for table := range refs {
				known[table] = true
				aliasRE := regexp.MustCompile(`(?is)\b(?:FROM|JOIN|UPDATE)\s+(?:[a-z_][a-z0-9_]*\.)?` + regexp.QuoteMeta(table) + `\s+(?:AS\s+)?([a-z_][a-z0-9_]*)`)
				for _, m := range aliasRE.FindAllStringSubmatch(body, -1) {
					if !sqlKeywords[m[1]] {
						known[m[1]] = true
					}
				}
			}
			checked++
			for _, tok := range sqlIdentRE.FindAllString(body, -1) {
				if sqlKeywords[tok] || known[tok] || isFunctionCall(body, tok) {
					continue
				}
				violations = append(violations, fmt.Sprintf("%s:%d  %q is not a column of %s (nor of any table in this query)", rel, block.line, tok, strings.Join(sortedKeys(refs), ", ")))
			}
		}
	}
	if checked < 5 {
		t.Fatalf("checked %d SQL block(s); expected at least 5 — the fenced-block parser stopped matching", checked)
	}
	if len(violations) > 0 {
		sort.Strings(violations)
		t.Fatalf("%d SQL identifier(s) in the runbooks do not resolve against migrations/*.up.sql:\n  %s\n\n"+
			"Point the query at a real column (report_file_status has created_at/started_at/completed_at and no updated_at), or add the column in a migration first.",
			len(violations), strings.Join(violations, "\n  "))
	}
	t.Logf("checked %d SQL block(s) against %d tables from the migrations", checked, len(tables))
}

// isFunctionCall reports whether tok appears as `tok(` in body.
func isFunctionCall(body, tok string) bool {
	return strings.Contains(strings.ToLower(body), strings.ToLower(tok)+"(")
}

func anyCatalogTable(refs map[string]bool) bool {
	for table := range refs {
		if strings.HasPrefix(table, "pg_") || strings.HasPrefix(table, "information_schema") {
			return true
		}
	}
	return false
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

type fencedBlock struct {
	line int
	body string
}

// fencedBlocks returns the fenced blocks with the given language tag.
func fencedBlocks(src, lang string) []fencedBlock {
	var out []fencedBlock
	for _, m := range fencedBlockRE.FindAllStringSubmatchIndex(src, -1) {
		if strings.ToLower(src[m[2]:m[3]]) != lang {
			continue
		}
		line := 1 + strings.Count(src[:m[0]], "\n")
		out = append(out, fencedBlock{line: line, body: src[m[4]:m[5]]})
	}
	return out
}

// metricDefinitionRE matches a Prometheus collector constructor; the label set
// follows the opts literal for a Vec.
var metricDefinitionRE = regexp.MustCompile(`(?:promauto|prometheus)\.New(?:Counter|Gauge|Histogram)(Vec)?\(`)

var (
	metricNameRE   = regexp.MustCompile(`Name:\s*"([a-z_][a-z0-9_]*)"`)
	metricLabelsRE = regexp.MustCompile(`\[\]string\{([^}]*)\}`)
	quotedRE       = regexp.MustCompile(`"([^"]+)"`)
	promqlByRE     = regexp.MustCompile(`\bby\s*\(([^)]*)\)`)
	promqlIdentRE  = regexp.MustCompile(`\b([a-z_][a-z0-9_]*)\b`)
)

// metricLabelSets parses the collector definitions in internal/, cmd/ and
// librobne/ into metric name → label set. Histograms also answer under their
// _bucket/_sum/_count child names; _bucket additionally carries "le".
func metricLabelSets(t *testing.T) map[string]map[string]bool {
	t.Helper()
	sets := map[string]map[string]bool{}
	roots := []string{filepath.Join("..", "..", "internal"), filepath.Join("..", "..", "cmd"), filepath.Join("..", "..", "librobne")}
	for _, root := range roots {
		err := filepath.Walk(root, func(path string, info os.FileInfo, walkErr error) error {
			if walkErr != nil || info.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return walkErr
			}
			raw, readErr := os.ReadFile(path) //nolint:gosec // G304: fixed source tree
			if readErr != nil {
				return readErr
			}
			src := string(raw)
			matches := metricDefinitionRE.FindAllStringSubmatchIndex(src, -1)
			for i, m := range matches {
				end := len(src)
				if i+1 < len(matches) {
					end = matches[i+1][0]
				}
				chunk := src[m[1]:end]
				name := metricNameRE.FindStringSubmatch(chunk)
				if name == nil {
					continue
				}
				labels := map[string]bool{}
				if m[2] != m[3] { // Vec constructor
					lm := metricLabelsRE.FindStringSubmatch(chunk)
					if lm == nil {
						t.Fatalf("%s: could not parse the label slice of %s; the metric parser would under-report labels", path, name[1])
					}
					for _, q := range quotedRE.FindAllStringSubmatch(lm[1], -1) {
						labels[q[1]] = true
					}
				}
				sets[name[1]] = labels
				base := strings.TrimSuffix(name[1], "_total")
				for _, suffix := range []string{"_bucket", "_sum", "_count"} {
					if strings.HasSuffix(name[1], "_seconds") || strings.HasSuffix(name[1], "_bytes") || base != name[1] {
						child := map[string]bool{"le": true}
						for l := range labels {
							child[l] = true
						}
						if _, exists := sets[name[1]+suffix]; !exists {
							sets[name[1]+suffix] = child
						}
					}
				}
			}
			return nil
		})
		require.NoError(t, err)
	}
	require.Greater(t, len(sets), 20, "parsed too few metric definitions; the source scan is broken")
	return sets
}

// TestRunbookPromQLLabelsExist is the PromQL half of #1080. Every label in a
// `by (...)` aggregation must be one the counter carries, or the aggregation
// silently returns empty labels — one cross-tenant series where the runbook
// promises a per-cluster split.
func TestRunbookPromQLLabelsExist(t *testing.T) {
	sets := metricLabelSets(t)

	checked := 0
	var violations []string
	for _, rel := range runbookFiles {
		raw, err := os.ReadFile(filepath.Join("..", "..", rel)) //nolint:gosec // G304: fixed docs tree
		require.NoError(t, err)
		for _, block := range fencedBlocks(string(raw), "promql") {
			for _, line := range strings.Split(block.body, "\n") {
				line = strings.TrimSpace(line)
				if line == "" || strings.HasPrefix(line, "#") {
					continue
				}
				by := promqlByRE.FindStringSubmatchIndex(line)
				if by == nil {
					continue
				}
				want := map[string]bool{}
				for _, label := range strings.Split(line[by[2]:by[3]], ",") {
					label = strings.TrimSpace(label)
					if label != "" {
						want[label] = true
					}
				}
				// The aggregation applies to the expression after `by (...)`.
				inner := line[by[1]:]
				var metric string
				for _, tok := range promqlIdentRE.FindAllString(inner, -1) {
					if _, known := sets[tok]; known {
						if metric != "" {
							metric = ""
							break
						}
						metric = tok
					}
				}
				if metric == "" {
					violations = append(violations, fmt.Sprintf("%s:%d  cannot resolve the metric aggregated by (…): %s", rel, block.line, line))
					continue
				}
				checked++
				var missing []string
				for label := range want {
					if !sets[metric][label] {
						missing = append(missing, label)
					}
				}
				if len(missing) > 0 {
					sort.Strings(missing)
					violations = append(violations, fmt.Sprintf("%s:%d  %s carries {%s}; the aggregation groups by %s", rel, block.line, metric, strings.Join(sortedKeys(sets[metric]), ", "), strings.Join(missing, ", ")))
				}
			}
		}
	}
	// The runbooks carry roughly a dozen label aggregations; fewer means the
	// block parser lost them.
	if checked < 6 {
		t.Fatalf("checked %d PromQL aggregation(s); expected at least 6 — the fenced-block parser stopped matching", checked)
	}
	if len(violations) > 0 {
		sort.Strings(violations)
		assert.Empty(t, violations, "%d PromQL aggregation(s) group by labels the metric does not carry", len(violations))
	}
	t.Logf("checked %d PromQL aggregation(s) against %d parsed metric name(s)", checked, len(sets))
}
