package model

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// PendingManifestRecommendation is the durable form of "a deferred
// recommendation run is still owed for this synthesized manifest" (#1183).
//
// ADR-0165 defers a synthesized manifest's recommendation cycle past the Kafka
// ack, so the message cannot carry the obligation: it is committed as soon as
// the files ingest. Before this row existed the obligation lived only in an
// in-memory timer, which shutdown deletes.
type PendingManifestRecommendation struct {
	ManifestID      string
	OrgID           string
	ClusterUUID     string
	Attempts        int
	FirstDeferredAt time.Time
	NextAttemptAt   time.Time
}

// UpsertPendingManifestRecommendation records (or renews) the obligation to run
// a synthesized manifest's recommendations at nextAttemptAt.
//
// Renewal resets attempts and first_deferred_at: the row is written on every
// defer and on every new file activity, so both values describe the current
// quiet period rather than the manifest's whole history. That is what keeps the
// abandonment TTL from expiring under a manifest that is still receiving files.
//
// One row, one statement, keyed by the primary key: the map-ordering deadlock
// rule in docs/agents/db-upsert-safety.md does not apply (there is no
// multi-row batch whose order could differ between writers).
func UpsertPendingManifestRecommendation(
	ctx context.Context,
	pool *pgxpool.Pool,
	manifestID, orgID, clusterUUID string,
	nextAttemptAt time.Time,
) error {
	_, err := pool.Exec(ctx, `
		INSERT INTO pending_manifest_recommendations
			(manifest_id, org_id, cluster_uuid, attempts, first_deferred_at, next_attempt_at, updated_at)
		VALUES ($1, $2, $3, 0, now(), $4, now())
		ON CONFLICT (manifest_id) DO UPDATE
		SET org_id = EXCLUDED.org_id,
		    cluster_uuid = EXCLUDED.cluster_uuid,
		    attempts = 0,
		    first_deferred_at = now(),
		    next_attempt_at = EXCLUDED.next_attempt_at,
		    updated_at = now()`,
		manifestID, orgID, clusterUUID, nextAttemptAt,
	)
	return err
}

// ListPendingManifestRecommendations returns every owed run, earliest due first.
//
// No LIMIT: the table is self-limiting by construction — a row is deleted when
// its run succeeds and abandoned after the TTL — and silently truncating the
// startup scan would drop obligations instead of reporting them.
func ListPendingManifestRecommendations(ctx context.Context, pool *pgxpool.Pool) ([]PendingManifestRecommendation, error) {
	rows, err := pool.Query(ctx, `
		SELECT manifest_id, org_id, cluster_uuid, attempts, first_deferred_at, next_attempt_at
		FROM pending_manifest_recommendations
		ORDER BY next_attempt_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var pending []PendingManifestRecommendation
	for rows.Next() {
		var p PendingManifestRecommendation
		if err := rows.Scan(&p.ManifestID, &p.OrgID, &p.ClusterUUID, &p.Attempts, &p.FirstDeferredAt, &p.NextAttemptAt); err != nil {
			return nil, err
		}
		pending = append(pending, p)
	}
	return pending, rows.Err()
}

// ReschedulePendingManifestRecommendation records a failed or not-yet-runnable
// attempt and moves the due time out. It is a no-op for a row that has since
// been deleted (the run succeeded or the obligation was abandoned).
func ReschedulePendingManifestRecommendation(ctx context.Context, pool *pgxpool.Pool, manifestID string, nextAttemptAt time.Time) error {
	_, err := pool.Exec(ctx, `
		UPDATE pending_manifest_recommendations
		SET attempts = attempts + 1,
		    next_attempt_at = $2,
		    updated_at = now()
		WHERE manifest_id = $1`,
		manifestID, nextAttemptAt,
	)
	return err
}

// DeletePendingManifestRecommendation drops the obligation after the run
// succeeded (or was abandoned as never-completable).
func DeletePendingManifestRecommendation(ctx context.Context, pool *pgxpool.Pool, manifestID string) error {
	_, err := pool.Exec(ctx,
		`DELETE FROM pending_manifest_recommendations WHERE manifest_id = $1`, manifestID)
	return err
}
