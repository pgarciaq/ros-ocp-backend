package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/labstack/echo/v4"

	"github.com/redhatinsights/ros-ocp-backend/internal/db"
	"github.com/redhatinsights/ros-ocp-backend/internal/engine"
	"github.com/redhatinsights/ros-ocp-backend/internal/engine/vm"
)

const vmRecommendationType = "vm"

var vmTermAPINames = []string{"short_term", "medium_term", "long_term"}

type vmTermSettingsRequest struct {
	Terms []vmTermSettingsItem `json:"terms"`
}

type vmTermSettingsItem struct {
	Name               string   `json:"name"`
	WindowDays         int      `json:"window_days"`
	MinDataDays        *int     `json:"min_data_days,omitempty"`
	DecayHalfLifeHours *float64 `json:"decay_halflife_hours,omitempty"`
}

type vmTermSettingsResponse struct {
	Terms          []vmTermSettingsResponseItem `json:"terms"`
	SettingsLocked bool                         `json:"settings_locked,omitempty"`
}

type vmTermSettingsResponseItem struct {
	Name               string  `json:"name"`
	WindowDays         int     `json:"window_days"`
	MinDataDays        int     `json:"min_data_days"`
	DecayHalfLifeHours float64 `json:"decay_halflife_hours"`
	Locked             bool    `json:"locked"`
	IsDefault          bool    `json:"is_default"`
}

// GetVMSettings handles GET /recommendations/openshift/settings/vm.
func GetVMSettings(c echo.Context) error {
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

	resp, err := vm.GetVMSettingsForAPI(c.Request().Context(), pool, orgID)
	if err != nil {
		hlog.Errorf("get VM settings failed: %v", err)
		return c.JSON(http.StatusServiceUnavailable, echo.Map{
			"status":  "error",
			"message": "unable to read VM settings",
		})
	}
	return c.JSON(http.StatusOK, resp)
}

