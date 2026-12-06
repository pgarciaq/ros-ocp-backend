package api

import (
	"net/http"
	"strings"

	"github.com/labstack/echo/v4"
	"github.com/labstack/echo/v4/middleware"
)

// settingsWriteBodyLimit caps request bodies on settings writes. It is applied
// once on the v1 group rather than inside each handler, because the settings
// routes are registered by several plugins and a per-handler cap is exactly the
// shape that leaves one route unbounded (#1066).
//
// Requests that are not settings writes pass straight through: this middleware
// sits on every v1 request, and only the settings prefix is bounded here.
func settingsWriteBodyLimit(limit string) echo.MiddlewareFunc {
	limited := middleware.BodyLimit(limit)
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		limitedNext := limited(next)
		return func(c echo.Context) error {
			if isSettingsWriteRequest(c.Request().Method, c.Request().URL.Path) {
				return limitedNext(c)
			}
			return next(c)
		}
	}
}

// isSettingsWriteRequest reports whether a request writes a settings document.
// Reads stay unbounded here: a GET carries no body, and the settings GETs are
// not part of the write path this cap protects.
func isSettingsWriteRequest(method, path string) bool {
	switch method {
	case http.MethodPut, http.MethodPost, http.MethodPatch, http.MethodDelete:
	default:
		return false
	}
	return strings.Contains(path, "/recommendations/openshift/settings/")
}
