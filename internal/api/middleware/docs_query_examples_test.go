package middleware

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/api/queryvocab"
)

// TestDocsQueryFilterExamplesPassGate is the #1058 guard for the corrected
// filter examples. The page taught `filter[project]` on
// /recommendations/openshift/workloads, a route that does not exist, so the
// example was a 404 before the key gate (#961) could even judge the key. A
// documented request must resolve to a registered, vocabulary-modelled route and
// pass the same key gate a client's request does.

// docsFencedBlock matches a fenced code block body; the capture is the body.
var docsFencedBlock = regexp.MustCompile("(?ms)^```[a-zA-Z]*[ \t]*\\n(.*?)^```")

// docsRequestLine matches the first line of a documented HTTP request.
var docsRequestLine = regexp.MustCompile(`^(GET|POST|PUT|DELETE|PATCH)\s+(/\S*)$`)

// docsCensusRequestPrefix recognizes a request-shaped line even when trailing
// tokens make it non-canonical. The census must see those forms so they cannot
// disappear from both sides of the parser/census comparison.
var docsCensusRequestPrefix = regexp.MustCompile(`(?i)^(GET|POST|PUT|DELETE|PATCH)\s+(/\S*)`)

// docsListPrefix matches a Markdown list marker at the start of a line.
var docsListPrefix = regexp.MustCompile(`^(?:[-*+]|\d+[.)])[ \t]+`)

// docsTaskPrefix matches the checkbox left after a GitHub task-list marker.
var docsTaskPrefix = regexp.MustCompile(`^\[[ xX]\][ \t]+`)

const minCanonicalAPIExamples = 11

// docsCensusRequest is one absolute API request found by the independent
// fenced-block census. canonical means the strict parser can see it too.
type docsCensusRequest struct {
	line      int
	method    string
	path      string
	canonical bool
	reason    string
}

// docsExampleCensus is the independent accounting of request forms. Unsupported
// curl forms are recorded separately: they are examples, but not requests the
// strict parser is allowed to accept.
type docsExampleCensus struct {
	requests    []docsCensusRequest
	unsupported []string
}

// docsFenceLine describes a Markdown fence after removing indentation and
// blockquote/list container prefixes.
type docsFenceLine struct {
	marker    byte
	length    int
	rest      string
	canonical bool
	reason    string
}

// parseDocsFenceLine recognizes backtick and tilde fences with optional
// indentation and container prefixes. canonical is deliberately narrower than
// Markdown: it is true only for the column-0 backtick form docsFencedBlock can
// parse, so every other fenced request is a census-visible divergence.
func parseDocsFenceLine(line string) (docsFenceLine, bool) {
	i := 0
	var reasons []string
	for i < len(line) && (line[i] == ' ' || line[i] == '\t') {
		i++
	}
	if i > 0 {
		reasons = append(reasons, "indented fence")
	}

	for {
		switch {
		case i < len(line) && line[i] == '>':
			reasons = append(reasons, "blockquote-wrapped fence")
			i++
			if i < len(line) && (line[i] == ' ' || line[i] == '\t') {
				i++
			}
		case i+1 < len(line) && (line[i] == '-' || line[i] == '*' || line[i] == '+') &&
			(line[i+1] == ' ' || line[i+1] == '\t'):
			reasons = append(reasons, "list-wrapped fence")
			i += 2
			for i < len(line) && (line[i] == ' ' || line[i] == '\t') {
				i++
			}
		default:
			j := i
			for j < len(line) && line[j] >= '0' && line[j] <= '9' {
				j++
			}
			if j > i && j+1 < len(line) && (line[j] == '.' || line[j] == ')') &&
				(line[j+1] == ' ' || line[j+1] == '\t') {
				reasons = append(reasons, "list-wrapped fence")
				i = j + 2
				for i < len(line) && (line[i] == ' ' || line[i] == '\t') {
					i++
				}
				continue
			}
			goto containersDone
		}
	}

containersDone:
	if i >= len(line) || (line[i] != '`' && line[i] != '~') {
		return docsFenceLine{}, false
	}
	marker := line[i]
	j := i
	for j < len(line) && line[j] == marker {
		j++
	}
	if j-i < 3 {
		return docsFenceLine{}, false
	}
	rest := line[j:]
	if marker == '~' {
		reasons = append(reasons, "tilde fence")
	}
	if marker == '`' && !strictDocsFenceInfo(rest) {
		reasons = append(reasons, "non-canonical fence info string")
	}

	return docsFenceLine{
		marker:    marker,
		length:    j - i,
		rest:      rest,
		canonical: len(reasons) == 0,
		reason:    strings.Join(reasons, ", "),
	}, true
}

