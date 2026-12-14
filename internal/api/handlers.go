package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/labstack/echo/v4"

	"github.com/redhatinsights/ros-ocp-backend/internal/api/listoptions"
	"github.com/redhatinsights/ros-ocp-backend/internal/api/queryparams"
	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	"github.com/redhatinsights/ros-ocp-backend/internal/db"
	"github.com/redhatinsights/ros-ocp-backend/internal/engine"
	"github.com/redhatinsights/ros-ocp-backend/internal/health"
	"github.com/redhatinsights/ros-ocp-backend/internal/model"
	"github.com/redhatinsights/ros-ocp-backend/internal/money"
)

func GetRecommendationSetList(c echo.Context) error {
	return getRecommendationSetList(c, MapQueryParameters)
}

// GetNativeCompatRecommendationSetList preserves the compatibility response
// while applying the native-mode updated_at date window.
func GetNativeCompatRecommendationSetList(c echo.Context) error {
	return getRecommendationSetList(c, MapNativeCompatQueryParameters)
}

type containerListQueryMapper func(echo.Context) (map[string]interface{}, error)

func getRecommendationSetList(c echo.Context, mapQueryParameters containerListQueryMapper) error {
	xrhid, err := requireXRHID(c)
	if err != nil {
		return err
	}
	OrgID := xrhid.Identity.OrgID
	user_permissions := get_user_permissions(c)
	handlerName := "recommendationset-list"
	hlog := requestLogger(c, OrgID)

	apiListOptions, err := listoptions.ListAPIOptions(c, listoptions.DefaultContainerRecsDBColumn, listoptions.ContainerAllowedOrderBy)
	if err != nil {
		return c.JSON(http.StatusBadRequest, echo.Map{
			"status":  "error",
			"message": err.Error(),
		})
	}

	queryParams, err := mapQueryParameters(c)
	if err != nil {
		return apiErrResponse(c, err, http.StatusBadRequest, err.Error())
	}

	unitChoices, setk8sUnits, unitParseErr := ParseUnitParams(c, "cores", "bytes")
	if unitParseErr != nil {
		return c.JSON(http.StatusBadRequest, echo.Map{"status": "error", "message": unitParseErr.Error()})
	}

	recommendationSet := model.RecommendationSet{}
	recommendationSets, count, queryErr := recommendationSet.GetRecommendationSets(OrgID, apiListOptions, queryParams, user_permissions)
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
		filename := "recommendations-" + time.Now().Format("20060102")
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
					_ = pipeWriter.Close() // graceful closure
				}
			}()
			generationErr = GenerateAndStreamCSV(reqCtx, pipeWriter, recommendationSets)
		}()
		return c.Stream(http.StatusOK, "text/csv", pipeReader)
	}
	return nil
}

