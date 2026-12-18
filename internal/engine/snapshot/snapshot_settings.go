package snapshot

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	"github.com/redhatinsights/ros-ocp-backend/internal/costdata"
	"github.com/redhatinsights/ros-ocp-backend/internal/engine"
)

func init() {
	engine.RegisterSettingsResolver("snapshot", func(ctx context.Context, pool *pgxpool.Pool, orgID string) (any, error) {
		return ResolveSnapshotSettings(ctx, pool, orgID, nil)
	})
}

const StorageGBUsagePerMonthMetric = "storage_gb_usage_per_month"

// SnapshotSettingsDefaults are the compiled-in defaults.
var SnapshotSettingsDefaults = SnapshotSettings{
	OrphanAgeDays:       7,
	NeverRestoredDays:   30,
	StaleDays:           90,
	RedundantThreshold:  3,
	CostPerGiBMonth:     0.05,
	InventoryFreshHours: 6,
}

// snapshotCostUnset is stored in cost_per_gib_month_usd when the tenant has
// never set the rate. The column is NOT NULL (migrations/000049), so "never
// set" cannot be NULL; -1 sits outside the range the API accepts for the field
// ([0, 1000], snapshot_settings_validation.go), so it cannot be confused with a
// rate the tenant chose — including a deliberate $0.05/GiB-month, which is
// stored as 0.05 and still wins in ResolveCostPerGiBMonth (#1001).
const snapshotCostUnset = -1.0

// storedCostPerGiBMonth interprets the cost_per_gib_month_usd column: a
// negative value is snapshotCostUnset ("the tenant never set this"), anything
// else is a rate the tenant asked for.
func storedCostPerGiBMonth(columnValue float64) (float64, bool) {
	if columnValue < 0 {
		return 0, false
	}
	return columnValue, true
}

// SnapshotSettingsRow is the DB shape for the snapshot_settings table.
//
// A threshold the tenant never set is NULL ("unset") since #1093: the resolver
// coalesces NULL to the compiled default, so a default change still reaches an
// org that only ever sent a partial update. The pointer fields carry that
// distinction; CostPerGiBMonthUSD keeps its own sentinel (#1001).
type SnapshotSettingsRow struct {
	OrphanAgeDays       *int    `json:"orphan_age_days"`
	NeverRestoredDays   *int    `json:"never_restored_days"`
	StaleDays           *int    `json:"stale_days"`
	RedundantThreshold  *int    `json:"redundant_threshold"`
	CostPerGiBMonthUSD  float64 `json:"cost_per_gib_month_usd"`
	InventoryFreshHours *int    `json:"inventory_fresh_hours"`
}

// CostRateSource names where the effective snapshot cost rate comes from.
type CostRateSource string

const (
	// CostRateSourceTenant — the org set cost_per_gib_month_usd via the Settings API.
	CostRateSourceTenant CostRateSource = "tenant"
	// CostRateSourceEnv — ROS_SNAPSHOT_COST_PER_GIB_MONTH locks the rate for every org.
	CostRateSourceEnv CostRateSource = "env"
	// CostRateSourceCostModel — the ingestion path read storage_gb_usage_per_month
	// from the cluster's cost model. It is per cluster, so the org-level Settings
	// API never reports it: an org with two clusters can have two such rates.
	CostRateSourceCostModel CostRateSource = "cost_model"
	// CostRateSourceUnset — neither the tenant nor the environment set a rate; the
	// rate in effect is resolved per cluster at recommendation time.
	CostRateSourceUnset CostRateSource = "unset"
)

// SnapshotSettingsResponse is the API GET response.
//
// CostPerGiBMonthUSD is null unless a tenant or env value is actually in force
// (#1092): the cost-model fallback is per cluster, and this endpoint has no
// cluster context, so reporting the compiled $0.05 here would name a rate no
// snapshot is priced at.
type SnapshotSettingsResponse struct {
	OrphanAgeDays            int            `json:"orphan_age_days"`
	NeverRestoredDays        int            `json:"never_restored_days"`
	StaleDays                int            `json:"stale_days"`
	RedundantThreshold       int            `json:"redundant_threshold"`
	CostPerGiBMonthUSD       *float64       `json:"cost_per_gib_month_usd"`
	CostPerGiBMonthUSDSource CostRateSource `json:"cost_per_gib_month_usd_source"`
	InventoryFreshHours      int            `json:"inventory_fresh_hours"`
	LockedFields             []string       `json:"locked_fields"`
	SettingsLocked           bool           `json:"settings_locked,omitempty"`
}

