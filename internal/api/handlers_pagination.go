package api

import (
	"bytes"
	"encoding/json"
	"fmt"

	"github.com/labstack/echo/v4"
	"github.com/redhatinsights/ros-ocp-backend/internal/api/listoptions"
	"github.com/redhatinsights/ros-ocp-backend/internal/model"
)

func applyContainerListCursor(c echo.Context, opts *listoptions.ListOptions) error {
	after := c.QueryParam("after")
	if after == "" {
		return nil
	}
	cursor, err := DecodeContainerCursor(after)
	if err != nil {
		return fmt.Errorf("invalid after parameter: %w", err)
	}
	if cursorSortMismatch(cursor.OrderBy, opts.OrderBy, cursor.SortValue) {
		return nil // sort column changed; discard stale cursor, start from page 1
	}
	opts.HasCursor = true
	opts.AfterNamespace = cursor.Namespace
	opts.AfterWorkload = cursor.Workload
	opts.AfterWorkloadType = cursor.WorkloadType
	opts.AfterContainer = cursor.ContainerName
	opts.AfterContainerClusterUUID = cursor.ClusterUUID
	opts.AfterContainerSortPresent = true
	if len(cursor.SortValue) > 0 {
		sortVal, decodeErr := model.DecodePaginationSortValue(cursor.SortValue)
		if decodeErr != nil {
			return fmt.Errorf("invalid after parameter: %w", decodeErr)
		}
		opts.AfterContainerSortValue = sortVal
	}
	return nil
}

func applyNamespaceListCursor(c echo.Context, opts *listoptions.ListOptions) error {
	after := c.QueryParam("after")
	if after == "" {
		return nil
	}
	cursor, err := DecodeNamespaceCursor(after)
	if err != nil {
		return fmt.Errorf("invalid after parameter: %w", err)
	}
	if cursorSortMismatch(cursor.OrderBy, opts.OrderBy, cursor.SortValue) {
		return nil // sort column changed; discard stale cursor, start from page 1
	}
	opts.HasCursor = true
	opts.AfterNamespaceName = cursor.Namespace
	opts.AfterNSClusterUUID = cursor.ClusterUUID
	opts.AfterNSSortPresent = true
	if len(cursor.SortValue) > 0 {
		sortVal, decodeErr := model.DecodePaginationSortValue(cursor.SortValue)
		if decodeErr != nil {
			return fmt.Errorf("invalid after parameter: %w", decodeErr)
		}
		opts.AfterNSSortValue = sortVal
	}
	return nil
}

func containerNextCursor(page model.NativeListPage, orderBy string) string {
	if !page.HasNext || page.LastAnchor == nil {
		return ""
	}
	anchor := page.LastAnchor
	return EncodeContainerCursor(ContainerCursor{
		Namespace:     anchor.Namespace,
		Workload:      anchor.Workload,
		WorkloadType:  anchor.WorkloadType,
		ContainerName: anchor.ContainerName,
		ClusterUUID:   anchor.ClusterUUID,
		SortValue:     model.PaginationSortValueJSON(anchor.SortValue),
		OrderBy:       orderBy,
	})
}

func namespaceNextCursor(page model.NativeNamespaceListPage, orderBy string) string {
	if !page.HasNext || page.LastAnchor == nil {
		return ""
	}
	anchor := page.LastAnchor
	return EncodeNamespaceCursor(NamespaceCursor{
		Namespace:   anchor.Namespace,
		ClusterUUID: anchor.ClusterUUID,
		SortValue:   model.PaginationSortValueJSON(anchor.SortValue),
		OrderBy:     orderBy,
	})
}

func buildContainerListMeta(c echo.Context, page model.NativeListPage, opts listoptions.ListOptions, currency string) *Collection[*model.ListResponse] {
	offset := opts.Offset
	if opts.HasCursor {
		offset = 0
	}

	nextCursor := ""
	if page.HasNext {
		nextCursor = containerNextCursor(page, opts.OrderBy)
	}

	resp := PaginatedCollectionResponse[*model.ListResponse](nil, c.Request(), page.Count, opts.Limit, offset, page.HasNext, nextCursor)
	resp.Meta.Currency = currency
	return resp
}

func buildNamespaceDetailListMeta(c echo.Context, page model.NativeNamespaceListPage, opts listoptions.ListOptions, currency string) *Collection[*model.NamespaceDetailResponse] {
	offset := opts.Offset
	if opts.HasCursor {
		offset = 0
	}

	nextCursor := ""
	if page.HasNext {
		nextCursor = namespaceNextCursor(page, opts.OrderBy)
	}

	resp := PaginatedCollectionResponse[*model.NamespaceDetailResponse](nil, c.Request(), page.Count, opts.Limit, offset, page.HasNext, nextCursor)
	resp.Meta.Currency = currency
	return resp
}

