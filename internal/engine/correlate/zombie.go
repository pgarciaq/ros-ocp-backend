package correlate

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/redhatinsights/ros-ocp-backend/internal/costgroups"
	"github.com/redhatinsights/ros-ocp-backend/internal/engine"
	"github.com/redhatinsights/ros-ocp-backend/internal/logging"
	"github.com/redhatinsights/ros-ocp-backend/librobne/advisory"
	"github.com/redhatinsights/ros-ocp-backend/librobne/hcp"
	"github.com/redhatinsights/ros-ocp-backend/librobne/pgdigest"
	"github.com/redhatinsights/ros-ocp-backend/librobne/pgrec"
)

// W3 unused-hosted-cluster rule (#658 mechanism, #664 redefinition,
// design ADR-0333, research R4 GO).
//
// Per HC with fresh snapshot evidence, over a trailing 14-day window
// (two-weekend rationale — the window is a const, not a knob):
//   - idle leg (PRIMARY): zero active non-system workloads every day.
//     A workload is active iff its daily CPU sums at or above the
//     ceremonial floor (tenant-tunable, default 10m, discouraged).
//     Full 14d digest coverage required — missing days read as unknown
//     (silence), subsuming the brand-new-cluster grace period.
//   - still-on leg: fresh association snapshot AND CP-namespace CPU
//     requests above the absolute floor (a provisioned, running CP).
//     Digests present-but-zero read as known-not-on (silence); digests
//     absent read as unknown (medium confidence, never proof of off).
//
// Why workload+CPU, not API counts (#662): hosted background chatter
// measures 0.9–3.6M requests/day on quiet boxes across labs and months
// (controller leases, list/watch loops, monitoring) — no absolute
// request threshold separates zombie from alive, at any verb scoping.
// Workload CPU has a natural zero (true idle reads exactly 0.0000);
// a Sept specimen (1 workload @ 0 CPU, 888k API req/day) fires here
// and correctly never fires on API counts.
//
// Fire review_unused_hosted_cluster with high confidence on dual
// evidence, medium on snapshot+idle without digest proof. Unknown
// anywhere else is silence. Never recommends pausedUntil (ADR NO-GO);
// copy branching is downstream (rows only, #646 precedent).
//
// Grain note (locked pre-build): evaluation rides the hourly job, but
// evidence is mixed-grain — daily digests, per-upload snapshots.
// Freshness is per-leg following the evalC precedent (date-based for
// daily inputs); the 2h bucket freshness gate never touches this rule.
const (
	zombieVerdict = "review_unused_hosted_cluster"

	// zombieWindowDays is the trailing idle window. Const by owner
	// amendment (#391): two weekends catch weekend-only-idle dev
	// clusters without firing on them.
	zombieWindowDays = 14
	// zombieSnapshotFreshHours bounds "still on" to recently-observed
	// associations. Snapshots ride multi-hour upload cycles, so this is
	// day-scale, not the 2h bucket freshness gate.
	zombieSnapshotFreshHours = 72
)

// zombiePlatformPrefixes marks platform-owned namespaces by prefix.
// Narrow by design: an incomplete list fails silent (addon CPU counted
// as user activity no-fires), while an over-broad list would fire on
// alive clusters. Grounded in hosted namespace evidence (Sept pack +
// live hc01); tenant-curated replacement rides #665 (koku cost-groups
// sync), which also serves as the permanent fallback story in reverse.
var zombiePlatformPrefixes = []string{"kube-", "openshift-"}

// zombiePlatformExact marks platform addon namespaces that live outside
// the platform prefixes (evidence-grounded, same narrow-side rule).
var zombiePlatformExact = map[string]bool{
	"koku-metrics-operator":               true,
	"local-path-storage":                  true,
	"open-cluster-management-agent-addon": true,
	"open-cluster-management-hc01":        true,
}