// SnapshotSettingsUpdate is the API PUT request body.
type SnapshotSettingsUpdate struct {
	OrphanAgeDays       *int     `json:"orphan_age_days"`
	NeverRestoredDays   *int     `json:"never_restored_days"`
	StaleDays           *int     `json:"stale_days"`
	RedundantThreshold  *int     `json:"redundant_threshold"`
	CostPerGiBMonthUSD  *float64 `json:"cost_per_gib_month_usd"`
	InventoryFreshHours *int     `json:"inventory_fresh_hours"`
}

// envLockMap maps env variable names to JSON field names.
var envLockMap = map[string]string{
	"ROS_SNAPSHOT_ORPHAN_AGE_DAYS":       "orphan_age_days",
	"ROS_SNAPSHOT_NEVER_RESTORED_DAYS":   "never_restored_days",
	"ROS_SNAPSHOT_STALE_DAYS":            "stale_days",
	"ROS_SNAPSHOT_REDUNDANT_THRESHOLD":   "redundant_threshold",
	"ROS_SNAPSHOT_COST_PER_GIB_MONTH":    "cost_per_gib_month_usd",
	"ROS_SNAPSHOT_INVENTORY_FRESH_HOURS": "inventory_fresh_hours",
}

// GetLockedFields returns the fields the environment pins for this org.
//
// hasStoredCostRate says whether the org holds a cost rate of its own. It
// matters for exactly one field: ResolveCostPerGiBMonthWithSource puts a stored
// rate ahead of the env var, so with a stored rate the environment's value is
// not the one in force and reporting the field as locked described a lock that
// did not exist — while PUT's own lock check made the tenant unable to change
// the value it did have (#1173, V21-LEG1-S10-06). Every other field resolves
// env-first, so its lock is unconditional.
func GetLockedFields(hasStoredCostRate bool) []string {
	locked := make([]string, 0)
	for envKey, fieldName := range envLockMap {
		if fieldName == "cost_per_gib_month_usd" && hasStoredCostRate {
			continue
		}
		if config.EnvPinned(envKey) {
			locked = append(locked, fieldName)
		}
	}
	return locked
}

// IsFieldLocked returns true if the given JSON field name is pinned by an env
// var for this org. See GetLockedFields for hasStoredCostRate.
func IsFieldLocked(field string, hasStoredCostRate bool) bool {
	if field == "cost_per_gib_month_usd" && hasStoredCostRate {
		return false
	}
	for envKey, fieldName := range envLockMap {
		if fieldName != field {
			continue
		}
		if config.EnvPinned(envKey) {
			return true
		}
	}
	return false
}

// HasStoredCostRate reports whether the org holds a cost rate of its own, i.e.
// whether ResolveCostPerGiBMonthWithSource would return the tenant value ahead
// of the environment's.
func HasStoredCostRate(ctx context.Context, pool *pgxpool.Pool, orgID string) (bool, error) {
	if pool == nil {
		return false, nil
	}
	var columnValue *float64
	err := pool.QueryRow(ctx, `
		SELECT cost_per_gib_month_usd FROM snapshot_settings WHERE org_id = $1`, orgID,
	).Scan(&columnValue)
	if err == pgx.ErrNoRows || (err == nil && columnValue == nil) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("querying snapshot cost rate: %w", err)
	}
	_, set := storedCostPerGiBMonth(*columnValue)
	return set, nil
}

