package engine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/redhatinsights/ros-ocp-backend/internal/costdata"
	enginequota "github.com/redhatinsights/ros-ocp-backend/internal/engine/quota"
	"github.com/redhatinsights/ros-ocp-backend/internal/metrics"
	"github.com/redhatinsights/ros-ocp-backend/librobne/pgfence"
	"github.com/redhatinsights/ros-ocp-backend/librobne/pgrec"
	libquota "github.com/redhatinsights/ros-ocp-backend/librobne/quota"
)

const (
	ReconcileTargetStatusNotAttempted = "not_attempted"
	ReconcileTargetStatusPreviewed    = "previewed"
	ReconcileTargetStatusCommitted    = "committed"
	ReconcileTargetStatusFailed       = "failed"
)

var (
	// quotaReconcileReadHook is a test-only observation point inside the
	// per-target snapshot. Production never registers it.
	quotaReconcileReadHookMu sync.RWMutex
	quotaReconcileReadHook   func(context.Context, string)
)

// SetQuotaReconcileReadHookForTest installs a callback invoked at named points
// inside the reconciliation read stage. It returns an idempotent restore
// function. Tests use it to commit a concurrent change after the transaction's
// REPEATABLE READ snapshot is established.
func SetQuotaReconcileReadHookForTest(fn func(context.Context, string)) func() {
	quotaReconcileReadHookMu.Lock()
	previous := quotaReconcileReadHook
	quotaReconcileReadHook = fn
	quotaReconcileReadHookMu.Unlock()

	var once sync.Once
	return func() {
		once.Do(func() {
			quotaReconcileReadHookMu.Lock()
			quotaReconcileReadHook = previous
			quotaReconcileReadHookMu.Unlock()
		})
	}
}

func quotaReconcileReadHookPoint(ctx context.Context, point string) {
	quotaReconcileReadHookMu.RLock()
	fn := quotaReconcileReadHook
	quotaReconcileReadHookMu.RUnlock()
	if fn != nil {
		fn(ctx, point)
	}
}

var (
	// ErrReconcileInvalidOptions marks an invalid selector or apply request.
	ErrReconcileInvalidOptions = errors.New("invalid quota reconciliation options")
	// ErrReconcileReviewedPlan marks a reviewed plan that does not match the
	// recomputed target manifest or intended semantic output.
	ErrReconcileReviewedPlan = errors.New("quota reconciliation reviewed plan mismatch")
	// ErrReconcileResidual marks a post-write marker/provenance invariant
	// failure. The target transaction is rolled back.
	ErrReconcileResidual = errors.New("quota reconciliation residual invariant failed")
)

// ReconcileOptions is the T7 core contract. T10 owns file/flag parsing.
type ReconcileOptions struct {
	OrgID       string                 `json:"org_id,omitempty"`
	ClusterUUID string                 `json:"cluster_uuid,omitempty"`
	AsOf        time.Time              `json:"as_of,omitempty"`
	Apply       bool                   `json:"apply"`
	Reviewed    *ReviewedReconcilePlan `json:"reviewed,omitempty"`
	// TargetTimeout bounds each CLI target independently of chunk size.
	TargetTimeout time.Duration `json:"-"`
	// OnTarget reports each attempted target after its transaction ends.
	OnTarget func(ReconcileTargetReport) `json:"-"`
}

// ReconcileSelection records the exact target filter used for a run.
type ReconcileSelection struct {
	OrgID       string `json:"org_id,omitempty"`
	ClusterUUID string `json:"cluster_uuid,omitempty"`
}

// ReconcileTargetReport is the JSON-ready outcome for one tenant/cluster.
type ReconcileTargetReport struct {
	OrgID        string    `json:"org_id"`
	ClusterUUID  string    `json:"cluster_uuid"`
	AsOf         time.Time `json:"as_of"`
	Status       string    `json:"status"`
	ResultSHA256 string    `json:"result_sha256,omitempty"`

	NamespaceRows           int `json:"namespace_rows"`
	ClusterRows             int `json:"cluster_rows"`
	NamespaceChangedRows    int `json:"namespace_changed_rows"`
	ClusterChangedRows      int `json:"cluster_changed_rows"`
	NamespaceUnknownWritten int `json:"namespace_unknown_written"`
	ClusterUnknownWritten   int `json:"cluster_unknown_written"`

	NamespaceMarker0Residual *int `json:"namespace_marker0_residual"`
	ClusterMarker0Residual   *int `json:"cluster_marker0_residual"`

	Reviewed     *ReviewedReconcileTarget `json:"reviewed,omitempty"`
	FailureClass string                   `json:"failure_class,omitempty"`
	Error        string                   `json:"error,omitempty"`
}

// ReconcileReport contains one entry per selected target. Results is aligned
// with Targets so a partially completed apply can be resumed and audited.
type ReconcileReport struct {
	AsOf      time.Time                         `json:"as_of"`
	Selection ReconcileSelection                `json:"selection"`
	Targets   []ReconcileTargetReport           `json:"targets"`
	Results   []pgrec.ReconciledQuotaUsedResult `json:"results"`
}

