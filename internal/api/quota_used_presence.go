package api

import (
	"database/sql"
	"strconv"

	libquota "github.com/redhatinsights/ros-ocp-backend/librobne/quota"
)

const (
	quotaUsedCPURequestApplicable uint8 = 1 << iota
	quotaUsedCPULimitApplicable
	quotaUsedMemoryRequestApplicable
	quotaUsedMemoryLimitApplicable
	quotaUsedStorageRequestApplicable
	quotaUsedPodsApplicable
)

// QuotaUsed is the public used-value wire object. Each public resource is
// applicable independently: a non-applicable resource is omitted, an
// applicable resource with unknown usage is explicit null, and an observed
// zero is numeric 0. The object is omitted only when no public resource is
// applicable; internal object-count state cannot make it applicable.
//
// The value pointers also feed CSV, where unknown and non-applicable both use
// an empty cell. applicable is deliberately separate so JSON can preserve the
// three states that a plain *int64 plus omitempty cannot express.
type QuotaUsed struct {
	CPURequestMillicores *int64 `json:"cpu_request_millicores"`
	CPULimitMillicores   *int64 `json:"cpu_limit_millicores"`
	MemoryRequestBytes   *int64 `json:"memory_request_bytes"`
	MemoryLimitBytes     *int64 `json:"memory_limit_bytes"`
	StorageRequestBytes  *int64 `json:"storage_request_bytes"`
	Pods                 *int64 `json:"pods"`

	applicable uint8
	// participating marks public resources with hard > 0. known marks
	// resources whose used value is known under the row's semantics. They let
	// the read path reconstruct D3 public completeness for legacy rows, whose
	// capacity_complete column did not exist.
	participating uint8
	known         uint8
}

type quotaUsedField struct {
	hard  int64
	used  *int64
	input libquota.UsedInputMask
}

var quotaUsedPublicInputs = [6]libquota.UsedInputMask{
	libquota.UsedInputCPURequest,
	libquota.UsedInputCPULimit,
	libquota.UsedInputMemoryRequest,
	libquota.UsedInputMemoryLimit,
	libquota.UsedInputStorageRequest,
	libquota.UsedInputPods,
}

// quotaUsedFromStored scans marker-aware SQL state. Legacy marker-0 rows have
// no input mask, so only positive stored values are known; marker-1 rows treat
// every non-NULL value (including zero) as known. Hard limits apply only to
// public fields: callers never pass object-count hard/used here.
func quotaUsedFromStored(semanticsRaw, inputMaskRaw int16, hard, used [6]sql.NullInt64) *QuotaUsed {
	semantics := libquota.UsedSemantics(semanticsRaw)
	mask := libquota.UsedInputMask(0)
	if semantics == libquota.UsedSemanticsPresenceV1 {
		mask = libquota.UsedInputMaskFromInt16(inputMaskRaw)
	}

	fields := [6]quotaUsedField{}
	for i := range fields {
		fields[i] = quotaUsedField{
			hard:  nullInt64Val(hard[i]),
			used:  quotaUsedKnownPtr(used[i], semantics),
			input: quotaUsedPublicInputs[i],
		}
	}
	return quotaUsedFromFields(mask, fields)
}

func quotaUsedKnownPtr(v sql.NullInt64, semantics libquota.UsedSemantics) *int64 {
	if !v.Valid {
		return nil
	}
	return libquota.UsedFromStored(&v.Int64, semantics).Ptr()
}

func quotaUsedFromNamespaceSnapshot(s libquota.NamespaceQuotaSnapshot) *QuotaUsed {
	mask := libquota.UsedInputMask(0)
	if s.UsedSemantics == libquota.UsedSemanticsPresenceV1 {
		mask = s.UsedInput
	}
	return quotaUsedFromFields(mask, [6]quotaUsedField{
		{hard: s.CPURequestHardMC, used: s.CPURequestUsedMC.Ptr(), input: libquota.UsedInputCPURequest},
		{hard: s.CPULimitHardMC, used: s.CPULimitUsedMC.Ptr(), input: libquota.UsedInputCPULimit},
		{hard: s.MemoryRequestHardBytes, used: s.MemoryRequestUsedBytes.Ptr(), input: libquota.UsedInputMemoryRequest},
		{hard: s.MemoryLimitHardBytes, used: s.MemoryLimitUsedBytes.Ptr(), input: libquota.UsedInputMemoryLimit},
		{hard: s.StorageRequestHardBytes, used: s.StorageRequestUsedBytes.Ptr(), input: libquota.UsedInputStorageRequest},
		{hard: s.PodsHard, used: s.PodsUsed.Ptr(), input: libquota.UsedInputPods},
	})
}

