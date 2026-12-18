-- #1183 (V21-LEG5-MISC-04-S20): a synthesized manifest's recommendation run was
-- owed by an in-memory timer alone.
--
-- ADR-0165 defers the run past the Kafka ack: the offset is committed once the
-- files ingest, and the recommendation engines run after a quiet period. The
-- obligation to run them lived only in a time.Timer on a sync.Map entry, and
-- shutdown deletes those entries — so a restart between a failed attempt and
-- its retry dropped the run permanently. The upload had already been committed
-- and is not replayed, so the cluster's recommendations stayed stale until
-- another upload for the same date happened to arrive.
--
-- This table IS that obligation, and it is written when the run is DEFERRED,
-- not when it fails. A failure-only record would leave a second lost case
-- uncovered: runManifestRecommendations returns without running while the
-- manifest is still incomplete, so no retry was ever armed for the file whose
-- completion the quiet period was waiting on.
--
-- A row is deleted when the run succeeds, or when the obligation is abandoned
-- as never-completable. The next upload for the same (org, cluster, date)
-- synthesizes the same manifest id, so abandonment cannot lose work that a
-- later upload would not also produce. The offset stays where it is: this
-- repairs the durability of the deferred run without reopening the
-- ack-versus-latency trade-off ADR-0165 already decided.
--
-- cluster_uuid is TEXT, not UUID, on purpose: this row is bookkeeping written
-- on the ingest tail, and a malformed cluster id must not turn a successful
-- upload into a scheduling error. The engine that eventually runs already
-- rejects a non-UUID cluster id where it matters.
CREATE TABLE IF NOT EXISTS pending_manifest_recommendations (
    manifest_id       TEXT PRIMARY KEY,
    org_id            TEXT NOT NULL,
    cluster_uuid      TEXT NOT NULL,
    attempts          INTEGER NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    first_deferred_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    next_attempt_at   TIMESTAMPTZ NOT NULL,
    updated_at        TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- Startup rehydration reads every row, ordered by due time. The index also
-- serves manual inspection ("what is owed, and since when").
CREATE INDEX IF NOT EXISTS pending_manifest_recommendations_next_attempt_idx
    ON pending_manifest_recommendations (next_attempt_at);

COMMENT ON TABLE pending_manifest_recommendations IS
    'Durable obligation to run recommendation engines for a synthesized manifest after its quiet period (#1183); deleted on success or abandonment';
COMMENT ON COLUMN pending_manifest_recommendations.first_deferred_at IS
    'When the obligation was last renewed (a defer or new file activity). The abandonment TTL measures from here, so a manifest that keeps receiving files is never abandoned';
COMMENT ON COLUMN pending_manifest_recommendations.attempts IS
    'Attempts since the last renewal. Only drives the retry backoff and operator inspection — the row itself is the obligation';