// ResolveSnapshotSettings resolves snapshot classification settings.
//
// Threshold fields (orphan/stale/etc.) use: env variable (locked) → DB → compiled default.
//
// CostPerGiBMonth uses a separate priority when costData is provided (ingestion path):
//  1. Per-org DB setting the tenant explicitly configured via the Settings API
//  2. ROS_SNAPSHOT_COST_PER_GIB_MONTH env var (admin override)
//  3. storage_gb_usage_per_month from effective-rates (infra + supplementary sum)
//  4. Compiled default ($0.05/GiB/month)
//
// When costData is nil (Settings API GET/PUT), step 3 is skipped.
//
// A stored row only supplies the rate at step 1 when the tenant actually set it;
// a row created by a partial update holds snapshotCostUnset, so the chain keeps
// falling through (#1001).
func ResolveSnapshotSettings(
	ctx context.Context,
	pool *pgxpool.Pool,
	orgID string,
	costData *costdata.ClusterCostData,
) (SnapshotSettings, error) {
	resolved, err := resolveSnapshotSettings(ctx, pool, orgID, costData)
	return resolved.SnapshotSettings, err
}

// resolvedSnapshotSettings carries the resolved rate's provenance alongside the
// settings, so the Settings API can say whether the rate is one somebody chose
// (#1092), and whether the org still holds a rate of its own — which decides
// whether the environment's rate is the one in force (#1173).
type resolvedSnapshotSettings struct {
	SnapshotSettings
	costRateSource    CostRateSource
	hasStoredCostRate bool
}

func resolveSnapshotSettings(
	ctx context.Context,
	pool *pgxpool.Pool,
	orgID string,
	costData *costdata.ClusterCostData,
) (resolvedSnapshotSettings, error) {
	cfg := config.GetConfig()

	// Start with compiled-in defaults
	result := SnapshotSettingsDefaults

	// Override with DB values if a row exists (skipped when platform settings lock is active).
	var dbRow SnapshotSettingsRow
	dbHasRow := false
	if !engine.IsSettingsLocked("snapshot") {
		err := pool.QueryRow(ctx, `
			SELECT orphan_age_days, never_restored_days, stale_days,
				redundant_threshold, cost_per_gib_month_usd, inventory_fresh_hours
			FROM snapshot_settings WHERE org_id = $1`, orgID,
		).Scan(&dbRow.OrphanAgeDays, &dbRow.NeverRestoredDays, &dbRow.StaleDays,
			&dbRow.RedundantThreshold, &dbRow.CostPerGiBMonthUSD, &dbRow.InventoryFreshHours)

		if err == nil {
			dbHasRow = true
			applyStoredSnapshotThresholds(&result, dbRow)
		} else if err != pgx.ErrNoRows {
			// A driver failure is not "no row": reporting defaults here would
			// show values the tenant cannot save and the API would 200.
			return resolvedSnapshotSettings{}, fmt.Errorf("querying snapshot settings: %w", err)
		}
	}

	var storedCostValue float64
	storedCostSet := false
	if dbHasRow {
		storedCostValue, storedCostSet = storedCostPerGiBMonth(dbRow.CostPerGiBMonthUSD)
	}
	rate, costRateSource := ResolveCostPerGiBMonthWithSource(cfg, storedCostSet, storedCostValue, costData)
	result.CostPerGiBMonth = rate

	// Override with env variables (highest priority — locked)
	if cfg.SnapshotOrphanAgeDays != 0 {
		if config.EnvPinned("ROS_SNAPSHOT_ORPHAN_AGE_DAYS") {
			result.OrphanAgeDays = cfg.SnapshotOrphanAgeDays
		}
	}
	if cfg.SnapshotNeverRestoredDays != 0 {
		if config.EnvPinned("ROS_SNAPSHOT_NEVER_RESTORED_DAYS") {
			result.NeverRestoredDays = cfg.SnapshotNeverRestoredDays
		}
	}
	if cfg.SnapshotStaleDays != 0 {
		if config.EnvPinned("ROS_SNAPSHOT_STALE_DAYS") {
			result.StaleDays = cfg.SnapshotStaleDays
		}
	}
	if cfg.SnapshotRedundantThreshold != 0 {
		if config.EnvPinned("ROS_SNAPSHOT_REDUNDANT_THRESHOLD") {
			result.RedundantThreshold = cfg.SnapshotRedundantThreshold
		}
	}
	if cfg.SnapshotInventoryFreshHours > 0 {
		if config.EnvPinned("ROS_SNAPSHOT_INVENTORY_FRESH_HOURS") {
			result.InventoryFreshHours = cfg.SnapshotInventoryFreshHours
		}
	}

	return resolvedSnapshotSettings{
		SnapshotSettings:  result,
		costRateSource:    costRateSource,
		hasStoredCostRate: storedCostSet,
	}, nil
}

