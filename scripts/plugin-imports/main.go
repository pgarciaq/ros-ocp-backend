// Command plugin-imports validates the per-plugin aggregator import files and
// prints their filename/plugin/import-path inventory.
//
// The drift guard used to match blank-import lines with shell regexes. That
// accepted adversarial forms such as a valid-looking line followed by trailing
// garbage, or a bare `_ "path"` outside an import declaration. This helper
// parses each file with go/parser and validates the AST instead, so the shell
// check fails closed on anything that is not a real, single-purpose import
// file.
//
// Usage:
//
//	go run ./scripts/plugin-imports -dir internal/plugins \
//	  -prefix github.com/redhatinsights/ros-ocp-backend/internal/plugins
//
// With no positional file arguments it validates every import_*.go in -dir.
// Output is one tab-separated line per file: filename, plugin name, import
// path. Nothing is printed unless every file validates.
package main

import (
	"flag"
	"fmt"
	"go/parser"
	"go/token"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

const (
	defaultDir    = "internal/plugins"
	defaultPrefix = "github.com/redhatinsights/ros-ocp-backend/internal/plugins"
	packageName   = "plugins"
)

// importStemPattern is the underscore spelling of a plugin name: lowercase
// alphanumeric words separated by single underscores. It rejects glob
// metacharacters, dots, hyphens, and empty stems before the name is decoded.
var importStemPattern = regexp.MustCompile(`^[a-z0-9]+(?:_[a-z0-9]+)*$`)

type entry struct {
	filename   string
	pluginName string
	importPath string
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("plugin-imports", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dir := fs.String("dir", defaultDir, "directory holding import_*.go files")
	prefix := fs.String("prefix", defaultPrefix, "import-path prefix for plugin packages")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	files := fs.Args()
	if len(files) == 0 {
		matches, err := filepath.Glob(filepath.Join(*dir, "import_*.go"))
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "plugin-imports: glob %s: %v\n", *dir, err)
			return 1
		}
		files = matches
	}
	if len(files) == 0 {
		_, _ = fmt.Fprintf(stderr, "plugin-imports: no %s/import_*.go files found\n", *dir)
		return 1
	}

	entries, err := validateFiles(*dir, strings.TrimSuffix(*prefix, "/"), files)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "plugin-imports: %v\n", err)
		return 1
	}
	for _, e := range entries {
		_, _ = fmt.Fprintf(stdout, "%s\t%s\t%s\n", e.filename, e.pluginName, e.importPath)
	}
	return 0
}

func validateFiles(dir, prefix string, files []string) ([]entry, error) {
	entries := make([]entry, 0, len(files))
	seenNames := make(map[string]string, len(files))
	for _, file := range files {
		if filepath.Clean(filepath.Dir(file)) != filepath.Clean(dir) {
			return nil, fmt.Errorf("%s is outside %s", file, dir)
		}
		e, err := validateFile(file, prefix)
		if err != nil {
			return nil, err
		}
		if previous, dup := seenNames[e.pluginName]; dup {
			return nil, fmt.Errorf("%s and %s both derive plugin name %q", previous, file, e.pluginName)
		}
		seenNames[e.pluginName] = file
		entries = append(entries, e)
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].filename < entries[j].filename })
	return entries, nil
}

func validateFile(file, prefix string) (entry, error) {
	base := filepath.Base(file)
	stem, ok := strings.CutPrefix(base, "import_")
	if !ok {
		return entry{}, fmt.Errorf("%s: filename does not start with import_", file)
	}
	stem, ok = strings.CutSuffix(stem, ".go")
	if !ok {
		return entry{}, fmt.Errorf("%s: filename does not end with .go", file)
	}
	if !importStemPattern.MatchString(stem) {
		return entry{}, fmt.Errorf("%s: malformed plugin import filename", file)
	}
	// A _test.go file is not part of the package, so it cannot register a
	// production plugin even if its contents look right.
	if strings.HasSuffix(stem, "_test") {
		return entry{}, fmt.Errorf("%s: a _test.go file cannot be a production import file", file)
	}

	pluginName := strings.ReplaceAll(stem, "_", "-")
	wantImport := prefix + "/" + pluginName

	parsed, err := parser.ParseFile(token.NewFileSet(), file, nil, parser.AllErrors)
	if err != nil {
		return entry{}, fmt.Errorf("%s: Go parse error: %w", file, err)
	}
	if parsed.Name == nil || parsed.Name.Name != packageName {
		return entry{}, fmt.Errorf("%s: expected package %s", file, packageName)
	}

	markerImport := path.Join(path.Dir(prefix), "plugin")
	// Only the two unconditional aggregator files may carry a non-blank
	// import: container and namespace call plugin.MarkAggregatorLinked from
	// init(). Every other import file is exactly one blank import.
	markerAllowed := pluginName == "container" || pluginName == "namespace"
	markerImports := 0
	var blankImports []string
	for _, spec := range parsed.Imports {
		importPath, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			return entry{}, fmt.Errorf("%s: invalid import path %s: %w", file, spec.Path.Value, err)
		}
		if spec.Name != nil && spec.Name.Name == "_" {
			blankImports = append(blankImports, importPath)
			continue
		}
		if !markerAllowed || spec.Name != nil || importPath != markerImport {
			return entry{}, fmt.Errorf("%s: unexpected non-blank import %q; only %q may accompany the blank plugin import in container/namespace", file, importPath, markerImport)
		}
		markerImports++
	}
	if markerImports > 1 {
		return entry{}, fmt.Errorf("%s: expected at most one %s import, found %d", file, markerImport, markerImports)
	}

	if len(blankImports) != 1 {
		return entry{}, fmt.Errorf("%s: expected exactly one blank import of %s, found %d", file, wantImport, len(blankImports))
	}
	if blankImports[0] != wantImport {
		return entry{}, fmt.Errorf("%s: blank import %q does not match the filename-derived plugin %q", file, blankImports[0], wantImport)
	}

	return entry{filename: base, pluginName: pluginName, importPath: wantImport}, nil
}
