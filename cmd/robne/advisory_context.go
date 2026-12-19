package main

import (
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/redhatinsights/ros-ocp-backend/librobne/advisory"
	"github.com/redhatinsights/ros-ocp-backend/librobne/csv"
	"github.com/redhatinsights/ros-ocp-backend/librobne/pgrec"
	"github.com/redhatinsights/ros-ocp-backend/librobne/topology"
	"github.com/redhatinsights/ros-ocp-backend/librobne/types"
)

// zombieContextScope is one management cluster's association inputs.
// It is local to loadAdvisoryContext; only the selected scope reaches fileLoad.
type zombieContextScope struct {
	snapshots []pgrec.SnapshotRow
	digests   []types.KeyedDigest
}

// loadAdvisoryContext loads the extra --input payloads and extracts the
// cross-cluster facts the W8 sleep advisory needs, joined on the primary
// cluster's identity (#721, option d — the design record and the deferred
// generalizations live on #721/#725).
//
// Per-payload consistency: each context payload's manifest must match its
// own CSVs (the W1-review guard, applied per load — the same trap the
// primary enforces). A context payload never scopes the primary's
// guardrails; only these explicit joins consume it.
//
// #722 extends the captured facts beyond tier + worker nodes: the
// management digests (the still-on leg), the association namespaces, the
// NodePool rows (the short lane's parked gate), the SLO rows (API
// context), and the snapshot freshness — all anticipated by ADR-0350's
// "context payloads can carry any CSV kind".
func loadAdvisoryContext(fl *fileLoad, _ commonFlags, extraInputs []string, primaryClusterID string) error {
	var latestObserved string
	// Zombie association is per management cluster (#1167): snapshots and
	// still-on digests from one farm must never resolve or corroborate
	// another farm's hosted cluster. Scopes without a manifest cluster_id
	// cannot prove an association and are not accumulated.
	zombieScopes := map[string]*zombieContextScope{}
	for _, in := range extraInputs {
		if isPostgresURL(in) {
			return fmt.Errorf("context --input %q: a postgres:// URL is valid only as the first (primary) input", in)
		}
		if _, err := os.Stat(in); err != nil {
			return fmt.Errorf("context --input %q: %w", in, err)
		}
		loaded, err := csv.Load(in)
		if err != nil {
			return fmt.Errorf("context --input %q: %w", in, err)
		}
		// Per-payload guard: the context manifest must agree with the
		// cluster identity its own rows carry (empty either side skips —
		// a topology-only payload has no cluster-bearing CSVs).
		if m := loaded.Manifest; m != nil && m.ClusterUUID != "" {
			if rowsID, rerr := resolveClusterIDFromLoad(fl.cfg, loaded); rerr == nil && rowsID != "" &&
				!strings.EqualFold(m.ClusterUUID, rowsID) {
				return fmt.Errorf("context --input %q: manifest cluster_id %q does not match payload cluster %q",
					in, m.ClusterUUID, rowsID)
			}
		}

		// Zombie scope: every snapshot entry is association input for the
		// management cluster that observed it, before any primary filter.
		var zscope *zombieContextScope
		if m := loaded.Manifest; m != nil && m.ClusterUUID != "" {
			key := strings.ToLower(m.ClusterUUID)
			zscope = zombieScopes[key]
			if zscope == nil {
				zscope = &zombieContextScope{}
				zombieScopes[key] = zscope
			}
			for _, e := range m.Topology.HCPSnapshot {
				zscope.snapshots = append(zscope.snapshots, snapshotRowFromTopology(e))
			}
		}

		// Tier (latest-wins over the topology entries naming the primary).
		if m := loaded.Manifest; m != nil {
			for _, e := range m.Topology.HCPSnapshot {
				if e.HostedClusterID != primaryClusterID || !e.Complete {
					continue
				}
				if e.ObservedAt >= latestObserved {
					latestObserved = e.ObservedAt
					fl.hcTier = e.HcTier
					fl.hcContextLoaded = true
				}
				// Association namespaces (#621 map, offline slice): the
				// complete entries pinning this HC.
				if e.HCPNamespace != "" {
					fl.hcAssocNamespaces = appendUniqueString(fl.hcAssocNamespaces, e.HCPNamespace)
					fl.hcContextLoaded = true
				}
				// Snapshot observation (the #723 window proof): track the
				// latest complete observation and the strict incarnation
				// rule — every complete entry for this HC must name one
				// HostedCluster UID (a recreated HC fails, not downstream).
				if observed, perr := time.Parse(time.RFC3339, e.ObservedAt); perr == nil {
					if !fl.hcSnapshotSeen {
						fl.hcSnapshotSeen = true
						fl.hcSnapshotConsistent = true
						fl.hcSnapshotUID = e.HcUID
					} else if e.HcUID != "" && e.HcUID != fl.hcSnapshotUID {
						fl.hcSnapshotConsistent = false
					}
					if observed.After(fl.hcSnapshotObserved) {
						fl.hcSnapshotObserved = observed
					}
				}
			}
		}

		// Worker nodes: latest spec_replicas per pool for this HC.
		latest := map[string]int64{}
		for _, r := range loaded.NodepoolRows {
			if r.HCClusterID != primaryClusterID {
				continue
			}
			if prev, ok := latest[r.PoolName]; !ok || !r.CollectedAt.IsZero() {
				_ = prev
				latest[r.PoolName] = r.SpecReplicas
			}
			// The short lane consumes the raw rows (per-day parked
			// readings), not just the latest replica sum.
			fl.hcNodepoolRows = append(fl.hcNodepoolRows, r)
		}
		var sum int64
		for _, v := range latest {
			sum += v
		}
		if sum > 0 || len(latest) > 0 {
			fl.hcWorkerNodes = int(sum)
			fl.hcContextLoaded = true
		}

		// Management digests (#722 still-on leg): the context payload's
		// container digests, keyed by their own cluster identity — the
		// advisory filters them to the association namespaces.
		if len(loaded.Rows) > 0 {
			digests, _, derr := csv.DailyDigests(loaded.Rows)
			if derr != nil {
				return fmt.Errorf("context --input %q: %w", in, derr)
			}
			fl.hcContextDigests = append(fl.hcContextDigests, digests...)
			if zscope != nil {
				zscope.digests = append(zscope.digests, digests...)
			}
		}

		// SLO rows (API context; #723's H leg): identity-joined on
		// hc_cluster_id inside the advisory, so context rows for other
		// HCs are invisible by design.
		fl.sloRows = append(fl.sloRows, loaded.SLORows...)
	}
	selectZombieScope(fl, zombieScopes, primaryClusterID)
	return nil
}