// strictDocsFenceInfo mirrors docsFencedBlock's info-string grammar: an
// optional ASCII language followed only by spaces or tabs.
func strictDocsFenceInfo(rest string) bool {
	i := 0
	for i < len(rest) && ((rest[i] >= 'a' && rest[i] <= 'z') || (rest[i] >= 'A' && rest[i] <= 'Z')) {
		i++
	}
	for i < len(rest) && (rest[i] == ' ' || rest[i] == '\t') {
		i++
	}
	return i == len(rest)
}

// unwrapDocsCensusLine removes Markdown containers that can hide a request from
// the strict whole-line parser. It reports whether any wrapper was present.
func unwrapDocsCensusLine(raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	wrapped := false
	for s != "" {
		if strings.HasPrefix(s, ">") {
			s = strings.TrimSpace(s[1:])
			wrapped = true
			continue
		}
		if loc := docsListPrefix.FindStringIndex(s); loc != nil {
			s = strings.TrimSpace(s[loc[1]:])
			wrapped = true
			continue
		}
		if loc := docsTaskPrefix.FindStringIndex(s); loc != nil {
			s = strings.TrimSpace(s[loc[1]:])
			wrapped = true
			continue
		}
		if strings.HasPrefix(s, "$ ") {
			s = strings.TrimSpace(s[2:])
			wrapped = true
			continue
		}
		if s[0] == '`' {
			run := 0
			for run < len(s) && s[run] == '`' {
				run++
			}
			if run > 0 {
				// A code span ends at its next matching backtick run; text
				// after it is annotation, not a reason to lose the request.
				if end := strings.Index(s[run:], strings.Repeat("`", run)); end >= 0 {
					s = strings.TrimSpace(s[run : run+end])
					wrapped = true
					continue
				}
			}
		}
		break
	}
	return s, wrapped
}

// censusDocsAPIExamples independently scans every fenced block, including
// indented/list/blockquote fences the strict parser cannot see. Inline prose is
// excluded because only lines inside a fence are examined.
func censusDocsAPIExamples(src string) docsExampleCensus {
	lines := strings.Split(src, "\n")
	var census docsExampleCensus
	inFence := false
	var open docsFenceLine

	for i, raw := range lines {
		lineNo := i + 1
		if !inFence {
			if fence, ok := parseDocsFenceLine(raw); ok {
				inFence = true
				open = fence
			}
			continue
		}

		if fence, ok := parseDocsFenceLine(raw); ok && fence.marker == open.marker &&
			fence.length >= open.length && strings.TrimSpace(fence.rest) == "" {
			inFence = false
			continue
		}

		text, wrapped := unwrapDocsCensusLine(raw)
		if text == "" {
			continue
		}
		if isCurlDocsExample(text) && strings.Contains(text, "/api/") {
			census.unsupported = append(census.unsupported,
				fmt.Sprintf("%d: curl-form API example %q", lineNo, text))
			continue
		}

		method, path, exact, requestShaped := censusRequestShape(text)
		if !requestShaped || !strings.HasPrefix(path, "/api/") {
			continue
		}
		canonical := open.canonical && !wrapped && exact
		reason := ""
		if !canonical {
			var reasons []string
			if !open.canonical {
				reasons = append(reasons, open.reason)
			}
			if wrapped {
				reasons = append(reasons, "list/backtick wrapper")
			}
			if !exact {
				reasons = append(reasons, "trailing or non-canonical request text")
			}
			reason = strings.Join(reasons, ", ")
		}
		census.requests = append(census.requests, docsCensusRequest{
			line:      lineNo,
			method:    method,
			path:      path,
			canonical: canonical,
			reason:    reason,
		})
	}
	return census
}

