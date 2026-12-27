package api

import (
	"database/sql"
	"encoding/json"
)

// Task 8A grouped presence. A persisted capacity_freed tuple is authoritative
// only while the row's public capacity is complete. In an incomplete row the
// writer deliberately zeroes the whole tuple, so independent dimensions are
// rebuilt from the formula operands; a group exposes a dimension only when
// every contributing member is complete for that dimension.
//
// Legacy marker-0 rows predate capacity_complete. Their public completeness
// is inferred with D3 semantics: positive used is known, zero/NULL is unknown,
// and hard-zero resources do not participate.

func quotaStoredUsedKnownSQL(column string) string {
	return "(" + column + " IS NOT NULL AND (COALESCE(used_semantics, 0) = 1 OR " + column + " > 0))"
}

func quotaLegacyParticipantKnownSQL(hardColumn, usedColumn string) string {
	// COALESCE(...,0)>0 is false for a NULL used value, exactly like the old
	// "IS NOT NULL AND >0" pair, and gives PostgreSQL one less boolean term.
	return "(COALESCE(" + hardColumn + ", 0) <= 0 OR COALESCE(" + usedColumn + ", 0) > 0)"
}

func quotaLegacyPublicCompleteSQL(hardUsedPairs [][2]string) string {
	expr := ""
	for i, pair := range hardUsedPairs {
		if i > 0 {
			expr += " AND "
		}
		expr += quotaLegacyParticipantKnownSQL(pair[0], pair[1])
	}
	return expr
}

func quotaGroupedPublicCompleteSQL(legacyHardUsed [][2]string) string {
	return `CASE
		WHEN COALESCE(used_semantics, 0) = 1 THEN COALESCE(capacity_complete, FALSE)
		ELSE ` + quotaLegacyPublicCompleteSQL(legacyHardUsed) + `
	END`
}

// quotaSavingsEligibleSQL is the list-order counterpart of the savings
// formula's public-type gate (#1233 D8). Legacy rows predate
// capacity_complete, so their public completeness comes from D3 legacy
// semantics and their public type falls back to the final persisted type.
// Presence rows use the persisted capacity_complete gate. A final unknown
// verdict still has public tightening economics when the row is complete and
// carries public capacity freed; the known object-count-only exception is the
// case that produces that shape.
func quotaSavingsEligibleBranches(legacyHardUsed [][2]string, publicFreedColumns []string) (marker1, marker0 string) {
	marker1Freed := "GREATEST("
	for i, column := range publicFreedColumns {
		if i > 0 {
			marker1Freed += ", "
		}
		marker1Freed += column
	}
	// PostgreSQL GREATEST ignores NULLs. All-NULL therefore becomes NULL,
	// which is false in the enclosing CASE just like the old all-COALESCE-0
	// OR chain; any positive dimension still makes the row eligible.
	marker1Freed += ") > 0"
	marker1 = `(COALESCE(capacity_complete, FALSE)
		AND (recommendation_type = 'tighten'
			OR (recommendation_type = 'unknown' AND (` + marker1Freed + `))))`
	marker0 = `(recommendation_type = 'tighten' AND ` +
		quotaLegacyPublicCompleteSQL(legacyHardUsed) + `)`
	return marker1, marker0
}

func quotaSavingsEligibleSQL(legacyHardUsed [][2]string, publicFreedColumns []string) string {
	marker1, marker0 := quotaSavingsEligibleBranches(legacyHardUsed, publicFreedColumns)
	return `CASE
		WHEN COALESCE(used_semantics, 0) = 1 THEN ` + marker1 + `
		ELSE ` + marker0 + `
	END`
}

// quotaSavingsSortKeySQL keeps marker-0 legacy completeness out of the
// marker-1 hot path. The previous nested boolean CASE made every sorted row
// evaluate the full legacy expression before the outer CASE selected a
// branch. Only the selected branch is evaluated here.
func quotaSavingsSortKeySQL(legacyHardUsed [][2]string, publicFreedColumns []string) string {
	marker1, marker0 := quotaSavingsEligibleBranches(legacyHardUsed, publicFreedColumns)
	return `CASE
		WHEN COALESCE(used_semantics, 0) = 1 THEN
			CASE WHEN ` + marker1 + ` THEN COALESCE(estimated_savings_cents, 0) END
		WHEN ` + marker0 + ` THEN COALESCE(estimated_savings_cents, 0)
	END`
}