// snapshotRowFromTopology converts a manifest topology entry into the
// persisted-snapshot shape the shared resolver consumes. Unparseable or
// empty timestamps become zero time (unknown), never an error.
func snapshotRowFromTopology(e topology.HCPSnapshotEntry) pgrec.SnapshotRow {
	return pgrec.SnapshotRow{
		HCPNamespace:     e.HCPNamespace,
		HostedClusterID:  e.HostedClusterID,
		HcUID:            e.HcUID,
		HcpUID:           e.HcpUID,
		NamespaceUID:     e.NamespaceUID,
		NamespaceCreated: parseTopologyTime(e.NamespaceCreatedAt),
		ObservedAt:       parseTopologyTime(e.ObservedAt),
		Complete:         e.Complete,
		Diagnostics:      e.Diagnostics,
		HcTier:           e.HcTier,
	}
}

func parseTopologyTime(s string) time.Time {
	if s == "" {
		return time.Time{}
	}
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return time.Time{}
	}
	return t.UTC()
}

// scopeHasFreshPrimary applies the service's candidate rule: a management
// scope is a candidate when any complete snapshot names the primary and was
// observed within ZombieSnapshotFreshHours of the run's now.
func scopeHasFreshPrimary(snaps []pgrec.SnapshotRow, primaryClusterID string, now time.Time) bool {
	if now.IsZero() {
		return false
	}
	cutoff := now.Add(-advisory.ZombieSnapshotFreshHours * time.Hour)
	for _, s := range snaps {
		if s.Complete && s.HostedClusterID == primaryClusterID && s.ObservedAt.After(cutoff) {
			return true
		}
	}
	return false
}

