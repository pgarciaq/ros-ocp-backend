package api

import (
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/labstack/echo/v4"

	"github.com/redhatinsights/ros-ocp-backend/internal/costdata"

	"github.com/redhatinsights/ros-ocp-backend/internal/api/listoptions"
	"github.com/redhatinsights/ros-ocp-backend/internal/api/queryparams"
	database "github.com/redhatinsights/ros-ocp-backend/internal/db"
	"github.com/redhatinsights/ros-ocp-backend/internal/model"
	"github.com/redhatinsights/ros-ocp-backend/internal/money"
)

// MapHCPQueryParameters parses list filters for the dedicated HCP surface.
// It mirrors MapQueryParameters (same dates, same cluster/project/workload
// filters) plus the hosted_cluster_id filter. The HCP namespace scoping
// itself is forced server-side, never caller-selectable.
func MapHCPQueryParameters(c echo.Context) (map[string]interface{}, error) {
	queryParams, err := MapQueryParameters(c)
	if err != nil {
		return queryParams, err
	}
	if err := applyParamFilter(c, queryParams, "hosted_cluster_id", "recommendation_sets.hosted_cluster_id", model.ClusterMaxLen, true, SkipSanitizationForContainer); err != nil {
		return queryParams, err
	}
	return queryParams, nil
}

// hcpScopeParam reads and validates filter[scope] on the HCP surface.
// Empty = default HCP evidence scope; "management" = management-overhead
// scope (#694). Anything else is rejected (400), never ignored or partially
// served: a silently-dropped scope would surface rows under the wrong tab.
// Strict on purpose — comma lists, repeated params, and exact:/exclude:
// variants are not scope syntax (#694 review: first-value inspection leaks
// `management,garbage` as a 200 under management).
func hcpScopeParam(c echo.Context) (string, error) {
	if ex := queryparams.ExactValues(c, "scope"); len(ex) > 0 {
		return "", fmt.Errorf("filter[exact:scope] is not scope syntax; use filter[scope], got %v", ex)
	}
	if ex := queryparams.ExcludeValues(c, "scope"); len(ex) > 0 {
		return "", fmt.Errorf("exclude[scope] is not scope syntax; use filter[scope], got %v", ex)
	}
	vals := queryparams.IncludeValues(c, "scope")
	switch {
	case len(vals) == 0:
		return model.HCPScopeDefault, nil
	case len(vals) == 1 && vals[0] == model.HCPScopeManagement:
		return vals[0], nil
	default:
		return "", fmt.Errorf("unsupported filter[scope] value(s) %v; supported: %q", vals, model.HCPScopeManagement)
	}
}

