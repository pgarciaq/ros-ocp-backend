package docsgen

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// block is one generated region of a page.
type block struct {
	path   string
	slug   string
	render func(*Catalog, []PluginRow) (string, error)
}

// termCellFamilies, termCellFields and termCellTerms enumerate the single-value
// term-default cells on the configurability page. The page documents one
// setting per row (`ROS_TERMS_<FAMILY>_<TERM>_<FIELD>`, Default column), so each
// cell needs its own block; generating them here keeps the registry a loop
// instead of 45 literals (#1154).
var (
	// VM is absent on purpose: its per-setting table documents all three
	// windows per row, so it uses the joined inline blocks
	// (term-window-days:vm and friends) instead of one block per cell.
	termCellFamilies = []string{"container", "namespace", "node", "gpu", "pvc"}
	termCellFields   = []string{TermFieldWindow, TermFieldMinData, TermFieldDecay}
	termCellTerms    = []string{"short", "medium", "long"}
)

// blockRegistry is the registry of generated regions. A marker on a page that
// is not listed here fails generation, so a typo or a dropped renderer cannot
// leave a stale block unmanaged.
func blockRegistry(root string) []block {
	blocks := []block{
		{
			path:   "docs-site/architecture/notification-codes.md",
			slug:   "notification-catalog",
			render: RenderNotificationTable,
		},
		{
			path:   "docs/architecture/notification-codes.md",
			slug:   "plugin-filter-values",
			render: RenderPluginFilterList,
		},
		{
			path:   "docs/architecture/notification-codes.md",
			slug:   "notification-catalog-internal",
			render: RenderInternalTable,
		},
		{
			path:   "docs/architecture/notification-codes.md",
			slug:   "reserved-codes",
			render: RenderReservedCodes,
		},
		{
			path:   "docs-site/architecture/notification-codes.md",
			slug:   "feature-codes:containers",
			render: RenderPluginCodeSentence("container"),
		},
		{
			path:   "docs-site/architecture/notification-codes.md",
			slug:   "feature-codes:namespaces",
			render: RenderPluginCodeSentence("namespace"),
		},
		{
			path:   "docs-site/architecture/notification-codes.md",
			slug:   "feature-codes:nodes",
			render: RenderPluginCodeSentence("node"),
		},
		{
			path:   "docs-site/architecture/notification-codes.md",
			slug:   "feature-codes:gpu",
			render: RenderPluginCodeSentence("gpu"),
		},
		{
			path:   "docs-site/architecture/notification-codes.md",
			slug:   "feature-codes:pvcs",
			render: RenderPluginCodeSentence("pvc"),
		},
		{
			path:   "docs-site/architecture/notification-codes.md",
			slug:   "feature-codes:snapshots",
			render: RenderPluginCodeSentence("snapshot"),
		},
		{
			path:   "docs-site/architecture/notification-codes.md",
			slug:   "feature-codes:vms",
			render: RenderPluginCodeSentence("vm"),
		},
		{
			path:   "docs-site/architecture/notification-codes.md",
			slug:   "feature-codes:quotas",
			render: RenderPluginCodeSentence("quota", "cluster-quota"),
		},
		{
			path:   "docs-site/api-reference/notification-codes.md",
			slug:   "catalog-response-example",
			render: RenderCatalogExample("gpu"),
		},
		{
			path:   "docs-site/api-reference/notification-codes.md",
			slug:   "catalog-plugin-filter",
			render: RenderPluginFilterList,
		},
		{
			path:   "docs-site/plugin-reference/container.md",
			slug:   "plugin-notification-codes:container",
			render: RenderPluginCodes("container"),
		},
		{
			path:   "docs-site/plugin-reference/namespace.md",
			slug:   "plugin-notification-codes:namespace",
			render: RenderPluginCodes("namespace"),
		},
		{
			path:   "docs-site/plugin-reference/pvc.md",
			slug:   "plugin-notification-codes:pvc",
			render: RenderPluginCodes("pvc"),
		},
		{
			path:   "docs-site/plugin-reference/snapshot.md",
			slug:   "plugin-notification-codes:snapshot",
			render: RenderPluginCodes("snapshot"),
		},
		{
			path:   "docs-site/plugin-reference/quota.md",
			slug:   "plugin-notification-codes:quota",
			render: RenderPluginCodes("quota"),
		},
		{
			path:   "docs-site/plugin-reference/cluster-quota.md",
			slug:   "plugin-notification-codes:cluster-quota",
			render: RenderPluginCodes("cluster-quota"),
		},
		{
			path:   "docs-site/plugin-reference/index.md",
			slug:   "plugin-trait-matrix",
			render: RenderTraitMatrix,
		},
		{
			path:   "docs-site/architecture/recommendation-engines.md",
			slug:   "term-windows:container",
			render: RenderTermWindows("container"),
		},
		{
			path:   "docs-site/architecture/recommendation-engines.md",
			slug:   "term-windows:pvc",
			render: RenderTermWindows("pvc"),
		},
		{
			path:   "docs-site/architecture/recommendation-engines.md",
			slug:   "term-windows:vm",
			render: RenderTermWindows("vm"),
		},
		{
			path:   "docs-site/features/container-recommendations.md",
			slug:   "term-windows:container",
			render: RenderTermWindows("container"),
		},
		{
			path:   "docs-site/features/namespace-recommendations.md",
			slug:   "term-windows:container",
			render: RenderTermWindows("container"),
		},
		{
			path:   "docs-site/features/virtual-machines.md",
			slug:   "term-windows:vm",
			render: RenderTermWindows("vm"),
		},
		{
			path:   "docs-site/plugin-reference/node.md",
			slug:   "term:container:window:short",
			render: RenderTermField("container", TermFieldWindow, "short"),
		},
		{
			path:   "docs-site/plugin-reference/node.md",
			slug:   "term:container:window:medium",
			render: RenderTermField("container", TermFieldWindow, "medium"),
		},
		{
			path:   "docs-site/plugin-reference/node.md",
			slug:   "term:container:window:long",
			render: RenderTermField("container", TermFieldWindow, "long"),
		},
		{
			path:   "docs-site/plugin-reference/node.md",
			slug:   "term:container:min_data:short",
			render: RenderTermField("container", TermFieldMinData, "short"),
		},
		{
			path:   "docs-site/plugin-reference/node.md",
			slug:   "term:container:min_data:medium",
			render: RenderTermField("container", TermFieldMinData, "medium"),
		},
		{
			path:   "docs-site/plugin-reference/node.md",
			slug:   "term:container:min_data:long",
			render: RenderTermField("container", TermFieldMinData, "long"),
		},
		{
			path:   "docs-site/plugin-reference/container.md",
			slug:   "term:container:window:short",
			render: RenderTermField("container", TermFieldWindow, "short"),
		},
		{
			path:   "docs-site/plugin-reference/container.md",
			slug:   "term:container:window:medium",
			render: RenderTermField("container", TermFieldWindow, "medium"),
		},
		{
			path:   "docs-site/plugin-reference/container.md",
			slug:   "term:container:window:long",
			render: RenderTermField("container", TermFieldWindow, "long"),
		},
		{
			// The VM plugin's window prose restates its term table one value
			// per term, so each number is its own cell block (#1154).
			path:   "docs-site/plugin-reference/vm.md",
			slug:   "term:vm:window:short",
			render: RenderTermField("vm", TermFieldWindow, "short"),
		},
		{
			path:   "docs-site/plugin-reference/vm.md",
			slug:   "term:vm:window:medium",
			render: RenderTermField("vm", TermFieldWindow, "medium"),
		},
		{
			path:   "docs-site/plugin-reference/vm.md",
			slug:   "term:vm:window:long",
			render: RenderTermField("vm", TermFieldWindow, "long"),
		},
		{
			// The node feature page's cold-start table is the container
			// family's min-data row, one cell per term (#1154).
			path:   "docs-site/features/node-recommendations.md",
			slug:   "term:container:min_data:short",
			render: RenderTermField("container", TermFieldMinData, "short"),
		},
		{
			path:   "docs-site/features/node-recommendations.md",
			slug:   "term:container:min_data:medium",
			render: RenderTermField("container", TermFieldMinData, "medium"),
		},
		{
			path:   "docs-site/features/node-recommendations.md",
			slug:   "term:container:min_data:long",
			render: RenderTermField("container", TermFieldMinData, "long"),
		},
		{
			path:   "docs-site/plugin-reference/pvc.md",
			slug:   "term-windows:pvc",
			render: RenderTermWindows("pvc"),
		},
		{
			path:   "docs-site/architecture/configurability.md",
			slug:   "term-window-days:vm",
			render: RenderTermWindowDays("vm"),
		},
		{
			path:   "docs-site/architecture/configurability.md",
			slug:   "term-min-data:vm",
			render: RenderTermMinData("vm"),
		},
		{
			path:   "docs-site/architecture/configurability.md",
			slug:   "term-decay:vm",
			render: RenderTermDecay("vm"),
		},
		{
			path:   "docs-site/plugin-reference/query-parameters.md",
			slug:   "term-window-days:vm",
			render: RenderTermWindowDays("vm"),
		},
		{
			path:   "docs-site/plugin-reference/query-parameters.md",
			slug:   "term-window-days:container",
			render: RenderTermWindowDays("container"),
		},
		{
			// One row per family; the container row stands for all four
			// plugins that share its table (ADR-0346), which the page's first
			// column already says.
			path:   "docs-site/testing/validating-native-engine.md",
			slug:   "term-window-min-row:container",
			render: RenderTermWindowMinRow("container"),
		},
		{
			path:   "docs-site/testing/validating-native-engine.md",
			slug:   "term-window-min-row:pvc",
			render: RenderTermWindowMinRow("pvc"),
		},
		{
			path:   "docs-site/testing/validating-native-engine.md",
			slug:   "term-window-min-row:vm",
			render: RenderTermWindowMinRow("vm"),
		},
		{
			path:   "docs-site/architecture/adrs.md",
			slug:   "adr-count",
			render: RenderADRCount(root),
		},
	}

	for _, family := range termCellFamilies {
		for _, field := range termCellFields {
			for _, term := range termCellTerms {
				blocks = append(blocks, block{
					path:   "docs-site/architecture/configurability.md",
					slug:   "term:" + family + ":" + field + ":" + term,
					render: RenderTermField(family, field, term),
				})
			}
		}
	}

	return blocks
}

