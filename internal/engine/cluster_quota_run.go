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

// RunClusterQuotaRecommendations computes and persists cluster-quota recommendations.
func RunClusterQuotaRecommendations(ctx context.Context, pool *pgxpool.Pool, orgID, clusterUUID string) error {
	t0 := time.Now()
	defer func() { metrics.ObserveRecommendation("cluster-quota", t0) }()

	log := logging.ForOrg(orgID, clusterUUID)
	now := time.Now().UTC()

	costResult, err := FetchStrictQuotaCostData(ctx, orgID, clusterUUID, now, true)
	if err != nil {
		return fmt.Errorf("fetch cluster-quota cost data (%s): %w", costResult.Outcome, err)
	}
	hoursPerMonth := HoursInMonth(now.UTC().Year(), now.UTC().Month())

	carried := map[pgrec.ClusterQuotaRecommendationKey]struct{}{}
	var written int
	for attempt := 0; attempt < 2; attempt++ {
		var existing map[pgrec.ClusterQuotaRecommendationKey]struct{}
		written, existing, err = runClusterQuotaAttempt(
			ctx, pool, orgID, clusterUUID, costResult, hoursPerMonth, carried,
		)
		if err == nil {
			break
		}
		metrics.ObserveQuotaFenceRejection(metrics.QuotaWriterClusterRun, err)
		if !errors.Is(err, pgrec.ErrQuotaCurrentConflict) || attempt == 1 {
			return fmt.Errorf("write cluster-quota recommendations: %w", err)
		}
		carried = existing
	}

	metrics.IncRecommendationsWritten("cluster-quota", written)
	if written == 0 {
		log.Info("cluster-quota recs: no genuine recommendations produced; current state reconciled")
	} else {
		log.Infof("cluster-quota recs: wrote %d recommendations", written)
	}
	return nil
}

func runClusterQuotaAttempt(
	ctx context.Context,
	pool *pgxpool.Pool,
	orgID, clusterUUID string,
	costResult StrictCostDataResult,
	hoursPerMonth int64,
	carried map[pgrec.ClusterQuotaRecommendationKey]struct{},
) (int, map[pgrec.ClusterQuotaRecommendationKey]struct{}, error) {
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		return 0, nil, fmt.Errorf("begin cluster-quota run tx: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	cfg, err := ResolveClusterQuotaRecConfigTx(ctx, tx, orgID)
	if err != nil {
		return 0, nil, fmt.Errorf("resolve cluster-quota settings: %w", err)
	}
	clusterSnapshots, err := quota.QueryLatestClusterQuotaSnapshotsTx(ctx, tx, orgID, clusterUUID)
	if err != nil {
		return 0, nil, err
	}
	namespaceSnapshots, err := quota.QueryLatestNamespaceQuotaSnapshotsTx(ctx, tx, orgID, clusterUUID)
	if err != nil {
		return 0, nil, err
	}
	containerAggregates, err := quota.QueryContainerQuotaAggregatesTx(
		ctx, tx, orgID, clusterUUID, quota.QuotaContainerTerm, quota.QuotaContainerEngine,
	)
	if err != nil {
		return 0, nil, err
	}
	current, err := quota.QueryClusterQuotaCurrentStatesTx(ctx, tx, orgID, clusterUUID)
	if err != nil {
		return 0, nil, err
	}
	existing := clusterCurrentKeys(orgID, clusterUUID, current)
	if err := carriedClusterKeysSurvive(carried, existing); err != nil {
		return 0, existing, err
	}

	namespaceAggregates := aggregateNamespaceQuotasForClusterSnapshots(
		orgID, clusterUUID, namespaceSnapshots, containerAggregates, clusterSnapshots,
	)
	genuine := libquota.RecommendClusterQuotas(clusterSnapshots, namespaceAggregates, orgID, clusterUUID, cfg)
	applyClusterQuotaCostOutcome(genuine, current, costResult, hoursPerMonth)

	latest := make(map[pgrec.ClusterQuotaRecommendationKey]quota.ClusterQuotaSnapshot, len(clusterSnapshots))
	for _, snapshot := range clusterSnapshots {
		latest[pgrec.ClusterQuotaRecommendationKey{
			OrgID: orgID, ClusterUUID: clusterUUID, ClusterQuotaName: snapshot.ClusterQuotaName,
		}] = snapshot
	}
	var repairs []quota.ClusterQuotaRec
	for _, state := range current {
		key := pgrec.ClusterQuotaRecommendationKey{
			OrgID: orgID, ClusterUUID: clusterUUID, ClusterQuotaName: state.Snapshot.ClusterQuotaName,
		}
		snapshot, authoritative := latest[key]
		switch {
		case !authoritative:
			repairs = append(repairs, quota.RepairClusterQuotaMissingAuthority(orgID, clusterUUID, state, cfg))
		case !snapshot.HasHardLimits():
			repairs = append(repairs, quota.RepairClusterQuotaNoHard(orgID, clusterUUID, snapshot, cfg))
		}
	}

	writes, err := sortClusterWriteSet(genuine, repairs)
	if err != nil {
		return 0, existing, err
	}
	if len(writes) == 0 {
		return 0, existing, nil
	}

	if err := pgfence.RequireActiveTx(ctx, tx); err != nil {
		return 0, existing, err
	}
	insertable := clusterInsertableKeys(writes, existing, carried)
	if err := pgrec.WriteClusterQuotaRecommendationsTx(ctx, tx, writes, existing, insertable); err != nil {
		return 0, existing, err
	}
	if len(genuine) > 0 {
		if err := quota.AppendClusterQuotaRecommendationHistoryTx(ctx, tx, genuine); err != nil {
			return 0, existing, err
		}
		if err := quota.PruneClusterQuotaRecommendationHistoryTx(ctx, tx); err != nil {
			return 0, existing, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, existing, fmt.Errorf("commit cluster-quota run: %w", err)
	}
	unknown := 0
	for _, write := range writes {
		if write.RecommendationType == libquota.QuotaRecTypeUnknown {
			unknown++
		}
	}
	metrics.RecordQuotaRecommendations(metrics.QuotaGrainCluster, len(writes), unknown)
	return len(genuine), existing, nil
}