// GetHCPRecommendationSetList handles GET /recommendations/openshift/hcp:
// HCP-namespaced container rows (associated + incomplete:true unassociated).
// RBAC scoping in the model runs before the hosted filter by construction.
func GetHCPRecommendationSetList(c echo.Context) error {
	xrhid, err := requireXRHID(c)
	if err != nil {
		return err
	}
	OrgID := xrhid.Identity.OrgID
	user_permissions := get_user_permissions(c)
	handlerName := "hcprecommendationset-list"
	hlog := requestLogger(c, OrgID)

	apiListOptions, err := listoptions.ListAPIOptions(c, listoptions.DefaultContainerRecsDBColumn, listoptions.ContainerAllowedOrderBy)
	if err != nil {
		return c.JSON(http.StatusBadRequest, echo.Map{
			"status":  "error",
			"message": err.Error(),
		})
	}

	queryParams, err := MapHCPQueryParameters(c)
	if err != nil {
		return apiErrResponse(c, err, http.StatusBadRequest, err.Error())
	}
	scope, scopeErr := hcpScopeParam(c)
	if scopeErr != nil {
		return apiErrResponse(c, scopeErr, http.StatusBadRequest, scopeErr.Error())
	}

	if queryparams.GroupByField(c, "hosted_cluster_id") {
		return getHCPGroupedRecommendations(c, OrgID, scope, user_permissions, apiListOptions, queryParams)
	}
	if queryparams.GroupByField(c, "namespace") {
		return getHCPNamespaceGroupedRecommendations(c, OrgID, scope, user_permissions, apiListOptions, queryParams)
	}

	unitChoices, setk8sUnits, unitParseErr := ParseUnitParams(c, "cores", "MiB")
	if unitParseErr != nil {
		return c.JSON(http.StatusBadRequest, echo.Map{"status": "error", "message": unitParseErr.Error()})
	}
	// #637: user-friendly display units matching the native container tab
	// ("MiB"/"cores"). ParseUnitParams defaults to k8s-style ("Mi"/bare)
	// for classic-compat consumers; the HCP surface is new with no legacy
	// readers, so default friendly unless true-units is explicitly set.
	if c.QueryParam("true-units") == "" {
		setk8sUnits = false
	}

	recommendationSets, count, queryErr := model.GetHCPRecommendationSets(OrgID, scope, apiListOptions, queryParams, user_permissions)
	if queryErr != nil {
		hlog.Errorf("unable to fetch records from database: %v", queryErr)
		return c.JSON(http.StatusServiceUnavailable, echo.Map{
			"status":  "error",
			"message": "unable to fetch records from database",
		})
	}

	for i := range recommendationSets {
		recommendationSets[i].RecommendationsJSON = UpdateRecommendationJSON(
			handlerName,
			recommendationSets[i].ID,
			recommendationSets[i].ClusterUUID,
			unitChoices,
			setk8sUnits,
			recommendationSets[i].Recommendations,
			&recommendationSets[i].StoredVariationPcts,
		)
	}

	switch apiListOptions.Format {
	case listoptions.ResponseFormatJSON:
		results := CollectionResponse(recommendationSets, c.Request(), count, apiListOptions.Limit, apiListOptions.Offset)
		setRecommendationNoStore(c)
		return c.JSON(http.StatusOK, results)
	case listoptions.ResponseFormatCSV:
		filename := "hcp-recommendations-" + time.Now().Format("20060102")
		c.Response().Header().Set(echo.HeaderContentType, "text/csv")
		c.Response().Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%s.csv", filename))
		pipeReader, pipeWriter := io.Pipe()
		reqCtx := c.Request().Context()

		go func() {
			var generationErr error
			defer func() {
				if r := recover(); r != nil {
					generationErr = fmt.Errorf("panic in CSV generation goroutine: %v", r)
				}
				if generationErr != nil {
					_ = pipeWriter.CloseWithError(generationErr)
					hlog.Errorf("error during CSV generation: %v", generationErr)
				} else {
					_ = pipeWriter.Close()
				}
			}()
			generationErr = GenerateAndStreamCSV(reqCtx, pipeWriter, recommendationSets)
		}()
		return c.Stream(http.StatusOK, "text/csv", pipeReader)
	}
	return nil
}

// getHCPGroupedRecommendations serves group_by[hosted_cluster_id]: per-hosted
// counts plus summed savings rendered in display currency (fleet-summary
// pattern: stored cents converted once, stored-currency fallback).
func getHCPGroupedRecommendations(c echo.Context, orgID, scope string, userPermissions map[string][]string, apiListOptions listoptions.ListOptions, queryParams map[string]interface{}) error {
	hlog := requestLogger(c, orgID)
	groups, count, queryErr := model.GetHCPGroupedRecommendations(orgID, scope, apiListOptions, queryParams, userPermissions)
	if queryErr != nil {
		hlog.Errorf("unable to fetch records from database: %v", queryErr)
		return c.JSON(http.StatusServiceUnavailable, echo.Map{
			"status":  "error",
			"message": "unable to fetch records from database",
		})
	}
	ctx := c.Request().Context()
	displayCurrency, rate := resolveDisplayCurrency(ctx, orgID, "")
	for i := range groups {
		converted := costdata.ConvertCentsPPB(groups[i].SavingsCents, rate)
		groups[i].EstimatedSavings = money.FormatCentsToAmountPtr(&converted, displayCurrency)
	}
	results := CollectionResponse(groups, c.Request(), count, apiListOptions.Limit, apiListOptions.Offset)
	results.Meta.Currency = displayCurrency
	setRecommendationNoStore(c)
	// #1222: the grouped branch answers the export the request asked for.
	if apiListOptions.Format == listoptions.ResponseFormatCSV {
		return streamGroupedCSV(c, "hcp-groups", groups, generateHCPGroupedCSV)
	}
	return c.JSON(http.StatusOK, results)
}