// censusRequestShape extracts method and path from canonical and request-shaped
// lines. The path is normalized the same way parseDocsRequests normalizes it:
// the query string is not part of the route path.
func censusRequestShape(text string) (method, path string, exact, requestShaped bool) {
	if m := docsRequestLine.FindStringSubmatch(text); m != nil {
		method, path = m[1], m[2]
		exact = true
	} else if m := docsCensusRequestPrefix.FindStringSubmatch(text); m != nil {
		method, path = strings.ToUpper(m[1]), m[2]
	} else {
		return "", "", false, false
	}
	path, _, _ = strings.Cut(path, "?")
	return method, path, exact, true
}

func isCurlDocsExample(text string) bool {
	for _, command := range docsShellSimpleCommands(docsShellWords(text)) {
		if docsShellCommandIsCurl(command) {
			return true
		}
	}
	return false
}

// docsShellSimpleCommands splits at control operators so a setup command such
// as `cd /tmp && curl …` cannot hide the later curl command from the census.
func docsShellSimpleCommands(fields []string) [][]string {
	var commands [][]string
	var current []string
	for _, field := range fields {
		switch field {
		case "&&", "||", ";", "|", "&":
			if len(current) > 0 {
				commands = append(commands, current)
				current = nil
			}
		default:
			current = append(current, field)
		}
	}
	if len(current) > 0 {
		commands = append(commands, current)
	}
	return commands
}

func docsShellCommandIsCurl(fields []string) bool {
	skipOptionValue := false
	for _, field := range fields {
		if skipOptionValue {
			skipOptionValue = false
			continue
		}
		if docsShellAssignment(field) {
			continue
		}
		if strings.HasPrefix(field, "-") {
			skipOptionValue = docsShellOptionTakesValue(field)
			continue
		}
		switch docsCommandName(field) {
		case "curl":
			return true
		case "sudo", "env", "command", "nohup", "time":
			continue
		default:
			return false
		}
	}
	return false
}

// docsShellWords is the deliberately small shell lexer the census needs:
// whitespace separates words except inside quotes or after a backslash. It
// recognizes command position; it does not attempt to execute shell syntax.
func docsShellWords(s string) []string {
	var fields []string
	var field strings.Builder
	var quote byte
	escaped := false
	inField := false
	flush := func() {
		fields = append(fields, field.String())
		field.Reset()
		inField = false
	}

	for i := 0; i < len(s); i++ {
		c := s[i]
		if escaped {
			field.WriteByte(c)
			escaped = false
			inField = true
			continue
		}
		if quote != '\'' && c == '\\' {
			escaped = true
			inField = true
			continue
		}
		if quote != 0 {
			inField = true
			if c == quote {
				quote = 0
			} else {
				field.WriteByte(c)
			}
			continue
		}
		if c == '\'' || c == '"' {
			quote = c
			inField = true
			continue
		}
		if c == ';' || c == '|' || c == '&' {
			if inField {
				flush()
			}
			op := s[i : i+1]
			if c != ';' && i+1 < len(s) && s[i+1] == c {
				op = s[i : i+2]
				i++
			}
			fields = append(fields, op)
			continue
		}
		if c == ' ' || c == '\t' {
			if inField {
				flush()
			}
			continue
		}
		field.WriteByte(c)
		inField = true
	}
	if escaped {
		field.WriteByte('\\')
	}
	if inField {
		flush()
	}
	return fields
}

