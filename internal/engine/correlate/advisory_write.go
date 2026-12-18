package correlate

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/redhatinsights/ros-ocp-backend/internal/logging"
	"github.com/redhatinsights/ros-ocp-backend/internal/metrics"
)

// #1170: hcp_correlation_advisories is unique on
// (org_id, hc_cluster_id, window_start, management_cluster_uuid) — the key
// carries no verdict — so exactly one rule holds a window. Each writer used to
// carry its own locally-reasonable policy: headroom replaced whatever it found,
// zombie replaced and counted, sleep replaced only its own verdict. When
// headroom's and sleep's windows aligned (window_h = 24 x sleep_window_days
// makes both truncate to midnight) headroom ran first and sleep's conditional
// update never matched, so the sleep verdict was dropped for the day and
// re-dropped every day after.
//
// The precedence is stated once here, and every ranked writer enforces it, so
// cycle order never decides what the tenant sees:
//
//	review_unused_hosted_cluster (3) > schedule_nonprod_sleep (2) > do_not_add_workers_first (1)
//
// The order is measured, not taste. Sleep and zombie key on truncate(day) —
// one key per HC per day. Headroom keys on truncate(hour) — 24 keys per day,
// each re-served on a shifted window an hour later. Sleeping on top costs the
// headroom guardrail one of its 24 daily instances; headroom on top costs
// sleep its only key, permanently.
//
// tune_noisy_webhook is deliberately outside the ranked set: it writes an
// empty hc_cluster_id (apitax.go), a key disjoint from every per-HC key, so it
// can neither be displaced by nor displace a ranked verdict.
var advisoryRankOrder = []string{zombieVerdict, sleepVerdict, advisoryVerdict}

// advisoryRankOf returns the precedence of a ranked verdict. known=false means
// the verdict is outside the table above.
func advisoryRankOf(verdict string) (rank int, known bool) {
	for i, v := range advisoryRankOrder {
		if v == verdict {
			return len(advisoryRankOrder) - i, true
		}
	}
	return 0, false
}

// advisoryRankCaseSQL renders the rank table as the SQL CASE the guard compares
// against, so the ordering has one source of truth (Go) and cannot drift
// between the writers.
func advisoryRankCaseSQL() string {
	var b strings.Builder
	b.WriteString("CASE hcp_correlation_advisories.verdict")
	for i, v := range advisoryRankOrder {
		fmt.Fprintf(&b, " WHEN '%s' THEN %d", v, len(advisoryRankOrder)-i)
	}
	// A verdict this binary cannot rank is never displaced: it is swept at
	// expires_at anyway, and ranking it bottom would let a rollback clobber a
	// verdict written by a newer binary, unbounded until that binary writes
	// again.
	b.WriteString(" ELSE 2147483647 END")
	return b.String()
}

var advisoryRankCase = advisoryRankCaseSQL()

// advisoryRow is one fired verdict, before it is written. cRatio is a pointer
// so the per-verdict column semantics stay byte-identical (headroom carries it,
// sleep and zombie leave it NULL).
type advisoryRow struct {
	orgID, hcID, mgmtCluster string
	verdict                  string
	confidence               string
	windowStart, windowEnd   time.Time
	hP99, hThreshold         float64
	cRatio                   *float64
	nSignals                 []string
	expiresAt                time.Time
}

// writeAdvisoryRow upserts one ranked verdict under the shared precedence.
// wrote=false means a higher-precedence verdict — or one this binary cannot
// rank — already holds the key: the write was withheld and the collision
// counted, never silent.
//
// The collision counter is always (kept, dropped), so the two writers cannot
// disagree about which side of the pair is which.
func writeAdvisoryRow(ctx context.Context, pool *pgxpool.Pool, row advisoryRow) (wrote bool, err error) {
	if row.hcID == "" {
		return false, errors.New("write ranked advisory: empty hc_cluster_id")
	}
	rank, ranked := advisoryRankOf(row.verdict)
	if !ranked {
		return false, fmt.Errorf("write ranked advisory: unranked verdict %q", row.verdict)
	}
	signals := row.nSignals
	if signals == nil {
		signals = []string{}
	}
	var cRatio any
	if row.cRatio != nil {
		cRatio = *row.cRatio
	}
	// The prior verdict comes back from the same statement: the prior CTE reads
	// the pre-write snapshot, so a landed write learns what it displaced without
	// a second round trip. A withheld write returns no row at all (the guard's
	// WHERE is false), which is also how it is detected.
	var prior *string
	err = pool.QueryRow(ctx, `
		WITH prior AS (
			SELECT verdict FROM hcp_correlation_advisories
			WHERE org_id = $1 AND hc_cluster_id = $2
			  AND window_start = $4 AND management_cluster_uuid = $3
		)
		INSERT INTO hcp_correlation_advisories (
			org_id, hc_cluster_id, management_cluster_uuid,
			window_start, window_end, verdict, confidence,
			h_p99_s, h_threshold_s, c_ratio, n_signals,
			expires_at
		) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)
		ON CONFLICT (org_id, hc_cluster_id, window_start, management_cluster_uuid)
		DO UPDATE SET verdict = EXCLUDED.verdict, confidence = EXCLUDED.confidence,
			h_p99_s = EXCLUDED.h_p99_s, h_threshold_s = EXCLUDED.h_threshold_s,
			c_ratio = EXCLUDED.c_ratio, n_signals = EXCLUDED.n_signals,
			expires_at = EXCLUDED.expires_at
		WHERE hcp_correlation_advisories.verdict = EXCLUDED.verdict
		   OR $13 > `+advisoryRankCase+`
		RETURNING (SELECT verdict FROM prior)`,
		row.orgID, row.hcID, row.mgmtCluster,
		row.windowStart.UTC(), row.windowEnd.UTC(),
		row.verdict, row.confidence, row.hP99, row.hThreshold, cRatio, signals,
		row.expiresAt.UTC(), rank).Scan(&prior)
	if errors.Is(err, pgx.ErrNoRows) {
		held, perr := advisoryVerdictForWindow(ctx, pool, row.orgID, row.hcID, row.mgmtCluster, row.windowStart)
		if perr != nil || held == "" {
			held = "unknown"
		}
		metrics.HCPAdvisoryVerdictCollisionsTotal.WithLabelValues(held, row.verdict).Inc()
		logging.ForOrg(row.orgID, row.hcID).Infof(
			"correlator: %s withheld — %s holds this window at higher precedence (%s outranks %s) (#1170)",
			row.verdict, held, held, row.verdict)
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("write %s advisory: %w", row.verdict, err)
	}
	if prior != nil && *prior != row.verdict {
		if heldRank, known := advisoryRankOf(*prior); known {
			metrics.HCPAdvisoryVerdictCollisionsTotal.WithLabelValues(row.verdict, *prior).Inc()
			logging.ForOrg(row.orgID, row.hcID).Infof(
				"correlator: %s replaces %s for this window (rank %d > %d) (#1170)",
				row.verdict, *prior, rank, heldRank)
		}
	}
	metrics.HCPAdvisoriesTotal.WithLabelValues(row.verdict).Inc()
	return true, nil
}