// getHCPNamespaceGroupedRecommendations serves group_by[namespace]:
// per-namespace counts plus summed savings, same currency path as hosted.
func getHCPNamespaceGroupedRecommendations(c echo.Context, orgID, scope string, userPermissions map[string][]string, apiListOptions listoptions.ListOptions, queryParams map[string]interface{}) error {
	hlog := requestLogger(c, orgID)
	groups, count, queryErr := model.GetHCPNamespaceGroupedRecommendations(orgID, scope, apiListOptions, queryParams, userPermissions)
	if queryErr != nil {
		hlog.Errorf("unable to fetch records from database: %v", queryErr)
		return c.JSON(http.StatusServiceUnavailable, echo.Map{
			"status":  "error",
			"message": "unable to fetch records from database",
		})
	}
	ctx := c.Request().Context()
	displayCurrency, rate := resolveDisplayCurrency(ctx, orgID, "")
	for i := range groups {
		converted := costdata.ConvertCentsPPB(groups[i].SavingsCents, rate)
		groups[i].EstimatedSavings = money.FormatCentsToAmountPtr(&converted, displayCurrency)
	}
	results := CollectionResponse(groups, c.Request(), count, apiListOptions.Limit, apiListOptions.Offset)
	results.Meta.Currency = displayCurrency
	setRecommendationNoStore(c)
	// #1222: the grouped branch answers the export the request asked for.
	if apiListOptions.Format == listoptions.ResponseFormatCSV {
		return streamGroupedCSV(c, "hcp-namespace-groups", groups, generateHCPNamespaceGroupedCSV)
	}
	return c.JSON(http.StatusOK, results)
}