func docsShellAssignment(field string) bool {
	name, _, ok := strings.Cut(field, "=")
	if !ok || name == "" {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if c == '_' || (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') ||
			(i > 0 && c >= '0' && c <= '9') {
			continue
		}
		return false
	}
	return true
}

func docsCommandName(field string) string {
	if i := strings.LastIndexByte(field, '/'); i >= 0 {
		return field[i+1:]
	}
	return field
}

func docsShellOptionTakesValue(option string) bool {
	switch option {
	case "-u", "--user", "-g", "--group", "-h", "--host", "-p", "--prompt",
		"-C", "--close-from", "--chdir", "-R", "--chroot", "-T",
		"--command-timeout", "-D", "-r", "--role", "-t", "--type",
		"--unset", "-S", "--split-string", "-o", "--output":
		return true
	}
	if strings.HasPrefix(option, "-") && !strings.HasPrefix(option, "--") && len(option) > 2 {
		// In a short-option cluster, a final option that takes a value
		// consumes the next word (`sudo -Eu root curl`).
		switch option[len(option)-1] {
		case 'u', 'g', 'h', 'p', 'C', 'R', 'T', 'D', 'r', 't', 'U', 'S', 'o', 'f':
			return true
		}
	}
	return false
}

// validateDocsQueryExamples is the #1179 A guard. The strict parser remains the
// canonical grammar; the independent census proves that no API example was
// moved into an indented/list/backtick form or rewritten as curl. Only after
// those accounts agree does the anti-vacuity floor and query-vocabulary gate
// run.
func validateDocsQueryExamples(src, displayPath string, minExamples int) (int, error) {
	var strictAPI []docsRequest
	for _, req := range parseDocsRequests(src) {
		if strings.HasPrefix(req.path, "/api/") {
			strictAPI = append(strictAPI, req)
		}
	}
	checked := len(strictAPI)
	census := censusDocsAPIExamples(src)

	var problems []string
	for _, unsupported := range census.unsupported {
		problems = append(problems, fmt.Sprintf(
			"%s:%s: unsupported curl-form API example; use the canonical whole-line `METHOD /path` form or extend the parser intentionally",
			displayPath, unsupported))
	}
	for _, req := range census.requests {
		if req.canonical {
			continue
		}
		problems = append(problems, fmt.Sprintf(
			"%s:%d  %s %s is non-canonical (%s); use a whole-line `METHOD /path` in a column-0 fenced block",
			displayPath, req.line, req.method, req.path, req.reason))
	}
	if len(strictAPI) != len(census.requests) {
		problems = append(problems, fmt.Sprintf(
			"%s: parser/census divergence: the strict canonical parser counted %d absolute API request(s), the independent census counted %d",
			displayPath, len(strictAPI), len(census.requests)))
	} else {
		for i := range strictAPI {
			if strictAPI[i].line == census.requests[i].line &&
				strictAPI[i].method == census.requests[i].method &&
				strictAPI[i].path == census.requests[i].path {
				continue
			}
			problems = append(problems, fmt.Sprintf(
				"%s: parser/census divergence at position %d: parser has line %d %s %s, census has line %d %s %s",
				displayPath, i+1, strictAPI[i].line, strictAPI[i].method, strictAPI[i].path,
				census.requests[i].line, census.requests[i].method, census.requests[i].path))
		}
	}
	if len(problems) > 0 {
		return checked, fmt.Errorf("%s", strings.Join(problems, "\n"))
	}

	if checked < minExamples {
		return checked, fmt.Errorf(
			"%s: only %d canonical absolute API request example(s) parsed; the anti-vacuity floor is %d (deleting examples must not make this guard pass)",
			displayPath, checked, minExamples)
	}

	var violations []string
	for _, req := range strictAPI {
		rule, ok := queryvocab.Lookup(req.method, req.path)
		if !ok {
			violations = append(violations, fmt.Sprintf(
				"%s:%d  %s %s has no registered route with a query vocabulary (the example teaches a 404)",
				displayPath, req.line, req.method, req.path))
			continue
		}
		if unknown := unsupportedQueryKeys(rule, req.params); len(unknown) > 0 {
			violations = append(violations, fmt.Sprintf(
				"%s:%d  %s %s: the query gate would reject %s (the route reads %s)",
				displayPath, req.line, req.method, req.path, strings.Join(unknown, ", "), strings.Join(rule.Filters, ", ")))
		}
	}
	if len(violations) > 0 {
		return checked, fmt.Errorf(
			"%d documented request(s) do not pass the query gate:\n  %s\n\nPoint the example at a route the server registers and use only the filter keys that route reads.",
			len(violations), strings.Join(violations, "\n  "))
	}
	return checked, nil
}

// docsRequest is one request lifted from a fenced example.
type docsRequest struct {
	line   int
	method string
	path   string
	params map[string][]string
}

// parseDocsRequests returns every method + path + query a fenced block shows,
// joining the wrapped `?…` / `&…` continuation lines the page uses.
func parseDocsRequests(src string) []docsRequest {
	var out []docsRequest
	for _, block := range docsFencedBlock.FindAllStringSubmatchIndex(src, -1) {
		body := src[block[2]:block[3]]
		fenceLine := 1 + strings.Count(src[:block[0]], "\n")
		lines := strings.Split(body, "\n")
		for i, raw := range lines {
			m := docsRequestLine.FindStringSubmatch(strings.TrimSpace(raw))
			if m == nil {
				continue
			}
			joined := m[2]
			for _, cont := range lines[i+1:] {
				next := strings.TrimSpace(cont)
				if !strings.HasPrefix(next, "?") && !strings.HasPrefix(next, "&") {
					break
				}
				joined += next
			}
			path, rawQuery, _ := strings.Cut(joined, "?")
			params := map[string][]string{}
			for _, part := range strings.Split(rawQuery, "&") {
				if part == "" {
					continue
				}
				key, value, _ := strings.Cut(part, "=")
				params[key] = append(params[key], value)
			}
			out = append(out, docsRequest{
				line:   fenceLine + 1 + i,
				method: m[1],
				path:   path,
				params: params,
			})
		}
	}
	return out
}

func TestDocsQueryFilterExamplesPassGate(t *testing.T) {
	path := filepath.Join("..", "..", "..", "docs-site", "plugin-reference", "query-parameters.md")
	raw, err := os.ReadFile(path) //nolint:gosec // G304: fixed docs site inside the repo
	require.NoError(t, err, "read %s", path)

	checked, err := validateDocsQueryExamples(string(raw), "docs-site/plugin-reference/query-parameters.md", minCanonicalAPIExamples)
	require.NoError(t, err)
	// The page shows the bracket and flat forms, node filters, VM hourly
	// activity, tag filters and the savings summary. The checked-in floor is
	// 11; valid additions may raise the count, but deleting nine must fail.
	assert.GreaterOrEqual(t, checked, minCanonicalAPIExamples)
}

func TestDocsQueryExampleCensus_IndentedFenceDiverges(t *testing.T) {
	src := "```http\n" +
		"GET /api/cost-management/v1/recommendations/openshift\n" +
		"```\n\n" +
		"!!! note\n" +
		"    ```http\n" +
		"    GET /api/cost-management/v1/recommendations/openshift/nodes\n" +
		"    ```\n"

	_, err := validateDocsQueryExamples(src, "synthetic.md", 1)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "indented")
	assert.Contains(t, err.Error(), "synthetic.md:7")
}