func buildNamespaceSlimListMeta(c echo.Context, page model.NativeNamespaceListPage, opts listoptions.ListOptions, currency string) *Collection[*model.NamespaceListResponse] {
	offset := opts.Offset
	if opts.HasCursor {
		offset = 0
	}

	nextCursor := ""
	if page.HasNext {
		nextCursor = namespaceNextCursor(page, opts.OrderBy)
	}

	resp := PaginatedCollectionResponse[*model.NamespaceListResponse](nil, c.Request(), page.Count, opts.Limit, offset, page.HasNext, nextCursor)
	resp.Meta.Currency = currency
	return resp
}

func applyPVCCursor(c echo.Context, orderBy string) (PVCCursor, bool, error) {
	after := c.QueryParam("after")
	if after == "" {
		return PVCCursor{}, false, nil
	}
	cursor, err := DecodePVCCursor(after)
	if err != nil {
		return PVCCursor{}, false, fmt.Errorf("invalid after parameter: %w", err)
	}
	if cursorSortMismatch(cursor.OrderBy, orderBy, cursor.SortValue) {
		return PVCCursor{}, false, nil
	}
	return cursor, true, nil
}

func applyNodeUtilCursor(c echo.Context, orderBy string) (NodeUtilCursor, bool, error) {
	after := c.QueryParam("after")
	if after == "" {
		return NodeUtilCursor{}, false, nil
	}
	cursor, err := DecodeNodeUtilCursor(after)
	if err != nil {
		return NodeUtilCursor{}, false, fmt.Errorf("invalid after parameter: %w", err)
	}
	if cursorSortMismatch(cursor.OrderBy, orderBy, cursor.SortValue) {
		return NodeUtilCursor{}, false, nil
	}
	return cursor, true, nil
}

func applyNodeGPUCursor(c echo.Context, orderBy string) (NodeGPUCursor, bool, error) {
	after := c.QueryParam("after")
	if after == "" {
		return NodeGPUCursor{}, false, nil
	}
	cursor, err := DecodeNodeGPUCursor(after)
	if err != nil {
		return NodeGPUCursor{}, false, fmt.Errorf("invalid after parameter: %w", err)
	}
	if cursorSortMismatch(cursor.OrderBy, orderBy, cursor.SortValue) {
		return NodeGPUCursor{}, false, nil
	}
	return cursor, true, nil
}

func applyGPUMIGCursor(c echo.Context, orderBy string) (GPUMIGCursor, bool, error) {
	after := c.QueryParam("after")
	if after == "" {
		return GPUMIGCursor{}, false, nil
	}
	cursor, err := DecodeGPUMIGCursor(after)
	if err != nil {
		return GPUMIGCursor{}, false, fmt.Errorf("invalid after parameter: %w", err)
	}
	if cursorSortMismatch(cursor.OrderBy, orderBy, cursor.SortValue) {
		return GPUMIGCursor{}, false, nil
	}
	return cursor, true, nil
}

func pvcNextCursor(orderCol string, last PVCRecommendationResponse, sortValue interface{}) string {
	return EncodePVCCursor(PVCCursor{
		ClusterUUID:           last.ClusterUUID,
		Namespace:             last.Namespace,
		PersistentVolumeClaim: last.PersistentVolumeClaim,
		SortValue:             model.PaginationSortValueJSON(sortValue),
		OrderBy:               orderCol,
	})
}

func nodeUtilNextCursor(last model.NodeUtilizationRec, sortValue interface{}, orderBy string) string {
	return EncodeNodeUtilCursor(NodeUtilCursor{
		ClusterUUID: last.ClusterUUID,
		Node:        last.Node,
		SortValue:   model.PaginationSortValueJSON(sortValue),
		OrderBy:     orderBy,
	})
}

func nodeGPUNextCursor(last model.NodeGPURecommendation, sortValue interface{}, orderBy string) string {
	return EncodeNodeGPUCursor(NodeGPUCursor{
		ClusterUUID: last.ClusterUUID,
		NodeName:    last.NodeName,
		GPUModel:    last.GPUModel,
		Term:        last.Term,
		SortValue:   model.PaginationSortValueJSON(sortValue),
		OrderBy:     orderBy,
	})
}

func gpuMIGNextCursor(last model.GPUMIGRecommendationEntry, sortValue interface{}, orderBy string) string {
	return EncodeGPUMIGCursor(GPUMIGCursor{
		ClusterUUID: last.ClusterUUID,
		Namespace:   last.Namespace,
		Container:   last.Container,
		GPUModel:    last.GPUModel,
		Term:        last.Term,
		SortValue:   model.PaginationSortValueJSON(sortValue),
		OrderBy:     orderBy,
	})
}