func GetRecommendationSet(c echo.Context) error {
	xrhid, err := requireXRHID(c)
	if err != nil {
		return err
	}
	OrgID := xrhid.Identity.OrgID
	user_permissions := get_user_permissions(c)
	handlerName := "recommendationset"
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

	recommendationSetVar := model.RecommendationSet{}
	recommendationSet, error := recommendationSetVar.GetRecommendationSetByID(OrgID, RecommendationUUID.String(), user_permissions)

	if error != nil {
		hlog.WithField("recommendation_id", RecommendationIDStr).Errorf("unable to fetch recommendation: %v", error)
		return c.JSON(http.StatusNotFound, echo.Map{"status": "not_found", "message": "unable to fetch recommendation"})
	}

	// Detail builds display JSON from typed columns exactly like the list
	// path above (empty stored JSON is normal for native rows — not "not
	// found"). Only a fetch error 404s. Blob-empty rows synthesize from
	// siblings (#599 Phase 3a); sibling failure degrades to hollow.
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

func GetNamespaceRecommendationSetList(c echo.Context) error {
	xrhid, err := requireXRHID(c)
	if err != nil {
		return err
	}
	OrgID := xrhid.Identity.OrgID
	user_permissions := get_user_permissions(c)
	handlerName := "namespace-recommendationset-list"

	apiListOptions, listOptionsErr := listoptions.ListAPIOptions(c, listoptions.DefaultNsRecsDBColumn, listoptions.NsAllowedOrderBy)
	if listOptionsErr != nil {
		return apiErrResponse(c, listOptionsErr, http.StatusBadRequest, listOptionsErr.Error())
	}

	queryParams, paramErr := MapNamespaceQueryParameters(c)
	if paramErr != nil {
		return apiErrResponse(c, paramErr, http.StatusBadRequest, paramErr.Error())
	}

	unitChoices, setk8sUnits, err := ParseUnitParams(c, "cores", "bytes")
	if err != nil {
		return apiErrResponse(c, err, http.StatusBadRequest, err.Error())
	}

	NamespaceRecommendationSet := model.NamespaceRecommendationSet{}
	namespaceRecommendationSets, count, queryErr := NamespaceRecommendationSet.GetNamespaceRecommendationSets(
		OrgID, apiListOptions, queryParams, user_permissions,
	)

	if queryErr != nil {
		return apiErrResponse(c, queryErr, http.StatusServiceUnavailable, "unable to fetch records from database")
	}

	for i := range namespaceRecommendationSets {
		namespaceRecommendationSets[i].RecommendationsJSON = UpdateRecommendationJSON(
			handlerName,
			namespaceRecommendationSets[i].ID,
			namespaceRecommendationSets[i].ClusterUUID,
			unitChoices,
			setk8sUnits,
			namespaceRecommendationSets[i].Recommendations,
			&namespaceRecommendationSets[i].StoredVariationPcts,
		)
	}

	switch apiListOptions.Format {
	case listoptions.ResponseFormatJSON:
		results := CollectionResponse(namespaceRecommendationSets, c.Request(), count, apiListOptions.Limit, apiListOptions.Offset)
		setRecommendationNoStore(c)
		return c.JSON(http.StatusOK, results)
	case listoptions.ResponseFormatCSV:
		// TODO: Add CSV support when export feature is enabled
		csvErr := errors.New("CSV format is not supported. Please use application/json")
		return apiErrResponse(c, csvErr, http.StatusNotAcceptable, csvErr.Error())
	}
	return nil

}

func GetNamespaceRecommendationSet(c echo.Context) error {
	xrhid, err := requireXRHID(c)
	if err != nil {
		return err
	}
	OrgID := xrhid.Identity.OrgID
	user_permissions := get_user_permissions(c)
	handlerName := "namespace-recommendationset"
	hlog := requestLogger(c, OrgID)

	RecommendationIDStr := c.Param("recommendation-id")
	RecommendationUUID, err := uuid.Parse(RecommendationIDStr)
	if err != nil {
		return apiErrResponse(c, err, http.StatusBadRequest, "bad recommendation-id for project")
	}

	unitChoices, setk8sUnits, unitParseErr := ParseUnitParams(c, "cores", "bytes")
	if unitParseErr != nil {
		return apiErrResponse(c, unitParseErr, http.StatusBadRequest, unitParseErr.Error())
	}

	recommendationSetVar := model.NamespaceRecommendationSet{}
	nsRecommendationSet, getNSRecordErr := recommendationSetVar.GetNamespaceRecommendationSetByID(
		OrgID,
		RecommendationUUID.String(),
		user_permissions,
	)

	if getNSRecordErr != nil {
		return apiErrResponse(c, getNSRecordErr, http.StatusNotFound, "unable to fetch project recommendation")
	}

	// Detail builds display JSON from typed columns exactly like the list
	// path above (empty stored JSON is normal for native rows — not "not
	// found"). Only a fetch error 404s. Blob-empty rows synthesize from
	// siblings (#599 Phase 5); sibling failure degrades to hollow.
	if siblings, sibErr := recommendationSetVar.GetNamespaceRecommendationSiblingRows(
		OrgID, nsRecommendationSet.ClusterUUID, nsRecommendationSet.Project, user_permissions,
	); sibErr != nil {
		hlog.WithField("recommendation_id", RecommendationIDStr).Warnf("namespace sibling fetch failed, serving without synthesis: %v", sibErr)
	} else {
		populateNamespaceDetailRecommendations(&nsRecommendationSet, siblings)
	}
	nsRecommendationSet.RecommendationsJSON = UpdateRecommendationJSON(
		handlerName,
		nsRecommendationSet.ID,
		nsRecommendationSet.ClusterUUID,
		unitChoices,
		setk8sUnits,
		nsRecommendationSet.Recommendations,
		&nsRecommendationSet.StoredVariationPcts,
	)
	setRecommendationNoStore(c)
	return c.JSON(http.StatusOK, nsRecommendationSet)
}

// MapNativeQueryParameters parses query params using the native schema's column names.
func MapNativeQueryParameters(c echo.Context) (map[string]interface{}, error) {
	queryParams := make(map[string]interface{})
	var startTimestamp, endTimestamp time.Time

	now := time.Now().UTC()
	firstOfMonth := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)

	startDateStr := c.QueryParam("start_date")
	if startDateStr == "" {
		startTimestamp = firstOfMonth
	} else {
		var err error
		startTimestamp, err = time.Parse(timeLayout, startDateStr)
		if err != nil {
			return queryParams, err
		}
	}
	queryParams["rs.updated_at >= ?"] = startTimestamp

	endDateStr := c.QueryParam("end_date")
	if endDateStr == "" {
		endTimestamp = now.Add(time.Second)
	} else {
		var err error
		endTimestamp, err = time.Parse(timeLayout, endDateStr)
		if err != nil {
			return queryParams, err
		}
		endTimestamp = endTimestamp.Add(24 * time.Hour)
	}
	queryParams["rs.updated_at < ?"] = endTimestamp

	var filterErrs []error
	workloadTypeVals := queryparams.AllFilterValues(c, "workload_type")
	if err := validateWorkloadTypeValues(workloadTypeVals); err != nil {
		filterErrs = append(filterErrs, err)
	}
	if err := applyNativeParamFilter(c, queryParams, "cluster", "", model.ClusterMaxLen, true, false); err != nil {
		filterErrs = append(filterErrs, err)
	}
	if err := applyNativeParamFilter(c, queryParams, "project", "rs.namespace", model.NamespaceMaxLen, false, false); err != nil {
		filterErrs = append(filterErrs, err)
	}
	if err := applyNativeParamFilter(c, queryParams, "workload", "rs.workload", model.ClusterMaxLen, true, SkipSanitizationForContainer); err != nil {
		filterErrs = append(filterErrs, err)
	}
	if err := applyNativeParamFilter(c, queryParams, "workload_type", "rs.workload_type", model.NamespaceMaxLen, false, SkipSanitizationForContainer, true); err != nil {
		filterErrs = append(filterErrs, err)
	}
	if err := applyNativeParamFilter(c, queryParams, "container", "rs.container_name", model.NamespaceMaxLen, false, false); err != nil {
		filterErrs = append(filterErrs, err)
	}
	if idleVals := queryparams.IncludeValues(c, "idle_state"); len(idleVals) > 0 {
		states, err := model.IdleStateFilterValues(strings.Join(idleVals, ","))
		if err != nil {
			filterErrs = append(filterErrs, err)
		} else if len(states) > 0 {
			queryParams["rs.idle_state IN ?"] = states
		}
	}
	if len(filterErrs) > 0 {
		return queryParams, errors.Join(filterErrs...)
	}

	if config.TagsFeatureEnabled() {
		tagFilters, err := parseTagFiltersFromRequest(c)
		if err != nil {
			return queryParams, err
		}
		if len(tagFilters) > 0 {
			queryParams[model.TagFiltersQueryKey] = tagFilters
		}
	}

	if err := applyRecommendationStaleFilter(c, queryParams, "rs"); err != nil {
		filterErrs = append(filterErrs, err)
	}

	// GPU presence filter: pushed to SQL for correct pagination. Validated like
	// the VM list's has_gpu so a typo is a 400, not a silent false (#1065).
	if hasGPU, gpuErr := parseVMRecBoolFilter(c, "has_gpu"); gpuErr != nil {
		filterErrs = append(filterErrs, gpuErr)
	} else if hasGPU != nil {
		queryParams["rs.has_gpu = ?"] = *hasGPU
	}

	if len(filterErrs) > 0 {
		return queryParams, errors.Join(filterErrs...)
	}

	// GPU model filter: substring match pushed to SQL via ILIKE.
	if models := queryparams.IncludeValues(c, "gpu_model"); len(models) > 0 {
		clauses := make([]string, 0, len(models))
		vals := make([]string, 0, len(models))
		for _, m := range models {
			if m != "" {
				clauses = append(clauses, "rs.gpu_model_name ILIKE ? ESCAPE '\\'")
				vals = append(vals, containsPattern(m))
			}
		}
		if len(clauses) > 0 {
			key := strings.Join(clauses, " OR ")
			queryParams[key] = vals
		}
	}

	// GPU classification filter: exact match pushed to SQL.
	if classes := queryparams.IncludeValues(c, "gpu_classification"); len(classes) > 0 {
		var vals []string
		for _, cl := range classes {
			if cl != "" {
				vals = append(vals, cl)
			}
		}
		if len(vals) > 0 {
			queryParams["rs.gpu_classification IN ?"] = vals
		}
	}

	if gpuIdleVals := queryparams.IncludeValues(c, "gpu_idle_state"); len(gpuIdleVals) > 0 {
		states, err := model.IdleStateFilterValues(strings.Join(gpuIdleVals, ","))
		if err != nil {
			filterErrs = append(filterErrs, err)
		} else if len(states) > 0 {
			queryParams["rs.gpu_idle_state IN ?"] = states
		}
	}

	if err := applyNativeEngineQueryFilter(c, queryParams, "rs.engine"); err != nil {
		filterErrs = append(filterErrs, err)
	}

	// Term filter: selecting and subtracting families bind separately (#997).
	// Merging them made exclude[term] the positive selection.
	if terms, excludedTerms, termErr := queryparams.NormalizeTermFilters(c); termErr != nil {
		filterErrs = append(filterErrs, termErr)
	} else {
		if len(terms) > 0 {
			queryParams["rs.term IN ?"] = terms
		}
		if len(excludedTerms) > 0 {
			queryParams["rs.term NOT IN ?"] = excludedTerms
		}
	}

	// Category filter (includes activity states: zombie, idle)
	cats, catErr := queryparams.RecommendationCategoryFilter(c)
	if catErr != nil {
		filterErrs = append(filterErrs, catErr)
	} else if len(cats) > 0 {
		queryParams["rs.category IN ?"] = cats
	}

	if len(filterErrs) > 0 {
		return queryParams, errors.Join(filterErrs...)
	}

	return queryParams, nil
}

