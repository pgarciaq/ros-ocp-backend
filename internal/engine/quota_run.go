package engine

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redhatinsights/ros-ocp-backend/internal/engine/quota"
	"github.com/redhatinsights/ros-ocp-backend/internal/logging"
	"github.com/redhatinsights/ros-ocp-backend/internal/metrics"
	"github.com/redhatinsights/ros-ocp-backend/librobne/pgfence"
	"github.com/redhatinsights/ros-ocp-backend/librobne/pgrec"
	libquota "github.com/redhatinsights/ros-ocp-backend/librobne/quota"
)

// RunQuotaRecommendations computes and persists quota recommendations for a cluster.
func RunQuotaRecommendations(ctx context.Context, pool *pgxpool.Pool, orgID, clusterUUID string) error {
	t0 := time.Now()
	defer func() { metrics.ObserveRecommendation("quota", t0) }()

	log := logging.ForOrg(orgID, clusterUUID)
	now := time.Now().UTC()

	// Strict quota cost retrieval is deliberately outside the write
	// transaction. Every 404 aborts before any current/history write; a
	// disabled or intentionally unconfigured integration is a normal
	// unavailable outcome that preserves existing genuine-row savings.
	costResult, err := FetchStrictQuotaCostData(ctx, orgID, clusterUUID, now, true)
	if err != nil {
		return fmt.Errorf("fetch quota cost data (%s): %w", costResult.Outcome, err)
	}
	hoursPerMonth := HoursInMonth(now.UTC().Year(), now.UTC().Month())

	carried := map[pgrec.NamespaceQuotaRecommendationKey]struct{}{}
	var written int
	for attempt := 0; attempt < 2; attempt++ {
		var existing map[pgrec.NamespaceQuotaRecommendationKey]struct{}
		written, existing, err = runNamespaceQuotaAttempt(
			ctx, pool, orgID, clusterUUID, costResult, hoursPerMonth, carried,
		)
		if err == nil {
			break
		}
		metrics.ObserveQuotaFenceRejection(metrics.QuotaWriterNamespaceRun, err)
		if !errors.Is(err, pgrec.ErrQuotaCurrentConflict) || attempt == 1 {
			return fmt.Errorf("write quota recommendations: %w", err)
		}
		// A retry gets a fresh REPEATABLE READ snapshot but carries the first
		// snapshot's key set forward. A key deleted after attempt one is never
		// reinserted as though it had never existed.
		carried = existing
	}

	metrics.IncRecommendationsWritten("quota", written)
	if written == 0 {
		log.Info("quota recs: no genuine recommendations produced; current state reconciled")
	} else {
		log.Infof("quota recs: wrote %d recommendations", written)
	}
	return nil
}

func runNamespaceQuotaAttempt(
	ctx context.Context,
	pool *pgxpool.Pool,
	orgID, clusterUUID string,
	costResult StrictCostDataResult,
	hoursPerMonth int64,
	carried map[pgrec.NamespaceQuotaRecommendationKey]struct{},
) (int, map[pgrec.NamespaceQuotaRecommendationKey]struct{}, error) {
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		return 0, nil, fmt.Errorf("begin quota run tx: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	cfg, err := ResolveQuotaRecConfigTx(ctx, tx, orgID)
	if err != nil {
		return 0, nil, fmt.Errorf("resolve quota settings: %w", err)
	}
	snapshots, err := quota.QueryLatestNamespaceQuotaSnapshotsTx(ctx, tx, orgID, clusterUUID)
	if err != nil {
		return 0, nil, err
	}
	aggregates, err := quota.QueryContainerQuotaAggregatesTx(
		ctx, tx, orgID, clusterUUID, quota.QuotaContainerTerm, quota.QuotaContainerEngine,
	)
	if err != nil {
		return 0, nil, err
	}
	current, err := quota.QueryNamespaceQuotaCurrentStatesTx(ctx, tx, orgID, clusterUUID)
	if err != nil {
		return 0, nil, err
	}
	existing := namespaceCurrentKeys(orgID, clusterUUID, current)
	if err := carriedNamespaceKeysSurvive(carried, existing); err != nil {
		return 0, existing, err
	}

	genuine := libquota.RecommendQuotas(snapshots, aggregates, orgID, clusterUUID, cfg)
	applyNamespaceQuotaCostOutcome(genuine, current, costResult, hoursPerMonth)

	latest := make(map[pgrec.NamespaceQuotaRecommendationKey]quota.NamespaceQuotaSnapshot, len(snapshots))
	for _, snapshot := range snapshots {
		latest[pgrec.NamespaceQuotaRecommendationKey{
			OrgID: orgID, ClusterUUID: clusterUUID,
			Namespace: snapshot.Namespace, QuotaName: snapshot.QuotaName,
		}] = snapshot
	}
	var repairs []quota.QuotaRec
	for _, state := range current {
		key := pgrec.NamespaceQuotaRecommendationKey{
			OrgID: orgID, ClusterUUID: clusterUUID,
			Namespace: state.Snapshot.Namespace, QuotaName: state.Snapshot.QuotaName,
		}
		snapshot, authoritative := latest[key]
		switch {
		case !authoritative:
			repairs = append(repairs, quota.RepairNamespaceQuotaMissingAuthority(orgID, clusterUUID, state, cfg))
		case !snapshot.HasHardLimits():
			repairs = append(repairs, quota.RepairNamespaceQuotaNoHard(orgID, clusterUUID, snapshot, cfg))
		}
	}

	writes, err := sortNamespaceWriteSet(genuine, repairs)
	if err != nil {
		return 0, existing, err
	}
	if len(writes) == 0 {
		return 0, existing, nil
	}

	if err := pgfence.RequireActiveTx(ctx, tx); err != nil {
		return 0, existing, err
	}
	insertable := namespaceInsertableKeys(writes, existing, carried)
	if err := pgrec.WriteQuotaRecommendationsTx(ctx, tx, writes, existing, insertable); err != nil {
		return 0, existing, err
	}
	if len(genuine) > 0 {
		if err := quota.AppendQuotaRecommendationHistoryTx(ctx, tx, genuine); err != nil {
			return 0, existing, err
		}
		if err := quota.PruneQuotaRecommendationHistoryTx(ctx, tx); err != nil {
			return 0, existing, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, existing, fmt.Errorf("commit quota run: %w", err)
	}
	unknown := 0
	for _, write := range writes {
		if write.RecommendationType == libquota.QuotaRecTypeUnknown {
			unknown++
		}
	}
	metrics.RecordQuotaRecommendations(metrics.QuotaGrainNamespace, len(writes), unknown)
	return len(genuine), existing, nil
}