// applyStoredSnapshotThresholds overlays the thresholds the tenant actually set.
// A NULL column means "never set", so the compiled default seeded by the caller
// stays in place and a later default change still reaches the org (#1093).
func applyStoredSnapshotThresholds(dest *SnapshotSettings, row SnapshotSettingsRow) {
	if row.OrphanAgeDays != nil {
		dest.OrphanAgeDays = *row.OrphanAgeDays
	}
	if row.NeverRestoredDays != nil {
		dest.NeverRestoredDays = *row.NeverRestoredDays
	}
	if row.StaleDays != nil {
		dest.StaleDays = *row.StaleDays
	}
	if row.RedundantThreshold != nil {
		dest.RedundantThreshold = *row.RedundantThreshold
	}
	if row.InventoryFreshHours != nil {
		dest.InventoryFreshHours = *row.InventoryFreshHours
	}
}

// ResolveCostPerGiBMonth resolves the snapshot cost rate for ingestion/classification.
// See ResolveSnapshotSettings for the priority chain.
//
// hasStoredValue is true only when the tenant explicitly set the rate: a stored
// $0.05 is a tenant choice and wins, while snapshotCostUnset falls through.
func ResolveCostPerGiBMonth(
	cfg *config.Config,
	hasStoredValue bool,
	storedValue float64,
	costData *costdata.ClusterCostData,
) float64 {
	rate, _ := ResolveCostPerGiBMonthWithSource(cfg, hasStoredValue, storedValue, costData)
	return rate
}

// ResolveCostPerGiBMonthWithSource is the single resolution step: it returns the
// rate and where it came from, in the live priority order (tenant, then env,
// then cost model, then compiled default). Keeping value and provenance in one
// function is what stops the API and the pricing path from disagreeing about
// the order (#1092).
func ResolveCostPerGiBMonthWithSource(
	cfg *config.Config,
	hasStoredValue bool,
	storedValue float64,
	costData *costdata.ClusterCostData,
) (float64, CostRateSource) {
	if hasStoredValue {
		return storedValue, CostRateSourceTenant
	}
	if config.EnvPinned("ROS_SNAPSHOT_COST_PER_GIB_MONTH") {
		return cfg.SnapshotCostPerGiBMonth, CostRateSourceEnv
	}
	if rate, ok := StorageGBUsageRateFromCostData(costData); ok {
		return rate, CostRateSourceCostModel
	}
	return SnapshotSettingsDefaults.CostPerGiBMonth, CostRateSourceUnset
}

// StorageGBUsageRateFromCostData returns the sum of infrastructure and supplementary
// rates for storage_gb_usage_per_month from Koku effective-rates configured_rates,
// in USD per GiB-month. Koku emits micro-cents (#461); settings and API responses
// are dollars, so the conversion happens here at the boundary.
func StorageGBUsageRateFromCostData(costData *costdata.ClusterCostData) (float64, bool) {
	if costData == nil || costData.ConfiguredRates == nil {
		return 0, false
	}
	pair, ok := costData.ConfiguredRates[StorageGBUsagePerMonthMetric]
	if !ok {
		return 0, false
	}
	sum := pair.Infrastructure + pair.Supplementary
	if sum <= 0 {
		return 0, false
	}
	return float64(sum) / float64(engine.MicroCentsPerDollar), true
}