// isZombieUserNamespace reports whether CPU in ns counts as user
// activity for the idle leg. Platform by compiled prefixes/exact OR by
// synced admin-curated cost-groups (either source excluding is enough;
// unknown stays user activity — narrow-side failure preserved end to
// end). Everything else (including default/) counts.
func isZombieUserNamespace(ns string, syncedExact map[string]bool, syncedPrefixes []string) bool {
	if zombiePlatformExact[ns] || syncedExact[ns] {
		return false
	}
	for _, p := range zombiePlatformPrefixes {
		if len(ns) >= len(p) && ns[:len(p)] == p {
			return false
		}
	}
	for _, p := range syncedPrefixes {
		if p != "" && len(ns) >= len(p) && ns[:len(p)] == p {
			return false
		}
	}
	return true
}

// loadSyncedPlatformSet returns the org's pushed cost-groups exclusion
// set, or nil maps on any failure (compiled defaults alone — sync
// problems never fail evaluation and never widen exclusion).
func loadSyncedPlatformSet(ctx context.Context, pool *pgxpool.Pool, orgID string) (map[string]bool, []string) {
	exact, prefixes, err := costgroups.LoadOrgPlatformNamespaces(ctx, pool, orgID)
	if err != nil {
		logging.GetLogger().Warnf("correlator: platform-namespace sync unreadable, compiled defaults: %v", err)
		return nil, nil
	}
	return exact, prefixes
}

// zombieCandidate is one HC with a fresh association snapshot.
type zombieCandidate struct {
	orgID       string
	clusterUUID string
	hcID        string
	// hcUID is the HostedCluster object UID observed by the fresh snapshots —
	// the incarnation signal. Empty when the reporter never sent one (legacy
	// rows); the incarnation bound then stays unset and evaluation keeps the
	// pre-#1069 behavior.
	hcUID string
	// incarnationStart is the earliest complete snapshot for hcUID, across the
	// whole retained snapshot history. Zero when no incarnation is known.
	incarnationStart time.Time
}

// zombieCandidatesSQL is the shipped candidate enumeration, a const so the plan
// test can EXPLAIN it (#1170 S09-05).
const zombieCandidatesSQL = `
		WITH fresh AS (
			SELECT DISTINCT org_id, cluster_uuid, hosted_cluster_id, hc_uid
			FROM manifest_hcp_snapshots
			WHERE hosted_cluster_id IS NOT NULL AND hosted_cluster_id != ''
			  AND observed_at >= $1 AND complete = TRUE
		), ident AS (
			SELECT org_id, cluster_uuid, hosted_cluster_id,
			       COUNT(*) FILTER (WHERE hc_uid <> '') AS uids,
			       MIN(hc_uid) FILTER (WHERE hc_uid <> '') AS hc_uid
			FROM fresh
			GROUP BY 1, 2, 3
		), incarnations AS (
			SELECT org_id, cluster_uuid, hosted_cluster_id, hc_uid,
			       MIN(observed_at) AS started_at
			FROM manifest_hcp_snapshots
			WHERE complete = TRUE
			GROUP BY 1, 2, 3, 4
		)
		SELECT i.org_id, i.cluster_uuid::text, i.hosted_cluster_id,
		       (i.uids > 1) AS ambiguous,
		       COALESCE(i.hc_uid, '') AS hc_uid,
		       inc.started_at AS incarnation_start
		FROM ident i
		LEFT JOIN incarnations inc
		  ON inc.org_id = i.org_id AND inc.cluster_uuid = i.cluster_uuid
		 AND inc.hosted_cluster_id = i.hosted_cluster_id
		 AND COALESCE(inc.hc_uid, '') = COALESCE(i.hc_uid, '')`