// Change is one page whose generated region is stale, with the blocks that
// moved. A page can carry several (#1154): naming them shortens the hunt to
// the table the code owns, not the whole page.
type Change struct {
	Path  string
	Slugs []string
}

var beginRe = regexp.MustCompile(`<!-- docsgen:begin ([a-z0-9:-]+) -->`)

// markerPage is one source page carrying at least one live docsgen marker.
type markerPage struct {
	path  string
	slugs []string
}

// discoverMarkerPages walks the documentation source trees independently of
// blockRegistry. The registry says which markers are managed; this walk finds
// out which markers actually exist, so a page nobody registered cannot escape
// the check. Fenced and inline code is stripped first: those are examples, not
// live regions. The returned count is the number of Markdown pages read.
func discoverMarkerPages(root string) ([]markerPage, int, error) {
	var pages []markerPage
	scanned := 0
	for _, dir := range []string{"docs", "docs-site"} {
		base := filepath.Join(root, dir)
		if _, err := os.Stat(base); os.IsNotExist(err) {
			continue
		}
		err := filepath.WalkDir(base, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() {
				switch entry.Name() {
				case "_site", "node_modules", ".git":
					if path != base {
						return filepath.SkipDir
					}
				}
				return nil
			}
			if !strings.HasSuffix(entry.Name(), ".md") {
				return nil
			}
			raw, err := os.ReadFile(path) //nolint:gosec // G304: documentation page below root
			if err != nil {
				return err
			}
			scanned++

			matches := beginRe.FindAllStringSubmatch(stripMarkdownCode(string(raw)), -1)
			if len(matches) == 0 {
				return nil
			}
			rel, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			slugs := make([]string, 0, len(matches))
			for _, match := range matches {
				slugs = append(slugs, match[1])
			}
			pages = append(pages, markerPage{path: filepath.ToSlash(rel), slugs: slugs})
			return nil
		})
		if err != nil {
			return nil, scanned, fmt.Errorf("scan %s for docsgen markers: %w", dir, err)
		}
	}
	sort.Slice(pages, func(i, j int) bool { return pages[i].path < pages[j].path })
	return pages, scanned, nil
}

