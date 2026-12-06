package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/labstack/echo/v4"
	"github.com/redhatinsights/ros-ocp-backend/internal/db"
	"github.com/redhatinsights/ros-ocp-backend/internal/engine"
)

func validateThresholdRecommendationType(c echo.Context) (string, error) {
	rt := c.QueryParam("recommendation_type")
	if rt == "" {
		return "", echo.NewHTTPError(http.StatusBadRequest, echo.Map{
			"status":  "error",
			"message": "recommendation_type query parameter is required",
		})
	}
	return validateThresholdRecommendationTypeValue(rt)
}

func validateThresholdRecommendationTypeValue(rt string) (string, error) {
	switch rt {
	case "container", "namespace", "node", "gpu", "pvc":
		return rt, nil
	default:
		return "", echo.NewHTTPError(http.StatusBadRequest, echo.Map{
			"status":  "error",
			"message": "recommendation_type must be one of: container, namespace, node, gpu, pvc",
		})
	}
}

// GetThresholdSettings handles GET /recommendations/openshift/settings/thresholds (deprecated alias).
func GetThresholdSettings(c echo.Context) error {
	rt, err := validateThresholdRecommendationType(c)
	if err != nil {
		return err
	}
	return respondGetThresholdSettings(c, rt, true)
}

func respondGetThresholdSettings(c echo.Context, rt string, deprecated bool) error {
	if deprecated {
		setThresholdDeprecationHeaders(c, rt)
	}

	xrhid, err := requireXRHID(c)
	if err != nil {
		return err
	}
	orgID := xrhid.Identity.OrgID
	hlog := requestLogger(c, orgID)

	pool := db.GetPool()
	if pool == nil {
		return c.JSON(http.StatusServiceUnavailable, echo.Map{
			"status":  "error",
			"message": "database connection unavailable",
		})
	}

	resp, err := engine.GetThresholdSettingsForAPI(c.Request().Context(), pool, orgID, rt)
	if err != nil {
		hlog.Errorf("get threshold settings failed: %v", err)
		return c.JSON(http.StatusServiceUnavailable, echo.Map{
			"status":  "error",
			"message": "unable to read threshold settings",
		})
	}

	return c.JSON(http.StatusOK, resp)
}

// PutThresholdSettings handles PUT /recommendations/openshift/settings/thresholds (deprecated alias).
func PutThresholdSettings(c echo.Context) error {
	rt, err := validateThresholdRecommendationType(c)
	if err != nil {
		return err
	}
	return respondPutThresholdSettings(c, rt, true)
}

func respondPutThresholdSettings(c echo.Context, rt string, deprecated bool) error {
	if deprecated {
		setThresholdDeprecationHeaders(c, rt)
	}

	if err := requireSettingsWrite(c); err != nil {
		return err
	}
	if engine.IsSettingsLocked(rt) {
		return respondSettingsLockedForbidden(c)
	}
	xrhid, err := requireXRHID(c)
	if err != nil {
		return err
	}
	orgID := xrhid.Identity.OrgID
	hlog := requestLogger(c, orgID)

	pool := db.GetPool()
	if pool == nil {
		return c.JSON(http.StatusServiceUnavailable, echo.Map{
			"status":  "error",
			"message": "database connection unavailable",
		})
	}

	body, err := io.ReadAll(c.Request().Body)
	if err != nil {
		return c.JSON(http.StatusBadRequest, echo.Map{
			"status":  "error",
			"message": "invalid request body",
		})
	}

	if err := engine.UpdateThresholdSettings(c.Request().Context(), pool, orgID, rt, json.RawMessage(body)); err != nil {
		var valErr *engine.ThresholdValidationError
		if errors.As(err, &valErr) {
			return c.JSON(http.StatusBadRequest, echo.Map{
				"status":            "error",
				"message":           valErr.Error(),
				"validation_errors": valErr.Errors,
			})
		}
		if errors.Is(err, engine.ErrFieldsLocked) {
			lockedFields := engine.LockedFieldsFromError(err)
			return c.JSON(http.StatusForbidden, echo.Map{
				"status":        "error",
				"message":       "one or more fields are locked by environment configuration and cannot be modified via the API",
				"locked_fields": lockedFields,
			})
		}
		hlog.Errorf("put threshold settings failed: %v", err)
		return c.JSON(http.StatusServiceUnavailable, echo.Map{
			"status":  "error",
			"message": "unable to update threshold settings",
		})
	}

	// Recalculate before the read-back (#1066): the write has already
	// committed, so a read-back failure used to answer 503 having never
	// triggered the recalculation — the settings changed and nothing
	// recomputed. The trigger cannot un-happen a failed response, so it goes
	// first; the 503 below now means only "the response could not be built".
	engine.TriggerThresholdRecalculationAsync(pool, orgID, rt)

	resp, err := engine.GetThresholdSettingsForAPI(c.Request().Context(), pool, orgID, rt)
	if err != nil {
		return c.JSON(http.StatusServiceUnavailable, echo.Map{
			"status":  "error",
			"message": "settings saved and recalculation triggered, but unable to read back",
		})
	}

	return c.JSON(http.StatusOK, resp)
}

// DeleteThresholdSettings handles DELETE /recommendations/openshift/settings/thresholds (deprecated alias).
func DeleteThresholdSettings(c echo.Context) error {
	rt, err := validateThresholdRecommendationType(c)
	if err != nil {
		return err
	}
	return respondDeleteThresholdSettings(c, rt, true)
}

func respondDeleteThresholdSettings(c echo.Context, rt string, deprecated bool) error {
	if deprecated {
		setThresholdDeprecationHeaders(c, rt)
	}

	if err := requireSettingsWrite(c); err != nil {
		return err
	}
	xrhid, err := requireXRHID(c)
	if err != nil {
		return err
	}
	orgID := xrhid.Identity.OrgID
	hlog := requestLogger(c, orgID)

	if engine.IsSettingsLocked(rt) {
		return respondSettingsLockedForbidden(c)
	}

	pool := db.GetPool()
	if pool == nil {
		return c.JSON(http.StatusServiceUnavailable, echo.Map{
			"status":  "error",
			"message": "database connection unavailable",
		})
	}

	if err := engine.DeleteThresholdSettings(c.Request().Context(), pool, orgID, rt); err != nil {
		hlog.Errorf("delete threshold settings failed: %v", err)
		return c.JSON(http.StatusServiceUnavailable, echo.Map{
			"status":  "error",
			"message": "unable to reset threshold settings",
		})
	}

	// Resetting an override changes every recommendation computed under it, so
	// DELETE owes the same recalculation its PUT sibling fires (#1066). Without
	// it the deleted values kept serving until the next operator upload.
	engine.TriggerThresholdRecalculationAsync(pool, orgID, rt)

	return c.NoContent(http.StatusNoContent)
}