// ReviewedReconcilePlan is the immutable dry-run intent T10 serializes and
// passes back for apply.
type ReviewedReconcilePlan struct {
	AsOf    time.Time                 `json:"as_of"`
	Targets []ReviewedReconcileTarget `json:"targets"`
}

// ReviewedReconcileTarget pins target identity, output population counts, and
// the versioned intended-semantic-output hash. Changed-row counts are excluded.
type ReviewedReconcileTarget struct {
	OrgID         string `json:"org_id"`
	ClusterUUID   string `json:"cluster_uuid"`
	NamespaceRows int    `json:"namespace_rows"`
	ClusterRows   int    `json:"cluster_rows"`
	ResultSHA256  string `json:"result_sha256"`
}

type canonicalReconcileTargetV1 struct {
	Version          string                     `json:"version"`
	AsOf             time.Time                  `json:"as_of"`
	OrgID            string                     `json:"org_id"`
	ClusterUUID      string                     `json:"cluster_uuid"`
	NamespaceConfig  libquota.QuotaRecConfig    `json:"namespace_config"`
	ClusterConfig    libquota.QuotaRecConfig    `json:"cluster_config"`
	CostOutcome      costdata.CostDataOutcome   `json:"cost_outcome"`
	Rates            libquota.QuotaSavingsRates `json:"rates"`
	BaseResultSHA256 string                     `json:"base_result_sha256"`
	NamespaceRows    int                        `json:"namespace_rows"`
	ClusterRows      int                        `json:"cluster_rows"`
}

const reconcileTargetHashVersion = "v1"

// ReconcileQuotaUsedPresence rebuilds current namespace and cluster quota
// recommendation sets from one REPEATABLE READ snapshot per target. It never
// writes digests or recommendation history and never silently retries.
func ReconcileQuotaUsedPresence(
	ctx context.Context,
	pool *pgxpool.Pool,
	opts ReconcileOptions,
) (ReconcileReport, error) {
	selection := ReconcileSelection{
		OrgID:       strings.TrimSpace(opts.OrgID),
		ClusterUUID: strings.TrimSpace(opts.ClusterUUID),
	}
	if selection.ClusterUUID != "" {
		if _, err := uuid.Parse(selection.ClusterUUID); err != nil {
			return ReconcileReport{}, fmt.Errorf("%w: cluster UUID %q: %v", ErrReconcileInvalidOptions, selection.ClusterUUID, err)
		}
	}
	if pool == nil {
		return ReconcileReport{}, fmt.Errorf("%w: nil database pool", ErrReconcileInvalidOptions)
	}

	asOf := opts.AsOf.UTC().Round(0)
	if asOf.IsZero() {
		if opts.Apply {
			return ReconcileReport{}, fmt.Errorf("%w: apply requires as_of", ErrReconcileInvalidOptions)
		}
		asOf = time.Now().UTC().Round(0)
	}

	discoveryCtx, cancel := quotaReconcileDeadline(ctx, opts.TargetTimeout)
	targets, err := ListQuotaUsedReconciliationTargets(discoveryCtx, pool, selection.OrgID, selection.ClusterUUID)
	cancel()
	if err != nil {
		return ReconcileReport{AsOf: asOf, Selection: selection}, err
	}
	report := newReconcileReport(asOf, selection, targets, !opts.Apply)

	if opts.Apply {
		if opts.Reviewed == nil {
			return report, fmt.Errorf("%w: apply requires a reviewed plan", ErrReconcileInvalidOptions)
		}
		if opts.Reviewed.AsOf.IsZero() {
			return report, fmt.Errorf("%w: reviewed plan has no as_of", ErrReconcileReviewedPlan)
		}
		reviewedAsOf := opts.Reviewed.AsOf.UTC().Round(0)
		if !reviewedAsOf.Equal(asOf) {
			return report, fmt.Errorf("%w: reviewed as_of %s does not match apply as_of %s",
				ErrReconcileReviewedPlan, reviewedAsOf.Format(time.RFC3339Nano), asOf.Format(time.RFC3339Nano))
		}
		if err := validateReviewedTargetManifest(opts.Reviewed.Targets, targets); err != nil {
			return report, err
		}
		for i := range report.Targets {
			report.Targets[i].Reviewed = &opts.Reviewed.Targets[i]
		}
	}

	for i, target := range targets {
		reviewed := report.Targets[i].Reviewed
		targetCtx, cancel := quotaReconcileDeadline(ctx, opts.TargetTimeout)
		targetReport, result, err := reconcileQuotaUsedTarget(targetCtx, pool, target, asOf, opts.Apply, reviewed)
		cancel()
		targetReport.Reviewed = reviewed
		report.Targets[i] = targetReport
		report.Results[i] = result
		if err != nil {
			metrics.ObserveQuotaFenceRejection(metrics.QuotaWriterReconcile, err)
			report.Targets[i].Status = ReconcileTargetStatusFailed
			if report.Targets[i].FailureClass == "" {
				report.Targets[i].FailureClass = reconcileFailureClass(err)
			}
			report.Targets[i].Error = err.Error()
		}
		if opts.OnTarget != nil {
			opts.OnTarget(report.Targets[i])
		}
		if err != nil {
			return report, err
		}
	}
	return report, nil
}