// checkUnregisteredMarkers rejects a live marker on a page for which that slug
// has no renderer. The check is per page, not merely per slug: a registered
// slug copied to another page is still an unmanaged region there.
func checkUnregisteredMarkers(root string, registered map[string]map[string]bool) error {
	pages, _, err := discoverMarkerPages(root)
	if err != nil {
		return err
	}
	for _, page := range pages {
		for _, slug := range page.slugs {
			if !registered[page.path][slug] {
				return fmt.Errorf("%s: marker %q has no renderer registered for this page — add it to internal/docsgen blocks or remove the marker", page.path, slug)
			}
		}
	}
	return nil
}

// stripMarkdownCode removes fenced code blocks and inline code spans so a
// documentation example cannot masquerade as a live marker. Newlines are kept
// so line-oriented callers stay aligned with the source.
func stripMarkdownCode(text string) string {
	var out strings.Builder
	inFence := false
	var fenceChar byte
	fenceLen := 0
	for _, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimLeft(line, " \t")
		if inFence {
			if char, n, ok := fenceRun(trimmed); ok && char == fenceChar && n >= fenceLen && strings.TrimSpace(trimmed[n:]) == "" {
				inFence = false
			}
			out.WriteByte('\n')
			continue
		}
		if char, n, ok := fenceRun(trimmed); ok {
			inFence = true
			fenceChar = char
			fenceLen = n
			out.WriteByte('\n')
			continue
		}
		out.WriteString(stripInlineCode(line))
		out.WriteByte('\n')
	}
	return out.String()
}

