package correlate

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/redhatinsights/ros-ocp-backend/internal/ingestion"
	"github.com/redhatinsights/ros-ocp-backend/internal/logging"
	"github.com/redhatinsights/ros-ocp-backend/internal/metrics"
	"github.com/redhatinsights/ros-ocp-backend/librobne/pgrec"
)

// advisoryVerdict is the only v1 verdict. The column exists so future
// verdicts extend rows, not schemas.
const advisoryVerdict = "do_not_add_workers_first"

// writeAdvisory upserts one fired advisory; reruns refresh evidence in place.
//
// #1170: headroom is the lowest-precedence ranked verdict, so it never
// displaces a zombie or sleep row on the same key — see writeAdvisoryRow. The
// key still admits one verdict per (org, HC, window_start, management
// cluster); that the window happens to be 24 keys a day is what keeps yielding
// cheap.
func writeAdvisory(ctx context.Context, pool *pgxpool.Pool, orgID, hcID, mgmtCluster string, windowStart, windowEnd time.Time, a Advice, p Policy) (bool, error) {
	cRatio := a.CRatio
	return writeAdvisoryRow(ctx, pool, advisoryRow{
		orgID:       orgID,
		hcID:        hcID,
		mgmtCluster: mgmtCluster,
		verdict:     advisoryVerdict,
		confidence:  "high",
		windowStart: windowStart,
		windowEnd:   windowEnd,
		hP99:        a.HCP99,
		hThreshold:  a.HThreshold,
		cRatio:      &cRatio,
		nSignals:    a.NSignals,
		expiresAt:   windowEnd.UTC().Add(time.Duration(p.AdvisoryExpiryHours) * time.Hour),
	})
}

// sweepExpired deletes lapsed advisories; every run self-cleans so no
// housekeeper sweep entry is needed.
func sweepExpired(ctx context.Context, pool *pgxpool.Pool) (int64, error) {
	res, err := pool.Exec(ctx, `DELETE FROM hcp_correlation_advisories WHERE expires_at < now()`)
	if err != nil {
		return 0, fmt.Errorf("sweep expired hcp advisories: %w", err)
	}
	return res.RowsAffected(), nil
}

// windowProof requires a complete snapshot observed no earlier than the
// fire window (minus skew): association must be proven FOR this window, not
// merely sometime in the lookback. No upper bound — a fresher proof only
// strengthens the claim — combined with the strict incarnation rule in
// ResolveHCAssociation (a recreated HC fails there, not here).
func windowProof(ctx context.Context, pool *pgxpool.Pool, orgID, mgmtCluster, hcID string, windowStart time.Time, p Policy) bool {
	snaps, err := pgrec.LoadHCPSnapshotsForRun(ctx, pool, orgID, mgmtCluster,
		windowStart.Add(-time.Duration(p.SkewToleranceMinutes)*time.Minute))
	if err != nil || len(snaps) == 0 {
		return false
	}
	floor := windowStart.Add(-time.Duration(p.SkewToleranceMinutes) * time.Minute)
	proven := false
	for _, s := range snaps {
		if !s.Complete || s.HostedClusterID != hcID {
			continue
		}
		if s.ObservedAt.Equal(floor) || s.ObservedAt.After(floor) {
			proven = true
			break
		}
	}
	if !proven {
		return false
	}
	return ResolveHCAssociationForHC(snaps, hcID)
}

// ResolveHCAssociationForHC reports whether the snapshot set proves one
// incarnation for hc (strict rule shared with the association path).
func ResolveHCAssociationForHC(snaps []pgrec.SnapshotRow, hcID string) bool {
	seen := make(map[[2]string]bool)
	n := 0
	for _, s := range snaps {
		if !s.Complete || s.HostedClusterID != hcID {
			continue
		}
		n++
		seen[[2]string{s.HostedClusterID, s.HcUID}] = true
	}
	return n > 0 && len(seen) == 1
}

// CycleResult tallies one correlator run for logs and metrics.
type CycleResult struct {
	Fired  int
	Silent int
}