// quotaFlatCursorMetadataValid rejects cursors whose explicit state does not
// describe their payload. sort_state is authoritative: known carries sv
// (including zero), while null omits it. A direction, mode, or order-by change
// restarts at page 1 rather than reusing a seek position from a different
// ordering.
func quotaFlatCursorMetadataValid(
	sortState, orderHow, mode, cursorOrderBy, requestOrderBy, requestOrderHow string,
	sortValue json.RawMessage,
) bool {
	if mode != "flat" || (orderHow != "asc" && orderHow != "desc") || orderHow != requestOrderHow {
		return false
	}
	if cursorOrderBy != requestOrderBy {
		return false
	}
	switch sortState {
	case "known":
		return len(sortValue) > 0 &&
			!bytes.Equal(bytes.TrimSpace(sortValue), []byte("null")) &&
			quotaSortValueMatchesOrder(requestOrderBy, sortValue)
	case "null":
		return len(sortValue) == 0
	default:
		return false
	}
}

func quotaGroupedCursorMetadataValid(sortState, orderHow, mode, groupKey string, sortValue json.RawMessage, orderBy string) bool {
	if mode != "grouped" || sortState != "known" || orderHow != "asc" || groupKey == "" {
		return false
	}
	// Grouped reads seek only by group key; a flat sort payload means the
	// cursor was assembled for a different mode.
	return len(sortValue) == 0 && orderBy == ""
}

func quotaSortValueMatchesOrder(orderBy string, raw json.RawMessage) bool {
	value, err := model.DecodePaginationSortValue(raw)
	if err != nil {
		return false
	}
	switch {
	case isQuotaSavingsOrder(orderBy), isQuotaRiskOrder(orderBy), isQuotaUtilizationOrder(orderBy):
		// Integer literals now decode as int64; decimal/exponent forms keep
		// their legacy float64 representation.
		switch value.(type) {
		case int64, float64:
			return true
		default:
			return false
		}
	case orderBy == "namespace", orderBy == "quota_name", orderBy == "cluster_quota_name":
		_, ok := value.(string)
		return ok
	default:
		return true
	}
}

func applyQuotaCursor(c echo.Context, orderBy, orderHow string, grouped bool) (QuotaCursor, bool, error) {
	after := c.QueryParam("after")
	if after == "" {
		return QuotaCursor{}, false, nil
	}
	cursor, err := DecodeQuotaCursor(after)
	if err != nil {
		return QuotaCursor{}, false, fmt.Errorf("invalid after parameter: %w", err)
	}
	if grouped {
		if !quotaGroupedCursorMetadataValid(
			cursor.SortState, cursor.OrderHow, cursor.Mode, cursor.GroupKey,
			cursor.SortValue, cursor.OrderBy,
		) || cursor.ClusterUUID != "" || cursor.Namespace != "" || cursor.QuotaName != "" {
			return QuotaCursor{}, false, nil
		}
		return cursor, true, nil
	}
	if cursor.GroupKey != "" || cursor.ClusterUUID == "" || cursor.Namespace == "" {
		return QuotaCursor{}, false, nil
	}
	if !quotaFlatCursorMetadataValid(
		cursor.SortState, cursor.OrderHow, cursor.Mode, cursor.OrderBy,
		orderBy, orderHow, cursor.SortValue,
	) {
		return QuotaCursor{}, false, nil
	}
	return cursor, true, nil
}

func applyClusterQuotaCursor(c echo.Context, orderBy, orderHow string, grouped bool) (ClusterQuotaCursor, bool, error) {
	after := c.QueryParam("after")
	if after == "" {
		return ClusterQuotaCursor{}, false, nil
	}
	cursor, err := DecodeClusterQuotaCursor(after)
	if err != nil {
		return ClusterQuotaCursor{}, false, fmt.Errorf("invalid after parameter: %w", err)
	}
	if grouped {
		if !quotaGroupedCursorMetadataValid(
			cursor.SortState, cursor.OrderHow, cursor.Mode, cursor.GroupKey,
			cursor.SortValue, cursor.OrderBy,
		) || cursor.ClusterUUID != "" || cursor.ClusterQuotaName != "" {
			return ClusterQuotaCursor{}, false, nil
		}
		return cursor, true, nil
	}
	if cursor.GroupKey != "" || cursor.ClusterUUID == "" || cursor.ClusterQuotaName == "" {
		return ClusterQuotaCursor{}, false, nil
	}
	if !quotaFlatCursorMetadataValid(
		cursor.SortState, cursor.OrderHow, cursor.Mode, cursor.OrderBy,
		orderBy, orderHow, cursor.SortValue,
	) {
		return ClusterQuotaCursor{}, false, nil
	}
	return cursor, true, nil
}

