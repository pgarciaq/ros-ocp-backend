package notifications

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// This file guards the two directions in which the notification catalog can lie
// about what the engine emits (#1142):
//
//   - an engine path appends a code that pluginCatalogCodes does not list for its
//     plugin, so GET .../notification-codes?filter[plugin]=<plugin> never returns
//     a code the API hands out;
//   - a code is listed (or emitted) without a Definitions entry, so the API can
//     serve a code it cannot name or give a severity.
//
// Both are static properties of the source, so the guard reads the source: it
// resolves every `Notif*` constant in the module to its numeric code, then reads
// the identifiers each plugin's packages reference. A number-only inventory (the
// catalog table) cannot catch this -- 83 was absent from the node set while the
// constant sat in librobne/types, and 78 had no Definitions row at all.

// pluginEmitterDirs maps an emitting package to the catalog keys that must list
// its codes. A package may feed more than one key: librobne/quota emits both
// namespace-quota codes and the cluster-quota-only 73, and the two plugin keys
// split them.
var pluginEmitterDirs = []struct {
	dir     string
	plugins []string
}{
	{"librobne/container", []string{"container"}},
	{"internal/engine/container", []string{"container"}},
	{"librobne/namespace", []string{"namespace"}},
	{"internal/engine/namespace", []string{"namespace"}},
	{"librobne/node", []string{"node"}},
	{"internal/engine/node", []string{"node"}},
	{"librobne/gpu", []string{"gpu"}},
	{"internal/engine/gpu", []string{"gpu"}},
	{"librobne/pvc", []string{"pvc"}},
	{"internal/engine/pvc", []string{"pvc"}},
	{"librobne/snapshot", []string{"snapshot"}},
	{"internal/engine/snapshot", []string{"snapshot"}},
	{"librobne/vm", []string{"vm"}},
	{"internal/engine/vm", []string{"vm"}},
	{"librobne/quota", []string{"quota", "cluster-quota"}},
	{"internal/engine/quota", []string{"quota", "cluster-quota"}},
}

func TestPluginCatalogCoversEveryEmittedCode(t *testing.T) {
	root := repoRoot(t)
	consts := notificationCodeConstants(t, root)

	for _, src := range pluginEmitterDirs {
		emitted := emittedNotificationCodes(t, root, src.dir, consts)
		allowed := make(map[int16]bool)
		for _, plugin := range src.plugins {
			for _, code := range pluginCatalogCodes[plugin] {
				allowed[code] = true
			}
		}
		for _, code := range sortedCodes(emitted) {
			if allowed[code] {
				continue
			}
			filters := make([]string, len(src.plugins))
			for i, plugin := range src.plugins {
				filters[i] = "filter[plugin]=" + plugin
			}
			t.Errorf("%s emits %s (%d), but %s never returns it: pluginCatalogCodes omits the code (#1142)",
				src.dir, emitted[code], code, strings.Join(filters, " or "))
		}
	}
}

func TestPluginCatalogKeysAreScanned(t *testing.T) {
	covered := make(map[string]bool)
	for _, src := range pluginEmitterDirs {
		for _, plugin := range src.plugins {
			covered[plugin] = true
		}
	}
	plugins := make([]string, 0, len(pluginCatalogCodes))
	for plugin := range pluginCatalogCodes {
		plugins = append(plugins, plugin)
	}
	sort.Strings(plugins)
	for _, plugin := range plugins {
		if !covered[plugin] {
			t.Errorf("pluginCatalogCodes has a %q key that pluginEmitterDirs does not scan; add its emitting packages so emitted codes are checked against its set (#1142)", plugin)
		}
	}
}

func TestPluginCatalogCodesAreNamed(t *testing.T) {
	plugins := make([]string, 0, len(pluginCatalogCodes))
	for plugin := range pluginCatalogCodes {
		plugins = append(plugins, plugin)
	}
	sort.Strings(plugins)

	for _, plugin := range plugins {
		for _, code := range pluginCatalogCodes[plugin] {
			def, ok := Definitions[code]
			if !ok {
				t.Errorf("pluginCatalogCodes[%q] lists code %d, but Definitions has no entry; GET .../notification-codes?filter[plugin]=%s would return a code with no name or severity (#1142)", plugin, code, plugin)
				continue
			}
			if def.Severity == "" || def.Message == "" {
				t.Errorf("pluginCatalogCodes[%q] lists code %d with an empty severity or message (#1142)", plugin, code)
			}
			if CodeNames[code] == "" {
				t.Errorf("pluginCatalogCodes[%q] lists code %d, but CodeNames has no name for it (#1142)", plugin, code)
			}
		}
	}
}