// enumerateZombieCandidates lists (org, mgmt, hc) triples with a fresh
// complete association snapshot. Digest coverage is checked inside the
// idle leg (per-day unknown, never assumed). No snapshot means no
// evaluation.
//
// #1069: the candidate also carries the incarnation (hc_uid) the fresh
// snapshots prove and the incarnation's earliest observation. A cluster
// deleted and recreated under the same spec.clusterID keeps its id but gets a
// new HcUID; the idle leg reads digests keyed by that id, so without the
// incarnation bound the successor inherits the predecessor's idle days.
// Fresh snapshots claiming two incarnations (mid-transition) are ambiguous:
// precision-first skips them, mirroring ResolveHCAssociationForHC.
//
// #1170 (S09-05): the incarnation's first observation is one grouped
// aggregate joined once per cycle. It used to be a correlated MIN() evaluated
// per candidate row, re-scanning the snapshot table once per candidate every
// hour.
func enumerateZombieCandidates(ctx context.Context, pool *pgxpool.Pool, snapshotCutoff time.Time) ([]zombieCandidate, error) {
	rows, err := pool.Query(ctx, zombieCandidatesSQL, snapshotCutoff)
	if err != nil {
		return nil, fmt.Errorf("enumerate zombie candidates: %w", err)
	}
	defer rows.Close()
	var out []zombieCandidate
	for rows.Next() {
		var c zombieCandidate
		var ambiguous bool
		var start *time.Time
		if err := rows.Scan(&c.orgID, &c.clusterUUID, &c.hcID, &ambiguous, &c.hcUID, &start); err != nil {
			return nil, fmt.Errorf("scan zombie candidate: %w", err)
		}
		if ambiguous {
			logging.ForOrg(c.orgID, c.hcID).Infof(
				"correlator: fresh snapshots prove more than one incarnation, skipping (precision-first)")
			continue
		}
		if start != nil && c.hcUID != "" {
			c.incarnationStart = *start
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// zombieDayCPU is one workload-day of hosted burn.
type zombieDayCPU struct {
	day       string
	namespace string
	workload  string
	totalMC   int64
	measured  bool
}

// loadZombieDayCPU reads per-workload daily CPU sums for a hosted
// cluster over the window (cluster_uuid is the HC's own hosted ID, per
// the N-leg convention — never the management cluster). All namespaces
// load; platform split happens in Go so platform rows prove pipeline
// liveness. SUM skips NULLs (unmeasurable samples contribute nothing);
// measured flags rows with at least one real sample so all-NULL days
// read as unmeasurable, never zero.
//
// ACTIVITY CONTRACT (#746 pinned, #747 measure): the activity measure
// is the p95 — partial-day activity (daytime active, night idle) reads
// p50 = 0 (the median sample is off-hours) but p95 = the active window,
// so a used cluster is never a zombie, with or without a BH stream.
// Constant and truly-idle workloads are measure-invariant (p95 == p50
// for constants; 0 for idle — the #664 natural-zero rationale carries
// over). The floor's meaning: any ~5% of the day above it counts as
// activity; sub-5%-of-a-day usage still reads idle (documented on
// #747; the floor is tenant-tunable).
//
// The query deliberately carries NO schedule_type filter — with
// business hours enabled the table holds both streams and the
// per-workload daily sum is all_hours p95 + business_hours p95. The
// double-count is conservative by design (the rule's precision-first
// stance). robne's ZombieDaySums mirrors this measure and sum
// (librobne/advisory/zombie.go).
//
// notBefore bounds the read to days the current incarnation owns (#1069).
// The digest key is (org, cluster_uuid, namespace, workload, container,
// day) — no incarnation column — so a recreated cluster's rows and its
// predecessor's are indistinguishable by id alone. Days before the
// incarnation's first complete day are not evidence of this cluster's
// behavior; dropping them makes those window days read unknown (silence)
// exactly like a brand-new cluster. Zero means no bound (no incarnation
// signal in the snapshots).
func loadZombieDayCPU(ctx context.Context, pool *pgxpool.Pool, orgID, hostedCluster string, startDate, endDate, notBefore time.Time) ([]zombieDayCPU, error) {
	var bound any
	if !notBefore.IsZero() {
		bound = notBefore.UTC().Format("2006-01-02")
	}
	rows, err := pool.Query(ctx, `
		SELECT bucket_date, namespace, workload,
			SUM(cpu_usage_p95_mc) AS wcpu,
			COUNT(cpu_usage_p95_mc) AS nmeas
		FROM daily_container_digests
		WHERE org_id = $1 AND cluster_uuid = $2
		  AND bucket_date >= $3 AND bucket_date < $4
		  AND ($5::date IS NULL OR bucket_date >= $5::date)
		GROUP BY 1, 2, 3`,
		orgID, hostedCluster, startDate.Format("2006-01-02"), endDate.Format("2006-01-02"), bound)
	if err != nil {
		return nil, fmt.Errorf("load zombie day cpu: %w", err)
	}
	defer rows.Close()
	var out []zombieDayCPU
	for rows.Next() {
		var d zombieDayCPU
		var date time.Time
		var total *int64
		var nmeas int64
		if err := rows.Scan(&date, &d.namespace, &d.workload, &total, &nmeas); err != nil {
			return nil, fmt.Errorf("scan zombie day cpu: %w", err)
		}
		d.day = date.UTC().Format("2006-01-02")
		if total != nil {
			d.totalMC = *total
		}
		d.measured = nmeas > 0
		out = append(out, d)
	}
	return out, rows.Err()
}

// evalZombieIdle applies the idle leg: every window day covered by
// measurable digests, and zero active (at-or-above-floor) non-system
// workloads on every covered day. A day with digests but no user
// workloads is idle evidence (pipeline ran, user absent); a day with
// no measurable digests is unknown. Returns peak daily user CPU for
// evidence.
func evalZombieIdle(days []zombieDayCPU, windowStart, windowEnd time.Time, floorMC int64, syncedExact map[string]bool, syncedPrefixes []string) (peakUserMC int64, idle, known bool) {
	byDay := map[string][]zombieDayCPU{}
	for _, d := range days {
		byDay[d.day] = append(byDay[d.day], d)
	}
	peakUserMC = 0
	for d := windowStart; d.Before(windowEnd); d = d.AddDate(0, 0, 1) {
		key := d.UTC().Format("2006-01-02")
		rows, ok := byDay[key]
		if !ok {
			return 0, false, false
		}
		covered := false
		dayPeak := int64(0)
		for _, r := range rows {
			if !r.measured {
				continue
			}
			covered = true
			if !isZombieUserNamespace(r.namespace, syncedExact, syncedPrefixes) {
				continue
			}
			if r.totalMC > dayPeak {
				dayPeak = r.totalMC
			}
			if r.totalMC >= floorMC {
				return 0, false, true
			}
		}
		if !covered {
			return 0, false, false
		}
		if dayPeak > peakUserMC {
			peakUserMC = dayPeak
		}
	}
	return peakUserMC, true, true
}

// zombieDailyTotalsSQL is the shipped per-day rollup read, a const so the plan
// test can EXPLAIN it (#1170 S09-03).
const zombieDailyTotalsSQL = `
		SELECT source, verb_group, bucket_count, collected_at
		FROM hosted_api_bucket_rollups
		WHERE org_id = $1 AND cluster_uuid = $2 AND hc_cluster_id = $3
		  AND le = '+Infinity'
		  AND collected_at >= $4 AND collected_at < $5
		ORDER BY source, verb_group, collected_at ASC`

// zombieDailyTotals returns per-day hosted request totals per source (summed
// over verb groups from +Inf-bucket deltas). Corroborating context only: API
// counts never gate the zombie rule (#662). Counter resets resolve to the
// post-reset value (apitax precedent).
//
// #1170 (ENGINE-01): cluster_uuid is in the rollup's primary key but was
// absent from the read, so one HC reported by two farms had both farms' series
// appended into one `pts` slice and delta = last - first spanned two unrelated
// counter bases (a negative delta then clamped to `last`). The read is scoped
// to the candidate's own reporting cluster — the same equality evalZombieStillOn
// already uses for the management digests.
func zombieDailyTotals(ctx context.Context, pool *pgxpool.Pool, orgID, clusterUUID, hcID string, windowStart, windowEnd time.Time, minSpan time.Duration) (map[string]map[string]float64, error) {
	rows, err := pool.Query(ctx, zombieDailyTotalsSQL,
		orgID, clusterUUID, hcID, windowStart, windowEnd)
	if err != nil {
		return nil, fmt.Errorf("load zombie buckets: %w", err)
	}
	defer rows.Close()
	type point struct {
		count float64
		at    time.Time
	}
	bySource := map[string]map[string]map[string][]point{}
	for rows.Next() {
		var source, verb string
		var count float64
		var at time.Time
		if err := rows.Scan(&source, &verb, &count, &at); err != nil {
			return nil, fmt.Errorf("scan zombie bucket: %w", err)
		}
		day := at.UTC().Format("2006-01-02")
		if bySource[source] == nil {
			bySource[source] = map[string]map[string][]point{}
		}
		if bySource[source][verb] == nil {
			bySource[source][verb] = map[string][]point{}
		}
		bySource[source][verb][day] = append(bySource[source][verb][day], point{count, at})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	totals := map[string]map[string]float64{}
	for source, byVerb := range bySource {
		perDay := map[string]float64{}
		for _, byDay := range byVerb {
			for day, pts := range byDay {
				if len(pts) < 2 || pts[len(pts)-1].at.Sub(pts[0].at) < minSpan {
					continue
				}
				first, last := pts[0].count, pts[len(pts)-1].count
				delta := last - first
				if delta < 0 {
					delta = last
				}
				perDay[day] += delta
			}
		}
		if len(perDay) > 0 {
			totals[source] = perDay
		}
	}
	return totals, nil
}

// evalZombieStillOn applies the still-on leg over HCP namespaces: fresh
// snapshot (established by enumeration) plus CP CPU requests above the
// absolute floor. Digests absent is unknown (medium); digests
// present-but-zero is known-not-on (silence).
func evalZombieStillOn(ctx context.Context, pool *pgxpool.Pool, orgID, mgmtCluster string, namespaces []string) (cpReqMC int64, high, known bool) {
	if len(namespaces) == 0 {
		return 0, false, false
	}
	// #907: ONE coherent digest stream. Under a BH-enabled org the processor
	// stores the same containers in both all_hours and business_hours rows;
	// a filterless SUM double-counts the CP request (and flips sub-floor CPs
	// to "on"). The activity measure in loadZombieDayCPU is the deliberate
	// exception — dual-stream BY DESIGN (#746/#747).
	var usage, requests *int64
	err := pool.QueryRow(ctx, `
		SELECT SUM(cpu_usage_p95_mc), SUM(cpu_request_p50_mc)
		FROM daily_container_digests
		WHERE org_id = $1 AND cluster_uuid = $2 AND namespace = ANY($3)
		  AND bucket_date >= CURRENT_DATE - INTERVAL '1 day'
		  AND schedule_type = $4`,
		orgID, mgmtCluster, namespaces, pgdigest.ScheduleAllHours).Scan(&usage, &requests)
	if err != nil {
		return 0, false, false
	}
	if requests == nil {
		return 0, false, false
	}
	if *requests < hcp.ControlPlaneCPUFloorMC {
		return *requests, false, true
	}
	return *requests, true, true
}

// zombieAPIEvidence is the corroborating request count chosen for one
// advisory: the per-day maximum over ONE source's deltas, plus the source it
// came from (#1069).
type zombieAPIEvidence struct {
	maxDaily float64
	source   string
	known    bool
}

// zombieAPIMaxDaily is a best-effort corroborating read of trailing
// bucket deltas for signals context. Errors and absence yield unknown;
// it never gates evaluation (API counts are non-discriminating, #662).
func zombieAPIMaxDaily(ctx context.Context, pool *pgxpool.Pool, orgID, clusterUUID, hcID string, windowStart, windowEnd time.Time, minSpan time.Duration) zombieAPIEvidence {
	bySource, err := zombieDailyTotals(ctx, pool, orgID, clusterUUID, hcID, windowStart.AddDate(0, 0, -1), windowEnd, minSpan)
	if err != nil {
		return zombieAPIEvidence{}
	}
	// One implementation serves the server and the robne CLI (librobne/advisory),
	// so the two can never disagree about which source a number came from.
	source, totals, ok := advisory.PickZombieAPISource(bySource)
	if !ok {
		return zombieAPIEvidence{}
	}
	maxV := 0.0
	for _, v := range totals {
		if v > maxV {
			maxV = v
		}
	}
	return zombieAPIEvidence{maxDaily: maxV, source: source, known: true}
}

// writeZombieAdvisory upserts one fired zombie advisory. Daily window
// rows refresh in place on hourly reruns; the verdict distinguishes
// the row. Per-verdict column semantics (apitax precedent): h_p99_s
// carries peak daily user CPU (mC), h_threshold_s carries the floor;
// c_ratio stays NULL; HC identity and CP/API evidence ride n_signals.
//
// #1170: zombie holds the top of the precedence (advisoryRankOrder) — a day
// whose peak is below the tenant's idle floor is the stronger claim — so its
// write replaces a ranked verdict on the same key and the replacement is
// counted. Nothing in the ranked set displaces it; see writeAdvisoryRow.
func writeZombieAdvisory(ctx context.Context, pool *pgxpool.Pool, orgID, hcID, mgmtCluster string, peakUserMC, floorMC, cpReqMC int64, api zombieAPIEvidence, confidence string, windowStart, windowEnd time.Time, p Policy, lane ...string) error {
	apiCtx := "api_max_daily:unknown (context, no gate)"
	if api.known {
		// #1069: the count comes from ONE source — name it so the evidence is
		// reproducible instead of an arbitrary pick across counter bases.
		apiCtx = fmt.Sprintf("api_max_daily:%.0f (context, no gate)", api.maxDaily)
	}
	signals := []string{
		"hc:" + hcID,
		fmt.Sprintf("peak_user_mc:%d", peakUserMC),
		fmt.Sprintf("idle_floor_mc:%d", floorMC),
		fmt.Sprintf("cp_req_mc:%d", cpReqMC),
		apiCtx,
	}
	if api.known {
		signals = append(signals, "api_source:"+api.source)
	}
	signals = append(signals, lane...)
	_, err := writeAdvisoryRow(ctx, pool, advisoryRow{
		orgID:       orgID,
		hcID:        hcID,
		mgmtCluster: mgmtCluster,
		verdict:     zombieVerdict,
		confidence:  confidence,
		windowStart: windowStart,
		windowEnd:   windowEnd,
		hP99:        float64(peakUserMC),
		hThreshold:  float64(floorMC),
		nSignals:    signals,
		expiresAt:   windowEnd.UTC().Add(time.Duration(p.AdvisoryExpiryHours) * time.Hour),
	})
	return err
}

// evaluateZombieForHC fires at most one advisory per HC per day.
// Cluster routing (locked): idle leg reads HOSTED digests keyed by the
// HC's own cluster ID (N-leg convention); still-on reads MANAGEMENT
// digests over association namespaces. Never the reverse.
func evaluateZombieForHC(ctx context.Context, pool *pgxpool.Pool, c zombieCandidate, windowStart, windowEnd time.Time, p Policy) (fired bool, err error) {
	days, err := loadZombieDayCPU(ctx, pool, c.orgID, c.hcID, windowStart, windowEnd, zombieIncarnationBound(c.incarnationStart))
	if err != nil {
		return false, err
	}
	syncedExact, syncedPrefixes := loadSyncedPlatformSet(ctx, pool, c.orgID)
	peak, idle, known := evalZombieIdle(days, windowStart, windowEnd, int64(p.ZombieIdleCPUFloorMC), syncedExact, syncedPrefixes)
	if !known || !idle {
		return false, nil
	}
	hcMap, err := engine.LoadHCAssociationForRun(ctx, pool, c.orgID, c.clusterUUID)
	if err != nil || len(hcMap) == 0 {
		return false, err
	}
	var namespaces []string
	for ns, hc := range hcMap {
		if hc == c.hcID {
			namespaces = append(namespaces, ns)
		}
	}
	cpReq, stillOn, stillKnown := evalZombieStillOn(ctx, pool, c.orgID, c.clusterUUID, namespaces)
	// #1170 (S09-03): the API read is corroborating context for a WRITE. On
	// the still-known-but-off path this candidate is silent, so the read below
	// was one org-prefix scan of hosted_api_bucket_rollups per idle candidate
	// per hourly cycle for nothing. The early-out is above it now; the
	// !stillKnown path still needs the evidence.
	if stillKnown && !stillOn {
		return false, nil
	}
	api := zombieAPIMaxDaily(ctx, pool, c.orgID, c.clusterUUID, c.hcID, windowStart, windowEnd, time.Duration(p.HMinDataMinutes)*time.Minute)
	if !stillKnown {
		// Digests absent: snapshot + idle without CP proof — medium.
		if err := writeZombieAdvisory(ctx, pool, c.orgID, c.hcID, c.clusterUUID, peak, int64(p.ZombieIdleCPUFloorMC), 0, api, "medium", windowStart, windowEnd, p); err != nil {
			return false, err
		}
		return true, nil
	}
	if err := writeZombieAdvisory(ctx, pool, c.orgID, c.hcID, c.clusterUUID, peak, int64(p.ZombieIdleCPUFloorMC), cpReq, api, "high", windowStart, windowEnd, p); err != nil {
		return false, err
	}
	return true, nil
}

// zombieIncarnationBound converts an incarnation's first observation into the
// first day whose idle evidence can belong to it (#1069). The observation day
// itself is excluded: a recreate can land mid-day, and the digest key carries
// no incarnation, so that day's row may hold the predecessor's samples.
func zombieIncarnationBound(start time.Time) time.Time {
	if start.IsZero() {
		return time.Time{}
	}
	u := start.UTC()
	return time.Date(u.Year(), u.Month(), u.Day(), 0, 0, 0, 0, time.UTC).AddDate(0, 0, 1)
}

// RunZombieCycle evaluates idle evidence for every HC with daily
// windows and writes review_unused_hosted_cluster advisories. Daily
// window rows (midnight UTC boundaries) refresh in place on hourly
// reruns. Shares the sweep, metrics, and never-fail-on-evidence
// contract. Never fails on evidence problems — those are silence.
func RunZombieCycle(ctx context.Context, pool *pgxpool.Pool) (fired int, err error) {
	windowEnd := time.Now().UTC().Truncate(24 * time.Hour)
	snapshotCutoff := time.Now().UTC().Add(-time.Duration(zombieSnapshotFreshHours) * time.Hour)
	cands, err := enumerateZombieCandidates(ctx, pool, snapshotCutoff)
	if err != nil {
		if pgrec.IsUndefinedTable(err) {
			logging.GetLogger().Warnf("correlator: zombie tables unavailable (pre-migration, skipping): %v", err)
			return 0, nil
		}
		return 0, err
	}
	for _, c := range cands {
		if err := ctx.Err(); err != nil {
			return fired, err
		}
		p := policyForOrg(ctx, pool, c.orgID)
		// Idle window is tenant-tunable (const-lock overturn, #674);
		// clamp to sane bounds (validation guarantees 1-90, belt and
		// suspenders against direct Policy construction).
		idleWindow := p.ZombieIdleWindowDays
		if idleWindow < 1 || idleWindow > 90 {
			idleWindow = zombieWindowDays
		}
		windowStart := windowEnd.AddDate(0, 0, -idleWindow)
		ok, err := evaluateZombieForHC(ctx, pool, c, windowStart, windowEnd, p)
		if err != nil {
			logging.ForOrg(c.orgID, c.hcID).Warnf("correlator: zombie evaluation failed, silent: %v", err)
			continue
		}
		if ok {
			fired++
		}
	}
	return fired, nil
}