// selectZombieScope resolves the primary's association inside exactly one
// management scope. Zero candidates is no evidence; multiple candidates are
// ambiguous and fail closed rather than choosing by map/input order.
func selectZombieScope(fl *fileLoad, scopes map[string]*zombieContextScope, primaryClusterID string) {
	// Clear first so a repeated call can never retain a prior selection.
	fl.hcSnapshotFresh = false
	fl.hcZombieContextDigests = nil
	fl.hcZombieAssocNamespaces = nil
	fl.hcZombieAssocMapNonEmpty = false

	var selected *zombieContextScope
	for _, scope := range scopes {
		if !scopeHasFreshPrimary(scope.snapshots, primaryClusterID, fl.now) {
			continue
		}
		if selected != nil {
			// More than one management scope proves the primary: the
			// service cannot disambiguate, so neither may the CLI.
			fl.hcSnapshotFresh = false
			fl.hcZombieContextDigests = nil
			fl.hcZombieAssocNamespaces = nil
			fl.hcZombieAssocMapNonEmpty = false
			return
		}
		selected = scope
	}
	if selected == nil {
		return
	}

	assoc := pgrec.ResolveHCAssociation(selected.snapshots)
	fl.hcZombieAssocMapNonEmpty = len(assoc) > 0
	for ns, hc := range assoc {
		if hc == primaryClusterID {
			fl.hcZombieAssocNamespaces = append(fl.hcZombieAssocNamespaces, ns)
		}
	}
	sort.Strings(fl.hcZombieAssocNamespaces)
	fl.hcZombieContextDigests = append(fl.hcZombieContextDigests, selected.digests...)
	fl.hcSnapshotFresh = true
}

func appendUniqueString(dst []string, v string) []string {
	for _, e := range dst {
		if e == v {
			return dst
		}
	}
	return append(dst, v)
}

// sleepCandidateWithCoverage is a test seam. Production always uses the
// shared builder; tests replace it to prove the caller gate runs first.
var sleepCandidateWithCoverage = advisory.SleepCandidateWithCoverage

// computeSleepAdvisory runs the W8 sleep-candidate evaluation over the
// primary's evidence legs and the loaded context facts (#721, #760). Silence
// on any missing input mirrors the server's never-fail-on-evidence posture:
// no schedule, no context facts, or no evidence legs means no advisory row —
// never an error.
func computeSleepAdvisory(fl fileLoad) []advisory.Advisory {
	if !fl.bhEnabled || !fl.hcContextLoaded || fl.hcTier != advisory.TierNonProd {
		return nil
	}
	if len(fl.sleepBHLegs) == 0 || len(fl.sleepOffLegs) == 0 {
		return nil
	}
	pol := sleepPolicyFromYAML(fl.cfg.SleepAdvisory)
	syncedExact, syncedPrefixes := platformExclusionsFromYAML(fl.cfg.SleepAdvisory)
	sums := advisory.SleepSumsAll(fl.sleepBHLegs, fl.sleepOffLegs, fl.sleepOffLegacyLegs)
	// #827: the coverage input — per-leg observed hours, MIN over
	// containers. Computed by the CSV path from raw rows; read from the
	// hours columns by the DB path. Empty map = no coverage info
	// anywhere (legacy rows) — the floor skips those pairs.
	// #831/#847: attestation rides LegCoverage.Attested — the CSV path
	// builds it true (split and evaluation share fl.bhSchedule); the DB
	// path AND-collapses the rows' fingerprints in the coverage assembly.
	// The gate is user-workload-scoped in the advisory (the server's
	// shape) — a stale platform row never silences user evidence.
	got := sleepCandidateWithCoverage(
		fl.clusterID, fl.hcTier, sums, fl.sleepCoverage, fl.bhSchedule, pol,
		fl.hcWorkerNodes, syncedExact, syncedPrefixes, fl.now)
	if got == nil {
		return nil
	}
	return []advisory.Advisory{*got}
}

// computeZombieAdvisory runs the W3 unused-hosted-cluster evaluation over
// the primary's hosted digests and the loaded context facts (#722). Both
// lanes evaluate independently (standard 14d + pool-zero short); silence
// on any missing input mirrors the server's never-fail-on-evidence
// posture — no fresh snapshot or no digests means no advisory row, never
// an error.
//
// An empty namespace list for the primary is NOT silence (#1014): with a
// non-empty association map the server hands the empty slice to
// evalZombieStillOn and fires medium. The two caller-level guards here are
// the server's own: hcZombieAssocMapNonEmpty is evaluateZombieForHC's
// len(hcMap) > 0 check, and the per-HC emptiness is decided inside
// evaluateZombieLanes. Both association and digests come from the one
// selected management scope (#1167) — never pooled across farms.
func computeZombieAdvisory(fl fileLoad) []advisory.Advisory {
	if !fl.hcSnapshotFresh || len(fl.containerDigests) == 0 || !fl.hcZombieAssocMapNonEmpty {
		return nil
	}
	syncedExact, syncedPrefixes := splitPlatformNamespaces(zombiePlatformEntries(fl))
	in := advisory.ZombieInput{
		HcID:            fl.clusterID,
		Now:             fl.now,
		HostedDigests:   fl.containerDigests,
		HostedBHDigests: fl.containerBHDigests,
		MgmtDigests:     fl.hcZombieContextDigests,
		AssocNamespaces: fl.hcZombieAssocNamespaces,
		SnapshotFresh:   fl.hcSnapshotFresh,
		NodepoolRows:    fl.hcNodepoolRows,
		SLORows:         fl.sloRows,
		Policy:          zombiePolicyFromYAML(fl.cfg.ZombieAdvisory),
		SyncedExact:     syncedExact,
		SyncedPrefixes:  syncedPrefixes,
	}
	var out []advisory.Advisory
	if got := advisory.EvaluateZombieStandard(in); got != nil {
		out = append(out, *got)
	}
	if got := advisory.EvaluateZombieShort(in); got != nil {
		out = append(out, *got)
	}
	return out
}