// TestEveryEmittedCodeHasADefinition covers the emitters that do not sit in a
// plugin package (the business-hours narratives in internal/engine, the
// savings-summary and GPU-enrichment passes in internal/api). Whatever the file,
// a code the engine can append must be nameable by the API.
func TestEveryEmittedCodeHasADefinition(t *testing.T) {
	root := repoRoot(t)
	consts := notificationCodeConstants(t, root)

	for _, dir := range []string{"librobne", "internal"} {
		emitted := emittedNotificationCodes(t, root, dir, consts)
		for _, code := range sortedCodes(emitted) {
			if _, ok := Definitions[code]; ok {
				continue
			}
			t.Errorf("%s emits %s (%d), but Definitions has no entry for it, so the API cannot name the code it hands out (#1142)",
				dir, emitted[code], code)
		}
	}
}

// repoRoot locates the module root from this test file.
func repoRoot(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot locate the test file with runtime.Caller")
	}
	return filepath.Dir(filepath.Dir(filepath.Dir(file)))
}

// notificationCodeConstants resolves every `Notif*` constant under librobne and
// internal to its numeric code. Package aliases (`X = types.NotifY`) are followed
// to a fixpoint; a name that resolves to two different codes is a hard failure,
// because the source scan would then be ambiguous.
func notificationCodeConstants(t *testing.T, root string) map[string]int16 {
	t.Helper()

	codes := make(map[string]int16)
	aliases := make(map[string]string)

	for _, file := range parseGoFiles(t, root, []string{"librobne", "internal"}) {
		ast.Inspect(file.ast, func(n ast.Node) bool {
			decl, ok := n.(*ast.GenDecl)
			if !ok || decl.Tok != token.CONST {
				return true
			}
			for _, spec := range decl.Specs {
				value, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				for i, name := range value.Names {
					if !strings.HasPrefix(name.Name, "Notif") {
						continue
					}
					if i >= len(value.Values) {
						t.Fatalf("%s: constant %s has no explicit value; notificationCodeConstants cannot resolve it", file.path, name.Name)
					}
					switch v := value.Values[i].(type) {
					case *ast.BasicLit:
						if v.Kind != token.INT {
							t.Fatalf("%s: constant %s is not an integer literal (%s)", file.path, name.Name, v.Kind)
						}
						code, err := strconv.ParseInt(v.Value, 0, 16)
						if err != nil {
							t.Fatalf("%s: constant %s value %q: %v", file.path, name.Name, v.Value, err)
						}
						if prev, seen := codes[name.Name]; seen && prev != int16(code) {
							t.Fatalf("%s: constant %s is %d here but %d elsewhere", file.path, name.Name, code, prev)
						}
						codes[name.Name] = int16(code)
					case *ast.SelectorExpr:
						aliases[name.Name] = v.Sel.Name
					default:
						t.Fatalf("%s: constant %s has an unsupported value %T", file.path, name.Name, value.Values[i])
					}
				}
			}
			return true
		})
	}

	for len(aliases) > 0 {
		progressed := false
		for name, target := range aliases {
			code, ok := codes[target]
			if !ok {
				continue
			}
			if prev, seen := codes[name]; seen && prev != code {
				t.Fatalf("constant %s resolves to %d via %s but is declared as %d elsewhere", name, code, target, prev)
			}
			codes[name] = code
			delete(aliases, name)
			progressed = true
		}
		if progressed {
			continue
		}
		unresolved := make([]string, 0, len(aliases))
		for name := range aliases {
			unresolved = append(unresolved, name)
		}
		sort.Strings(unresolved)
		t.Fatalf("cannot resolve notification constants: %s", strings.Join(unresolved, ", "))
	}

	return codes
}

// emittedNotificationCodes returns code -> constant name for every `Notif*`
// identifier referenced under dir. Declarations count: a package that defines a
// code owns it in the same way a package that appends it does.
func emittedNotificationCodes(t *testing.T, root, dir string, consts map[string]int16) map[int16]string {
	t.Helper()

	emitted := make(map[int16]string)
	for _, file := range parseGoFiles(t, root, []string{dir}) {
		ast.Inspect(file.ast, func(n ast.Node) bool {
			ident, ok := n.(*ast.Ident)
			if !ok {
				return true
			}
			code, ok := consts[ident.Name]
			if !ok {
				return true
			}
			if existing, seen := emitted[code]; !seen || ident.Name < existing {
				emitted[code] = ident.Name
			}
			return true
		})
	}
	return emitted
}

type parsedFile struct {
	path string
	ast  *ast.File
}

// parseGoFiles parses every non-test .go file under the given directories,
// relative to root.
func parseGoFiles(t *testing.T, root string, dirs []string) []parsedFile {
	t.Helper()

	var files []parsedFile
	for _, dir := range dirs {
		base := filepath.Join(root, dir)
		err := filepath.WalkDir(base, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() {
				if entry.Name() == "testdata" {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			file, parseErr := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
			if parseErr != nil {
				return parseErr
			}
			files = append(files, parsedFile{path: path, ast: file})
			return nil
		})
		if err != nil {
			t.Fatalf("scanning %s: %v", base, err)
		}
	}
	if len(files) == 0 {
		t.Fatalf("no Go files found under %v", dirs)
	}
	return files
}

func sortedCodes(codes map[int16]string) []int16 {
	out := make([]int16, 0, len(codes))
	for code := range codes {
		out = append(out, code)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}
