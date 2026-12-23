package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/labstack/echo/v4"

	"github.com/redhatinsights/ros-ocp-backend/internal/clustercache"
	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	"github.com/redhatinsights/ros-ocp-backend/internal/db"
	"github.com/redhatinsights/ros-ocp-backend/internal/engine"
	"github.com/redhatinsights/ros-ocp-backend/internal/fleetheatmap"
	"github.com/redhatinsights/ros-ocp-backend/internal/fleetsummary"
	"github.com/redhatinsights/ros-ocp-backend/internal/reship"
)

const (
	businessHoursStorageWarning = "Enabling business hours approximately doubles digest storage for affected scopes."
	// Overnight wrap is classified in librohne/bhschedule.InBusinessHours, not in PUT.
	businessHoursOvernightWarning = "Overnight windows wrap past midnight on the local wall clock (not elapsed duration): samples after midnight belong to the previous calendar day's shift (for example Friday 22:00–06:00 includes Saturday morning until end_time). DST may skip or repeat an hour inside the window."
)

var (
	validBusinessDays = map[string]struct{}{
		"monday": {}, "tuesday": {}, "wednesday": {}, "thursday": {},
		"friday": {}, "saturday": {}, "sunday": {},
	}
	hhmmPattern = regexp.MustCompile(`^([01][0-9]|2[0-3]):[0-5][0-9]$`)
)

type businessHoursScheduleBody struct {
	Days      []string `json:"days"`
	StartTime string   `json:"start_time"`
	EndTime   string   `json:"end_time"`
}

type businessHoursPutRequest struct {
	Timezone       string                    `json:"timezone"`
	Schedule       businessHoursScheduleBody `json:"schedule"`
	OffHoursWeight *float64                  `json:"off_hours_weight"`
	// Enabled stays raw so an omitted key and an explicit null are
	// distinguishable; a *bool reads both as nil (#1173, V21-LEG3-S06-04).
	Enabled json.RawMessage `json:"enabled"`
}

type businessHoursSettingsResponse struct {
	Timezone          string                     `json:"timezone,omitempty"`
	Schedule          *businessHoursScheduleBody `json:"schedule,omitempty"`
	OffHoursWeight    float64                    `json:"off_hours_weight,omitempty"`
	Enabled           bool                       `json:"enabled"`
	ReshipStatus      string                     `json:"reship_status,omitempty"`
	ReshipStatusSince *time.Time                 `json:"reship_status_since,omitempty"`
	SettingsLocked    bool                       `json:"settings_locked,omitempty"`
}

type businessHoursPutResponse struct {
	businessHoursSettingsResponse
	Warnings []string `json:"warnings,omitempty"`
}

type businessHoursEffectiveResponse struct {
	businessHoursSettingsResponse
	ResolvedFrom string `json:"resolved_from"`
}

// BusinessHoursSettingsHandler serves org/cluster/namespace business-hours settings.
type BusinessHoursSettingsHandler struct {
	Reship reship.Triggerer
}

// NewBusinessHoursSettingsHandler returns a handler with the given reship trigger (noop if nil).
func NewBusinessHoursSettingsHandler(trigger reship.Triggerer) *BusinessHoursSettingsHandler {
	if trigger == nil {
		trigger = &reship.NoopTriggerer{}
	}
	return &BusinessHoursSettingsHandler{Reship: trigger}
}