// GetNativeRecommendationSetList serves recommendations from the native Go engine
// using relational columns instead of JSONB.
func GetNativeRecommendationSetList(c echo.Context) error {
	xrhid, err := requireXRHID(c)
	if err != nil {
		return err
	}
	OrgID := xrhid.Identity.OrgID
	userPerms := get_user_permissions(c)
	hlog := requestLogger(c, OrgID)

	apiListOptions, err := listoptions.ListAPIOptions(c, listoptions.DefaultContainerRecsDBColumn, listoptions.ContainerAllowedOrderBy)
	if err != nil {
		return c.JSON(http.StatusBadRequest, echo.Map{"status": "error", "message": err.Error()})
	}
	if err := applyContainerListCursor(c, &apiListOptions); err != nil {
		return c.JSON(http.StatusBadRequest, echo.Map{"status": "error", "message": err.Error()})
	}

	queryParams, err := MapNativeQueryParameters(c)
	if err != nil {
		return c.JSON(http.StatusBadRequest, echo.Map{"status": "error", "message": err.Error()})
	}

	currency := resolveListCurrencyFromRequest(c, OrgID)
	page, queryErr := model.GetNativeRecommendations(OrgID, apiListOptions, queryParams, userPerms, currency)
	if queryErr != nil {
		hlog.Errorf("unable to fetch native recommendations: %v", queryErr)
		return c.JSON(http.StatusServiceUnavailable, echo.Map{
			"status":  "error",
			"message": "unable to fetch records from database",
		})
	}

	results := page.Results

	if !shouldSkipListEnrichment(apiListOptions) {
		EnrichNativeContainerResults(c.Request().Context(), &NativeContainerEnrichmentInput{OrgID: OrgID, Results: results})
	}

	switch apiListOptions.Format {
	case listoptions.ResponseFormatCSV:
		filename := "recommendations-" + time.Now().Format("20060102")
		c.Response().Header().Set(echo.HeaderContentType, "text/csv")
		c.Response().Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%s.csv", filename))
		pipeReader, pipeWriter := io.Pipe()
		reqCtx := c.Request().Context()
		go func() {
			var genErr error
			defer func() {
				if r := recover(); r != nil {
					genErr = fmt.Errorf("panic in native CSV generation: %v", r)
				}
				if genErr != nil {
					_ = pipeWriter.CloseWithError(genErr)
				} else {
					_ = pipeWriter.Close()
				}
			}()
			genErr = GenerateNativeCSV(reqCtx, pipeWriter, results)
		}()
		return c.Stream(http.StatusOK, "text/csv", pipeReader)
	default:
		listOpts := listResponseOptions(c)
		listData := make([]*model.ListResponse, len(results))
		for i := range results {
			listData[i] = model.BuildListResponse(&results[i], results[i].MonitoringEndTime, listOpts)
		}
		if shouldFilterListByProjection(c) {
			listData = filterContainerListByProjection(listData)
		}
		response := buildContainerListMeta(c, page, apiListOptions, currency)
		response.Data = listData

		termFilter := normalizedTermFilter(c)
		terms, termErr := engine.LoadTermConfigCached(c.Request().Context(), db.GetPool(), OrgID, "container")
		if termErr != nil {
			terms = engine.DefaultTermsForPlugin("container")
		}
		response.Meta.MinDataDays = engine.MinDataDaysForTerm(terms, termFilter)

		// #828 (V16-01): scope the data-derived tag-key catalog to the
		// caller's cluster set (lazily resolved — see requestTagWarningScope).
		attachTagWarningsToCollection(response, c, OrgID, len(results), requestTagWarningScope(c, OrgID))
		setRecommendationNoStore(c)
		return c.JSON(http.StatusOK, response)
	}
}