// RunCycle evaluates the last complete hour for every evidenced HC and
// writes advisories for high-confidence H && C && !N only. It never fails
// on evidence problems: those are silence, and silence is unmetered except
// for the run counter. Infrastructure errors (DB down) do return errors.
func RunCycle(ctx context.Context, pool *pgxpool.Pool) (CycleResult, error) {
	var res CycleResult
	cands, err := enumerateCandidates(ctx, pool)
	if err != nil {
		if pgrec.IsUndefinedTable(err) {
			// Pre-migration database (code ahead of SLO/advisory tables):
			// degrade to an empty run, never error-loop hourly.
			logging.GetLogger().Warnf("correlator: SLO tables unavailable (pre-migration, skipping): %v", err)
			return res, nil
		}
		return res, err
	}
	for _, c := range cands {
		if err := ctx.Err(); err != nil {
			return res, err
		}
		p := policyForOrg(ctx, pool, c.orgID)
		windowEnd := time.Now().UTC().Truncate(time.Hour)
		windowStart := windowEnd.Add(-time.Duration(p.HWindowHours) * time.Hour)
		advice, known := evaluateCandidate(ctx, pool, c, windowStart, windowEnd, p)
		if !known || !advice.Fire {
			res.Silent++
			continue
		}
		wrote, err := writeAdvisory(ctx, pool, c.orgID, c.hcID, c.clusterUUID, windowStart, windowEnd, advice, p)
		if err != nil {
			return res, err
		}
		// #1170: a write withheld by a higher-precedence verdict served the
		// tenant nothing, so it is silence for this candidate — the collision
		// counter is where it is accounted.
		if !wrote {
			res.Silent++
			continue
		}
		res.Fired++
	}
	if swept, err := sweepExpired(ctx, pool); err != nil {
		logging.GetLogger().Warnf("correlator: expiry sweep failed: %v", err)
	} else if swept > 0 {
		logging.GetLogger().Infof("correlator: swept %d expired advisories", swept)
	}
	// Thin W5 (#393): webhook advisories share the sweep, metrics, and
	// never-fail-on-evidence contract. Independent of the HC pass.
	if taxFired, err := RunAPITaxCycle(ctx, pool); err != nil {
		logging.GetLogger().Warnf("correlator: api tax cycle failed: %v", err)
	} else if taxFired > 0 {
		logging.GetLogger().Infof("correlator: fired %d api tax advisories", taxFired)
	}
	// W3 (#658): zombie advisories share the same contract. Daily
	// windows refresh in place; independent of both passes above.
	if zombieFired, err := RunZombieCycle(ctx, pool); err != nil {
		logging.GetLogger().Warnf("correlator: zombie cycle failed: %v", err)
	} else if zombieFired > 0 {
		logging.GetLogger().Infof("correlator: fired %d zombie advisories", zombieFired)
	}
	// W8 non-prod sleep candidates (#716, ADR-0348): declared-gated BH
	// signature. Partitioned from the zombie rule by predicate; shares its
	// enumeration, sweep, metrics, and never-fail contract.
	if sleepFired, err := RunSleepCandidateCycle(ctx, pool); err != nil {
		logging.GetLogger().Warnf("correlator: sleep candidate cycle failed: %v", err)
	} else if sleepFired > 0 {
		logging.GetLogger().Infof("correlator: fired %d sleep candidate advisories", sleepFired)
	}
	// W3 short lane (Child B, #674): parked-pool fast lane. Independent
	// windows per HC; never suppresses the standard lane above.
	if shortFired, err := RunZombieShortCycle(ctx, pool); err != nil {
		logging.GetLogger().Warnf("correlator: zombie short cycle failed: %v", err)
	} else if shortFired > 0 {
		logging.GetLogger().Infof("correlator: fired %d zombie short advisories", shortFired)
	}
	metrics.HCPCorrelatorRunsTotal.WithLabelValues("fired").Add(float64(res.Fired))
	metrics.HCPCorrelatorRunsTotal.WithLabelValues("silent").Add(float64(res.Silent))
	return res, nil
}

// evaluateCandidate runs H/C/N for one HC and applies the verdict rule.
// known=false means silence regardless of Fire.
func evaluateCandidate(ctx context.Context, pool *pgxpool.Pool, c hcCandidate, windowStart, windowEnd time.Time, p Policy) (Advice, bool) {
	hP99, hThreshold, hHigh, hKnown := evalH(ctx, pool, c.orgID, c.clusterUUID, c.hcID, windowEnd, p)
	if !hKnown {
		return Advice{}, false
	}
	cRatio, cHigh, cKnown := evalC(ctx, pool, c.orgID, c.clusterUUID, c.hcID, p)
	if !cKnown {
		return Advice{}, false
	}
	nPressured, nKnown, nSignals, nTotal, nHot := evalN(ctx, pool, c.orgID, c.hcID, p)
	if !nKnown {
		return Advice{}, false
	}
	// Persist the derived pressure row for audit and future M3 use (#644):
	// written only when fresh evidence exists, never synthesized otherwise.
	coverage := 0.0
	if nTotal > 0 {
		coverage = 100 * float64(nHot) / float64(nTotal)
	}
	if err := ingestion.UpsertWorkerPressureDerived(ctx, pool, c.orgID, c.hcID, c.hcID,
		windowStart, windowEnd, nPressured, coverage, nSignals, windowEnd); err != nil {
		logging.ForOrg(c.orgID, c.hcID).Warnf("correlator: worker pressure persist failed: %v", err)
	}
	if !windowProof(ctx, pool, c.orgID, c.clusterUUID, c.hcID, windowStart, p) {
		return Advice{}, false
	}
	a := Evaluate(hHigh, true, cHigh, true, nPressured, true, hP99, hThreshold, cRatio, nSignals, c.clusterUUID)
	return a, true
}