// RegisterBusinessHoursRoutes wires GET/PUT/DELETE at org, cluster, and namespace scope.
func RegisterBusinessHoursRoutes(v1 *echo.Group, h *BusinessHoursSettingsHandler) {
	if h == nil {
		h = NewBusinessHoursSettingsHandler(nil)
	}
	v1.GET("/recommendations/openshift/settings/business-hours", h.GetOrgDefault)
	v1.PUT("/recommendations/openshift/settings/business-hours", h.PutOrgDefault)
	v1.DELETE("/recommendations/openshift/settings/business-hours", h.DeleteOrgDefault)
	v1.GET("/recommendations/openshift/settings/business-hours/effective", h.GetEffective)

	v1.GET("/recommendations/openshift/settings/business-hours/clusters/:cluster_id", h.GetCluster)
	v1.PUT("/recommendations/openshift/settings/business-hours/clusters/:cluster_id", h.PutCluster)
	v1.DELETE("/recommendations/openshift/settings/business-hours/clusters/:cluster_id", h.DeleteCluster)

	v1.GET("/recommendations/openshift/settings/business-hours/clusters/:cluster_id/namespaces/:namespace", h.GetNamespace)
	v1.PUT("/recommendations/openshift/settings/business-hours/clusters/:cluster_id/namespaces/:namespace", h.PutNamespace)
	v1.DELETE("/recommendations/openshift/settings/business-hours/clusters/:cluster_id/namespaces/:namespace", h.DeleteNamespace)
}

func (h *BusinessHoursSettingsHandler) GetOrgDefault(c echo.Context) error {
	return h.getSettings(c, engine.OrgClusterSentinelUUID, "", false, false)
}

func (h *BusinessHoursSettingsHandler) GetEffective(c echo.Context) error {
	xrhid, err := requireXRHID(c)
	if err != nil {
		return err
	}
	orgID := xrhid.Identity.OrgID

	if engine.IsSettingsLocked("business_hours") {
		return c.JSON(http.StatusOK, businessHoursEffectiveResponse{
			businessHoursSettingsResponse: businessHoursSettingsResponse{Enabled: false, SettingsLocked: true},
			ResolvedFrom:                  "none",
		})
	}

	clusterID := c.QueryParam("cluster_id")
	namespace := c.QueryParam("namespace")
	if namespace != "" && clusterID == "" {
		return badRequest(c, "cluster_id is required when namespace is specified")
	}
	if clusterID != "" {
		if _, err := uuid.Parse(clusterID); err != nil {
			return badRequest(c, "cluster_id must be a valid UUID")
		}
	}

	pool := db.GetPool()
	if pool == nil {
		return serviceUnavailable(c, "database connection unavailable")
	}

	ctx := c.Request().Context()

	if clusterID == "" {
		row, err := engine.LoadBusinessHoursScheduleAtScope(ctx, pool, orgID, engine.OrgClusterSentinelUUID, "")
		if err != nil {
			requestLogger(c, orgID).Errorf("load org business hours schedule: %v", err)
			return serviceUnavailable(c, "unable to read business hours settings")
		}
		if row == nil {
			return c.JSON(http.StatusOK, scheduleToEffectiveResponse(engine.AllHoursSchedule(), "none"))
		}
		return c.JSON(http.StatusOK, scheduleToEffectiveResponse(*row, "org"))
	}

	if err := h.ensureClusterExists(ctx, pool, orgID, clusterID); err != nil {
		return err
	}

	cache, err := engine.LoadSchedules(ctx, pool, orgID, clusterID)
	if err != nil {
		requestLogger(c, orgID).Errorf("load business hours schedules: %v", err)
		return serviceUnavailable(c, "unable to read business hours settings")
	}
	sched, source := cache.ResolveWithSource(namespace)
	return c.JSON(http.StatusOK, scheduleToEffectiveResponse(sched, source))
}

func (h *BusinessHoursSettingsHandler) PutOrgDefault(c echo.Context) error {
	return h.putSettings(c, engine.OrgClusterSentinelUUID, "", true)
}

func (h *BusinessHoursSettingsHandler) DeleteOrgDefault(c echo.Context) error {
	return h.deleteSettings(c, engine.OrgClusterSentinelUUID, "", true)
}

func (h *BusinessHoursSettingsHandler) GetCluster(c echo.Context) error {
	clusterUUID, err := h.parseClusterID(c)
	if err != nil {
		return err
	}
	return h.getSettings(c, clusterUUID, "", true, true)
}

func (h *BusinessHoursSettingsHandler) PutCluster(c echo.Context) error {
	clusterUUID, err := h.parseClusterID(c)
	if err != nil {
		return err
	}
	return h.putSettings(c, clusterUUID, "", false)
}