func quotaNamespaceSavingsSortKeySQL() string {
	legacyPublic := [][2]string{
		{"cpu_request_hard_millicores", "cpu_request_used_millicores"},
		{"cpu_limit_hard_millicores", "cpu_limit_used_millicores"},
		{"memory_request_hard_bytes", "memory_request_used_bytes"},
		{"memory_limit_hard_bytes", "memory_limit_used_bytes"},
		{"storage_request_hard_bytes", "storage_request_used_bytes"},
		{"pods_hard", "pods_used"},
	}
	publicFreed := []string{
		"cpu_freed_millicores", "memory_freed_bytes",
		"storage_freed_bytes", "pods_freed",
	}
	return quotaSavingsSortKeySQL(legacyPublic, publicFreed)
}

func quotaClusterSavingsSortKeySQL() string {
	legacyPublic := [][2]string{
		{"cpu_request_hard", "cpu_request_used"},
		{"memory_request_hard", "memory_request_used"},
		{"storage_request_hard", "storage_request_used"},
		{"pods_hard", "pods_used"},
	}
	publicFreed := []string{
		"savings_cpu_millicores_freed", "savings_memory_bytes_freed",
		"savings_storage_bytes_freed", "savings_pods_freed",
	}
	return quotaSavingsSortKeySQL(legacyPublic, publicFreed)
}

func quotaGroupedOperandKnownSQL(marker1Expr, usedColumn string) string {
	return `CASE
		WHEN COALESCE(used_semantics, 0) = 1 THEN ` + marker1Expr + `
		ELSE ` + quotaStoredUsedKnownSQL(usedColumn) + `
	END`
}

// quotaGroupedDimensionSelect builds the per-row complete/value pair for one
// capacity dimension. hard/rec/saved are aliases in the base CTE.
func quotaGroupedDimensionSelect(operandKnownAlias, hardAlias, recAlias, savedAlias string) string {
	return `CASE
			WHEN ` + hardAlias + ` <= 0 THEN TRUE
			WHEN public_complete THEN TRUE
			ELSE ` + operandKnownAlias + `
		END AS ` + operandKnownAlias + `_complete,
		CASE
			WHEN ` + hardAlias + ` <= 0 THEN 0
			WHEN public_complete THEN ` + savedAlias + `
			WHEN ` + operandKnownAlias + ` AND ` + recAlias + ` > 0 AND ` + recAlias + ` < ` + hardAlias + `
				THEN ` + hardAlias + ` - ` + recAlias + `
			ELSE 0
		END AS ` + operandKnownAlias + `_value`
}

func quotaNamespaceGroupedInnerQuery(groupCol, filterSQL string) string {
	legacyPublic := [][2]string{
		{"cpu_request_hard_millicores", "cpu_request_used_millicores"},
		{"cpu_limit_hard_millicores", "cpu_limit_used_millicores"},
		{"memory_request_hard_bytes", "memory_request_used_bytes"},
		{"memory_limit_hard_bytes", "memory_limit_used_bytes"},
		{"storage_request_hard_bytes", "storage_request_used_bytes"},
		{"pods_hard", "pods_used"},
	}
	return `
		WITH base AS (
			SELECT ` + groupCol + ` AS group_key,
				` + quotaGroupedPublicCompleteSQL(legacyPublic) + ` AS public_complete,
				` + quotaSavingsEligibleSQL(legacyPublic, []string{
		"cpu_freed_millicores", "memory_freed_bytes",
		"storage_freed_bytes", "pods_freed",
	}) + ` AS savings_eligible,
				` + quotaGroupedOperandKnownSQL("expl_container_cpu_sum_mc IS NOT NULL", "cpu_request_used_millicores") + ` AS cpu_operand_known,
				` + quotaGroupedOperandKnownSQL("expl_container_mem_sum_bytes IS NOT NULL", "memory_request_used_bytes") + ` AS memory_operand_known,
				` + quotaGroupedOperandKnownSQL(quotaStoredUsedKnownSQL("storage_request_used_bytes"), "storage_request_used_bytes") + ` AS storage_operand_known,
				` + quotaGroupedOperandKnownSQL(quotaStoredUsedKnownSQL("pods_used"), "pods_used") + ` AS pods_operand_known,
				COALESCE(cpu_request_hard_millicores, 0) AS cpu_hard,
				COALESCE(cpu_request_recommended_millicores, 0) AS cpu_rec,
				COALESCE(cpu_freed_millicores, 0) AS cpu_saved,
				COALESCE(memory_request_hard_bytes, 0) AS memory_hard,
				COALESCE(memory_request_recommended_bytes, 0) AS memory_rec,
				COALESCE(memory_freed_bytes, 0) AS memory_saved,
				COALESCE(storage_request_hard_bytes, 0) AS storage_hard,
				COALESCE(storage_request_recommended_bytes, 0) AS storage_rec,
				COALESCE(storage_freed_bytes, 0) AS storage_saved,
				COALESCE(pods_hard, 0) AS pods_hard,
				COALESCE(pods_recommended, 0) AS pods_rec,
				COALESCE(pods_freed, 0) AS pods_saved,
				COALESCE(estimated_savings_cents, 0) AS savings_cents,
				estimated_savings_cents IS NOT NULL AS savings_value_present,
				currency,
				last_observed_at
			FROM quota_recommendation_sets
			WHERE org_id = $1` + filterSQL + `
		), dims AS (
			SELECT group_key,
				` + quotaGroupedDimensionSelect("cpu_operand_known", "cpu_hard", "cpu_rec", "cpu_saved") + `,
				` + quotaGroupedDimensionSelect("memory_operand_known", "memory_hard", "memory_rec", "memory_saved") + `,
				` + quotaGroupedDimensionSelect("storage_operand_known", "storage_hard", "storage_rec", "storage_saved") + `,
				` + quotaGroupedDimensionSelect("pods_operand_known", "pods_hard", "pods_rec", "pods_saved") + `,
				public_complete,
				CASE WHEN savings_eligible THEN savings_cents ELSE 0 END AS eligible_savings_cents,
				CASE WHEN savings_eligible AND savings_value_present THEN TRUE ELSE FALSE END AS savings_priced,
				currency,
				last_observed_at
			FROM base
		)
		SELECT group_key,
			COUNT(*) AS row_count,
			CASE WHEN BOOL_AND(cpu_operand_known_complete) THEN SUM(cpu_operand_known_value)::bigint END AS cpu_freed,
			CASE WHEN BOOL_AND(memory_operand_known_complete) THEN SUM(memory_operand_known_value)::bigint END AS mem_freed,
			CASE WHEN BOOL_AND(storage_operand_known_complete) THEN SUM(storage_operand_known_value)::bigint END AS storage_freed,
			CASE WHEN BOOL_AND(pods_operand_known_complete) THEN SUM(pods_operand_known_value)::bigint END AS pods_freed,
			CASE WHEN BOOL_AND(public_complete) AND BOOL_OR(savings_priced)
				THEN SUM(eligible_savings_cents)::bigint END AS savings_cents,
			MAX(currency) AS currency,
			MAX(last_observed_at) AS last_observed_at
		FROM dims
		GROUP BY group_key`
}