func applyVMCursor(c echo.Context, orderBy string) (VMCursor, bool, error) {
	after := c.QueryParam("after")
	if after == "" {
		return VMCursor{}, false, nil
	}
	cursor, err := DecodeVMCursor(after)
	if err != nil {
		return VMCursor{}, false, fmt.Errorf("invalid after parameter: %w", err)
	}
	if cursorSortMismatch(cursor.OrderBy, orderBy, cursor.SortValue) {
		return VMCursor{}, false, nil
	}
	return cursor, true, nil
}

func applyMachineSetCursor(c echo.Context, orderBy string) (MachineSetCursor, bool, error) {
	after := c.QueryParam("after")
	if after == "" {
		return MachineSetCursor{}, false, nil
	}
	cursor, err := DecodeMachineSetCursor(after)
	if err != nil {
		return MachineSetCursor{}, false, fmt.Errorf("invalid after parameter: %w", err)
	}
	if cursorSortMismatch(cursor.OrderBy, orderBy, cursor.SortValue) {
		return MachineSetCursor{}, false, nil
	}
	return cursor, true, nil
}

func applySnapshotCursor(c echo.Context, orderBy string) (SnapshotCursor, bool, error) {
	after := c.QueryParam("after")
	if after == "" {
		return SnapshotCursor{}, false, nil
	}
	cursor, err := DecodeSnapshotCursor(after)
	if err != nil {
		return SnapshotCursor{}, false, fmt.Errorf("invalid after parameter: %w", err)
	}
	if cursorSortMismatch(cursor.OrderBy, orderBy, cursor.SortValue) {
		return SnapshotCursor{}, false, nil
	}
	return cursor, true, nil
}

// compareSortValues is a generic comparator for cursor sort values (strings and
// numbers). Two integer values are compared exactly before any float fallback:
// converting both to float64 collapses distinct keys above 2^53 and can make a
// keyset seek revisit or skip rows (#1233 D8). Mixed integer/float values keep
// the historical numeric behavior for legacy cursor forms.
func compareSortValues(a, b interface{}) int {
	if ai, aok := exactIntegerSortValue(a); aok {
		if bi, bok := exactIntegerSortValue(b); bok {
			return compareExactIntegers(ai, bi)
		}
	}
	if af, aok := numericSortValue(a); aok {
		bf, bok := numericSortValue(b)
		if !bok {
			return 0
		}
		switch {
		case af < bf:
			return -1
		case af > bf:
			return 1
		default:
			return 0
		}
	}
	av, ok := a.(string)
	if !ok {
		return 0
	}
	bv, _ := b.(string)
	if av < bv {
		return -1
	}
	if av > bv {
		return 1
	}
	return 0
}

type exactInteger struct {
	signed bool
	i      int64
	u      uint64
}

func exactIntegerSortValue(v interface{}) (exactInteger, bool) {
	switch n := v.(type) {
	case int:
		return exactInteger{signed: true, i: int64(n)}, true
	case int8:
		return exactInteger{signed: true, i: int64(n)}, true
	case int16:
		return exactInteger{signed: true, i: int64(n)}, true
	case int32:
		return exactInteger{signed: true, i: int64(n)}, true
	case int64:
		return exactInteger{signed: true, i: n}, true
	case uint:
		return exactInteger{u: uint64(n)}, true
	case uint8:
		return exactInteger{u: uint64(n)}, true
	case uint16:
		return exactInteger{u: uint64(n)}, true
	case uint32:
		return exactInteger{u: uint64(n)}, true
	case uint64:
		return exactInteger{u: n}, true
	default:
		return exactInteger{}, false
	}
}

func compareExactIntegers(a, b exactInteger) int {
	if a.signed && b.signed {
		switch {
		case a.i < b.i:
			return -1
		case a.i > b.i:
			return 1
		default:
			return 0
		}
	}
	if !a.signed && !b.signed {
		switch {
		case a.u < b.u:
			return -1
		case a.u > b.u:
			return 1
		default:
			return 0
		}
	}
	if a.signed {
		if a.i < 0 {
			return -1
		}
		a.u = uint64(a.i)
	} else {
		if b.i < 0 {
			return 1
		}
		b.u = uint64(b.i)
	}
	switch {
	case a.u < b.u:
		return -1
	case a.u > b.u:
		return 1
	default:
		return 0
	}
}

func numericSortValue(v interface{}) (float64, bool) {
	switch n := v.(type) {
	case float32:
		return float64(n), true
	case float64:
		return n, true
	case int:
		return float64(n), true
	case int32:
		return float64(n), true
	case int64:
		return float64(n), true
	default:
		return 0, false
	}
}