// GetNativeRecommendationSet returns a single container's native recommendations by deterministic UUID.
// The response is wrapped in the Kruize-compatible shape including percentile bands and monitoring_end_time.
func GetNativeRecommendationSet(c echo.Context) error {
	xrhid, err := requireXRHID(c)
	if err != nil {
		return err
	}
	OrgID := xrhid.Identity.OrgID
	userPerms := get_user_permissions(c)
	hlog := requestLogger(c, OrgID)

	idStr := c.Param("recommendation-id")
	if _, err := uuid.Parse(idStr); err != nil {
		return c.JSON(http.StatusBadRequest, echo.Map{"status": "error", "message": "bad recommendation_id"})
	}

	includeExplanation := RequestIncludesExplanation(c.QueryParam("include"))
	result, err := model.GetNativeRecommendationByID(OrgID, idStr, userPerms, includeExplanation, money.DefaultCurrency)
	if err != nil {
		hlog.WithField("recommendation_id", idStr).Errorf("unable to fetch native recommendation: %v", err)
		return c.JSON(http.StatusServiceUnavailable, echo.Map{
			"status":  "error",
			"message": "unable to fetch recommendation",
		})
	}
	if result == nil {
		return c.JSON(http.StatusNotFound, echo.Map{"status": "not_found", "message": "recommendation not found"})
	}

	detail := enrichNativeDetail(c.Request().Context(), OrgID, result, listResponseOptions(c))
	setRecommendationNoStore(c)
	return c.JSON(http.StatusOK, detail)
}

// GetRecommendationSetListWithFallback serves the container list from the
// native engine only. It does not fall back to the legacy Kruize JSONB path at
// any point: an org with no native rows gets 200 and an empty page. Only the
// per-ID detail lookup (GetRecommendationSetWithFallback) falls back, so a
// paged read always stays inside one dataset instead of mixing pages from two.
// The name is kept for the route wiring and its tests; the list itself is the
// migration's authority (#1065).
func GetRecommendationSetListWithFallback(c echo.Context) error {
	xrhid, err := requireXRHID(c)
	if err != nil {
		return err
	}
	OrgID := xrhid.Identity.OrgID
	userPerms := get_user_permissions(c)
	hlog := requestLogger(c, OrgID)

	apiListOptions, err := listoptions.ListAPIOptions(c, listoptions.DefaultContainerRecsDBColumn, listoptions.ContainerAllowedOrderBy)
	if err != nil {
		return c.JSON(http.StatusBadRequest, echo.Map{"status": "error", "message": err.Error()})
	}
	if err := applyContainerListCursor(c, &apiListOptions); err != nil {
		return c.JSON(http.StatusBadRequest, echo.Map{"status": "error", "message": err.Error()})
	}

	queryParams, err := MapNativeQueryParameters(c)
	if err != nil {
		return c.JSON(http.StatusBadRequest, echo.Map{"status": "error", "message": err.Error()})
	}

	currency := resolveListCurrencyFromRequest(c, OrgID)
	page, queryErr := model.GetNativeRecommendations(OrgID, apiListOptions, queryParams, userPerms, currency)
	if queryErr != nil {
		hlog.Errorf("unable to fetch native recommendations: %v", queryErr)
		return c.JSON(http.StatusServiceUnavailable, echo.Map{
			"status":  "error",
			"message": "unable to fetch records from database",
		})
	}

	results := page.Results
	if !shouldSkipListEnrichment(apiListOptions) {
		EnrichNativeContainerResults(c.Request().Context(), &NativeContainerEnrichmentInput{OrgID: OrgID, Results: results})
	}
	page.Results = results

	return serveNativeList(c, page, apiListOptions, currency)
}