func TestDocsQueryExampleCensus_RejectsCurlForm(t *testing.T) {
	src := "```sh\n" +
		"curl 'https://example.test/api/cost-management/v1/recommendations/openshift?limit=1'\n" +
		"```\n"

	_, err := validateDocsQueryExamples(src, "synthetic.md", 1)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "curl")
	assert.Contains(t, err.Error(), "canonical")
	assert.Contains(t, err.Error(), "synthetic.md:2")
}

func TestDocsQueryExampleCensus_RejectsShellPrefixedCurlForms(t *testing.T) {
	forms := []string{
		"sudo curl 'https://example.test/api/cost-management/v1/recommendations/openshift?limit=1'",
		"TOKEN=x curl 'https://example.test/api/cost-management/v1/recommendations/openshift?limit=2'",
		`TOKEN="a b" curl 'https://example.test/api/cost-management/v1/recommendations/openshift?limit=3'`,
		"env TOKEN=x curl 'https://example.test/api/cost-management/v1/recommendations/openshift?limit=4'",
		"env -i TOKEN=x curl 'https://example.test/api/cost-management/v1/recommendations/openshift?limit=5'",
		"sudo -u root curl 'https://example.test/api/cost-management/v1/recommendations/openshift?limit=6'",
		"sudo -Eu root curl 'https://example.test/api/cost-management/v1/recommendations/openshift?limit=7'",
		"echo start && curl 'https://example.test/api/cost-management/v1/recommendations/openshift?limit=8'",
		"export TOKEN=x && curl 'https://example.test/api/cost-management/v1/recommendations/openshift?limit=9'",
		"cd /tmp && curl 'https://example.test/api/cost-management/v1/recommendations/openshift?limit=10'",
		"true; sudo curl 'https://example.test/api/cost-management/v1/recommendations/openshift?limit=11'",
		"echo start | curl 'https://example.test/api/cost-management/v1/recommendations/openshift?limit=12'",
	}
	for i, form := range forms {
		t.Run(fmt.Sprintf("form_%d", i+1), func(t *testing.T) {
			src := "```sh\n" + form + "\n```\n"
			_, err := validateDocsQueryExamples(src, "synthetic.md", 1)
			require.Error(t, err)
			assert.Contains(t, err.Error(), "curl")
			assert.Contains(t, err.Error(), "canonical")
			assert.Contains(t, err.Error(), "synthetic.md:2")
		})
	}
}