// GetSnapshotSettingsForAPI resolves settings and adds locked_fields for the GET
// response.
//
// The cost rate is reported only when a tenant or env value is in force. This
// endpoint has no cluster context, and the cost-model rate comes from each
// cluster's own cost model, so there is no single org-level number to report
// (#1092): the response says unset and leaves the value null instead of naming
// the compiled $0.05, which would invite a tenant to save it as an explicit
// rate and pin pricing (#1001).
func GetSnapshotSettingsForAPI(ctx context.Context, pool *pgxpool.Pool, orgID string) (SnapshotSettingsResponse, error) {
	resolved, err := resolveSnapshotSettings(ctx, pool, orgID, nil)
	if err != nil {
		return SnapshotSettingsResponse{}, err
	}

	var costRate *float64
	switch resolved.costRateSource {
	case CostRateSourceTenant, CostRateSourceEnv:
		rate := resolved.CostPerGiBMonth
		costRate = &rate
	}

	return SnapshotSettingsResponse{
		OrphanAgeDays:            resolved.OrphanAgeDays,
		NeverRestoredDays:        resolved.NeverRestoredDays,
		StaleDays:                resolved.StaleDays,
		RedundantThreshold:       resolved.RedundantThreshold,
		CostPerGiBMonthUSD:       costRate,
		CostPerGiBMonthUSDSource: resolved.costRateSource,
		InventoryFreshHours:      resolved.InventoryFreshHours,
		LockedFields:             engine.LockedFieldsForAPI("snapshot", GetLockedFields(resolved.hasStoredCostRate)),
		SettingsLocked:           engine.IsSettingsLocked("snapshot"),
	}, nil
}

// ClearSnapshotCostRate removes only the org's cost-per-GiB override, leaving
// the age thresholds alone.
//
// PUT cannot express this: a field absent from the body means "keep", an
// explicit null binds to the same nil pointer, and the stored unset sentinel is
// rejected by range validation. Koku's settings API removes a single override
// with a narrow endpoint of its own (settings/tags/disable/,
// settings/tags/mappings/child/remove/), and this repo already does the same for
// business-hours cluster overrides, so the rate gets a narrow DELETE rather than
// a second write path through PUT (#1092).
//
// An org with no settings row is already unset, so the no-row case is a no-op
// rather than an error: the caller's contract is "after this call the rate is
// unset", and it already is.
func ClearSnapshotCostRate(ctx context.Context, pool *pgxpool.Pool, orgID string) error {
	if _, err := pool.Exec(ctx, `
		UPDATE snapshot_settings
		SET cost_per_gib_month_usd = $2, updated_at = NOW()
		WHERE org_id = $1`, orgID, snapshotCostUnset); err != nil {
		return fmt.Errorf("clearing snapshot cost rate: %w", err)
	}
	return nil
}

// DeleteSnapshotSettings removes tenant snapshot settings overrides.
func DeleteSnapshotSettings(ctx context.Context, pool *pgxpool.Pool, orgID string) error {
	_, err := pool.Exec(ctx, `DELETE FROM snapshot_settings WHERE org_id = $1`, orgID)
	if err != nil {
		return fmt.Errorf("delete snapshot settings: %w", err)
	}
	return nil
}

// UpdateSnapshotSettings applies a partial update to the org's settings.
// Returns an error if any requested field is locked by an env variable.
//
// Only the fields present in the request are written: a field the tenant did not
// send keeps its stored value, and a rate the tenant never sent is stored as
// snapshotCostUnset instead of the compiled default, so the resolver still falls
// through to the env override or the cost-model rate (#1001).
func UpdateSnapshotSettings(ctx context.Context, pool *pgxpool.Pool, orgID string, update SnapshotSettingsUpdate) error {
	if err := ValidateSnapshotSettingsUpdate(update); err != nil {
		return err
	}

	// Check for locked fields. The cost-rate lock depends on what the org
	// currently holds, because a stored rate resolves ahead of the env var
	// (#1173): with one, the environment is not in force and must not block the
	// write. Read it only when the update names the field, so the common PUT
	// still costs one statement.
	hasStoredCostRate := false
	if update.CostPerGiBMonthUSD != nil {
		var err error
		hasStoredCostRate, err = HasStoredCostRate(ctx, pool, orgID)
		if err != nil {
			return err
		}
	}
	lockedAttempts := lockedFieldsInUpdate(update, hasStoredCostRate)
	if len(lockedAttempts) > 0 {
		return fmt.Errorf("%w: %v", engine.ErrFieldsLocked, lockedAttempts)
	}

	sql, args := buildSnapshotSettingsUpsert(orgID, update)
	if _, err := pool.Exec(ctx, sql, args...); err != nil {
		return fmt.Errorf("upserting snapshot settings: %w", err)
	}
	return nil
}