func quotaClusterGroupedInnerQuery(filterSQL string) string {
	legacyPublic := [][2]string{
		{"cpu_request_hard", "cpu_request_used"},
		{"memory_request_hard", "memory_request_used"},
		{"storage_request_hard", "storage_request_used"},
		{"pods_hard", "pods_used"},
	}
	return `
			WITH base AS (
				SELECT cluster_uuid::text AS group_key,
				` + quotaGroupedPublicCompleteSQL(legacyPublic) + ` AS public_complete,
				` + quotaSavingsEligibleSQL(legacyPublic, []string{
		"savings_cpu_millicores_freed", "savings_memory_bytes_freed",
		"savings_storage_bytes_freed", "savings_pods_freed",
	}) + ` AS savings_eligible,
				` + quotaGroupedOperandKnownSQL("expl_base_cpu_mc IS NOT NULL", "cpu_request_used") + ` AS cpu_operand_known,
				` + quotaGroupedOperandKnownSQL("expl_ns_quota_mem_sum_bytes IS NOT NULL AND "+quotaStoredUsedKnownSQL("memory_request_used"), "memory_request_used") + ` AS memory_operand_known,
				` + quotaGroupedOperandKnownSQL(quotaStoredUsedKnownSQL("storage_request_used"), "storage_request_used") + ` AS storage_operand_known,
				` + quotaGroupedOperandKnownSQL(quotaStoredUsedKnownSQL("pods_used"), "pods_used") + ` AS pods_operand_known,
				COALESCE(cpu_request_hard, 0) AS cpu_hard,
				COALESCE(cpu_request_recommended, 0) AS cpu_rec,
				COALESCE(savings_cpu_millicores_freed, 0) AS cpu_saved,
				COALESCE(memory_request_hard, 0) AS memory_hard,
				COALESCE(memory_request_recommended, 0) AS memory_rec,
				COALESCE(savings_memory_bytes_freed, 0) AS memory_saved,
				COALESCE(storage_request_hard, 0) AS storage_hard,
				COALESCE(storage_request_recommended, 0) AS storage_rec,
				COALESCE(savings_storage_bytes_freed, 0) AS storage_saved,
				COALESCE(pods_hard, 0) AS pods_hard,
				COALESCE(pods_recommended, 0) AS pods_rec,
				COALESCE(savings_pods_freed, 0) AS pods_saved,
				COALESCE(estimated_savings_cents, 0) AS savings_cents,
				estimated_savings_cents IS NOT NULL AS savings_value_present
			FROM cluster_quota_recommendation_sets
			WHERE org_id = $1` + filterSQL + `
		), dims AS (
			SELECT group_key,
				` + quotaGroupedDimensionSelect("cpu_operand_known", "cpu_hard", "cpu_rec", "cpu_saved") + `,
				` + quotaGroupedDimensionSelect("memory_operand_known", "memory_hard", "memory_rec", "memory_saved") + `,
				` + quotaGroupedDimensionSelect("storage_operand_known", "storage_hard", "storage_rec", "storage_saved") + `,
				` + quotaGroupedDimensionSelect("pods_operand_known", "pods_hard", "pods_rec", "pods_saved") + `,
				public_complete,
				CASE WHEN savings_eligible THEN savings_cents ELSE 0 END AS eligible_savings_cents,
				CASE WHEN savings_eligible AND savings_value_present THEN TRUE ELSE FALSE END AS savings_priced
			FROM base
		)
		SELECT group_key,
			COUNT(*) AS row_count,
			CASE WHEN BOOL_AND(cpu_operand_known_complete) THEN SUM(cpu_operand_known_value)::bigint END AS cpu_freed,
			CASE WHEN BOOL_AND(memory_operand_known_complete) THEN SUM(memory_operand_known_value)::bigint END AS mem_freed,
			CASE WHEN BOOL_AND(storage_operand_known_complete) THEN SUM(storage_operand_known_value)::bigint END AS storage_freed,
			CASE WHEN BOOL_AND(pods_operand_known_complete) THEN SUM(pods_operand_known_value)::bigint END AS pods_freed,
			CASE WHEN BOOL_AND(public_complete) AND BOOL_OR(savings_priced)
				THEN SUM(eligible_savings_cents)::bigint END AS savings_cents
		FROM dims
		GROUP BY group_key`
}

