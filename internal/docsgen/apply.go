package docsgen

import (
	"fmt"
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

// blockRegistry is the registry of generated regions. A marker on a page that
// is not listed here fails generation, so a typo or a dropped renderer cannot
// leave a stale block unmanaged.
func blockRegistry(root string) []block {
	return []block{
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
			path:   "docs-site/architecture/adrs.md",
			slug:   "adr-count",
			render: RenderADRCount(root),
		},
	}
}

// Change is one page whose generated region is stale.
type Change struct {
	Path string
}

var beginRe = regexp.MustCompile(`<!-- docsgen:begin ([a-z0-9:-]+) -->`)

// Generate renders every block and returns the pages whose text changed. With
// write set it rewrites them; otherwise it reports only.
func Generate(root string, write bool) ([]Change, error) {
	cat, err := LoadCatalog(root)
	if err != nil {
		return nil, err
	}
	rows, err := PluginRows()
	if err != nil {
		return nil, err
	}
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

		for _, b := range byPath[path] {
			rendered, err := b.render(cat, rows)
			if err != nil {
				return nil, fmt.Errorf("%s [%s]: %w", path, b.slug, err)
			}
			text, err = applyBlock(path, text, b.slug, rendered)
			if err != nil {
				return nil, err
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
		changes = append(changes, Change{Path: path})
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

	between := text[start:stop]
	if !strings.Contains(between, "\n") {
		return text[:start] + rendered + text[stop:], nil
	}
	return text[:start] + "\n" + strings.TrimRight(rendered, "\n") + "\n" + text[stop:], nil
}