// snapshotSettingsInsertClause writes a full row for an org that has none yet;
// buildSnapshotSettingsUpsert appends the DO UPDATE SET body. A column left out
// of the request is written as NULL ("never set"), not the compiled default:
// the resolver is the only place a default is chosen, so a default change still
// reaches an org that only ever sent a partial update (#1093).
const snapshotSettingsInsertClause = `INSERT INTO snapshot_settings (
			org_id, orphan_age_days, never_restored_days, stale_days,
			redundant_threshold, cost_per_gib_month_usd, inventory_fresh_hours, updated_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7, NOW())
		ON CONFLICT (org_id)
		DO UPDATE SET `

// buildSnapshotSettingsUpsert returns the partial upsert statement and its
// arguments. The SET clause names only the columns present in the request, so a
// partial PUT cannot overwrite (and thereby freeze) a field the tenant never
// set. The VALUES clause carries insertRow(): a new row gets NULL for absent
// thresholds and snapshotCostUnset for an absent rate.
func buildSnapshotSettingsUpsert(orgID string, update SnapshotSettingsUpdate) (string, []any) {
	row := update.insertRow()

	sets := make([]string, 0, 7)
	add := func(present bool, column string) {
		if present {
			sets = append(sets, column+" = EXCLUDED."+column)
		}
	}
	add(update.OrphanAgeDays != nil, "orphan_age_days")
	add(update.NeverRestoredDays != nil, "never_restored_days")
	add(update.StaleDays != nil, "stale_days")
	add(update.RedundantThreshold != nil, "redundant_threshold")
	add(update.CostPerGiBMonthUSD != nil, "cost_per_gib_month_usd")
	add(update.InventoryFreshHours != nil, "inventory_fresh_hours")
	sets = append(sets, "updated_at = NOW()")

	return snapshotSettingsInsertClause + strings.Join(sets, ", "),
		[]any{
			orgID, row.OrphanAgeDays, row.NeverRestoredDays, row.StaleDays,
			row.RedundantThreshold, row.CostPerGiBMonthUSD, row.InventoryFreshHours,
		}
}

// insertRow materializes the row written when the org has no settings row yet:
// absent thresholds stay NULL ("never set") so the resolver keeps choosing the
// compiled default — freezing it into the row at write time is what made a
// later default change skip these orgs (#1093). An absent cost rate is stored
// as snapshotCostUnset rather than the compiled default, which is what pinned
// $0.05 over tenant cost models (#1001).
func (update SnapshotSettingsUpdate) insertRow() SnapshotSettingsRow {
	row := SnapshotSettingsRow{
		CostPerGiBMonthUSD: snapshotCostUnset,
	}
	row.OrphanAgeDays = update.OrphanAgeDays
	row.NeverRestoredDays = update.NeverRestoredDays
	row.StaleDays = update.StaleDays
	row.RedundantThreshold = update.RedundantThreshold
	row.InventoryFreshHours = update.InventoryFreshHours
	if update.CostPerGiBMonthUSD != nil {
		row.CostPerGiBMonthUSD = *update.CostPerGiBMonthUSD
	}
	return row
}

func lockedFieldsInUpdate(update SnapshotSettingsUpdate, hasStoredCostRate bool) []string {
	var locked []string
	if update.OrphanAgeDays != nil && IsFieldLocked("orphan_age_days", hasStoredCostRate) {
		locked = append(locked, "orphan_age_days")
	}
	if update.NeverRestoredDays != nil && IsFieldLocked("never_restored_days", hasStoredCostRate) {
		locked = append(locked, "never_restored_days")
	}
	if update.StaleDays != nil && IsFieldLocked("stale_days", hasStoredCostRate) {
		locked = append(locked, "stale_days")
	}
	if update.RedundantThreshold != nil && IsFieldLocked("redundant_threshold", hasStoredCostRate) {
		locked = append(locked, "redundant_threshold")
	}
	if update.CostPerGiBMonthUSD != nil && IsFieldLocked("cost_per_gib_month_usd", hasStoredCostRate) {
		locked = append(locked, "cost_per_gib_month_usd")
	}
	if update.InventoryFreshHours != nil && IsFieldLocked("inventory_fresh_hours", hasStoredCostRate) {
		locked = append(locked, "inventory_fresh_hours")
	}
	return locked
}