func quotaReconcileDeadline(ctx context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	if timeout > 0 {
		return context.WithTimeout(ctx, timeout)
	}
	return ctx, func() {}
}

func newReconcileReport(
	asOf time.Time,
	selection ReconcileSelection,
	targets []QuotaUsedReconciliationTarget,
	dryRun bool,
) ReconcileReport {
	report := ReconcileReport{
		AsOf:      asOf,
		Selection: selection,
		Targets:   make([]ReconcileTargetReport, len(targets)),
		Results:   make([]pgrec.ReconciledQuotaUsedResult, len(targets)),
	}
	for i, target := range targets {
		report.Targets[i] = ReconcileTargetReport{
			OrgID:       target.OrgID,
			ClusterUUID: target.ClusterUUID,
			AsOf:        asOf,
			Status:      ReconcileTargetStatusNotAttempted,
		}
		report.Results[i].DryRun = dryRun
	}
	return report
}

func validateReviewedTargetManifest(
	reviewed []ReviewedReconcileTarget,
	targets []QuotaUsedReconciliationTarget,
) error {
	if len(reviewed) != len(targets) {
		return fmt.Errorf("%w: reviewed target count %d does not match selected target count %d",
			ErrReconcileReviewedPlan, len(reviewed), len(targets))
	}
	for i, target := range targets {
		got := reviewed[i]
		if got.OrgID != target.OrgID || got.ClusterUUID != target.ClusterUUID {
			return fmt.Errorf("%w: reviewed target %d is %s/%s, selected target is %s/%s",
				ErrReconcileReviewedPlan, i, got.OrgID, got.ClusterUUID, target.OrgID, target.ClusterUUID)
		}
		if got.ResultSHA256 == "" {
			return fmt.Errorf("%w: reviewed target %s/%s has no result hash",
				ErrReconcileReviewedPlan, got.OrgID, got.ClusterUUID)
		}
	}
	return nil
}

func reconcileFailureClass(err error) string {
	switch {
	case errors.Is(err, ErrReconcileReviewedPlan):
		return "reviewed_plan"
	case errors.Is(err, ErrReconcileResidual):
		return "residual_invariant"
	case errors.Is(err, pgrec.ErrQuotaCurrentConflict):
		return "write_conflict"
	case errors.Is(err, pgfence.ErrFenceInactive):
		return "writer_fence_inactive"
	case errors.Is(err, costdata.ErrEffectiveRatesNotFound):
		return string(costdata.CostOutcomeNotFound)
	default:
		outcome := costdata.CostDataOutcomeOf(err)
		if outcome != "" {
			return string(outcome)
		}
		return "error"
	}
}