// GetHCPRecommendationSet handles GET /recommendations/openshift/hcp/:recommendation-id.
// IDs are the unchanged management identities; off-scope (non-HCP) IDs 404.
func GetHCPRecommendationSet(c echo.Context) error {
	xrhid, err := requireXRHID(c)
	if err != nil {
		return err
	}
	OrgID := xrhid.Identity.OrgID
	user_permissions := get_user_permissions(c)
	handlerName := "hcprecommendationset"
	hlog := requestLogger(c, OrgID)

	RecommendationIDStr := c.Param("recommendation-id")
	RecommendationUUID, err := uuid.Parse(RecommendationIDStr)
	if err != nil {
		return c.JSON(http.StatusBadRequest, echo.Map{"status": "error", "message": "bad recommendation_id"})
	}

	unitChoices, setk8sUnits, unitParseErr := ParseUnitParams(c, "cores", "MiB")
	if unitParseErr != nil {
		return c.JSON(http.StatusBadRequest, echo.Map{"status": "error", "message": unitParseErr.Error()})
	}
	// #637: friendly units by default (see list handler).
	if c.QueryParam("true-units") == "" {
		setk8sUnits = false
	}

	scope, scopeErr := hcpScopeParam(c)
	if scopeErr != nil {
		return apiErrResponse(c, scopeErr, http.StatusBadRequest, scopeErr.Error())
	}
	// #696: native-first HCP detail — the same native path the container
	// detail serves (GetRecommendationSetWithFallback native branch), gated
	// to the HCP scope. It serves explanation (include=explanation), plots
	// (percentile bands) and honors filter[term]/filter[engine] via
	// enrichNativeDetail, matching the "same shape as container detail"
	// contract. The legacy synth path below stays as the fallback for rows
	// the native engine has not written (pre-migration/degraded sources).
	includeExplanation := RequestIncludesExplanation(c.QueryParam("include"))
	nativeResult, nativeErr := model.GetNativeRecommendationByID(OrgID, RecommendationIDStr, user_permissions, includeExplanation, money.DefaultCurrency)
	if nativeErr != nil {
		hlog.WithField("recommendation_id", RecommendationIDStr).Errorf("unable to fetch native recommendation: %v", nativeErr)
		return c.JSON(http.StatusServiceUnavailable, echo.Map{"status": "error", "message": "unable to fetch recommendation"})
	}
	if nativeResult != nil {
		scopedNative, nativeScopeErr := model.HCPRowScoped(OrgID, nativeResult.ClusterUUID, nativeResult.Project, scope)
		if nativeScopeErr != nil {
			hlog.WithField("recommendation_id", RecommendationIDStr).Warnf("hcp scope check failed, serving without scope gate: %v", nativeScopeErr)
		} else if !scopedNative {
			return c.JSON(http.StatusNotFound, echo.Map{"status": "not_found", "message": "unable to fetch recommendation"})
		}
		detail := enrichNativeDetail(c.Request().Context(), OrgID, nativeResult, listResponseOptions(c))
		// HCP facts ride on the shared native shape (#695/#638): hosted
		// association plus the explicit management/incomplete flags.
		flagFacts, factErr := model.GetHCPFlagFacts(database.GetDB(), OrgID, []string{RecommendationIDStr})
		if factErr != nil {
			hlog.WithField("recommendation_id", RecommendationIDStr).Errorf("unable to resolve hcp flag facts: %v", factErr)
			return c.JSON(http.StatusServiceUnavailable, echo.Map{"status": "error", "message": "unable to fetch recommendation"})
		}
		if facts, ok := flagFacts[RecommendationIDStr]; ok {
			mgmt := facts.Management
			detail.Management = &mgmt
			detail.HostedClusterID = facts.HostedClusterID
			if detail.HostedClusterID == "" && facts.Evidence {
				detail.Incomplete = true
			}
		}
		setRecommendationNoStore(c)
		return c.JSON(http.StatusOK, detail)
	}
	recommendationSetVar := model.RecommendationSet{}
	recommendationSet, fetchErr := recommendationSetVar.GetRecommendationSetByID(OrgID, RecommendationUUID.String(), user_permissions)
	if fetchErr != nil {
		hlog.WithField("recommendation_id", RecommendationIDStr).Errorf("unable to fetch recommendation: %v", fetchErr)
		return c.JSON(http.StatusNotFound, echo.Map{"status": "not_found", "message": "unable to fetch recommendation"})
	}
	scoped, scopeErr := model.HCPRowScoped(OrgID, recommendationSet.ClusterUUID, recommendationSet.Project, scope)
	if scopeErr != nil {
		hlog.WithField("recommendation_id", RecommendationIDStr).Warnf("hcp scope check failed, serving without scope gate: %v", scopeErr)
	} else if !scoped {
		return c.JSON(http.StatusNotFound, echo.Map{"status": "not_found", "message": "unable to fetch recommendation"})
	}
	// #695: same fact-based derivation as the list — incomplete fires only
	// when the row is HCP-evidenced (either-source) and association is
	// missing; management serves the topology fact explicitly. Content-level
	// assertions in TestHCPDetail_ManagementFlags hold through the #696
	// native-first rebuild of this handler.
	flagFacts, factErr := model.GetHCPFlagFacts(database.GetDB(), OrgID, []string{recommendationSet.ID})
	if factErr != nil {
		hlog.WithField("recommendation_id", RecommendationIDStr).Errorf("unable to resolve hcp flag facts: %v", factErr)
		return c.JSON(http.StatusServiceUnavailable, echo.Map{"status": "error", "message": "unable to fetch recommendation"})
	}
	if facts, ok := flagFacts[recommendationSet.ID]; ok {
		mgmt := facts.Management
		recommendationSet.Management = &mgmt
		if recommendationSet.HostedClusterID == "" && facts.Evidence {
			recommendationSet.Incomplete = true
		}
	}

	if siblings, sibErr := recommendationSetVar.GetRecommendationSiblingRows(OrgID, RecommendationUUID.String(), user_permissions); sibErr != nil {
		hlog.WithField("recommendation_id", RecommendationIDStr).Warnf("sibling fetch failed, serving without synthesis: %v", sibErr)
	} else {
		populateDetailRecommendations(&recommendationSet, siblings)
	}
	recommendationSet.RecommendationsJSON = UpdateRecommendationJSON(
		handlerName,
		recommendationSet.ID,
		recommendationSet.ClusterUUID,
		unitChoices,
		setk8sUnits,
		recommendationSet.Recommendations,
		&recommendationSet.StoredVariationPcts,
	)
	setRecommendationNoStore(c)
	return c.JSON(http.StatusOK, recommendationSet)
}
