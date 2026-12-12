package api

import (
	"encoding/json"
	"net/http"
	"os"
	"sync"

	"github.com/labstack/echo/v4"

	"github.com/redhatinsights/ros-ocp-backend/internal/plugin"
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
			filtered[path] = filterPluginEnums(methods)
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

// pluginEnumTermProvider marks an enum that lists plugins implementing
// plugin.TermProvider (#1191). The authored document keeps the full set so it
// documents the product, while the served copy keeps only the names a request
// can actually use: the same plugin.ByTrait[plugin.TermProvider] walk that
// /settings/terms validates against, so an enum value in the served copy is a
// value that answers 200.
const pluginEnumTermProvider = "term-provider"

// filterPluginEnums narrows the enum of every parameter carrying
// x-plugin-enum to the plugins enabled for that token, keeping the authored
// order. It returns the original path item when nothing changes, so the
// all-enabled case shares the cached document instead of copying it.
//
// Every level it changes is copied: the cached authored spec is read by
// concurrent requests, and an in-place edit would leave the first request's
// plugin state visible to the next.
func filterPluginEnums(methodsRaw interface{}) interface{} {
	methods, ok := methodsRaw.(map[string]interface{})
	if !ok {
		return methodsRaw
	}

	var filtered map[string]interface{}
	httpMethods := []string{"get", "post", "put", "patch", "delete", "head", "options"}
	for _, method := range httpMethods {
		op, ok := methods[method].(map[string]interface{})
		if !ok {
			continue
		}
		narrowed := filterOperationPluginEnums(op)
		if narrowed == nil {
			continue
		}
		if filtered == nil {
			filtered = make(map[string]interface{}, len(methods))
			for k, v := range methods {
				filtered[k] = v
			}
		}
		filtered[method] = narrowed
	}
	if filtered == nil {
		return methodsRaw
	}
	return filtered
}

// filterOperationPluginEnums returns a copy of op with the marked enums
// narrowed, or nil when no parameter needs a narrower enum. An unknown token or
// a malformed schema/enum is left exactly as authored: the marker is a promise
// about the value set, and guessing at a broken one would hide the mistake
// instead of serving it.
func filterOperationPluginEnums(op map[string]interface{}) map[string]interface{} {
	params, ok := op["parameters"].([]interface{})
	if !ok {
		return nil
	}

	var narrowedParams []interface{}
	for i, paramRaw := range params {
		param, ok := paramRaw.(map[string]interface{})
		if !ok {
			continue
		}
		token, ok := param["x-plugin-enum"].(string)
		if !ok || token == "" {
			continue
		}
		enum, schema, ok := narrowedPluginEnum(param["schema"], token)
		if !ok {
			continue
		}
		if narrowedParams == nil {
			narrowedParams = make([]interface{}, len(params))
			copy(narrowedParams, params)
		}
		newParam := make(map[string]interface{}, len(param))
		for k, v := range param {
			newParam[k] = v
		}
		newSchema := make(map[string]interface{}, len(schema))
		for k, v := range schema {
			newSchema[k] = v
		}
		newSchema["enum"] = enum
		newParam["schema"] = newSchema
		narrowedParams[i] = newParam
	}
	if narrowedParams == nil {
		return nil
	}

	narrowed := make(map[string]interface{}, len(op))
	for k, v := range op {
		narrowed[k] = v
	}
	narrowed["parameters"] = narrowedParams
	return narrowed
}

// narrowedPluginEnum intersects an authored enum with the enabled names for
// token. ok is false when the value should be left alone: an unknown token, a
// schema that is not an object, an enum that is not a string list, or an
// authored set the enabled plugins do not narrow.
func narrowedPluginEnum(schemaRaw interface{}, token string) ([]interface{}, map[string]interface{}, bool) {
	schema, ok := schemaRaw.(map[string]interface{})
	if !ok {
		return nil, nil, false
	}
	enumRaw, ok := schema["enum"].([]interface{})
	if !ok || len(enumRaw) == 0 {
		return nil, nil, false
	}

	enabled, ok := enabledPluginNames(token)
	if !ok {
		return nil, nil, false
	}

	narrowed := make([]interface{}, 0, len(enumRaw))
	for _, valueRaw := range enumRaw {
		value, ok := valueRaw.(string)
		if !ok {
			return nil, nil, false
		}
		if enabled[value] {
			narrowed = append(narrowed, value)
		}
	}
	if len(narrowed) == len(enumRaw) {
		return nil, nil, false
	}
	return narrowed, schema, true
}

// enabledPluginNames is the x-plugin-enum token table. A token absent from it
// leaves the enum as authored; the spec census test pins the token set, so a
// new marker cannot be added without a filter behind it.
func enabledPluginNames(token string) (map[string]bool, bool) {
	if token != pluginEnumTermProvider {
		return nil, false
	}
	providers := plugin.ByTrait[plugin.TermProvider]()
	enabled := make(map[string]bool, len(providers))
	for _, provider := range providers {
		enabled[provider.Name()] = true
	}
	return enabled, true
}