// GetRecommendationSetWithFallback tries the native detail lookup first.
// If not found, falls back to the legacy Kruize JSONB lookup. Native uses a
// deterministic UUID v5 (from composite key), while legacy uses the DB row's
// random UUID — both are valid UUIDs from different namespaces so there is no
// collision risk.
func GetRecommendationSetWithFallback(c echo.Context) error {
	xrhid, err := requireXRHID(c)
	if err != nil {
		return err
	}
	OrgID := xrhid.Identity.OrgID
	userPerms := get_user_permissions(c)
	hlog := requestLogger(c, OrgID)

	idStr := c.Param("recommendation-id")
	if _, err := uuid.Parse(idStr); err != nil {
		return c.JSON(http.StatusBadRequest, echo.Map{"status": "error", "message": "bad recommendation_id"})
	}

	includeExplanation := RequestIncludesExplanation(c.QueryParam("include"))
	result, err := model.GetNativeRecommendationByID(OrgID, idStr, userPerms, includeExplanation, money.DefaultCurrency)
	if err != nil {
		hlog.WithField("recommendation_id", idStr).Errorf("unable to fetch native recommendation: %v", err)
		return c.JSON(http.StatusServiceUnavailable, echo.Map{
			"status":  "error",
			"message": "unable to fetch recommendation",
		})
	}
	if result != nil {
		detail := enrichNativeDetail(c.Request().Context(), OrgID, result, listResponseOptions(c))
		setRecommendationNoStore(c)
		return c.JSON(http.StatusOK, detail)
	}

	return serveLegacyDetail(c, OrgID, idStr, userPerms)
}

func serveNativeList(c echo.Context, page model.NativeListPage, opts listoptions.ListOptions, currency string) error {
	results := page.Results
	switch opts.Format {
	case listoptions.ResponseFormatCSV:
		filename := "recommendations-" + time.Now().Format("20060102")
		c.Response().Header().Set(echo.HeaderContentType, "text/csv")
		c.Response().Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%s.csv", filename))
		pipeReader, pipeWriter := io.Pipe()
		reqCtx := c.Request().Context()
		go func() {
			var genErr error
			defer func() {
				if r := recover(); r != nil {
					genErr = fmt.Errorf("panic in native CSV generation: %v", r)
				}
				if genErr != nil {
					_ = pipeWriter.CloseWithError(genErr)
				} else {
					_ = pipeWriter.Close()
				}
			}()
			genErr = GenerateNativeCSV(reqCtx, pipeWriter, results)
		}()
		return c.Stream(http.StatusOK, "text/csv", pipeReader)
	default:
		listOpts := listResponseOptions(c)
		listData := make([]*model.ListResponse, len(results))
		for i := range results {
			listData[i] = model.BuildListResponse(&results[i], results[i].MonitoringEndTime, listOpts)
		}
		if shouldFilterListByProjection(c) {
			listData = filterContainerListByProjection(listData)
		}
		response := buildContainerListMeta(c, page, opts, currency)
		response.Data = listData

		orgID := ""
		if xrhid, xErr := requireXRHID(c); xErr == nil {
			orgID = xrhid.Identity.OrgID
		}
		termFilter := normalizedTermFilter(c)
		recType := "container"
		terms, termErr := engine.LoadTermConfigCached(c.Request().Context(), db.GetPool(), orgID, recType)
		if termErr != nil {
			terms = engine.DefaultTermsForPlugin(recType)
		}
		response.Meta.MinDataDays = engine.MinDataDaysForTerm(terms, termFilter)

		if orgID != "" {
			// #828 (V16-01): scope the data-derived tag-key catalog to the
			// caller's cluster set (lazily resolved — see requestTagWarningScope).
			attachTagWarningsToCollection(response, c, orgID, len(results), requestTagWarningScope(c, orgID))
		}
		setRecommendationNoStore(c)
		return c.JSON(http.StatusOK, response)
	}
}

func serveLegacyDetail(c echo.Context, orgID, idStr string, userPerms map[string][]string) error {
	hlog := requestLogger(c, orgID)
	unitChoices, setk8sUnits, unitParseErr := ParseUnitParams(c, "cores", "MiB")
	if unitParseErr != nil {
		return c.JSON(http.StatusBadRequest, echo.Map{"status": "error", "message": unitParseErr.Error()})
	}

	recSetVar := model.RecommendationSet{}
	recSet, err := recSetVar.GetRecommendationSetByID(orgID, idStr, userPerms)
	if err != nil {
		hlog.WithField("recommendation_id", idStr).Errorf("legacy fallback: unable to fetch recommendation: %v", err)
		return c.JSON(http.StatusNotFound, echo.Map{"status": "not_found", "message": "unable to fetch recommendation"})
	}

	// Same synthesis as the compat detail path (#599 Phase 3a); the
	// empty-gate below now only fires for truly contentless rows.
	if siblings, sibErr := recSetVar.GetRecommendationSiblingRows(orgID, idStr, userPerms); sibErr != nil {
		hlog.WithField("recommendation_id", idStr).Warnf("sibling fetch failed, serving without synthesis: %v", sibErr)
	} else {
		populateDetailRecommendations(&recSet, siblings)
	}

	if len(recSet.Recommendations) == 0 {
		return c.JSON(http.StatusNotFound, echo.Map{"status": "not_found", "message": "recommendation not found"})
	}

	recSet.RecommendationsJSON = UpdateRecommendationJSON(
		"recommendationset",
		recSet.ID,
		recSet.ClusterUUID,
		unitChoices,
		setk8sUnits,
		recSet.Recommendations,
		&recSet.StoredVariationPcts,
	)
	setRecommendationNoStore(c)
	return c.JSON(http.StatusOK, recSet)
}