func reconcileQuotaUsedTarget(
	ctx context.Context,
	pool *pgxpool.Pool,
	target QuotaUsedReconciliationTarget,
	asOf time.Time,
	apply bool,
	reviewed *ReviewedReconcileTarget,
) (ReconcileTargetReport, pgrec.ReconciledQuotaUsedResult, error) {
	report := ReconcileTargetReport{
		OrgID:       target.OrgID,
		ClusterUUID: target.ClusterUUID,
		AsOf:        asOf,
		Status:      ReconcileTargetStatusNotAttempted,
	}
	txOptions := pgx.TxOptions{
		IsoLevel:   pgx.RepeatableRead,
		AccessMode: pgx.ReadWrite,
	}
	if !apply {
		txOptions.AccessMode = pgx.ReadOnly
	}
	tx, err := pool.BeginTx(ctx, txOptions)
	if err != nil {
		return report, pgrec.ReconciledQuotaUsedResult{}, fmt.Errorf("begin reconciliation target tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	namespaceCfg, err := ResolveQuotaRecConfigTx(ctx, tx, target.OrgID)
	if err != nil {
		return report, pgrec.ReconciledQuotaUsedResult{}, fmt.Errorf("resolve quota settings: %w", err)
	}
	clusterCfg, err := ResolveClusterQuotaRecConfigTx(ctx, tx, target.OrgID)
	if err != nil {
		return report, pgrec.ReconciledQuotaUsedResult{}, fmt.Errorf("resolve cluster-quota settings: %w", err)
	}

	namespaceSnapshots, err := enginequota.QueryLatestNamespaceQuotaSnapshotsTx(ctx, tx, target.OrgID, target.ClusterUUID)
	if err != nil {
		return report, pgrec.ReconciledQuotaUsedResult{}, err
	}
	quotaReconcileReadHookPoint(ctx, "namespace_snapshots")
	clusterSnapshots, err := enginequota.QueryLatestClusterQuotaSnapshotsTx(ctx, tx, target.OrgID, target.ClusterUUID)
	if err != nil {
		return report, pgrec.ReconciledQuotaUsedResult{}, err
	}
	containerAggregates, err := enginequota.QueryContainerQuotaAggregatesTx(
		ctx, tx, target.OrgID, target.ClusterUUID,
		enginequota.QuotaContainerTerm, enginequota.QuotaContainerEngine,
	)
	if err != nil {
		return report, pgrec.ReconciledQuotaUsedResult{}, err
	}
	namespaceCurrent, err := enginequota.QueryNamespaceQuotaCurrentStatesTx(ctx, tx, target.OrgID, target.ClusterUUID)
	if err != nil {
		return report, pgrec.ReconciledQuotaUsedResult{}, err
	}
	clusterCurrent, err := enginequota.QueryClusterQuotaCurrentStatesTx(ctx, tx, target.OrgID, target.ClusterUUID)
	if err != nil {
		return report, pgrec.ReconciledQuotaUsedResult{}, err
	}
	currentNamespaceKeys, currentClusterKeys, err := pgrec.QueryReconciledQuotaUsedRecommendationKeys(
		ctx, tx, target.OrgID, target.ClusterUUID,
	)
	if err != nil {
		return report, pgrec.ReconciledQuotaUsedResult{}, err
	}
	existing := pgrec.ReconciledQuotaUsedExistingKeys{
		Namespace: namespaceKeySet(currentNamespaceKeys),
		Cluster:   clusterKeySet(currentClusterKeys),
	}

	genuineNamespace := libquota.RecommendQuotas(
		namespaceSnapshots, containerAggregates, target.OrgID, target.ClusterUUID, namespaceCfg,
	)
	namespaceAggregates := aggregateNamespaceQuotasForClusterSnapshots(
		target.OrgID, target.ClusterUUID, namespaceSnapshots, containerAggregates, clusterSnapshots,
	)
	genuineCluster := libquota.RecommendClusterQuotas(
		clusterSnapshots, namespaceAggregates, target.OrgID, target.ClusterUUID, clusterCfg,
	)

	eligible := quotaRecommendationsSavingsEligible(genuineNamespace, genuineCluster)
	costResult, err := FetchStrictQuotaCostData(ctx, target.OrgID, target.ClusterUUID, asOf, eligible)
	if err != nil {
		report.FailureClass = string(costResult.Outcome)
		return report, pgrec.ReconciledQuotaUsedResult{}, err
	}
	hoursPerMonth := HoursInMonth(asOf.UTC().Year(), asOf.UTC().Month())
	applyNamespaceQuotaCostOutcome(genuineNamespace, namespaceCurrent, costResult, hoursPerMonth)
	applyClusterQuotaCostOutcome(genuineCluster, clusterCurrent, costResult, hoursPerMonth)

	namespaceRepairs, err := namespaceReconciliationRepairs(
		target.OrgID, target.ClusterUUID, namespaceCurrent, namespaceSnapshots, genuineNamespace, namespaceCfg,
	)
	if err != nil {
		return report, pgrec.ReconciledQuotaUsedResult{}, err
	}
	clusterRepairs, err := clusterReconciliationRepairs(
		target.OrgID, target.ClusterUUID, clusterCurrent, clusterSnapshots, genuineCluster, clusterCfg,
	)
	if err != nil {
		return report, pgrec.ReconciledQuotaUsedResult{}, err
	}
	namespaceWrites, err := sortNamespaceWriteSet(genuineNamespace, namespaceRepairs)
	if err != nil {
		return report, pgrec.ReconciledQuotaUsedResult{}, err
	}
	clusterWrites, err := sortClusterWriteSet(genuineCluster, clusterRepairs)
	if err != nil {
		return report, pgrec.ReconciledQuotaUsedResult{}, err
	}

	input := pgrec.ReconciledQuotaUsedInput{
		NamespaceRecommendations: namespaceWrites,
		ClusterRecommendations:   clusterWrites,
		NamespaceDigestKeys:      namespaceDigestKeys(target.OrgID, target.ClusterUUID, namespaceSnapshots),
		NamespaceRecommendationKeys: pgrec.UnionNamespaceRecommendationKeys(
			currentNamespaceKeys, pgrec.NamespaceKeysForRecommendations(namespaceWrites),
		),
		ClusterDigestKeys: clusterDigestKeys(target.OrgID, target.ClusterUUID, clusterSnapshots),
		ClusterRecommendationKeys: pgrec.UnionClusterRecommendationKeys(
			currentClusterKeys, pgrec.ClusterKeysForRecommendations(clusterWrites),
		),
	}
	prepared, err := pgrec.BuildReconciledQuotaUsedResult(input, !apply)
	if err != nil {
		return report, pgrec.ReconciledQuotaUsedResult{}, err
	}
	rates := libquota.QuotaSavingsRates{}
	if costResult.PricingApplied() {
		rates = enginequota.QuotaSavingsRatesForCostData(costResult.Data)
	}
	targetHash, err := buildReconcileTargetHash(
		asOf, target, namespaceCfg, clusterCfg, costResult.Outcome, rates, prepared,
	)
	if err != nil {
		return report, pgrec.ReconciledQuotaUsedResult{}, err
	}

	report.ResultSHA256 = targetHash
	report.NamespaceRows = prepared.NamespaceRows
	report.ClusterRows = prepared.ClusterRows
	if apply {
		if reviewed == nil {
			return report, pgrec.ReconciledQuotaUsedResult{}, fmt.Errorf("%w: no reviewed target", ErrReconcileReviewedPlan)
		}
		if err := validateReviewedTargetOutput(*reviewed, report); err != nil {
			return report, pgrec.ReconciledQuotaUsedResult{}, err
		}
	}

	if !apply {
		nsResidual, clResidual, err := quotaMarker0ResidualTx(ctx, tx, target.OrgID, target.ClusterUUID)
		if err != nil {
			return report, pgrec.ReconciledQuotaUsedResult{}, err
		}
		report.NamespaceMarker0Residual = &nsResidual
		report.ClusterMarker0Residual = &clResidual
		report.Status = ReconcileTargetStatusPreviewed
		return report, prepared, nil
	}

	if len(namespaceWrites) > 0 || len(clusterWrites) > 0 {
		if err := pgfence.RequireActiveTx(ctx, tx); err != nil {
			return report, pgrec.ReconciledQuotaUsedResult{}, err
		}
	}
	written, err := pgrec.WriteReconciledQuotaUsed(ctx, tx, input, existing, false)
	if err != nil {
		return report, pgrec.ReconciledQuotaUsedResult{}, err
	}
	if written.ResultSHA256 != prepared.ResultSHA256 {
		return report, pgrec.ReconciledQuotaUsedResult{}, fmt.Errorf(
			"%w: write result hash %s differs from reviewed output %s",
			ErrReconcileReviewedPlan, written.ResultSHA256, prepared.ResultSHA256,
		)
	}
	nsResidual, clResidual, err := quotaMarker0ResidualTx(ctx, tx, target.OrgID, target.ClusterUUID)
	if err != nil {
		return report, pgrec.ReconciledQuotaUsedResult{}, err
	}
	if nsResidual != 0 || clResidual != 0 {
		return report, pgrec.ReconciledQuotaUsedResult{}, fmt.Errorf(
			"%w: namespace marker-0 residual %d, cluster marker-0 residual %d",
			ErrReconcileResidual, nsResidual, clResidual,
		)
	}
	if err := tx.Commit(ctx); err != nil {
		var pgErr *pgconn.PgError
		serverRejected := errors.As(err, &pgErr) && pgErr.SeverityUnlocalized == "ERROR" &&
			pgErr.Code != "40003" && pgErr.Code != "08007"
		if !serverRejected && !pgconn.SafeToRetry(err) && !errors.Is(err, pgx.ErrTxCommitRollback) {
			report.FailureClass = "commit_unconfirmed"
			return report, pgrec.ReconciledQuotaUsedResult{},
				fmt.Errorf("commit reconciliation target: verify committed state before resuming: %w", err)
		}
		return report, pgrec.ReconciledQuotaUsedResult{}, fmt.Errorf("commit reconciliation target: %w", err)
	}
	metrics.RecordQuotaRecommendations(metrics.QuotaGrainNamespace, written.NamespaceChangedRows, written.NamespaceChangedUnknown)
	metrics.RecordQuotaRecommendations(metrics.QuotaGrainCluster, written.ClusterChangedRows, written.ClusterChangedUnknown)
	report.NamespaceChangedRows = written.NamespaceChangedRows
	report.ClusterChangedRows = written.ClusterChangedRows
	report.NamespaceUnknownWritten = written.NamespaceChangedUnknown
	report.ClusterUnknownWritten = written.ClusterChangedUnknown
	report.NamespaceMarker0Residual = &nsResidual
	report.ClusterMarker0Residual = &clResidual
	report.Status = ReconcileTargetStatusCommitted
	return report, written, nil
}

func validateReviewedTargetOutput(reviewed ReviewedReconcileTarget, report ReconcileTargetReport) error {
	if reviewed.OrgID != report.OrgID || reviewed.ClusterUUID != report.ClusterUUID {
		return fmt.Errorf("%w: reviewed target identity differs", ErrReconcileReviewedPlan)
	}
	if reviewed.NamespaceRows != report.NamespaceRows || reviewed.ClusterRows != report.ClusterRows {
		return fmt.Errorf(
			"%w: reviewed output counts for %s/%s are namespace=%d cluster=%d, recomputed namespace=%d cluster=%d",
			ErrReconcileReviewedPlan, report.OrgID, report.ClusterUUID,
			reviewed.NamespaceRows, reviewed.ClusterRows, report.NamespaceRows, report.ClusterRows,
		)
	}
	if reviewed.ResultSHA256 != report.ResultSHA256 {
		return fmt.Errorf("%w: reviewed result hash for %s/%s is %s, recomputed %s",
			ErrReconcileReviewedPlan, report.OrgID, report.ClusterUUID,
			reviewed.ResultSHA256, report.ResultSHA256)
	}
	return nil
}

func buildReconcileTargetHash(
	asOf time.Time,
	target QuotaUsedReconciliationTarget,
	namespaceCfg, clusterCfg libquota.QuotaRecConfig,
	outcome costdata.CostDataOutcome,
	rates libquota.QuotaSavingsRates,
	result pgrec.ReconciledQuotaUsedResult,
) (string, error) {
	canonical := canonicalReconcileTargetV1{
		Version:          reconcileTargetHashVersion,
		AsOf:             asOf.UTC().Round(0),
		OrgID:            target.OrgID,
		ClusterUUID:      target.ClusterUUID,
		NamespaceConfig:  namespaceCfg,
		ClusterConfig:    clusterCfg,
		CostOutcome:      outcome,
		Rates:            rates,
		BaseResultSHA256: result.ResultSHA256,
		NamespaceRows:    result.NamespaceRows,
		ClusterRows:      result.ClusterRows,
	}
	payload, err := json.Marshal(canonical)
	if err != nil {
		return "", fmt.Errorf("marshal reconciliation target hash: %w", err)
	}
	hashInput := make([]byte, 0, len(reconcileTargetHashVersion)+1+len(payload))
	hashInput = append(hashInput, reconcileTargetHashVersion...)
	hashInput = append(hashInput, '\n')
	hashInput = append(hashInput, payload...)
	digest := sha256.Sum256(hashInput)
	return reconcileTargetHashVersion + ":" + hex.EncodeToString(digest[:]), nil
}

func namespaceKeySet(
	keys []pgrec.NamespaceQuotaRecommendationKey,
) map[pgrec.NamespaceQuotaRecommendationKey]struct{} {
	out := make(map[pgrec.NamespaceQuotaRecommendationKey]struct{}, len(keys))
	for _, key := range keys {
		out[key] = struct{}{}
	}
	return out
}

func clusterKeySet(
	keys []pgrec.ClusterQuotaRecommendationKey,
) map[pgrec.ClusterQuotaRecommendationKey]struct{} {
	out := make(map[pgrec.ClusterQuotaRecommendationKey]struct{}, len(keys))
	for _, key := range keys {
		out[key] = struct{}{}
	}
	return out
}

func namespaceReconciliationRepairs(
	orgID, clusterUUID string,
	current []enginequota.NamespaceQuotaCurrentState,
	snapshots []libquota.NamespaceQuotaSnapshot,
	genuine []libquota.QuotaRec,
	cfg libquota.QuotaRecConfig,
) ([]libquota.QuotaRec, error) {
	latest := make(map[pgrec.NamespaceQuotaRecommendationKey]libquota.NamespaceQuotaSnapshot, len(snapshots))
	for _, snapshot := range snapshots {
		latest[pgrec.NamespaceQuotaRecommendationKey{
			OrgID: orgID, ClusterUUID: clusterUUID,
			Namespace: snapshot.Namespace, QuotaName: snapshot.QuotaName,
		}] = snapshot
	}
	genuineKeys := make(map[pgrec.NamespaceQuotaRecommendationKey]struct{}, len(genuine))
	for _, rec := range genuine {
		genuineKeys[pgrec.NamespaceQuotaRecommendationKey{
			OrgID: orgID, ClusterUUID: clusterUUID,
			Namespace: rec.Namespace, QuotaName: rec.QuotaName,
		}] = struct{}{}
	}

	var repairs []libquota.QuotaRec
	for _, state := range current {
		key := pgrec.NamespaceQuotaRecommendationKey{
			OrgID: orgID, ClusterUUID: clusterUUID,
			Namespace: state.Snapshot.Namespace, QuotaName: state.Snapshot.QuotaName,
		}
		snapshot, authoritative := latest[key]
		switch {
		case !authoritative:
			repairs = append(repairs, enginequota.RepairNamespaceQuotaMissingAuthority(orgID, clusterUUID, state, cfg))
		case !snapshot.HasHardLimits():
			repairs = append(repairs, enginequota.RepairNamespaceQuotaNoHard(orgID, clusterUUID, snapshot, cfg))
		default:
			if _, ok := genuineKeys[key]; !ok {
				return nil, fmt.Errorf("authoritative namespace digest %s/%s produced no recommendation",
					key.Namespace, key.QuotaName)
			}
		}
	}
	return repairs, nil
}

func clusterReconciliationRepairs(
	orgID, clusterUUID string,
	current []enginequota.ClusterQuotaCurrentState,
	snapshots []libquota.ClusterQuotaSnapshot,
	genuine []libquota.ClusterQuotaRec,
	cfg libquota.QuotaRecConfig,
) ([]libquota.ClusterQuotaRec, error) {
	latest := make(map[pgrec.ClusterQuotaRecommendationKey]libquota.ClusterQuotaSnapshot, len(snapshots))
	for _, snapshot := range snapshots {
		latest[pgrec.ClusterQuotaRecommendationKey{
			OrgID: orgID, ClusterUUID: clusterUUID, ClusterQuotaName: snapshot.ClusterQuotaName,
		}] = snapshot
	}
	genuineKeys := make(map[pgrec.ClusterQuotaRecommendationKey]struct{}, len(genuine))
	for _, rec := range genuine {
		genuineKeys[pgrec.ClusterQuotaRecommendationKey{
			OrgID: orgID, ClusterUUID: clusterUUID, ClusterQuotaName: rec.ClusterQuotaName,
		}] = struct{}{}
	}

	var repairs []libquota.ClusterQuotaRec
	for _, state := range current {
		key := pgrec.ClusterQuotaRecommendationKey{
			OrgID: orgID, ClusterUUID: clusterUUID, ClusterQuotaName: state.Snapshot.ClusterQuotaName,
		}
		snapshot, authoritative := latest[key]
		switch {
		case !authoritative:
			repairs = append(repairs, enginequota.RepairClusterQuotaMissingAuthority(orgID, clusterUUID, state, cfg))
		case !snapshot.HasHardLimits():
			repairs = append(repairs, enginequota.RepairClusterQuotaNoHard(orgID, clusterUUID, snapshot, cfg))
		default:
			if _, ok := genuineKeys[key]; !ok {
				return nil, fmt.Errorf("authoritative cluster digest %s produced no recommendation", key.ClusterQuotaName)
			}
		}
	}
	return repairs, nil
}

// applyNamespaceQuotaCostOutcome performs a shared pricing pass only when
// strict retrieval yielded a usable model (including a valid empty model).
// Disabled/unconfigured cost is unknown, not zero: preserve the savings of
// genuine rows already present, while newly derived rows remain unpriced.
// Synthetic repairs are never passed through pricing.
func applyNamespaceQuotaCostOutcome(
	recs []libquota.QuotaRec,
	current []enginequota.NamespaceQuotaCurrentState,
	cost StrictCostDataResult,
	hoursPerMonth int64,
) {
	if cost.PricingApplied() {
		enginequota.ApplyQuotaSavings(recs, cost.Data, hoursPerMonth)
		return
	}
	if cost.Outcome != costdata.CostOutcomeDisabled && cost.Outcome != costdata.CostOutcomeUnconfigured {
		return
	}
	old := make(map[pgrec.NamespaceQuotaRecommendationKey]*int64, len(current))
	for _, state := range current {
		old[pgrec.NamespaceQuotaRecommendationKey{
			Namespace: state.Snapshot.Namespace, QuotaName: state.Snapshot.QuotaName,
		}] = state.EstimatedSavingsCents
	}
	for i := range recs {
		key := pgrec.NamespaceQuotaRecommendationKey{
			Namespace: recs[i].Namespace, QuotaName: recs[i].QuotaName,
		}
		if previous, ok := old[key]; ok && previous != nil {
			recs[i].EstimatedSavingsCents = *previous
			// A stored zero is a previously priced outcome; preserve that
			// presence across a disabled/unconfigured cost interval.
			recs[i].SavingsPriced = true
		}
	}
}

func applyClusterQuotaCostOutcome(
	recs []libquota.ClusterQuotaRec,
	current []enginequota.ClusterQuotaCurrentState,
	cost StrictCostDataResult,
	hoursPerMonth int64,
) {
	if cost.PricingApplied() {
		enginequota.ApplyClusterQuotaSavings(recs, cost.Data, hoursPerMonth)
		return
	}
	if cost.Outcome != costdata.CostOutcomeDisabled && cost.Outcome != costdata.CostOutcomeUnconfigured {
		return
	}
	old := make(map[pgrec.ClusterQuotaRecommendationKey]*int64, len(current))
	for _, state := range current {
		old[pgrec.ClusterQuotaRecommendationKey{
			ClusterQuotaName: state.Snapshot.ClusterQuotaName,
		}] = state.EstimatedSavingsCents
	}
	for i := range recs {
		key := pgrec.ClusterQuotaRecommendationKey{
			ClusterQuotaName: recs[i].ClusterQuotaName,
		}
		if previous, ok := old[key]; ok && previous != nil {
			recs[i].EstimatedSavingsCents = *previous
			recs[i].SavingsPriced = true
		}
	}
}

func quotaRecommendationsSavingsEligible(
	namespace []libquota.QuotaRec,
	cluster []libquota.ClusterQuotaRec,
) bool {
	for _, rec := range namespace {
		if libquota.PublicSavingsEligible(rec.CapacityComplete, rec.PublicRecommendationType, rec.RecommendationType) {
			return true
		}
	}
	for _, rec := range cluster {
		if libquota.PublicSavingsEligible(rec.CapacityComplete, rec.PublicRecommendationType, rec.RecommendationType) {
			return true
		}
	}
	return false
}

func quotaMarker0ResidualTx(
	ctx context.Context,
	tx pgx.Tx,
	orgID, clusterUUID string,
) (int, int, error) {
	var namespaceResidual, clusterResidual int
	if err := tx.QueryRow(ctx, `
		SELECT COUNT(*) FROM quota_recommendation_sets
		WHERE org_id = $1 AND cluster_uuid = $2::uuid AND used_semantics = 0`,
		orgID, clusterUUID,
	).Scan(&namespaceResidual); err != nil {
		return 0, 0, fmt.Errorf("count namespace marker-0 residual: %w", err)
	}
	if err := tx.QueryRow(ctx, `
		SELECT COUNT(*) FROM cluster_quota_recommendation_sets
		WHERE org_id = $1 AND cluster_uuid = $2::uuid AND used_semantics = 0`,
		orgID, clusterUUID,
	).Scan(&clusterResidual); err != nil {
		return 0, 0, fmt.Errorf("count cluster marker-0 residual: %w", err)
	}
	return namespaceResidual, clusterResidual, nil
}

func namespaceDigestKeys(
	orgID, clusterUUID string,
	snapshots []libquota.NamespaceQuotaSnapshot,
) []pgrec.NamespaceQuotaRecommendationKey {
	keys := make([]pgrec.NamespaceQuotaRecommendationKey, 0, len(snapshots))
	for _, snapshot := range snapshots {
		keys = append(keys, pgrec.NamespaceQuotaRecommendationKey{
			OrgID: orgID, ClusterUUID: clusterUUID,
			Namespace: snapshot.Namespace, QuotaName: snapshot.QuotaName,
		})
	}
	return keys
}

func clusterDigestKeys(
	orgID, clusterUUID string,
	snapshots []libquota.ClusterQuotaSnapshot,
) []pgrec.ClusterQuotaRecommendationKey {
	keys := make([]pgrec.ClusterQuotaRecommendationKey, 0, len(snapshots))
	for _, snapshot := range snapshots {
		keys = append(keys, pgrec.ClusterQuotaRecommendationKey{
			OrgID: orgID, ClusterUUID: clusterUUID, ClusterQuotaName: snapshot.ClusterQuotaName,
		})
	}
	return keys
}

// aggregateNamespaceQuotasForClusterSnapshots executes the shared
// librobne/quota roster aggregation for every ClusterResourceQuota snapshot.
// No query is issued here: the caller supplies one coherent namespace/container
// set read. The namespace index is built once for the whole population;
// explicit rosters then touch only their selected members. All-rosters include
// the union of snapshot and container-only namespaces.
func aggregateNamespaceQuotasForClusterSnapshots(
	orgID, clusterUUID string,
	namespaceSnapshots []libquota.NamespaceQuotaSnapshot,
	containerAggregates map[string]libquota.ContainerQuotaAggregate,
	clusterSnapshots []libquota.ClusterQuotaSnapshot,
) map[string]libquota.NamespaceQuotaClusterAggregate {
	out := make(map[string]libquota.NamespaceQuotaClusterAggregate, len(clusterSnapshots))
	cfg := libquota.DefaultQuotaRecConfig()
	index := libquota.IndexNamespaceQuotaSnapshots(namespaceSnapshots)

	var allAggregate libquota.NamespaceQuotaClusterAggregate
	allReady := false
	explicit := make(map[string]libquota.NamespaceQuotaClusterAggregate)
	for _, clusterSnapshot := range clusterSnapshots {
		if !clusterSnapshot.HasHardLimits() {
			continue
		}
		roster := libquota.ParseNamespaceRoster(clusterSnapshot.Namespaces)
		var aggregate libquota.NamespaceQuotaClusterAggregate
		if roster.All {
			if !allReady {
				allAggregate = libquota.AggregateNamespaceQuotaForRosterIndexed(
					orgID, clusterUUID, roster, namespaceSnapshots, index, containerAggregates, cfg,
				)
				allReady = true
			}
			aggregate = allAggregate
		} else {
			key := strings.Join(roster.Names, "\x00")
			cached, ok := explicit[key]
			if !ok {
				cached = libquota.AggregateNamespaceQuotaForRosterIndexed(
					orgID, clusterUUID, roster, namespaceSnapshots, index, containerAggregates, cfg,
				)
				explicit[key] = cached
			}
			aggregate = cached
		}
		out[clusterSnapshot.ClusterQuotaName] = aggregate
	}
	return out
}
