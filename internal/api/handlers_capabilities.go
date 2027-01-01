package api

import (
	"net/http"

	"github.com/labstack/echo/v4"
	"github.com/redhatinsights/ros-ocp-backend/internal/plugin"
)

type capabilityItem struct {
	Name          string `json:"name"`
	SupportsTerms bool   `json:"supports_terms"`
	Enabled       bool   `json:"enabled"`
}

type capabilitiesResponse struct {
	RecommendationTypes []capabilityItem `json:"recommendation_types"`
	BusinessHours       bool             `json:"business_hours"`
}

// GetCapabilities handles GET /recommendations/openshift/settings/capabilities.
// It lists all registered production plugins, their enabled state, and whether they
// support configurable recommendation terms. Disabled plugins are included so that
// API consumers can discover what domains exist even if temporarily turned off.
func GetCapabilities(c echo.Context) error {
	allPlugins := plugin.All()
	var items []capabilityItem
	for _, p := range allPlugins {
		_, supportTerms := p.(plugin.TermProvider)
		items = append(items, capabilityItem{
			Name:          p.Name(),
			SupportsTerms: supportTerms,
			Enabled:       p.Enabled(),
		})
	}

	return c.JSON(http.StatusOK, capabilitiesResponse{
		RecommendationTypes: items,
		BusinessHours:       businessHoursRoutesActive(),
	})
}