// GetNamespaceRecommendationSetListWithFallback serves the namespace list from
// the native engine only. It does not fall back to the legacy Kruize JSONB path
// at any point: an org with no native rows gets 200 and an empty page.
//
// The zero-row fallback is gone (#1169). Both readers read the same table, so
// the fallback was a second projection of the same data with different
// semantics, and it answered requests the native leg had just emptied with rows
// it could not filter (it reads limit/offset, never `after`, and has no CSV
// branch — an empty page 406'd where a populated one served 200; V21-LEG1-S07-01
// and -02). Kruize mode registers GetNamespaceRecommendationSetList directly
// (internal/plugins/namespace/plugin.go), so that handler is the legacy
// primary, not a second leg of this one.
//
// The name is kept for the route wiring and its existing tests, matching the
// container list (#1065); the list itself is the native engine's answer.
func GetNamespaceRecommendationSetListWithFallback(c echo.Context) error {
	xrhid, err := requireXRHID(c)
	if err != nil {
		return err
	}
	OrgID := xrhid.Identity.OrgID
	userPerms := get_user_permissions(c)
	hlog := requestLogger(c, OrgID)

	apiListOptions, err := listoptions.ListAPIOptions(c, listoptions.DefaultNsRecsDBColumn, listoptions.NsAllowedOrderBy)
	if err != nil {
		return c.JSON(http.StatusBadRequest, echo.Map{"status": "error", "message": err.Error()})
	}
	if err := applyNamespaceListCursor(c, &apiListOptions); err != nil {
		return c.JSON(http.StatusBadRequest, echo.Map{"status": "error", "message": err.Error()})
	}

	queryParams, err := MapNativeNamespaceQueryParameters(c)
	if err != nil {
		hlog.Error(err.Error())
		var pe *ParamError
		if errors.As(err, &pe) && pe.UserErr {
			return c.JSON(http.StatusBadRequest, echo.Map{"status": "error", "message": err.Error()})
		}
		return c.JSON(http.StatusBadRequest, echo.Map{"status": "error", "message": "unable to parse query parameters"})
	}

	currency := resolveListCurrencyFromRequest(c, OrgID)
	page, queryErr := model.GetNativeNamespaceRecommendations(OrgID, apiListOptions, queryParams, userPerms, currency)
	if queryErr != nil {
		hlog.Errorf("unable to fetch native namespace recommendations: %v", queryErr)
		return c.JSON(http.StatusServiceUnavailable, echo.Map{
			"status":  "error",
			"message": "unable to fetch records from database",
		})
	}

	if !shouldSkipListEnrichment(apiListOptions) {
		EnrichNativeNamespaceListResults(c.Request().Context(), OrgID, page.Results)
	}
	// An empty page is the answer, not a signal to try another dataset: the
	// legacy reader cannot honour `after`, the CSV format, or the filters the
	// native mapper accepts (#1169).
	return serveNativeNamespaceList(c, page, apiListOptions, currency)
}

func serveNativeNamespaceList(c echo.Context, page model.NativeNamespaceListPage, opts listoptions.ListOptions, currency string) error {
	results := page.Results
	switch opts.Format {
	case listoptions.ResponseFormatCSV:
		filename := "namespace-recommendations-" + time.Now().Format("20060102")
		c.Response().Header().Set(echo.HeaderContentType, "text/csv")
		c.Response().Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%s.csv", filename))
		pipeReader, pipeWriter := io.Pipe()
		reqCtx := c.Request().Context()
		go func() {
			var genErr error
			defer func() {
				if r := recover(); r != nil {
					genErr = fmt.Errorf("panic in native namespace CSV generation: %v", r)
				}
				if genErr != nil {
					_ = pipeWriter.CloseWithError(genErr)
				} else {
					_ = pipeWriter.Close()
				}
			}()
			genErr = GenerateNativeNamespaceCSV(reqCtx, pipeWriter, results)
		}()
		return c.Stream(http.StatusOK, "text/csv", pipeReader)
	default:
		orgID := ""
		if xrhid, err := requireXRHID(c); err == nil {
			orgID = xrhid.Identity.OrgID
		}

		termFilter := normalizedTermFilter(c)
		// #1155: the namespace family has its own terms — the namespace
		// recommender resolves them (engine/recommend_namespace.go), so the list
		// meta and the per-row durations read the same family. Reading
		// "container" here reported container min-data/durations for a namespace
		// response, which no namespace override could move.
		nsTerms, nsTermErr := engine.LoadTermConfigCached(c.Request().Context(), db.GetPool(), orgID, "namespace")
		if nsTermErr != nil {
			nsTerms = engine.DefaultTermsForPlugin("namespace")
		}
		nsMinDataDays := engine.MinDataDaysForTerm(nsTerms, termFilter)
		nsDurationOpts := model.ListResponseOptions{TermDurationHours: effectiveTermDurationHours(nsTerms)}

		if hasListProjectionParams(c) {
			listOpts := listResponseOptions(c)
			listData := make([]*model.NamespaceListResponse, len(results))
			for i := range results {
				listData[i] = model.BuildNamespaceListResponse(&results[i], listOpts)
			}
			if shouldFilterListByProjection(c) {
				listData = filterNamespaceListByProjection(listData)
			}
			response := buildNamespaceSlimListMeta(c, page, opts, currency)
			response.Data = listData
			response.Meta.MinDataDays = nsMinDataDays
			if orgID != "" {
				// #828 (V16-01): scope the data-derived tag-key catalog to the
				// caller's cluster set (lazily resolved — see requestTagWarningScope).
				attachTagWarningsToCollection(response, c, orgID, len(results), requestTagWarningScope(c, orgID))
			}
			setRecommendationNoStore(c)
			return c.JSON(http.StatusOK, response)
		}
		listData := make([]*model.NamespaceDetailResponse, len(results))
		for i := range results {
			row := model.BuildNamespaceDetailResponse(&results[i], nil, nil, time.Time{}, nsDurationOpts)
			model.StripNamespaceDetailBusinessHours(row)
			listData[i] = row
		}
		response := buildNamespaceDetailListMeta(c, page, opts, currency)
		response.Data = listData
		response.Meta.MinDataDays = nsMinDataDays
		if orgID != "" {
			// #828 (V16-01): scope the data-derived tag-key catalog to the
			// caller's cluster set (lazily resolved — see requestTagWarningScope).
			attachTagWarningsToCollection(response, c, orgID, len(results), requestTagWarningScope(c, orgID))
		}
		setRecommendationNoStore(c)
		return c.JSON(http.StatusOK, response)
	}
}

