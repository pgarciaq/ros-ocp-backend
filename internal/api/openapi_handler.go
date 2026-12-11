package api

import (
	"encoding/json"
	"net/http"
	"os"
	"sync"

	"github.com/labstack/echo/v4"
)

var (
	openapiOnce sync.Once
	openapiSpec map[string]interface{}
	openapiErr  error
	// Indirected for unit testing: the sync.Once loader cannot be re-driven
	// with bad input, so tests swap the reader (and reset the Once) instead
	// (#564). Production always uses os.ReadFile.
	openapiReadFile = os.ReadFile
)

func loadOpenAPISpec() (map[string]interface{}, error) {
	openapiOnce.Do(func() {
		data, err := openapiReadFile("openapi.json")
		if err != nil {
			openapiErr = err
			return
		}
		openapiSpec, openapiErr = parseOpenAPISpec(data)
	})
	return openapiSpec, openapiErr
}

// parseOpenAPISpec decodes raw spec bytes. Split out for unit testing: the
// cached loader above cannot be re-driven with bad input (sync.Once).
func parseOpenAPISpec(data []byte) (map[string]interface{}, error) {
	var spec map[string]interface{}
	if err := json.Unmarshal(data, &spec); err != nil {
		return nil, err
	}
	return spec, nil
}

// ServeFilteredOpenAPI returns the OpenAPI spec with disabled plugin paths removed.
func ServeFilteredOpenAPI(c echo.Context) error {
	spec, err := loadOpenAPISpec()
	if err != nil {
		return c.JSON(http.StatusInternalServerError, echo.Map{"error": "failed to load openapi.json"})
	}

	filtered := filterSpecByPlugins(spec)
	return c.JSON(http.StatusOK, filtered)
}

func filterSpecByPlugins(spec map[string]interface{}) map[string]interface{} {
	result := make(map[string]interface{}, len(spec))
	for k, v := range spec {
		if k == "paths" {
			result[k] = filterPaths(v)
		} else {
			result[k] = v
		}
	}
	return result
}

func filterPaths(pathsRaw interface{}) interface{} {
	paths, ok := pathsRaw.(map[string]interface{})
	if !ok {
		return pathsRaw
	}

	filtered := make(map[string]interface{}, len(paths))
	for path, methods := range paths {
		if shouldIncludePath(methods) {
			filtered[path] = methods
		}
	}
	return filtered
}

// shouldIncludePath checks all HTTP methods in a path item; if ANY operation
// names a disabled plugin in x-plugin-required, or a config switch that is off
// in x-requires-config, the entire path is excluded. The second check is what
// keeps the promise the spec's plugin-system note makes: a path in the served
// copy is a path the process can answer (#1194).
func shouldIncludePath(methodsRaw interface{}) bool {
	methods, ok := methodsRaw.(map[string]interface{})
	if !ok {
		return true
	}

	httpMethods := []string{"get", "post", "put", "patch", "delete", "head", "options"}
	for _, method := range httpMethods {
		op, ok := methods[method].(map[string]interface{})
		if !ok {
			continue
		}
		if pluginName, ok := op["x-plugin-required"].(string); ok && pluginName != "" {
			if !pluginRecommendationRoutesActive(pluginName) {
				return false
			}
		}
		tokens, ok := configRequirementsFromSpec(op["x-requires-config"])
		if !ok || !configRequirementsActive(tokens) {
			return false
		}
	}
	return true
}

// configRequirementsFromSpec reads an x-requires-config value as a token list.
// Absent means "no extra requirement"; a malformed value (not an array of
// strings) is reported as unsatisfiable, so the served copy withholds the path
// rather than promising one the process may not register (#1194).
func configRequirementsFromSpec(raw interface{}) ([]string, bool) {
	if raw == nil {
		return nil, true
	}
	items, ok := raw.([]interface{})
	if !ok {
		return nil, false
	}
	tokens := make([]string, 0, len(items))
	for _, item := range items {
		token, ok := item.(string)
		if !ok || token == "" {
			return nil, false
		}
		tokens = append(tokens, token)
	}
	return tokens, true
}