func (h *BusinessHoursSettingsHandler) DeleteCluster(c echo.Context) error {
	clusterUUID, err := h.parseClusterID(c)
	if err != nil {
		return err
	}
	return h.deleteSettings(c, clusterUUID, "", false)
}

func (h *BusinessHoursSettingsHandler) GetNamespace(c echo.Context) error {
	clusterUUID, err := h.parseClusterID(c)
	if err != nil {
		return err
	}
	namespace := c.Param("namespace")
	if namespace == "" {
		return badRequest(c, "namespace is required")
	}
	return h.getSettings(c, clusterUUID, namespace, true, true)
}

func (h *BusinessHoursSettingsHandler) PutNamespace(c echo.Context) error {
	clusterUUID, err := h.parseClusterID(c)
	if err != nil {
		return err
	}
	namespace := c.Param("namespace")
	if namespace == "" {
		return badRequest(c, "namespace is required")
	}
	return h.putSettings(c, clusterUUID, namespace, false)
}

func (h *BusinessHoursSettingsHandler) DeleteNamespace(c echo.Context) error {
	clusterUUID, err := h.parseClusterID(c)
	if err != nil {
		return err
	}
	namespace := c.Param("namespace")
	if namespace == "" {
		return badRequest(c, "namespace is required")
	}
	return h.deleteSettings(c, clusterUUID, namespace, false)
}

func (h *BusinessHoursSettingsHandler) getSettings(c echo.Context, clusterUUID, namespace string, useInheritance, includeReshipStatus bool) error {
	xrhid, err := requireXRHID(c)
	if err != nil {
		return err
	}
	orgID := xrhid.Identity.OrgID

	if engine.IsSettingsLocked("business_hours") {
		resp := businessHoursSettingsResponse{Enabled: false, SettingsLocked: true}
		return c.JSON(http.StatusOK, resp)
	}

	pool := db.GetPool()
	if pool == nil {
		return serviceUnavailable(c, "database connection unavailable")
	}

	ctx := c.Request().Context()

	if clusterUUID != engine.OrgClusterSentinelUUID {
		if err := h.ensureClusterExists(ctx, pool, orgID, clusterUUID); err != nil {
			return err
		}
	}

	if useInheritance {
		cache, err := engine.LoadSchedules(ctx, pool, orgID, clusterUUID)
		if err != nil {
			requestLogger(c, orgID).Errorf("load business hours schedules: %v", err)
			return serviceUnavailable(c, "unable to read business hours settings")
		}
		effective := cache.Resolve(namespace)
		resp := scheduleToResponse(effective)
		if includeReshipStatus {
			enrichReshipStatus(ctx, pool, orgID, clusterUUID, &resp)
		}
		return c.JSON(http.StatusOK, resp)
	}

	row, err := engine.LoadBusinessHoursScheduleAtScope(ctx, pool, orgID, clusterUUID, namespace)
	if err != nil {
		requestLogger(c, orgID).Errorf("load business hours row: %v", err)
		return serviceUnavailable(c, "unable to read business hours settings")
	}
	if row == nil {
		resp := businessHoursSettingsResponse{Enabled: false}
		if includeReshipStatus {
			enrichReshipStatus(ctx, pool, orgID, clusterUUID, &resp)
		}
		return c.JSON(http.StatusOK, resp)
	}
	resp := scheduleToResponse(*row)
	if includeReshipStatus {
		enrichReshipStatus(ctx, pool, orgID, clusterUUID, &resp)
	}
	return c.JSON(http.StatusOK, resp)
}

