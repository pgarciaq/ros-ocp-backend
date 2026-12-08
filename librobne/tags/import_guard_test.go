package tags_test

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

// TestProductionImportsStayDependencyFree enforces ADR-0303's boundary for the
// shared predicate: librobne/tags (and its fixture package) may use the standard
// library and itself, nothing else. A pgx, gorm, config or internal/ import
// would make the package unusable from the CGO-free CLI and would let the
// "single source" become a second server copy again.
func TestProductionImportsStayDependencyFree(t *testing.T) {
	t.Parallel()

	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	pkgDir := filepath.Dir(thisFile)
	dirs := []string{pkgDir, filepath.Join(pkgDir, "tagstest")}

	const selfPrefix = "github.com/redhatinsights/ros-ocp-backend/librobne/tags"
	fset := token.NewFileSet()
	for _, dir := range dirs {
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatalf("read %s: %v", dir, err)
		}
		for _, e := range entries {
			name := e.Name()
			if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
				continue
			}
			file, err := parser.ParseFile(fset, filepath.Join(dir, name), nil, parser.ImportsOnly)
			if err != nil {
				t.Fatalf("parse %s: %v", name, err)
			}
			for _, spec := range file.Imports {
				path, err := strconv.Unquote(spec.Path.Value)
				if err != nil {
					t.Fatalf("%s: unquote import %s: %v", name, spec.Path.Value, err)
				}
				if isStandardLibrary(path) || strings.HasPrefix(path, selfPrefix) {
					continue
				}
				t.Errorf("%s imports %q: librobne/tags must depend only on the standard library and itself", name, path)
			}
		}
	}
}

// isStandardLibrary reports whether an import path is standard library: the
// first path element has no dot (module paths always do).
func isStandardLibrary(path string) bool {
	first, _, _ := strings.Cut(path, "/")
	return !strings.Contains(first, ".")
}
