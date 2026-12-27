package quota

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	libquota "github.com/redhatinsights/ros-ocp-backend/librobne/quota"
)

// QueryNamespaceQuotaSnapshotsForNamespaces loads the latest authoritative
// namespace quota digest rows selected by roster. All=true means the whole
// cluster; an explicit roster means exactly its named members. Missing
// explicit members are intentionally not synthesized here: callers use
// roster.Missing(observed) and AddMissing so the absence stays visible.
func QueryNamespaceQuotaSnapshotsForNamespaces(
	ctx context.Context,
	pool *pgxpool.Pool,
	orgID, clusterUUID string,
	roster libquota.NamespaceRoster,
) ([]NamespaceQuotaSnapshot, error) {
	return queryNamespaceQuotaSnapshotsForNamespaces(ctx, pool, orgID, clusterUUID, roster)
}

// QueryNamespaceQuotaSnapshotsForNamespacesTx is the transaction-scoped variant.
func QueryNamespaceQuotaSnapshotsForNamespacesTx(
	ctx context.Context,
	tx pgx.Tx,
	orgID, clusterUUID string,
	roster libquota.NamespaceRoster,
) ([]NamespaceQuotaSnapshot, error) {
	return queryNamespaceQuotaSnapshotsForNamespaces(ctx, tx, orgID, clusterUUID, roster)
}

func queryNamespaceQuotaSnapshotsForNamespaces(
	ctx context.Context,
	q rowQueryer,
	orgID, clusterUUID string,
	roster libquota.NamespaceRoster,
) ([]NamespaceQuotaSnapshot, error) {
	if !roster.All && len(roster.Names) == 0 {
		return nil, nil
	}

	base := `
		SELECT DISTINCT ON (namespace, quota_name)
			namespace, quota_name,
			cpu_request_hard, cpu_limit_hard,
			memory_request_hard, memory_limit_hard,
			cpu_request_used, cpu_limit_used,
			memory_request_used, memory_limit_used,
			storage_request_hard, storage_request_used,
			pods_hard, pods_used,
			object_count_hard, object_count_used,
			used_semantics, used_input_mask, report_date
		FROM daily_namespace_quota_digests
		WHERE org_id = $1 AND cluster_uuid = $2::uuid`
	order := `
		ORDER BY namespace, quota_name, report_date DESC`

	var (
		rows pgxRows
		err  error
	)
	if roster.All {
		rows, err = q.Query(ctx, base+order, orgID, clusterUUID)
	} else {
		rows, err = q.Query(ctx, base+" AND namespace = ANY($3::text[])"+order, orgID, clusterUUID, roster.Names)
	}
	if err != nil {
		return nil, fmt.Errorf("query namespace quota snapshots for roster: %w", err)
	}
	defer rows.Close()

	var out []NamespaceQuotaSnapshot
	for rows.Next() {
		snap, err := scanNamespaceQuotaSnapshot(rows)
		if err != nil {
			return nil, fmt.Errorf("scan namespace quota snapshot: %w", err)
		}
		out = append(out, snap)
	}
	return out, rows.Err()
}

// pgxRows is the subset of pgx.Rows used here; it also keeps the query
// branches above readable without duplicating the scan loop.
type pgxRows interface {
	Next() bool
	Scan(dest ...any) error
	Close()
	Err() error
}

// QueryNamespaceQuotaAggregateForRoster is the shared normal/reprojection
// aggregate path. It recomputes each member recommendation from authoritative
// digest snapshots plus the requested container aggregate, then adds explicit
// missing members as unknown instead of letting them disappear.
func QueryNamespaceQuotaAggregateForRoster(
	ctx context.Context,
	pool *pgxpool.Pool,
	orgID, clusterUUID string,
	roster libquota.NamespaceRoster,
	term, engine string,
	cfg QuotaRecConfig,
) (NamespaceQuotaClusterAggregate, error) {
	var agg NamespaceQuotaClusterAggregate
	if !roster.All && len(roster.Names) == 0 {
		return agg, nil
	}

	containerAggs, err := QueryContainerQuotaAggregates(ctx, pool, orgID, clusterUUID, term, engine)
	if err != nil {
		return agg, err
	}
	snapshots, err := QueryNamespaceQuotaSnapshotsForNamespaces(ctx, pool, orgID, clusterUUID, roster)
	if err != nil {
		return agg, err
	}

	return libquota.AggregateNamespaceQuotaForRoster(
		orgID, clusterUUID, roster, snapshots, containerAggs, cfg,
	), nil
}

func queryNamespaceQuotaAggregateForRoster(
	ctx context.Context,
	pool *pgxpool.Pool,
	orgID, clusterUUID string,
	roster libquota.NamespaceRoster,
	term, engine string,
	cfg QuotaRecConfig,
) (NamespaceQuotaClusterAggregate, error) {
	return QueryNamespaceQuotaAggregateForRoster(ctx, pool, orgID, clusterUUID, roster, term, engine, cfg)
}