func (h *BusinessHoursSettingsHandler) putSettings(c echo.Context, clusterUUID, namespace string, orgLevel bool) error {
	if err := requireSettingsWrite(c); err != nil {
		return err
	}
	if engine.IsSettingsLocked("business_hours") {
		return respondSettingsLockedForbidden(c)
	}
	xrhid, err := requireXRHID(c)
	if err != nil {
		return err
	}
	orgID := xrhid.Identity.OrgID
	hlog := requestLogger(c, orgID)

	var req businessHoursPutRequest
	body := http.MaxBytesReader(c.Response(), c.Request().Body, 1<<20)
	if err := json.NewDecoder(body).Decode(&req); err != nil {
		return badRequest(c, "invalid JSON body")
	}

	// An explicit null has no meaning here: absent already means "leave it as
	// stored" (#1066), so accepting null would be a second spelling of "no
	// value" that hides a client's serialization bug (#1173, V21-LEG3-S06-04).
	requestedEnabled, err := parseOptionalBool(req.Enabled)
	if err != nil {
		return badRequest(c, err.Error())
	}

	// Validation is pure and comes first: a malformed body must be a 400 even
	// when the database is unreachable, and it must never cost a query.
	sched, err := validateBusinessHoursPut(req, requestedEnabled)
	if err != nil {
		return badRequest(c, err.Error())
	}

	pool := db.GetPool()
	if pool == nil {
		return serviceUnavailable(c, "database connection unavailable")
	}

	ctx := c.Request().Context()

	if clusterUUID != engine.OrgClusterSentinelUUID {
		if err := h.ensureClusterExists(ctx, pool, orgID, clusterUUID); err != nil {
			return err
		}
	}

	// An omitted `enabled` means "leave it as stored" (#1066). Treating the
	// field's absence as true turned a body that never mentioned it into an
	// enable: a scope stored as disabled came back on, roughly doubling digest
	// storage for the scope and arming an org-wide masu reship the caller never
	// asked for. Only a scope with no stored row takes the documented default,
	// which validateBusinessHoursPut already applied.
	//
	// The decision lives in the statement, not in a read before it: resolving
	// the stored value in the handler and writing it back lost a concurrent
	// change between the two queries (#1173, V21-LEG5-API-B-05). The returned
	// value is the row as committed, which is what the prunes and the response
	// must describe.
	sched.OrgID = orgID
	sched.ClusterUUID = clusterUUID
	sched.Namespace = namespace

	effectiveEnabled, err := engine.UpsertBusinessHoursScheduleRequested(ctx, pool, sched, requestedEnabled)
	if err != nil {
		hlog.Errorf("upsert business hours schedule: %v", err)
		return serviceUnavailable(c, "unable to save business hours settings")
	}
	sched.Enabled = effectiveEnabled

	if config.BusinessHoursFeatureEnabled() {
		switch {
		case namespace != "":
			// Namespace schedule changes require recomputing business_hours digests for
			// that namespace only (narrow vs inherited cluster window).
			if err := engine.PruneNamespaceBusinessHoursDigests(ctx, pool, orgID, clusterUUID, namespace); err != nil {
				hlog.Errorf("prune namespace business hours digests: %v", err)
				return serviceUnavailable(c, "unable to prune business hours digests")
			}
		case !sched.Enabled && clusterUUID != engine.OrgClusterSentinelUUID:
			if err := engine.PruneClusterBusinessHoursDigests(ctx, pool, orgID, clusterUUID); err != nil {
				hlog.Errorf("prune cluster business hours digests: %v", err)
				return serviceUnavailable(c, "unable to prune business hours digests")
			}
		case !sched.Enabled && orgLevel:
			if err := engine.PruneOrgBusinessHoursDigests(ctx, pool, orgID); err != nil {
				hlog.Errorf("prune org business hours digests: %v", err)
				return serviceUnavailable(c, "unable to prune business hours digests")
			}
		}
	}

	clusterIDs, err := h.reshipClusterIDs(ctx, pool, orgID, clusterUUID, orgLevel)
	if err != nil {
		hlog.Errorf("resolve reship clusters: %v", err)
		return serviceUnavailable(c, "unable to trigger re-ingestion")
	}
	if config.BusinessHoursFeatureEnabled() {
		for _, clusterID := range clusterIDs {
			if err := reship.MarkReshipPending(ctx, pool, orgID, clusterID); err != nil {
				hlog.Errorf("mark reship pending: %v", err)
			}
		}
		hlog.Warnf("business-hours settings change triggered masu reship for org=%s clusters=%d", orgID, len(clusterIDs))
		reship.TriggerAsync(h.Reship, orgID, clusterIDs)
	}

	resp := businessHoursPutResponse{
		businessHoursSettingsResponse: scheduleToResponse(sched),
	}
	appendBusinessHoursPutWarnings(&resp, sched, orgLevel, clusterIDs)

	fleetsummary.InvalidateOrg(orgID)
	fleetheatmap.InvalidateOrg(orgID)
	clustercache.InvalidateOrg(orgID)

	return c.JSON(http.StatusAccepted, resp)
}