// GetNamespaceRecommendationSetWithFallback tries the native namespace detail
// lookup first. If not found, falls back to the legacy Kruize JSONB lookup.
func GetNamespaceRecommendationSetWithFallback(c echo.Context) error {
	xrhid, err := requireXRHID(c)
	if err != nil {
		return err
	}
	OrgID := xrhid.Identity.OrgID
	userPerms := get_user_permissions(c)
	hlog := requestLogger(c, OrgID)

	idStr := c.Param("recommendation-id")
	if _, err := uuid.Parse(idStr); err != nil {
		return c.JSON(http.StatusBadRequest, echo.Map{"status": "error", "message": "bad recommendation-id"})
	}

	includeExplanation := RequestIncludesExplanation(c.QueryParam("include"))
	result, err := model.GetNativeNamespaceRecommendationByID(OrgID, idStr, userPerms, includeExplanation, money.DefaultCurrency)
	if err != nil {
		hlog.WithField("recommendation_id", idStr).Errorf("unable to fetch native namespace recommendation: %v", err)
		return c.JSON(http.StatusServiceUnavailable, echo.Map{
			"status":  "error",
			"message": "unable to fetch recommendation",
		})
	}
	if result != nil {
		enriched := enrichNativeNamespaceDetail(c.Request().Context(), OrgID, result, listResponseOptions(c))
		setRecommendationNoStore(c)
		return c.JSON(http.StatusOK, enriched)
	}

	log.Infof("native namespace detail miss for %s, falling back to Kruize path", idStr)
	return GetNamespaceRecommendationSet(c)
}

// enrichNativeDetail fetches percentile bands and monitoring_end_time for a native
// recommendation and wraps it in the Kruize-compatible DetailResponse shape.
func enrichNativeDetail(ctx context.Context, orgID string, result *model.NativeContainerResult, opts model.ListResponseOptions) *model.DetailResponse {
	pool := db.GetPool()

	key := model.ContainerKey{
		OrgID:         orgID,
		ClusterUUID:   result.ClusterUUID,
		Namespace:     result.Project,
		Workload:      result.Workload,
		WorkloadType:  result.WorkloadType,
		ContainerName: result.Container,
	}

	plots := map[string]*model.NativePlot{}
	var bhPlots map[string]*model.NativePlot
	var met time.Time

	if pool != nil {
		termNames := make([]string, 0, len(result.Recommendations))
		for termKey := range result.Recommendations {
			if opts.TermFilter != "" && termKey != opts.TermFilter {
				continue
			}
			termNames = append(termNames, termKey)
		}
		batchPlots, err := model.AssembleAllTermPercentileBands(ctx, pool, key, termNames, orgID)
		if err != nil {
			log.Warnf("percentile-band assembly failed for container %s/%s: %v", key.Namespace, key.ContainerName, err)
		} else {
			plots = batchPlots
		}
		batchBHPlots, err := model.AssembleAllTermPercentileBandsBH(ctx, pool, key, termNames, orgID)
		if err != nil {
			log.Warnf("BH percentile-band assembly failed for container %s/%s: %v", key.Namespace, key.ContainerName, err)
		} else if len(batchBHPlots) > 0 {
			bhPlots = batchBHPlots
		}
		met, _ = model.MonitoringEndTime(ctx, pool, key)
	}

	singleSlice := []model.NativeContainerResult{*result}
	savedGPUExpl := savedGPUExplanations(result)
	EnrichNativeContainerResults(ctx, &NativeContainerEnrichmentInput{OrgID: orgID, Results: singleSlice})
	*result = singleSlice[0]
	restoreGPUExplanations(result, savedGPUExpl)

	if pool != nil {
		if err := engine.EnrichContainerDetailGPUWithBusinessHours(ctx, pool, orgID, result); err != nil {
			log.Warnf("GPU business hours enrichment failed for container %s/%s: %v", key.Namespace, key.ContainerName, err)
		}
	}

	// #1155: duration_in_hours reports the window the p95 was computed over, so
	// resolve the container family's effective terms once per request (the same
	// 60-second org cache the hourly routes use) instead of a fixed table.
	if pool != nil {
		terms, err := engine.LoadTermConfigCached(ctx, pool, orgID, "container")
		if err != nil {
			log.Warnf("detail: load container term config failed, using plugin defaults: %v", err)
			terms = engine.DefaultTermsForPlugin("container")
		}
		opts.TermDurationHours = effectiveTermDurationHours(terms)
	}

	return model.BuildDetailResponse(result, plots, bhPlots, met, opts)
}