// DeleteVMSettings handles DELETE /recommendations/openshift/settings/vm.
func DeleteVMSettings(c echo.Context) error {
	if err := requireSettingsWrite(c); err != nil {
		return err
	}
	if engine.IsSettingsLocked(vmRecommendationType) {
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

	if err := vm.DeleteVMSettings(c.Request().Context(), pool, orgID); err != nil {
		hlog.Errorf("delete VM settings failed: %v", err)
		return c.JSON(http.StatusServiceUnavailable, echo.Map{
			"status":  "error",
			"message": "unable to delete VM settings",
		})
	}
	return c.NoContent(http.StatusNoContent)
}

// PutVMSettings handles PUT /recommendations/openshift/settings/vm.
func PutVMSettings(c echo.Context) error {
	if err := requireSettingsWrite(c); err != nil {
		return err
	}
	if engine.IsSettingsLocked(vmRecommendationType) {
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

	if err := vm.UpdateVMSettings(c.Request().Context(), pool, orgID, json.RawMessage(body)); err != nil {
		var valErr *engine.ThresholdValidationError
		if errors.As(err, &valErr) {
			return c.JSON(http.StatusBadRequest, echo.Map{
				"status":            "error",
				"message":           valErr.Error(),
				"validation_errors": valErr.Errors,
			})
		}
		if errors.Is(err, engine.ErrFieldsLocked) {
			return c.JSON(http.StatusForbidden, echo.Map{
				"status":        "error",
				"message":       "one or more fields are locked by environment configuration and cannot be modified via the API",
				"locked_fields": engine.LockedFieldsFromError(err),
			})
		}
		if isVMSettingsClientError(err) {
			return c.JSON(http.StatusBadRequest, echo.Map{
				"status":  "error",
				"message": err.Error(),
			})
		}
		hlog.Errorf("put VM settings failed: %v", err)
		return c.JSON(http.StatusServiceUnavailable, echo.Map{
			"status":  "error",
			"message": "unable to update VM settings",
		})
	}

	resp, err := vm.GetVMSettingsForAPI(c.Request().Context(), pool, orgID)
	if err != nil {
		return c.JSON(http.StatusServiceUnavailable, echo.Map{
			"status":  "error",
			"message": "settings saved but unable to read back",
		})
	}
	return c.JSON(http.StatusOK, resp)
}

// GetVMTermSettings handles GET /recommendations/openshift/settings/vm/terms.
func GetVMTermSettings(c echo.Context) error {
	xrhid, err := requireXRHID(c)
	if err != nil {
		return err
	}
	orgID := xrhid.Identity.OrgID
	hlog := requestLogger(c, orgID)

	ctx := c.Request().Context()
	terms, err := engine.LoadTermConfigCached(ctx, db.GetPool(), orgID, vmRecommendationType)
	if err != nil {
		hlog.Errorf("failed to load VM term config: %v", err)
		return c.JSON(http.StatusServiceUnavailable, echo.Map{
			"status":  "error",
			"message": "failed to load term configuration",
		})
	}

	defaults := engine.DefaultTermsForPlugin(vmRecommendationType)
	items := make([]vmTermSettingsResponseItem, len(terms))
	for i, t := range terms {
		apiName := vmTermAPINames[i]
		if i >= len(vmTermAPINames) {
			apiName = t.Name
		}
		isDefault := i < len(defaults) &&
			t.WindowDays == defaults[i].WindowDays &&
			t.MinDataDays == defaults[i].MinDataDays &&
			t.DecayHalfLifeHours == defaults[i].DecayHalfLifeHours
		items[i] = vmTermSettingsResponseItem{
			Name:               apiName,
			WindowDays:         t.WindowDays,
			MinDataDays:        t.MinDataDays,
			DecayHalfLifeHours: t.DecayHalfLifeHours,
			// #866: lock probes use the shared ord vocabulary (the env
			// spellings), not the display names served above.
			Locked:    engine.IsTermLocked(vmRecommendationType, termOrdNames[i]),
			IsDefault: isDefault,
		}
	}

	return c.JSON(http.StatusOK, vmTermSettingsResponse{
		Terms:          items,
		SettingsLocked: engine.IsSettingsLocked(vmRecommendationType),
	})
}

// DeleteVMTermSettings handles DELETE /recommendations/openshift/settings/vm/terms.
func DeleteVMTermSettings(c echo.Context) error {
	if err := requireSettingsWrite(c); err != nil {
		return err
	}
	if engine.IsSettingsLocked(vmRecommendationType) {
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

	if err := vm.DeleteVMTermSettings(c.Request().Context(), pool, orgID); err != nil {
		hlog.Errorf("delete VM term settings failed: %v", err)
		return c.JSON(http.StatusServiceUnavailable, echo.Map{
			"status":  "error",
			"message": "unable to delete VM term settings",
		})
	}
	// 204: every settings DELETE answers No Content; GET serves the reset values (#1192).
	return c.NoContent(http.StatusNoContent)
}

// PutVMTermSettings handles PUT /recommendations/openshift/settings/vm/terms.
func PutVMTermSettings(c echo.Context) error {
	if err := requireSettingsWrite(c); err != nil {
		return err
	}
	if engine.IsSettingsLocked(vmRecommendationType) {
		return respondSettingsLockedForbidden(c)
	}
	xrhid, err := requireXRHID(c)
	if err != nil {
		return err
	}
	orgID := xrhid.Identity.OrgID
	hlog := requestLogger(c, orgID)

	var req vmTermSettingsRequest
	body := http.MaxBytesReader(c.Response(), c.Request().Body, 1<<20)
	if err := json.NewDecoder(body).Decode(&req); err != nil {
		return c.JSON(http.StatusBadRequest, echo.Map{
			"status":  "error",
			"message": "invalid JSON body",
		})
	}

	if len(req.Terms) == 0 || len(req.Terms) > 3 {
		return c.JSON(http.StatusBadRequest, echo.Map{
			"status":  "error",
			"message": "terms must contain 1-3 items",
		})
	}

	maxWin := engine.PluginMaxWindowDays(vmRecommendationType)
	var lockedTerms []string
	// Keyed on the storage ord: this route accepts both the display spelling
	// (short_term) and the ord (short), and both write the same row, so a body
	// naming one term twice must be rejected rather than silently last-wins
	// (#1173, V21-LEG3-S06-03).
	seenOrd := make(map[int]string, len(req.Terms))
	for _, t := range req.Terms {
		engineName, mapErr := vmTermNameToEngine(t.Name)
		if mapErr != nil {
			return c.JSON(http.StatusBadRequest, echo.Map{
				"status":  "error",
				"message": mapErr.Error(),
			})
		}
		ord, ok := termNameToOrd[engineName]
		if !ok {
			// Unreachable while vmTermNameToEngine and termNameToOrd agree;
			// failing closed keeps a future rename from writing ord 0.
			return c.JSON(http.StatusBadRequest, echo.Map{
				"status":  "error",
				"message": "term name must be one of: short_term, medium_term, long_term",
			})
		}
		if first, dup := seenOrd[ord]; dup {
			return c.JSON(http.StatusBadRequest, echo.Map{
				"status": "error",
				"message": fmt.Sprintf(
					"term %q named more than once (%q and %q); both spellings set the same term, so send it once",
					termOrdNames[ord-1], first, t.Name),
			})
		}
		seenOrd[ord] = t.Name
		if t.WindowDays < 1 || t.WindowDays > maxWin {
			return c.JSON(http.StatusBadRequest, echo.Map{
				"status":  "error",
				"message": fmt.Sprintf("window_days must be between 1 and %d for vm", maxWin),
			})
		}
		if t.MinDataDays != nil && (*t.MinDataDays < 1 || *t.MinDataDays > t.WindowDays) {
			return c.JSON(http.StatusBadRequest, echo.Map{
				"status":  "error",
				"message": "min_data_days must be between 1 and window_days",
			})
		}
		if t.DecayHalfLifeHours != nil && *t.DecayHalfLifeHours < 0 {
			return c.JSON(http.StatusBadRequest, echo.Map{
				"status":  "error",
				"message": "decay_halflife_hours must be non-negative",
			})
		}
		if t.DecayHalfLifeHours != nil && *t.DecayHalfLifeHours > 8760 {
			return c.JSON(http.StatusBadRequest, echo.Map{
				"status":  "error",
				"message": "decay_halflife_hours must not exceed 8760 (1 year)",
			})
		}
		if engine.IsTermLocked(vmRecommendationType, engineName) {
			lockedTerms = append(lockedTerms, t.Name)
		}
	}

	if len(lockedTerms) > 0 {
		return c.JSON(http.StatusUnprocessableEntity, echo.Map{
			"status":       "error",
			"message":      "one or more terms are locked by administrator and cannot be modified",
			"locked_terms": lockedTerms,
		})
	}

	ctx := c.Request().Context()
	pool := db.GetPool()
	if pool == nil {
		return c.JSON(http.StatusServiceUnavailable, echo.Map{
			"status":  "error",
			"message": "database connection unavailable",
		})
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		hlog.Errorf("failed to begin tx for VM term settings: %v", err)
		return c.JSON(http.StatusServiceUnavailable, echo.Map{
			"status":  "error",
			"message": "database error",
		})
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	// #1145: upsert only, mirroring the generic terms route. An omitted term
	// keeps its row, so omitting an administrator-locked term (the only term a
	// payload may not name) no longer deletes the tenant's stored values.
	// DELETE /settings/vm/terms is the reset verb.
	for _, t := range req.Terms {
		engineName, _ := vmTermNameToEngine(t.Name)
		ord := termNameToOrd[engineName]
		var minData int
		if t.MinDataDays != nil {
			minData = *t.MinDataDays
		} else {
			minData = engine.ComputeMinDataDays(t.WindowDays)
		}
		var decayHL *float64
		if t.DecayHalfLifeHours != nil {
			decayHL = t.DecayHalfLifeHours
		}
		if _, err := tx.Exec(ctx,
			`INSERT INTO org_recommendation_terms (org_id, recommendation_type, term_ord, window_days, min_data_days, decay_halflife_hours)
			 VALUES ($1, $2, $3, $4, $5, $6)
			 ON CONFLICT (org_id, recommendation_type, term_ord) DO UPDATE SET
			   window_days = $4, min_data_days = $5, decay_halflife_hours = $6`,
			orgID, vmRecommendationType, ord, t.WindowDays, minData, decayHL,
		); err != nil {
			hlog.Errorf("failed to upsert VM term settings: %v", err)
			return c.JSON(http.StatusServiceUnavailable, echo.Map{
				"status":  "error",
				"message": "database error",
			})
		}
	}

	if err := tx.Commit(ctx); err != nil {
		hlog.Errorf("failed to commit VM term settings: %v", err)
		return c.JSON(http.StatusServiceUnavailable, echo.Map{
			"status":  "error",
			"message": "database error",
		})
	}

	engine.InvalidateTermCache(orgID, vmRecommendationType)
	return GetVMTermSettings(c)
}

func isVMSettingsClientError(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "invalid request body") ||
		strings.Contains(msg, "invalid thresholds") ||
		strings.Contains(msg, "invalid memory_floors") ||
		strings.Contains(msg, "invalid stability") ||
		strings.Contains(msg, "invalid disk") ||
		strings.Contains(msg, "invalid io") ||
		strings.Contains(msg, "invalid instance_type_matching") ||
		strings.Contains(msg, "unknown field")
}

func vmTermNameToEngine(name string) (string, error) {
	switch name {
	case "short_term", "short":
		return "short", nil
	case "medium_term", "medium":
		return "medium", nil
	case "long_term", "long":
		return "long", nil
	default:
		return "", fmt.Errorf("term name must be one of: short_term, medium_term, long_term")
	}
}