func (h *BusinessHoursSettingsHandler) deleteSettings(c echo.Context, clusterUUID, namespace string, orgLevel bool) error {
	if err := requireSettingsWrite(c); err != nil {
		return err
	}
	if engine.IsSettingsLocked("business_hours") {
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
		return serviceUnavailable(c, "database connection unavailable")
	}

	ctx := c.Request().Context()

	if clusterUUID != engine.OrgClusterSentinelUUID {
		if err := h.ensureClusterExists(ctx, pool, orgID, clusterUUID); err != nil {
			return err
		}
	}

	if err := engine.DeleteBusinessHoursSchedule(ctx, pool, orgID, clusterUUID, namespace); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return c.JSON(http.StatusNotFound, echo.Map{
				"status":  "error",
				"message": "no business hours override at this level",
			})
		}
		hlog.Errorf("delete business hours schedule: %v", err)
		return serviceUnavailable(c, "unable to delete business hours settings")
	}

	if config.BusinessHoursFeatureEnabled() {
		switch {
		case namespace != "":
			if err := engine.PruneNamespaceBusinessHoursDigests(ctx, pool, orgID, clusterUUID, namespace); err != nil {
				hlog.Errorf("prune namespace business hours digests: %v", err)
				return serviceUnavailable(c, "unable to prune business hours digests")
			}
		case clusterUUID != engine.OrgClusterSentinelUUID:
			if err := engine.PruneClusterBusinessHoursDigests(ctx, pool, orgID, clusterUUID); err != nil {
				hlog.Errorf("prune cluster business hours digests: %v", err)
				return serviceUnavailable(c, "unable to prune business hours digests")
			}
		case orgLevel:
			if err := engine.PruneOrgBusinessHoursDigests(ctx, pool, orgID); err != nil {
				hlog.Errorf("prune org business hours digests: %v", err)
				return serviceUnavailable(c, "unable to prune business hours digests")
			}
		}
	}

	clusterIDs, err := h.reshipClusterIDs(ctx, pool, orgID, clusterUUID, orgLevel)
	if err != nil {
		hlog.Errorf("resolve reship clusters: %v", err)
		return serviceUnavailable(c, "unable to trigger re-ingestion")
	}
	if config.BusinessHoursFeatureEnabled() {
		for _, clusterID := range clusterIDs {
			if err := reship.MarkReshipPending(ctx, pool, orgID, clusterID); err != nil {
				hlog.Errorf("mark reship pending: %v", err)
			}
		}
		hlog.Warnf("business-hours settings delete triggered masu reship for org=%s clusters=%d", orgID, len(clusterIDs))
		reship.TriggerAsync(h.Reship, orgID, clusterIDs)
	}

	fleetsummary.InvalidateOrg(orgID)
	fleetheatmap.InvalidateOrg(orgID)
	clustercache.InvalidateOrg(orgID)

	return c.NoContent(http.StatusNoContent)
}

func (h *BusinessHoursSettingsHandler) parseClusterID(c echo.Context) (string, error) {
	raw := c.Param("cluster_id")
	if raw == "" {
		return "", badRequest(c, "cluster_id is required")
	}
	if _, err := uuid.Parse(raw); err != nil {
		return "", badRequest(c, "cluster_id must be a valid UUID")
	}
	return raw, nil
}

