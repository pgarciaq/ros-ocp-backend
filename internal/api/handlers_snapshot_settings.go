package api

import (
	"errors"
	"net/http"

	"github.com/labstack/echo/v4"

	"github.com/redhatinsights/ros-ocp-backend/internal/db"
	"github.com/redhatinsights/ros-ocp-backend/internal/engine"
	"github.com/redhatinsights/ros-ocp-backend/internal/engine/snapshot"
)

// GetSnapshotSettings handles GET /recommendations/openshift/settings/snapshot.
func GetSnapshotSettings(c echo.Context) error {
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

	resp, err := snapshot.GetSnapshotSettingsForAPI(c.Request().Context(), pool, orgID)
	if err != nil {
		hlog.Errorf("get snapshot settings failed: %v", err)
		return c.JSON(http.StatusServiceUnavailable, echo.Map{
			"status":  "error",
			"message": "unable to read snapshot settings",
		})
	}

	return c.JSON(http.StatusOK, resp)
}

// DeleteSnapshotSettings handles DELETE /recommendations/openshift/settings/snapshot.
func DeleteSnapshotSettings(c echo.Context) error {
	if err := requireSettingsWrite(c); err != nil {
		return err
	}
	if engine.IsSettingsLocked("snapshot") {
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

	if err := snapshot.DeleteSnapshotSettings(c.Request().Context(), pool, orgID); err != nil {
		hlog.Errorf("delete snapshot settings failed: %v", err)
		return c.JSON(http.StatusServiceUnavailable, echo.Map{
			"status":  "error",
			"message": "unable to delete snapshot settings",
		})
	}

	// Same trigger as the PUT and as DeleteSnapshotCostRate: the deleted age
	// thresholds and managed-namespace list are inputs to every snapshot
	// classification, so the rows recompute (#1066).
	engine.TriggerThresholdRecalculationAsync(pool, orgID, "snapshot")

	return c.NoContent(http.StatusNoContent)
}

// DeleteSnapshotCostRate handles
// DELETE /recommendations/openshift/settings/snapshot/cost-rate.
//
// It clears only the org's cost-per-GiB override so the rate falls back to the
// env lock or each cluster's cost-model storage rate, leaving the age
// thresholds the tenant tuned untouched. GET then reports a null rate with
// source "unset" (#1092).
func DeleteSnapshotCostRate(c echo.Context) error {
	if err := requireSettingsWrite(c); err != nil {
		return err
	}
	if engine.IsSettingsLocked("snapshot") {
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

	// The env rate is only in force while the org holds no rate of its own
	// (ResolveCostPerGiBMonthWithSource puts a stored rate first). When it does,
	// this route is the only way to release the org onto the administrator's
	// value, so refusing it left the two locked against each other (#1173,
	// V21-LEG1-S10-06).
	ctx := c.Request().Context()
	hasStoredCostRate, err := snapshot.HasStoredCostRate(ctx, pool, orgID)
	if err != nil {
		hlog.Errorf("read snapshot cost rate: %v", err)
		return c.JSON(http.StatusServiceUnavailable, echo.Map{
			"status":  "error",
			"message": "unable to read snapshot cost rate",
		})
	}
	if snapshot.IsFieldLocked("cost_per_gib_month_usd", hasStoredCostRate) {
		return c.JSON(http.StatusForbidden, echo.Map{
			"status":        "error",
			"message":       "one or more fields are locked by environment configuration and cannot be modified via the API",
			"locked_fields": []string{"cost_per_gib_month_usd"},
		})
	}

	if err := snapshot.ClearSnapshotCostRate(ctx, pool, orgID); err != nil {
		hlog.Errorf("clear snapshot cost rate failed: %v", err)
		return c.JSON(http.StatusServiceUnavailable, echo.Map{
			"status":  "error",
			"message": "unable to clear snapshot cost rate",
		})
	}

	// The cleared rate changes what snapshot savings are priced at, exactly as a
	// PUT does, so the same recalculation is triggered.
	engine.TriggerThresholdRecalculationAsync(pool, orgID, "snapshot")

	return c.NoContent(http.StatusNoContent)
}

// PutSnapshotSettings handles PUT /recommendations/openshift/settings/snapshot.
func PutSnapshotSettings(c echo.Context) error {
	if err := requireSettingsWrite(c); err != nil {
		return err
	}
	if engine.IsSettingsLocked("snapshot") {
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

	var update snapshot.SnapshotSettingsUpdate
	if err := c.Bind(&update); err != nil {
		return c.JSON(http.StatusBadRequest, echo.Map{
			"status":  "error",
			"message": "invalid request body",
		})
	}

	if err := snapshot.UpdateSnapshotSettings(c.Request().Context(), pool, orgID, update); err != nil {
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
		hlog.Errorf("put snapshot settings failed: %v", err)
		return c.JSON(http.StatusServiceUnavailable, echo.Map{
			"status":  "error",
			"message": "unable to update snapshot settings",
		})
	}

	engine.TriggerThresholdRecalculationAsync(pool, orgID, "snapshot")

	resp, err := snapshot.GetSnapshotSettingsForAPI(c.Request().Context(), pool, orgID)
	if err != nil {
		return c.JSON(http.StatusServiceUnavailable, echo.Map{
			"status":  "error",
			"message": "settings saved but unable to read back",
		})
	}

	return c.JSON(http.StatusOK, resp)
}