func fenceRun(s string) (byte, int, bool) {
	if s == "" || (s[0] != '`' && s[0] != '~') {
		return 0, 0, false
	}
	i := 0
	for i < len(s) && s[i] == s[0] {
		i++
	}
	if i < 3 {
		return 0, 0, false
	}
	return s[0], i, true
}

func stripInlineCode(line string) string {
	var out strings.Builder
	for i := 0; i < len(line); {
		if line[i] != '`' {
			out.WriteByte(line[i])
			i++
			continue
		}
		j := i
		for j < len(line) && line[j] == '`' {
			j++
		}
		run := j - i
		closeEnd := -1
		for k := j; k < len(line); {
			if line[k] != '`' {
				k++
				continue
			}
			m := k
			for m < len(line) && line[m] == '`' {
				m++
			}
			if m-k == run {
				closeEnd = m
				break
			}
			k = m
		}
		if closeEnd < 0 {
			out.WriteString(line[i:j])
			i = j
			continue
		}
		i = closeEnd
	}
	return out.String()
}

// Generate renders every block and returns the pages whose text changed. With
// write set it rewrites them; otherwise it reports only.
func Generate(root string, write bool) ([]Change, error) {
	blocks := blockRegistry(root)

	byPath := map[string][]block{}
	registered := map[string]map[string]bool{}
	paths := make([]string, 0, len(blocks))
	for _, b := range blocks {
		if _, ok := byPath[b.path]; !ok {
			paths = append(paths, b.path)
			registered[b.path] = map[string]bool{}
		}
		byPath[b.path] = append(byPath[b.path], b)
		registered[b.path][b.slug] = true
	}
	sort.Strings(paths)

	if err := checkUnregisteredMarkers(root, registered); err != nil {
		return nil, err
	}

	cat, err := LoadCatalog(root)
	if err != nil {
		return nil, err
	}
	rows, err := PluginRows()
	if err != nil {
		return nil, err
	}

	changes := make([]Change, 0, len(paths))
	for _, path := range paths {
		full := filepath.Join(root, path)
		raw, err := os.ReadFile(full) //nolint:gosec // G304: fixed repo pages
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", path, err)
		}
		text := string(raw)
		if err := checkMarkers(path, text, registered[path]); err != nil {
			return nil, err
		}

		var changed []string
		for _, b := range byPath[path] {
			rendered, err := b.render(cat, rows)
			if err != nil {
				return nil, fmt.Errorf("%s [%s]: %w", path, b.slug, err)
			}
			before := text
			text, err = applyBlock(path, text, b.slug, rendered)
			if err != nil {
				return nil, err
			}
			if text != before {
				changed = append(changed, b.slug)
			}
		}

		if text == string(raw) {
			continue
		}
		if write {
			if err := os.WriteFile(full, []byte(text), 0o644); err != nil { //nolint:gosec // G306: docs pages are world-readable
				return nil, err
			}
		}
		changes = append(changes, Change{Path: path, Slugs: changed})
	}
	return changes, nil
}

// checkMarkers rejects a marker with no renderer and a slug used twice.
func checkMarkers(path, text string, registered map[string]bool) error {
	seen := map[string]int{}
	for _, m := range beginRe.FindAllStringSubmatch(text, -1) {
		slug := m[1]
		if !registered[slug] {
			return fmt.Errorf("%s: marker %q has no renderer in internal/docsgen — add it to blocks or remove the marker", path, slug)
		}
		seen[slug]++
		if seen[slug] > 1 {
			return fmt.Errorf("%s: marker %q appears %d times", path, slug, seen[slug])
		}
	}
	return nil
}

func applyBlock(path, text, slug, rendered string) (string, error) {
	begin := "<!-- docsgen:begin " + slug + " -->"
	end := "<!-- docsgen:end " + slug + " -->"

	bi := strings.Index(text, begin)
	if bi < 0 {
		return "", fmt.Errorf("%s: missing %q", path, begin)
	}
	start := bi + len(begin)
	rel := strings.Index(text[start:], end)
	if rel < 0 {
		return "", fmt.Errorf("%s: missing %q after %q", path, end, begin)
	}
	stop := start + rel

	// Multi-line output always takes block form, so a newline-free region
	// holding a table cannot alternate between inline and block on successive
	// passes. A single-line renderer keeps the region's existing style: both
	// forms are stable, and existing block-form cells (for example adr-count)
	// must not collapse onto one line.
	rendered = strings.Trim(rendered, "\n")
	between := text[start:stop]
	if !strings.Contains(rendered, "\n") && !strings.Contains(between, "\n") {
		return text[:start] + rendered + text[stop:], nil
	}
	return text[:start] + "\n" + rendered + "\n" + text[stop:], nil
}
