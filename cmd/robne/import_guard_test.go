package main

import (
	"go/parser"
	"go/token"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestProductionFilesDoNotImportEngineGodPackage(t *testing.T) {
	t.Parallel()
	banned := []string{
		"github.com/redhatinsights/ros-ocp-backend/internal/engine",
		"github.com/redhatinsights/ros-ocp-backend/internal/costdata",
		// #1261: robne is registry-independent (#1239 ruling 3). The
		// plugins command EXECUTES a server binary; it must never link the
		// server registry or aggregator.
		"github.com/redhatinsights/ros-ocp-backend/internal/plugin",
		"github.com/redhatinsights/ros-ocp-backend/internal/plugins",
	}
	entries, err := os.ReadDir(".")
	require.NoError(t, err)
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), name, nil, parser.ImportsOnly)
		require.NoError(t, err)
		for _, imp := range f.Imports {
			path, err := strconv.Unquote(imp.Path.Value)
			require.NoError(t, err)
			for _, root := range banned {
				if path == root || strings.HasPrefix(path, root+"/") {
					t.Errorf("%s must not import %s", name, path)
				}
			}
		}
	}
}