// zombiePlatformEntries resolves the synced exclusions from the zombie
// section, falling back to the sleep section's entries (one shared
// cost-groups push serves the whole family).
func zombiePlatformEntries(fl fileLoad) []string {
	if fl.cfg.ZombieAdvisory != nil && len(fl.cfg.ZombieAdvisory.PlatformNamespaces) > 0 {
		return fl.cfg.ZombieAdvisory.PlatformNamespaces
	}
	if fl.cfg.SleepAdvisory != nil {
		return fl.cfg.SleepAdvisory.PlatformNamespaces
	}
	return nil
}

// computeHeadroomAdvisory runs the W2 headroom evaluation (#723): the H
// leg over the SLO rows identity-joined to the primary, the C leg over
// the context payload's management digests on the association
// namespaces, the N leg over the node recommendations robne itself
// computes, and the window proof over the context snapshot. Silence on
// any missing input mirrors the server's never-fail-on-evidence posture.
func computeHeadroomAdvisory(fl fileLoad) []advisory.Advisory {
	if len(fl.sloRows) == 0 || !fl.hcSnapshotSeen || len(fl.hcAssocNamespaces) == 0 {
		return nil
	}
	// The N leg reads the computed node recommendations (fresh by
	// construction — this run computed them from the loaded payload).
	nodeRecs := recommendNodes(fl)
	var codes []int16
	for _, r := range nodeRecs {
		codes = append(codes, r.NotificationCodes...)
	}
	in := advisory.HeadroomInput{
		HcID:               fl.clusterID,
		Now:                fl.now,
		SLORows:            fl.sloRows,
		MgmtDigests:        fl.hcContextDigests,
		AssocNamespaces:    fl.hcAssocNamespaces,
		NodeNotifications:  codes,
		NodeRecsExist:      len(nodeRecs) > 0,
		SnapshotObserved:   fl.hcSnapshotObserved,
		SnapshotConsistent: fl.hcSnapshotConsistent,
		Policy:             headroomPolicyFromYAML(fl.cfg.HeadroomAdvisory),
	}
	if got := advisory.EvaluateHeadroom(in); got != nil {
		return []advisory.Advisory{*got}
	}
	return nil
}

// computeAPITaxAdvisory runs the W5 webhook evaluation (#724) over the
// primary payload's api-tax rows — the run's cluster identity (a
// management-plane webhook serves N hosted clusters; naming one would be
// misattribution, so the advisory carries an empty hosted_cluster_id).
// The window shares the headroom rule's hours (the server's shared
// HWindowHours knob); the thresholds are consts, not knobs.
func computeAPITaxAdvisory(fl fileLoad) []advisory.Advisory {
	if len(fl.apiTaxRows) == 0 {
		return nil
	}
	pol := headroomPolicyFromYAML(fl.cfg.HeadroomAdvisory)
	windowEnd := fl.now.UTC().Truncate(time.Hour)
	windowStart := windowEnd.Add(-time.Duration(pol.HWindowHours) * time.Hour)
	if got := advisory.EvaluateAPITax(fl.apiTaxRows, windowStart, windowEnd, time.Duration(advisory.HeadroomMinDataMinutes)*time.Minute); got != nil {
		return []advisory.Advisory{*got}
	}
	return nil
}

// sortAdvisoryOut orders output deterministically (by HC then verdict).
func sortAdvisoryOut(a []advisory.Advisory) {
	sort.Slice(a, func(i, j int) bool {
		if a[i].HostedClusterID != a[j].HostedClusterID {
			return a[i].HostedClusterID < a[j].HostedClusterID
		}
		return a[i].Verdict < a[j].Verdict
	})
}