func savedGPUExplanations(result *model.NativeContainerResult) map[string]*model.GPUExplanationAPI {
	if result == nil || result.GPU == nil {
		return nil
	}
	saved := make(map[string]*model.GPUExplanationAPI)
	for term, gpu := range result.GPU {
		if gpu != nil && gpu.Explanation != nil {
			saved[term] = gpu.Explanation
		}
	}
	if len(saved) == 0 {
		return nil
	}
	return saved
}

func restoreGPUExplanations(result *model.NativeContainerResult, saved map[string]*model.GPUExplanationAPI) {
	if result == nil || len(saved) == 0 {
		return
	}
	if result.GPU == nil {
		result.GPU = make(map[string]*model.GPURecommendation)
	}
	for term, expl := range saved {
		if gpu, ok := result.GPU[term]; ok && gpu != nil {
			gpu.Explanation = expl
		} else {
			result.GPU[term] = &model.GPURecommendation{Explanation: expl}
		}
	}
}

// enrichNativeNamespaceDetail fetches percentile bands and monitoring_end_time for a
// native namespace recommendation and returns it in the Kruize-compatible
// NamespaceDetailResponse shape.
func enrichNativeNamespaceDetail(ctx context.Context, orgID string, result *model.NativeNamespaceResult, opts model.ListResponseOptions) *model.NamespaceDetailResponse {
	pool := db.GetPool()

	plots := map[string]*model.NativePlot{}
	var bhPlots map[string]*model.NativePlot
	var met time.Time

	if pool != nil {
		key := model.NamespaceKey{
			OrgID:       orgID,
			ClusterUUID: result.ClusterUUID,
			Namespace:   result.Project,
		}

		termNames := make([]string, 0, len(result.Recommendations))
		for termKey := range result.Recommendations {
			if termKey == "monitoring_end_time" {
				continue
			}
			if opts.TermFilter != "" && termKey != opts.TermFilter {
				continue
			}
			termNames = append(termNames, termKey)
		}
		batchPlots, err := model.AssembleAllTermNamespacePercentileBands(ctx, pool, key, termNames, orgID)
		if err != nil {
			log.Warnf("namespace percentile-band assembly failed for %s/%s: %v", key.ClusterUUID, key.Namespace, err)
		} else {
			plots = batchPlots
		}
		batchBHPlots, err := model.AssembleAllTermNamespacePercentileBandsBH(ctx, pool, key, termNames, orgID)
		if err != nil {
			log.Warnf("namespace BH percentile-band assembly failed for %s/%s: %v", key.ClusterUUID, key.Namespace, err)
		} else if len(batchBHPlots) > 0 {
			bhPlots = batchBHPlots
		}

		met, _ = model.NamespaceMonitoringEndTime(ctx, pool, key)
	}

	singleSlice := []model.NativeNamespaceResult{*result}
	EnrichNativeNamespaceResults(ctx, orgID, singleSlice)
	*result = singleSlice[0]

	// #1155: same as the container detail — the namespace family has its own
	// effective terms (the namespace recommender reads them), so the reported
	// duration follows them rather than a fixed table.
	if pool != nil {
		terms, err := engine.LoadTermConfigCached(ctx, pool, orgID, "namespace")
		if err != nil {
			log.Warnf("namespace detail: load namespace term config failed, using plugin defaults: %v", err)
			terms = engine.DefaultTermsForPlugin("namespace")
		}
		opts.TermDurationHours = effectiveTermDurationHours(terms)
	}

	return model.BuildNamespaceDetailResponse(result, plots, bhPlots, met, opts)
}

func GetAppStatus(c echo.Context) error {
	status := map[string]string{
		"api-server": "working",
	}
	return c.JSON(http.StatusOK, status)
}

// GetHealthz reports runtime health (goroutines, GC pressure, scheduler responsiveness).
func GetHealthz(c echo.Context) error {
	ctx, cancel := context.WithTimeout(c.Request().Context(), 2*time.Second)
	defer cancel()
	result := health.RunHealthzChecks(ctx)
	if !result.OK {
		return c.JSON(http.StatusServiceUnavailable, result)
	}
	return c.JSON(http.StatusOK, result)
}

// GetReadyz reports readiness by pinging the primary DB pool and optional dependencies.
func GetReadyz(c echo.Context) error {
	ctx, cancel := context.WithTimeout(c.Request().Context(), 2*time.Second)
	defer cancel()
	var pool db.ReadyzDB
	if db.ReadyzPoolProvider != nil {
		pool = db.ReadyzPoolProvider()
	} else {
		pool = db.GetPool()
	}
	result := health.RunReadyzChecks(ctx, pool)
	if !result.OK {
		for name, status := range result.Checks {
			if status != "ok" {
				log.Warnf("readyz: %s check failed: %s", name, status)
			}
		}
		return c.JSON(http.StatusServiceUnavailable, echo.Map{
			"status": "error",
			"checks": result.Checks,
		})
	}
	return c.JSON(http.StatusOK, echo.Map{
		"status": "ok",
		"checks": result.Checks,
	})
}