func quotaUsedFromClusterSnapshot(s libquota.ClusterQuotaSnapshot) *QuotaUsed {
	mask := libquota.UsedInputMask(0)
	if s.UsedSemantics == libquota.UsedSemanticsPresenceV1 {
		mask = s.UsedInput
	}
	return quotaUsedFromFields(mask, [6]quotaUsedField{
		{hard: s.CPURequestHardMC, used: s.CPURequestUsedMC.Ptr(), input: libquota.UsedInputCPURequest},
		{hard: s.CPULimitHardMC, used: s.CPULimitUsedMC.Ptr(), input: libquota.UsedInputCPULimit},
		{hard: s.MemoryRequestHardBytes, used: s.MemoryRequestUsedBytes.Ptr(), input: libquota.UsedInputMemoryRequest},
		{hard: s.MemoryLimitHardBytes, used: s.MemoryLimitUsedBytes.Ptr(), input: libquota.UsedInputMemoryLimit},
		{hard: s.StorageRequestHardBytes, used: s.StorageRequestUsedBytes.Ptr(), input: libquota.UsedInputStorageRequest},
		{hard: s.PodsHard, used: s.PodsUsed.Ptr(), input: libquota.UsedInputPods},
	})
}

func quotaUsedFromFields(mask libquota.UsedInputMask, fields [6]quotaUsedField) *QuotaUsed {
	var values [6]*int64
	var applicable, participating, knownMask uint8
	for i, field := range fields {
		bit := quotaUsedCPURequestApplicable << i
		known := field.used != nil
		if field.hard > 0 {
			participating |= bit
		}
		if field.hard > 0 || known || (field.input != 0 && mask.Has(field.input)) {
			applicable |= bit
		}
		if known {
			knownMask |= bit
			values[i] = field.used
		}
	}
	if applicable == 0 {
		return nil
	}
	return &QuotaUsed{
		CPURequestMillicores: values[0],
		CPULimitMillicores:   values[1],
		MemoryRequestBytes:   values[2],
		MemoryLimitBytes:     values[3],
		StorageRequestBytes:  values[4],
		Pods:                 values[5],
		applicable:           applicable,
		participating:        participating,
		known:                knownMask,
	}
}

// quotaPublicCompleteFromStored reconstructs the public (object-count-free)
// completeness gate for capacity_freed and estimated_savings. Presence-v1
// rows persist the formula's verdict in capacity_complete. Legacy marker-0
// rows predate that column, so D3 applies: positive used is known, zero/NULL
// is ambiguous, and hard<=0 resources do not participate.
func quotaPublicCompleteFromStored(semanticsRaw int16, capacityComplete bool, used *QuotaUsed) bool {
	if used == nil {
		return false
	}
	if libquota.UsedSemantics(semanticsRaw) == libquota.UsedSemanticsPresenceV1 {
		return capacityComplete
	}
	return used.participating&^used.known == 0
}

// MarshalJSON emits only applicable resources. A nil value for an applicable
// resource is an explicit null; a non-applicable resource is absent. Field
// order is stable so response goldens and diffs do not depend on map order.
func (q QuotaUsed) MarshalJSON() ([]byte, error) {
	buf := make([]byte, 0, 160)
	buf = append(buf, '{')
	if q.applicable&quotaUsedCPURequestApplicable != 0 {
		buf = appendQuotaUsedJSONField(buf, "cpu_request_millicores", q.CPURequestMillicores)
	}
	if q.applicable&quotaUsedCPULimitApplicable != 0 {
		buf = appendQuotaUsedJSONField(buf, "cpu_limit_millicores", q.CPULimitMillicores)
	}
	if q.applicable&quotaUsedMemoryRequestApplicable != 0 {
		buf = appendQuotaUsedJSONField(buf, "memory_request_bytes", q.MemoryRequestBytes)
	}
	if q.applicable&quotaUsedMemoryLimitApplicable != 0 {
		buf = appendQuotaUsedJSONField(buf, "memory_limit_bytes", q.MemoryLimitBytes)
	}
	if q.applicable&quotaUsedStorageRequestApplicable != 0 {
		buf = appendQuotaUsedJSONField(buf, "storage_request_bytes", q.StorageRequestBytes)
	}
	if q.applicable&quotaUsedPodsApplicable != 0 {
		buf = appendQuotaUsedJSONField(buf, "pods", q.Pods)
	}
	buf = append(buf, '}')
	return buf, nil
}

func appendQuotaUsedJSONField(buf []byte, name string, value *int64) []byte {
	if len(buf) > 1 {
		buf = append(buf, ',')
	}
	buf = append(buf, '"')
	buf = append(buf, name...)
	buf = append(buf, '"', ':')
	if value == nil {
		return append(buf, "null"...)
	}
	return strconv.AppendInt(buf, *value, 10)
}