func quotaCapacityFreedFromGroupedTotals(cpu, memory, storage, pods sql.NullInt64) *QuotaCapacityFreedResponse {
	anyPositive := false
	for _, v := range []sql.NullInt64{cpu, memory, storage, pods} {
		if v.Valid && v.Int64 > 0 {
			anyPositive = true
			break
		}
	}
	if !anyPositive {
		return nil
	}
	return &QuotaCapacityFreedResponse{
		CPUMillicores:       nullInt64Val(cpu),
		MemoryBytes:         nullInt64Val(memory),
		StorageRequestBytes: nullInt64Val(storage),
		PodsFreed:           nullInt64Val(pods),
		presenceSet:         true,
		cpuPresent:          cpu.Valid,
		memoryPresent:       memory.Valid,
		storagePresent:      storage.Valid,
		podsPresent:         pods.Valid,
	}
}

// MarshalJSON preserves the legacy shape for all non-grouped constructors. A
// grouped response opts into per-dimension presence so an incomplete SUM is
// omitted rather than serialized as a complete zero.
func (r QuotaCapacityFreedResponse) MarshalJSON() ([]byte, error) {
	if !r.presenceSet {
		type plain QuotaCapacityFreedResponse
		return json.Marshal(plain(r))
	}
	intPtr := func(v int64) *int64 { return &v }
	var cpu, memory, storage, pods *int64
	if r.cpuPresent {
		cpu = intPtr(r.CPUMillicores)
	}
	if r.memoryPresent {
		memory = intPtr(r.MemoryBytes)
	}
	if r.storagePresent {
		storage = intPtr(r.StorageRequestBytes)
	}
	if r.podsPresent {
		pods = intPtr(r.PodsFreed)
	}
	return json.Marshal(struct {
		CPU     *int64 `json:"cpu_millicores,omitempty"`
		Memory  *int64 `json:"memory_bytes,omitempty"`
		Storage *int64 `json:"storage_request_bytes,omitempty"`
		Pods    *int64 `json:"pods_freed,omitempty"`
	}{CPU: cpu, Memory: memory, Storage: storage, Pods: pods})
}

func (r *QuotaCapacityFreedResponse) cpuFreedPresent() bool {
	if r == nil {
		return false
	}
	return !r.presenceSet || r.cpuPresent
}

func (r *QuotaCapacityFreedResponse) memoryFreedPresent() bool {
	if r == nil {
		return false
	}
	return !r.presenceSet || r.memoryPresent
}

func (r *QuotaCapacityFreedResponse) storageFreedPresent() bool {
	if r == nil {
		return false
	}
	return !r.presenceSet || r.storagePresent
}

func (r *QuotaCapacityFreedResponse) podsFreedPresent() bool {
	if r == nil {
		return false
	}
	return !r.presenceSet || r.podsPresent
}