func TestDocsQueryExampleCensus_RejectsWrappedRequestsWithAnnotations(t *testing.T) {
	src := "```http\n" +
		"`GET /api/cost-management/v1/recommendations/openshift?limit=6` # example\n" +
		"- [ ] GET /api/cost-management/v1/recommendations/openshift/nodes?limit=7\n" +
		"- [x] GET /api/cost-management/v1/recommendations/openshift/namespaces?limit=8\n" +
		"```\n"

	_, err := validateDocsQueryExamples(src, "synthetic.md", 1)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "non-canonical")
	assert.Contains(t, err.Error(), "synthetic.md:2")
	assert.Contains(t, err.Error(), "synthetic.md:3")
	assert.Contains(t, err.Error(), "synthetic.md:4")
}

func TestDocsQueryExampleCensus_RejectsListAndBacktickForms(t *testing.T) {
	src := "```http\n" +
		"- GET /api/cost-management/v1/recommendations/openshift\n" +
		"`GET /api/cost-management/v1/recommendations/openshift/nodes`\n" +
		"```\n"

	_, err := validateDocsQueryExamples(src, "synthetic.md", 1)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "non-canonical")
	assert.Contains(t, err.Error(), "synthetic.md:2")
	assert.Contains(t, err.Error(), "synthetic.md:3")
}

func TestDocsQueryExampleCensus_InlineProseIsNotAFencedExample(t *testing.T) {
	src := "Use `GET /api/cost-management/v1/recommendations/openshift` here.\n\n" +
		"```http\n" +
		"GET /api/cost-management/v1/recommendations/openshift/nodes\n" +
		"```\n"

	census := censusDocsAPIExamples(src)
	require.Len(t, census.requests, 1)
	assert.Equal(t, "/api/cost-management/v1/recommendations/openshift/nodes", census.requests[0].path)
}

func TestDocsQueryExampleCensus_FloorIsEleven(t *testing.T) {
	src := "```http\n" +
		"GET /api/cost-management/v1/recommendations/openshift\n" +
		"GET /api/cost-management/v1/recommendations/openshift/nodes\n" +
		"```\n"

	_, err := validateDocsQueryExamples(src, "synthetic.md", minCanonicalAPIExamples)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "11")
	assert.Contains(t, err.Error(), "anti-vacuity")
}

func TestDocsQueryExampleCensus_ValidAdditionRaisesCount(t *testing.T) {
	var src strings.Builder
	src.WriteString("```http\n")
	for i := 1; i <= 12; i++ {
		fmt.Fprintf(&src, "GET /api/cost-management/v1/recommendations/openshift?limit=%d\n", i)
	}
	src.WriteString("```\n")

	checked, err := validateDocsQueryExamples(src.String(), "synthetic.md", minCanonicalAPIExamples)
	require.NoError(t, err)
	assert.Equal(t, 12, checked)
}