func (h *BusinessHoursSettingsHandler) ensureClusterExists(ctx context.Context, pool *pgxpool.Pool, orgID, clusterUUID string) error {
	exists, err := clusterExistsForOrg(ctx, pool, orgID, clusterUUID)
	if err != nil {
		return serviceUnavailableEcho(err)
	}
	if !exists {
		return echo.NewHTTPError(http.StatusNotFound, echo.Map{
			"status":  "error",
			"message": "cluster not found",
		})
	}
	return nil
}

func (h *BusinessHoursSettingsHandler) reshipClusterIDs(ctx context.Context, pool *pgxpool.Pool, orgID, clusterUUID string, orgLevel bool) ([]uuid.UUID, error) {
	if orgLevel {
		return listClusterUUIDsForOrg(ctx, pool, orgID)
	}
	id, err := uuid.Parse(clusterUUID)
	if err != nil {
		return nil, err
	}
	return []uuid.UUID{id}, nil
}

func validateBusinessHoursPut(req businessHoursPutRequest, requestedEnabled *bool) (engine.BusinessHoursSchedule, error) {
	var sched engine.BusinessHoursSchedule

	if req.Timezone == "" {
		return sched, fmt.Errorf("timezone is required")
	}
	if _, err := time.LoadLocation(req.Timezone); err != nil {
		return sched, fmt.Errorf("timezone must be a valid IANA location")
	}
	sched.Timezone = req.Timezone

	if len(req.Schedule.Days) == 0 {
		return sched, fmt.Errorf("schedule.days must not be empty")
	}
	days := make([]string, 0, len(req.Schedule.Days))
	for _, d := range req.Schedule.Days {
		if d != strings.ToLower(d) {
			return sched, fmt.Errorf("schedule.days must use lowercase day names")
		}
		if _, ok := validBusinessDays[d]; !ok {
			return sched, fmt.Errorf("schedule.days contains invalid day name %q", d)
		}
		days = append(days, d)
	}
	sched.Days = days

	if !hhmmPattern.MatchString(req.Schedule.StartTime) {
		return sched, fmt.Errorf("schedule.start_time must be HH:MM (24-hour)")
	}
	if !hhmmPattern.MatchString(req.Schedule.EndTime) {
		return sched, fmt.Errorf("schedule.end_time must be HH:MM (24-hour)")
	}
	if !timeWindowValid(req.Schedule.StartTime, req.Schedule.EndTime) {
		return sched, fmt.Errorf("schedule.start_time and schedule.end_time must differ (zero-width windows are not supported)")
	}
	sched.StartTime = req.Schedule.StartTime
	sched.EndTime = req.Schedule.EndTime

	weight := 0.0
	if req.OffHoursWeight != nil {
		weight = *req.OffHoursWeight
	}
	if math.IsNaN(weight) || math.IsInf(weight, 0) || weight < 0.0 || weight > 1.0 {
		return sched, fmt.Errorf("off_hours_weight must be a finite number between 0.0 and 1.0")
	}
	sched.OffHoursWeight = weight

	// sched.Enabled is the default a scope with no stored row takes. A stored
	// row keeps its own value when the body omits the key; the upsert decides
	// that, not this function.
	enabled := true
	if requestedEnabled != nil {
		enabled = *requestedEnabled
	}
	sched.Enabled = enabled

	return sched, nil
}

// parseOptionalBool distinguishes an omitted key from an explicit null. A *bool
// cannot: encoding/json decodes both into nil, so a client that serialized a
// null silently took the "leave it alone" path (#1173, V21-LEG3-S06-04).
func parseOptionalBool(raw json.RawMessage) (*bool, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, nil
	}
	if string(trimmed) == "null" {
		return nil, fmt.Errorf("enabled must be true or false: a null value names no state, so omit the field to keep the stored value")
	}
	var v bool
	if err := json.Unmarshal(trimmed, &v); err != nil {
		return nil, fmt.Errorf("enabled must be true or false")
	}
	return &v, nil
}

func timeWindowValid(start, end string) bool {
	return hhmmToMinutes(start) != hhmmToMinutes(end)
}

func isOvernightWindow(start, end string) bool {
	return hhmmToMinutes(end) < hhmmToMinutes(start)
}

func appendBusinessHoursPutWarnings(resp *businessHoursPutResponse, sched engine.BusinessHoursSchedule, orgLevel bool, clusterIDs []uuid.UUID) {
	if isOvernightWindow(sched.StartTime, sched.EndTime) {
		resp.Warnings = append(resp.Warnings, businessHoursOvernightWarning)
	}
	if orgLevel {
		resp.Warnings = append(resp.Warnings, businessHoursStorageWarning)
	}
	if len(clusterIDs) > 0 && config.BusinessHoursFeatureEnabled() {
		resp.Warnings = append(resp.Warnings, fmt.Sprintf("Historical re-ingestion (masu reship) triggered for %d cluster(s)", len(clusterIDs)))
	}
}

func hhmmToMinutes(hhmm string) int {
	var h, m int
	_, _ = fmt.Sscanf(hhmm, "%d:%d", &h, &m)
	return h*60 + m
}

func scheduleToResponse(sched engine.BusinessHoursSchedule) businessHoursSettingsResponse {
	if !sched.Enabled && sched.Timezone == "" && len(sched.Days) == 0 {
		return businessHoursSettingsResponse{Enabled: false}
	}
	return businessHoursSettingsResponse{
		Timezone:       sched.Timezone,
		OffHoursWeight: sched.OffHoursWeight,
		Enabled:        sched.Enabled,
		Schedule: &businessHoursScheduleBody{
			Days:      sched.Days,
			StartTime: sched.StartTime,
			EndTime:   sched.EndTime,
		},
	}
}

func scheduleToEffectiveResponse(sched engine.BusinessHoursSchedule, resolvedFrom string) businessHoursEffectiveResponse {
	if resolvedFrom == "none" {
		return businessHoursEffectiveResponse{
			businessHoursSettingsResponse: businessHoursSettingsResponse{Enabled: false},
			ResolvedFrom:                  "none",
		}
	}
	return businessHoursEffectiveResponse{
		businessHoursSettingsResponse: scheduleToResponse(sched),
		ResolvedFrom:                  resolvedFrom,
	}
}

func enrichReshipStatus(ctx context.Context, pool *pgxpool.Pool, orgID, clusterUUID string, resp *businessHoursSettingsResponse) {
	clusterID, err := uuid.Parse(clusterUUID)
	if err != nil {
		return
	}
	status, err := reship.GetClusterReshipStatus(ctx, pool, orgID, clusterID)
	if err != nil {
		return
	}
	resp.ReshipStatus = status.Status
	if status.Since != nil {
		ts := status.Since.UTC()
		resp.ReshipStatusSince = &ts
	}
}

func clusterExistsForOrg(ctx context.Context, pool *pgxpool.Pool, orgID, clusterUUID string) (bool, error) {
	var exists bool
	err := pool.QueryRow(ctx, `
		SELECT EXISTS(
			SELECT 1 FROM clusters c
			WHERE c.org_id = $1 AND c.cluster_uuid = $2::uuid
		)`, orgID, clusterUUID).Scan(&exists)
	return exists, err
}

func listClusterUUIDsForOrg(ctx context.Context, pool *pgxpool.Pool, orgID string) ([]uuid.UUID, error) {
	rows, err := pool.Query(ctx, `
		SELECT DISTINCT c.cluster_uuid::text
		FROM clusters c
		WHERE c.org_id = $1`, orgID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []uuid.UUID
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		id, err := uuid.Parse(raw)
		if err != nil {
			continue
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

func badRequest(c echo.Context, message string) error {
	return c.JSON(http.StatusBadRequest, echo.Map{
		"status":  "error",
		"message": message,
	})
}

func serviceUnavailable(c echo.Context, message string) error {
	return c.JSON(http.StatusServiceUnavailable, echo.Map{
		"status":  "error",
		"message": message,
	})
}

func serviceUnavailableEcho(err error) error {
	return echo.NewHTTPError(http.StatusServiceUnavailable, echo.Map{
		"status":  "error",
		"message": err.Error(),
	})
}
