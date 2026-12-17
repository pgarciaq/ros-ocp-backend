package api_test

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/api"
	ros_middleware "github.com/redhatinsights/ros-ocp-backend/internal/api/middleware"
	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	database "github.com/redhatinsights/ros-ocp-backend/internal/db"
	"github.com/redhatinsights/ros-ocp-backend/internal/engine"
	"github.com/redhatinsights/ros-ocp-backend/internal/model"
	_ "github.com/redhatinsights/ros-ocp-backend/internal/plugins/hcp"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
	"github.com/redhatinsights/ros-ocp-backend/librobne/pgrec"
	"github.com/redhatinsights/ros-ocp-backend/librobne/topology"
)

const (
	hcpTestMC1 = "22222222-2222-2222-2222-222222222222"
	hcpTestMC2 = "33333333-3333-3333-3333-333333333333"
	hcpTestMC3 = "44444444-4444-4444-4444-444444444433" // dedicated-topology cluster
	hcpTestMC4 = "55555555-5555-5555-5555-555555555544" // management topology, NULL hcp_namespaces
	hcpTestNS1 = "clusters-hc1"
	hcpTestNS2 = "clusters-hc2"
	hcpTestHC1 = "aaa-11111"
	hcpTestHC2 = "bbb-22222"
)

// seedHCPServerFixtures creates two management clusters with HCP namespaces,
// rec rows (associated + incomplete + app rows), and backing snapshots.
// MC1 serves HC1 (associated etcd + incomplete kas); MC2 serves HC2.
func seedHCPServerFixtures(t *testing.T, pool *pgxpool.Pool, orgID string) {
	t.Helper()
	ctx := context.Background()
	now := time.Now().UTC()

	seedCluster := func(uuid, alias string, namespaces []string) {
		require.NoError(t, pgrec.EnsureIngestClusterRow(ctx, pool, orgID, "src-"+alias, uuid, alias, now))
		require.NoError(t, pgrec.UpdateHCPNamespaces(ctx, pool, orgID, "src-"+alias, uuid, namespaces))
	}
	seedRec := func(clusterUUID, namespace, workload, hc, containerID string, savingsCents int64) {
		hcpSeedRec(t, ctx, pool, orgID, clusterUUID, namespace, workload, hc, containerID, savingsCents)
	}

	seedCluster(hcpTestMC1, "mc1", []string{hcpTestNS1})
	seedCluster(hcpTestMC2, "mc2", []string{hcpTestNS2})
	seedRec(hcpTestMC1, hcpTestNS1, "etcd", hcpTestHC1, "44444444-4444-4444-4444-444444444444", 300000)
	seedRec(hcpTestMC1, hcpTestNS1, "kube-apiserver", "", "55555555-5555-5555-5555-555555555555", 0)
	seedRec(hcpTestMC1, "tenant-app", "web", "", "66666666-6666-6666-6666-666666666666", 0)
	seedRec(hcpTestMC2, hcpTestNS2, "etcd", hcpTestHC2, "77777777-7777-7777-7777-777777777777", 150000)

	snap := func(ns, hc string) topology.HCPSnapshotEntry {
		return topology.HCPSnapshotEntry{
			HCPNamespace: ns, HostedClusterID: hc, HcUID: "uid-" + hc,
			ObservedAt: now.Format(time.RFC3339), Complete: true,
		}
	}
	require.NoError(t, pgrec.UpsertHCPSnapshots(ctx, pool, orgID, hcpTestMC1, "m-hcp-1",
		[]topology.HCPSnapshotEntry{snap(hcpTestNS1, hcpTestHC1)}))
	require.NoError(t, pgrec.UpsertHCPSnapshots(ctx, pool, orgID, hcpTestMC2, "m-hcp-2",
		[]topology.HCPSnapshotEntry{snap(hcpTestNS2, hcpTestHC2)}))
}

// hcpTestEcho builds the contract-style app with optional fixed RBAC perms.
// Empty perms + disabled RBAC (test default) means full access.
func hcpTestEcho(perms map[string][]string) *echo.Echo {
	e := echo.New()
	v1 := e.Group("/api/cost-management/v1")
	v1.Use(ros_middleware.Identity)
	if perms != nil {
		v1.Use(func(next echo.HandlerFunc) echo.HandlerFunc {
			return func(c echo.Context) error {
				c.Set("user.permissions", perms)
				return next(c)
			}
		})
	}
	api.RegisterV1RoutesForTest(v1, nil)
	return e
}

func hcpGET(t *testing.T, e *echo.Echo, identityHeader, path string) (int, map[string]interface{}) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Header.Set("X-Rh-Identity", identityHeader)
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	var body map[string]interface{}
	if rec.Code == http.StatusOK {
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body), "body: %s", rec.Body.String())
	}
	return rec.Code, body
}

func hcpDataItems(t *testing.T, body map[string]interface{}) []interface{} {
	t.Helper()
	raw, ok := body["data"]
	require.True(t, ok, "response must have data key: %v", body)
	if raw == nil {
		return []interface{}{}
	}
	data, ok := raw.([]interface{})
	require.True(t, ok, "data must be an array: %v", body)
	return data
}

// TestHCPList_ServesOnlyHCPNamespaces proves row-scope: associated rows carry
// the frozen ID, unassociated HCP rows show incomplete:true, app-namespace
// rows never appear — with adversarial same workload names across scopes.
func TestHCPList_ServesOnlyHCPNamespaces(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	orgID := testutil.TestOrgID + "-hcp-list"
	database.DB = testutil.OpenTestGORM(pool)
	database.Pool = pool
	t.Cleanup(func() { database.DB = nil; database.Pool = nil })
	seedHCPServerFixtures(t, pool, orgID)

	e := hcpTestEcho(nil)
	code, body := hcpGET(t, e, makeIdentityHeader(orgID),
		"/api/cost-management/v1/recommendations/openshift/hcp?limit=50")
	require.Equal(t, http.StatusOK, code, "body: %v", body)

	byWorkload := map[string]map[string]interface{}{}
	for _, item := range hcpDataItems(t, body) {
		m := item.(map[string]interface{})
		byWorkload[m["workload"].(string)] = m
	}
	require.Contains(t, byWorkload, "etcd", "associated HCP row must appear")
	assert.Equal(t, hcpTestHC1, byWorkload["etcd"]["hosted_cluster_id"])
	require.Contains(t, byWorkload, "kube-apiserver", "unassociated HCP row must appear")
	assert.Equal(t, true, byWorkload["kube-apiserver"]["incomplete"], "unassociated HCP rows show incomplete:true")
	assert.NotContains(t, byWorkload["kube-apiserver"], "hosted_cluster_id", "empty IDs must omit the field")
	assert.NotContains(t, byWorkload, "web", "app-namespace rows must never appear on the HCP surface")
}

// TestHCPList_ClusterAliasFromClustersTable proves the farm column reads
// the friendly alias: seeded clusters carry aliases ("mc1"/"mc2"), so rows
// must show them — not the hardcoded UUID fallback. The orphan cluster (in
// scope via snapshot, no clusters row) must fall back to its UUID, and
// distinct aliases per cluster defeat constant/collision masking.
func TestHCPList_ClusterAliasFromClustersTable(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	orgID := testutil.TestOrgID + "-hcp-alias"
	database.DB = testutil.OpenTestGORM(pool)
	database.Pool = pool
	t.Cleanup(func() { database.DB = nil; database.Pool = nil })
	seedHCPServerFixtures(t, pool, orgID)

	orphanUUID := "99999999-9999-9999-9999-999999999999"
	orphanNS := "orphan-hc-ns"
	ctx := context.Background()
	now := time.Now().UTC()
	require.NoError(t, pgrec.UpsertHCPSnapshots(ctx, pool, orgID, orphanUUID, "m-hcp-orphan",
		[]topology.HCPSnapshotEntry{{
			HCPNamespace: orphanNS, HostedClusterID: "orphan-hc",
			HcUID:      "uid-orphan-hc",
			ObservedAt: now.Format(time.RFC3339), Complete: true,
		}}))
	_, err := pool.Exec(ctx, `
		INSERT INTO recommendation_sets (
			org_id, cluster_uuid, namespace, workload, workload_type,
			container_name, term, engine, stale, updated_at,
			container_id, monitoring_start_time, monitoring_end_time
		) VALUES ($1, $2, $3, 'orphan-wl', 'deployment', 'orphan-wl',
			'short', 'cost', false, now(),
			'88888888-8888-8888-8888-888888888888',
			$4, $5)
		ON CONFLICT DO NOTHING`,
		orgID, orphanUUID, orphanNS,
		monthToDateRecent(25*time.Hour), monthToDateRecent(time.Hour))
	require.NoError(t, err)

	e := hcpTestEcho(nil)
	code, body := hcpGET(t, e, makeIdentityHeader(orgID),
		"/api/cost-management/v1/recommendations/openshift/hcp?limit=50")
	require.Equal(t, http.StatusOK, code, "body: %v", body)

	byWorkload := map[string][]map[string]interface{}{}
	for _, item := range hcpDataItems(t, body) {
		m := item.(map[string]interface{})
		w := m["workload"].(string)
		byWorkload[w] = append(byWorkload[w], m)
	}
	// Seeded aliases must surface (pre-fix: UUID — the hardcoded read path),
	// distinct per cluster (not a shared constant).
	require.Contains(t, byWorkload, "etcd")
	etcdAliases := map[string]bool{}
	for _, m := range byWorkload["etcd"] {
		alias, _ := m["cluster_alias"].(string)
		etcdAliases[alias] = true
	}
	assert.True(t, etcdAliases["mc1"], "mc1 rows must show alias mc1, got %v", etcdAliases)
	assert.True(t, etcdAliases["mc2"], "mc2 rows must show alias mc2, got %v", etcdAliases)
	// Orphan (no clusters row) falls back to UUID, never errors.
	require.Contains(t, byWorkload, "orphan-wl")
	require.Len(t, byWorkload["orphan-wl"], 1)
	assert.Equal(t, orphanUUID, byWorkload["orphan-wl"][0]["cluster_alias"])
}

// TestHCPList_FilterNarrows proves filter[hosted_cluster_id] narrows to one
// HC and unknown IDs return empty (200, not 404).
func TestHCPList_FilterNarrows(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	orgID := testutil.TestOrgID + "-hcp-filter"
	database.DB = testutil.OpenTestGORM(pool)
	database.Pool = pool
	t.Cleanup(func() { database.DB = nil; database.Pool = nil })
	seedHCPServerFixtures(t, pool, orgID)

	e := hcpTestEcho(nil)
	code, body := hcpGET(t, e, makeIdentityHeader(orgID),
		"/api/cost-management/v1/recommendations/openshift/hcp?limit=50&filter[hosted_cluster_id]="+hcpTestHC2)
	require.Equal(t, http.StatusOK, code)
	items := hcpDataItems(t, body)
	require.Len(t, items, 1)
	assert.Equal(t, hcpTestHC2, items[0].(map[string]interface{})["hosted_cluster_id"])

	code, body = hcpGET(t, e, makeIdentityHeader(orgID),
		"/api/cost-management/v1/recommendations/openshift/hcp?limit=50&filter[hosted_cluster_id]=no-such-hc")
	require.Equal(t, http.StatusOK, code)
	assert.Empty(t, hcpDataItems(t, body), "unknown HC IDs return empty, never an error")
}

// TestHCPList_TermProjectionSynthesizesVariants proves #651: list rows carry
// all six term/engine variants (classic sibling fan-out), so term/engine
// projection is display-side. Medium-term data must be present even though
// keys collapse on short/cost — pre-fan-out rows carried short/cost only.
func TestHCPList_TermProjectionSynthesizesVariants(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	orgID := testutil.TestOrgID + "-hcp-projection"
	database.DB = testutil.OpenTestGORM(pool)
	database.Pool = pool
	t.Cleanup(func() { database.DB = nil; database.Pool = nil })
	seedHCPServerFixtures(t, pool, orgID)

	e := hcpTestEcho(nil)
	// Filters tolerated (no 400) and ignored at DB level: same rows back.
	for _, query := range []string{
		"/api/cost-management/v1/recommendations/openshift/hcp?limit=50",
		"/api/cost-management/v1/recommendations/openshift/hcp?limit=50&filter[term]=medium_term&filter[engine]=cost",
	} {
		code, body := hcpGET(t, e, makeIdentityHeader(orgID), query)
		require.Equal(t, http.StatusOK, code, "body: %v", body)
		items := hcpDataItems(t, body)
		require.Len(t, items, 3, "associated + incomplete rows regardless of projection")
		for _, item := range items {
			m := item.(map[string]interface{})
			recs, ok := m["recommendations"].(map[string]interface{})
			require.True(t, ok, "row must carry recommendations: %v", m)
			terms, ok := recs["recommendation_terms"].(map[string]interface{})
			require.True(t, ok, "row must carry recommendation_terms: %v", recs)
			medium, ok := terms["medium_term"].(map[string]interface{})
			require.True(t, ok, "sibling fan-out must synthesize medium_term: %v", terms)
			engines, ok := medium["recommendation_engines"].(map[string]interface{})
			require.True(t, ok)
			cost, ok := engines["cost"].(map[string]interface{})
			require.True(t, ok, "medium cost engine must be present: %v", engines)
			_, hasConfig := cost["config"]
			assert.True(t, hasConfig, "medium cost engine must have config: %v", cost)
			// #637: user-friendly units matching the native container tab.
			cfg, ok := cost["config"].(map[string]interface{})
			require.True(t, ok)
			for _, side := range []string{"requests", "limits"} {
				sideMap, ok := cfg[side].(map[string]interface{})
				if !ok {
					continue
				}
				if mem, ok := sideMap["memory"].(map[string]interface{}); ok {
					assert.Equal(t, "MiB", mem["format"], "memory must render MiB, not bytes")
				}
				if cpu, ok := sideMap["cpu"].(map[string]interface{}); ok {
					assert.Equal(t, "cores", cpu["format"], "cpu must carry cores suffix")
				}
			}
		}
	}
}

// TestHCPList_TrueUnitsFalseKeepsK8sStyle locks the explicit opt-out:
// ?true-units=false keeps k8s canonical formats (Mi/bare) even though the
// HCP default is friendly (ParseUnitParams returns setk8sUnits = !trueUnits).
func TestHCPList_TrueUnitsFalseKeepsK8sStyle(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	orgID := testutil.TestOrgID + "-hcp-units"
	database.DB = testutil.OpenTestGORM(pool)
	database.Pool = pool
	t.Cleanup(func() { database.DB = nil; database.Pool = nil })
	seedHCPServerFixtures(t, pool, orgID)

	e := hcpTestEcho(nil)
	code, body := hcpGET(t, e, makeIdentityHeader(orgID),
		"/api/cost-management/v1/recommendations/openshift/hcp?limit=5&filter[term]=medium_term&filter[engine]=cost&true-units=false")
	require.Equal(t, http.StatusOK, code, "body: %v", body)
	items := hcpDataItems(t, body)
	require.NotEmpty(t, items)
	m := items[0].(map[string]interface{})
	recs := m["recommendations"].(map[string]interface{})
	medium := recs["recommendation_terms"].(map[string]interface{})["medium_term"].(map[string]interface{})
	cost := medium["recommendation_engines"].(map[string]interface{})["cost"].(map[string]interface{})
	cfg := cost["config"].(map[string]interface{})
	req := cfg["requests"].(map[string]interface{})
	assert.Equal(t, "Mi", req["memory"].(map[string]interface{})["format"])
	assert.Equal(t, "", req["cpu"].(map[string]interface{})["format"])
}

// TestHCPList_CSVExpandsVariants proves the fan-out reaches CSV: one data row
// per term/engine variant (3 containers x 6 variants), mirroring classic.
func TestHCPList_CSVExpandsVariants(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	orgID := testutil.TestOrgID + "-hcp-projection-csv"
	database.DB = testutil.OpenTestGORM(pool)
	database.Pool = pool
	t.Cleanup(func() { database.DB = nil; database.Pool = nil })
	seedHCPServerFixtures(t, pool, orgID)

	e := hcpTestEcho(nil)
	req := httptest.NewRequest(http.MethodGet,
		"/api/cost-management/v1/recommendations/openshift/hcp?limit=50&format=csv", nil)
	req.Header.Set("X-Rh-Identity", makeIdentityHeader(orgID))
	req.Header.Set("Accept", "text/csv")
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)
	lines := strings.Split(strings.TrimSpace(rec.Body.String()), "\n")
	require.Greater(t, len(lines), 4, "CSV must expand variants, not stream pinned rows only")
	assert.Equal(t, 19, len(lines), "header + 3 containers x 6 variants")
}

// TestHCPList_GroupByNamespaceCounts proves the namespace rollup for the
// Management sub-tab: per-namespace counts over ALL in-scope rows —
// associated, unassociated (kube-apiserver), but never app rows — plus
// summed savings rendered as MoneyAmount. Hand-computed SUM fixture.
func TestHCPList_GroupByNamespaceCounts(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	orgID := testutil.TestOrgID + "-hcp-group-ns"
	database.DB = testutil.OpenTestGORM(pool)
	database.Pool = pool
	t.Cleanup(func() { database.DB = nil; database.Pool = nil })
	seedHCPServerFixtures(t, pool, orgID)

	e := hcpTestEcho(nil)
	code, body := hcpGET(t, e, makeIdentityHeader(orgID),
		"/api/cost-management/v1/recommendations/openshift/hcp?group_by[namespace]=*")
	require.Equal(t, http.StatusOK, code, "body: %v", body)
	items := hcpDataItems(t, body)
	require.Len(t, items, 2, "exactly the two HCP namespaces; app rows excluded, nothing merged")
	byNS := map[string]map[string]interface{}{}
	for _, item := range items {
		m := item.(map[string]interface{})
		byNS[m["namespace"].(string)] = m
	}
	require.Contains(t, byNS, hcpTestNS1)
	require.Contains(t, byNS, hcpTestNS2)
	// NS1: etcd (assoc, 300000) + kube-apiserver (unassoc, 0) = 2 rows, $3000.00.
	assert.Equal(t, float64(2), byNS[hcpTestNS1]["count"])
	sav1 := byNS[hcpTestNS1]["estimated_savings"].(map[string]interface{})
	assert.Equal(t, "3000.00", sav1["value"])
	assert.Equal(t, "USD", sav1["units"])
	// NS2: etcd (assoc, 150000) = 1 row, $1500.00.
	assert.Equal(t, float64(1), byNS[hcpTestNS2]["count"])
	sav2 := byNS[hcpTestNS2]["estimated_savings"].(map[string]interface{})
	assert.Equal(t, "1500.00", sav2["value"])
	assert.Equal(t, "USD", sav2["units"])
	meta := body["meta"].(map[string]interface{})
	assert.Equal(t, "USD", meta["currency"])
}

// TestHCPList_GroupByCounts proves the grouped rollup: per-HC counts over
// associated rows only (unassociated + app rows excluded), plus summed
// savings rendered as MoneyAmount in display currency.
func TestHCPList_GroupByCounts(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	orgID := testutil.TestOrgID + "-hcp-group"
	database.DB = testutil.OpenTestGORM(pool)
	database.Pool = pool
	t.Cleanup(func() { database.DB = nil; database.Pool = nil })
	seedHCPServerFixtures(t, pool, orgID)

	e := hcpTestEcho(nil)
	code, body := hcpGET(t, e, makeIdentityHeader(orgID),
		"/api/cost-management/v1/recommendations/openshift/hcp?group_by[hosted_cluster_id]=*")
	require.Equal(t, http.StatusOK, code, "body: %v", body)
	items := hcpDataItems(t, body)
	require.Len(t, items, 2, "exactly the two associated HCs; nothing unassociated")
	byHC := map[string]map[string]interface{}{}
	for _, item := range items {
		m := item.(map[string]interface{})
		byHC[m["hosted_cluster_id"].(string)] = m
	}
	require.Contains(t, byHC, hcpTestHC1)
	require.Contains(t, byHC, hcpTestHC2)
	assert.Equal(t, float64(1), byHC[hcpTestHC1]["count"])
	assert.Equal(t, float64(1), byHC[hcpTestHC2]["count"])
	// Seeded pinned cents: HC1 etcd 300000 ($3000.00), HC2 etcd 150000 ($1500.00).
	sav1 := byHC[hcpTestHC1]["estimated_savings"].(map[string]interface{})
	assert.Equal(t, "3000.00", sav1["value"])
	assert.Equal(t, "USD", sav1["units"])
	sav2 := byHC[hcpTestHC2]["estimated_savings"].(map[string]interface{})
	assert.Equal(t, "1500.00", sav2["value"])
	assert.Equal(t, "USD", sav2["units"])
	meta := body["meta"].(map[string]interface{})
	assert.Equal(t, "USD", meta["currency"])
}

// TestHCPList_GroupBySavingsSumsPinnedRows proves the rollup is a SUM over
// pinned (short/cost) rows: a second HC1 container at 100000 cents joins the
// first at 300000 for $4000.00 — not MAX ($3000.00), not all-variant rows
// ($24000.00 had the query forgotten the pinned filter).
func TestHCPList_GroupBySavingsSumsPinnedRows(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	orgID := testutil.TestOrgID + "-hcp-group-sum"
	database.DB = testutil.OpenTestGORM(pool)
	database.Pool = pool
	t.Cleanup(func() { database.DB = nil; database.Pool = nil })
	seedHCPServerFixtures(t, pool, orgID)

	ctx := context.Background()
	for _, te := range [][2]string{
		{"short", "cost"}, {"short", "performance"},
		{"medium", "cost"}, {"medium", "performance"},
		{"long", "cost"}, {"long", "performance"},
	} {
		_, err := pool.Exec(ctx, `
			INSERT INTO recommendation_sets (
				org_id, cluster_uuid, namespace, workload, workload_type,
				container_name, term, engine, stale, updated_at, hosted_cluster_id,
				container_id, monitoring_start_time, monitoring_end_time,
				rec_cpu_request_millicores, rec_memory_request_kib,
				estimated_savings_cents
			) VALUES ($1, $2, $3, $4, 'deployment', $4, $7, $8, false, now(), $5,
				$6,
				$10, $11, 100, 1024, $9)
			ON CONFLICT (org_id, cluster_uuid, namespace, workload, workload_type, container_name, term, engine)
			DO UPDATE SET estimated_savings_cents = EXCLUDED.estimated_savings_cents`,
			orgID, hcpTestMC1, hcpTestNS1, "coredns", hcpTestHC1, "88888888-8888-8888-8888-888888888888", te[0], te[1], 100000,
			monthToDateRecent(25*time.Hour), monthToDateRecent(time.Hour))
		require.NoError(t, err)
	}

	e := hcpTestEcho(nil)
	code, body := hcpGET(t, e, makeIdentityHeader(orgID),
		"/api/cost-management/v1/recommendations/openshift/hcp?group_by[hosted_cluster_id]=*")
	require.Equal(t, http.StatusOK, code, "body: %v", body)
	byHC := map[string]map[string]interface{}{}
	for _, item := range hcpDataItems(t, body) {
		m := item.(map[string]interface{})
		byHC[m["hosted_cluster_id"].(string)] = m
	}
	require.Contains(t, byHC, hcpTestHC1)
	assert.Equal(t, float64(2), byHC[hcpTestHC1]["count"])
	sav := byHC[hcpTestHC1]["estimated_savings"].(map[string]interface{})
	assert.Equal(t, "4000.00", sav["value"], "SUM of pinned rows (300000+100000), not MAX, not all variants")
	assert.Equal(t, "USD", sav["units"])
}

// TestHCPDetail_ScopeGate proves detail serves HCP rows with fields and 404s
// app-namespace IDs (scope enforcement, not just filtering).
func TestHCPDetail_ScopeGate(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	orgID := testutil.TestOrgID + "-hcp-detail"
	database.DB = testutil.OpenTestGORM(pool)
	database.Pool = pool
	t.Cleanup(func() { database.DB = nil; database.Pool = nil })
	seedHCPServerFixtures(t, pool, orgID)

	var etcdID, webID string
	require.NoError(t, pool.QueryRow(context.Background(),
		`SELECT container_id FROM recommendation_sets WHERE org_id = $1 AND cluster_uuid = $2 AND workload = 'etcd'`,
		orgID, hcpTestMC1).Scan(&etcdID))
	require.NoError(t, pool.QueryRow(context.Background(),
		`SELECT container_id FROM recommendation_sets WHERE org_id = $1 AND workload = 'web'`,
		orgID).Scan(&webID))

	e := hcpTestEcho(nil)
	code, body := hcpGET(t, e, makeIdentityHeader(orgID),
		"/api/cost-management/v1/recommendations/openshift/hcp/"+etcdID)
	require.Equal(t, http.StatusOK, code, "body: %v", body)
	assert.Equal(t, hcpTestHC1, body["hosted_cluster_id"])

	req := httptest.NewRequest(http.MethodGet,
		"/api/cost-management/v1/recommendations/openshift/hcp/"+webID, nil)
	req.Header.Set("X-Rh-Identity", makeIdentityHeader(orgID))
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusNotFound, rec.Code, "app-namespace IDs must 404 on the HCP surface")
}

// hcpSeedRec inserts one recommendation row family (all six term/engine
// variants) for a container; shared by the HCP and management-scope fixtures.
func hcpSeedRec(t *testing.T, ctx context.Context, pool *pgxpool.Pool, orgID, clusterUUID, namespace, workload, hc, containerID string, savingsCents int64) {
	t.Helper()
	// Clock discipline: monitoring_end_time must strictly precede the
	// truncated `< now` upper bound the list handlers apply, so back off
	// an hour — seeding exactly now() filters the row back out.
	for _, te := range [][2]string{
		{"short", "cost"}, {"short", "performance"},
		{"medium", "cost"}, {"medium", "performance"},
		{"long", "cost"}, {"long", "performance"},
	} {
		_, err := pool.Exec(ctx, `
			INSERT INTO recommendation_sets (
				org_id, cluster_uuid, namespace, workload, workload_type,
				container_name, term, engine, stale, updated_at, hosted_cluster_id,
				container_id, monitoring_start_time, monitoring_end_time,
				rec_cpu_request_millicores, rec_memory_request_kib,
				estimated_savings_cents
			) VALUES ($1, $2, $3, $4, 'deployment', $4, $7, $8, false, now(), NULLIF($5, ''), $6,
				$10, $11, 100, 1024, $9)
			ON CONFLICT (org_id, cluster_uuid, namespace, workload, workload_type, container_name, term, engine)
			DO UPDATE SET hosted_cluster_id = EXCLUDED.hosted_cluster_id,
				monitoring_start_time = EXCLUDED.monitoring_start_time,
				monitoring_end_time = EXCLUDED.monitoring_end_time,
				estimated_savings_cents = EXCLUDED.estimated_savings_cents`,
			orgID, clusterUUID, namespace, workload, hc, containerID, te[0], te[1], savingsCents,
			monthToDateRecent(25*time.Hour), monthToDateRecent(time.Hour))
		require.NoError(t, err)
	}
}

// seedManagementScopeFixtures extends the HCP fixtures with the management
// scope surface (#694): MC1 management-topped (its hosted NS1 stays
// HCP-only), MC2 hosted, MC3 dedicated, MC4 management with NULL
// hcp_namespaces. Management namespaces carry the same-value savings
// collision (300000 + 300000 cents across pl-b/pl-c) so a MAX or DISTINCT
// regression cannot green the SUM assertion.
func seedManagementScopeFixtures(t *testing.T, pool *pgxpool.Pool, orgID string) {
	t.Helper()
	seedHCPServerFixtures(t, pool, orgID)
	ctx := context.Background()
	now := time.Now().UTC()

	setTopo := func(uuid, alias string, topo topology.ClusterTopology) {
		require.NoError(t, pgrec.UpdateClusterTopology(ctx, pool, orgID, "src-"+alias, uuid, topo))
	}
	setTopo(hcpTestMC1, "mc1", topology.TopologyManagement)
	setTopo(hcpTestMC2, "mc2", topology.TopologyHosted)
	require.NoError(t, pgrec.EnsureIngestClusterRow(ctx, pool, orgID, "src-mc3", hcpTestMC3, "mc3", now))
	setTopo(hcpTestMC3, "mc3", topology.TopologyDedicated)
	require.NoError(t, pgrec.EnsureIngestClusterRow(ctx, pool, orgID, "src-mc4", hcpTestMC4, "mc4", now))
	setTopo(hcpTestMC4, "mc4", topology.TopologyManagement) // no UpdateHCPNamespaces → NULL

	hcpSeedRec(t, ctx, pool, orgID, hcpTestMC1, "mgmt-ns", "metrics-scraper", "", "99999999-9999-9999-9999-999999999991", 50000)
	hcpSeedRec(t, ctx, pool, orgID, hcpTestMC1, "mgmt-ns2", "pl-b", "", "99999999-9999-9999-9999-999999999992", 300000)
	hcpSeedRec(t, ctx, pool, orgID, hcpTestMC1, "mgmt-ns2", "pl-c", "", "99999999-9999-9999-9999-999999999993", 300000)
	hcpSeedRec(t, ctx, pool, orgID, hcpTestMC3, "dedi-ns", "dedi-wl", "", "99999999-9999-9999-9999-999999999994", 400000)
	hcpSeedRec(t, ctx, pool, orgID, hcpTestMC4, "null-hcp-ns", "orphan-topo", "", "99999999-9999-9999-9999-999999999995", 70000)
}

// TestHCPList_ManagementScope proves the management-overhead scope: rows on
// management-topology clusters outside the hosted-control-plane namespaces
// are served; hosted-namespace rows on the same management cluster and rows
// on hosted/dedicated-topology clusters never appear; the grouped rollup
// SUMs across same-namespace containers (same-value collision).
func TestHCPList_ManagementScope(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	orgID := testutil.TestOrgID + "-hcp-mgmt"
	database.DB = testutil.OpenTestGORM(pool)
	database.Pool = pool
	t.Cleanup(func() { database.DB = nil; database.Pool = nil })
	seedManagementScopeFixtures(t, pool, orgID)

	e := hcpTestEcho(nil)
	code, body := hcpGET(t, e, makeIdentityHeader(orgID),
		"/api/cost-management/v1/recommendations/openshift/hcp?filter[scope]=management&limit=50")
	require.Equal(t, http.StatusOK, code, "body: %v", body)
	byWorkload := map[string]map[string]interface{}{}
	for _, item := range hcpDataItems(t, body) {
		m := item.(map[string]interface{})
		byWorkload[m["workload"].(string)] = m
	}
	require.Contains(t, byWorkload, "metrics-scraper")
	require.Contains(t, byWorkload, "pl-b")
	require.Contains(t, byWorkload, "pl-c")
	require.Contains(t, byWorkload, "web", "management cluster namespace (tenant-app) outside hcp_namespaces is in scope")
	require.NotContains(t, byWorkload, "etcd", "hosted-control-plane namespace on the same management cluster stays out")
	require.NotContains(t, byWorkload, "kube-apiserver")
	require.NotContains(t, byWorkload, "dedi-wl", "dedicated-topology cluster never in management scope")
	meta := body["meta"].(map[string]interface{})
	assert.Equal(t, float64(5), meta["count"], "five distinct management-scope containers")

	// Grouped rollup under the same scope: mgmt-ns2 SUMs pl-b + pl-c at
	// identical cents (600000 → $6000.00) — not MAX ($3000.00).
	code, body = hcpGET(t, e, makeIdentityHeader(orgID),
		"/api/cost-management/v1/recommendations/openshift/hcp?filter[scope]=management&group_by[namespace]=*")
	require.Equal(t, http.StatusOK, code, "body: %v", body)
	byNS := map[string]map[string]interface{}{}
	for _, item := range hcpDataItems(t, body) {
		m := item.(map[string]interface{})
		byNS[m["namespace"].(string)] = m
	}
	require.Len(t, byNS, 4, "mgmt-ns, mgmt-ns2, null-hcp-ns, tenant-app; nothing merged")
	require.Contains(t, byNS, "mgmt-ns2")
	assert.Equal(t, float64(2), byNS["mgmt-ns2"]["count"])
	sav := byNS["mgmt-ns2"]["estimated_savings"].(map[string]interface{})
	assert.Equal(t, "6000.00", sav["value"], "SUM over pinned rows (300000+300000), not MAX")
	assert.Equal(t, "USD", sav["units"])
}

// TestHCPList_ManagementScope_NullHCPNamespaces proves NULL hcp_namespaces
// on a management cluster reads as empty: every collected namespace on it
// appears, nothing errors.
func TestHCPList_ManagementScope_NullHCPNamespaces(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	orgID := testutil.TestOrgID + "-hcp-mgmt-null"
	database.DB = testutil.OpenTestGORM(pool)
	database.Pool = pool
	t.Cleanup(func() { database.DB = nil; database.Pool = nil })
	ctx := context.Background()
	require.NoError(t, pgrec.EnsureIngestClusterRow(ctx, pool, orgID, "src-mc4", hcpTestMC4, "mc4", time.Now().UTC()))
	require.NoError(t, pgrec.UpdateClusterTopology(ctx, pool, orgID, "src-mc4", hcpTestMC4, topology.TopologyManagement))
	hcpSeedRec(t, ctx, pool, orgID, hcpTestMC4, "null-hcp-ns", "orphan-topo", "", "99999999-9999-9999-9999-999999999995", 70000)

	e := hcpTestEcho(nil)
	code, body := hcpGET(t, e, makeIdentityHeader(orgID),
		"/api/cost-management/v1/recommendations/openshift/hcp?filter[scope]=management&limit=50")
	require.Equal(t, http.StatusOK, code, "body: %v", body)
	byWorkload := map[string]map[string]interface{}{}
	for _, item := range hcpDataItems(t, body) {
		m := item.(map[string]interface{})
		byWorkload[m["workload"].(string)] = m
	}
	require.Contains(t, byWorkload, "orphan-topo", "NULL hcp_namespaces reads as empty, never an error")
}

// TestHCPDetail_ManagementScope proves the detail gate honors the scope:
// a management row serves with the param, 404s without it (HCP scope), and
// a hosted row 404s under the management scope — the gates are disjoint.
func TestHCPDetail_ManagementScope(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	orgID := testutil.TestOrgID + "-hcp-mgmt-detail"
	database.DB = testutil.OpenTestGORM(pool)
	database.Pool = pool
	t.Cleanup(func() { database.DB = nil; database.Pool = nil })
	seedManagementScopeFixtures(t, pool, orgID)

	var plbID, etcdID string
	require.NoError(t, pool.QueryRow(context.Background(),
		`SELECT container_id FROM recommendation_sets WHERE org_id = $1 AND workload = 'pl-b'`,
		orgID).Scan(&plbID))
	require.NoError(t, pool.QueryRow(context.Background(),
		`SELECT container_id FROM recommendation_sets WHERE org_id = $1 AND cluster_uuid = $2 AND workload = 'etcd'`,
		orgID, hcpTestMC1).Scan(&etcdID))

	e := hcpTestEcho(nil)
	code, body := hcpGET(t, e, makeIdentityHeader(orgID),
		"/api/cost-management/v1/recommendations/openshift/hcp/"+plbID+"?filter[scope]=management")
	require.Equal(t, http.StatusOK, code, "management row serves under its scope; body: %v", body)

	req := httptest.NewRequest(http.MethodGet,
		"/api/cost-management/v1/recommendations/openshift/hcp/"+plbID, nil)
	req.Header.Set("X-Rh-Identity", makeIdentityHeader(orgID))
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusNotFound, rec.Code, "same management row 404s under the default HCP scope")

	code, body = hcpGET(t, e, makeIdentityHeader(orgID),
		"/api/cost-management/v1/recommendations/openshift/hcp/"+etcdID+"?filter[scope]=management")
	require.Equal(t, http.StatusNotFound, code, "hosted row 404s under the management scope; body: %v", body)
}

// TestHCPList_DefaultScopeUnchanged guards the additive contract: without
// filter[scope], the HCP surface serves exactly today's shape — hosted
// namespaces present, management namespaces absent.
func TestHCPList_DefaultScopeUnchanged(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	orgID := testutil.TestOrgID + "-hcp-mgmt-default"
	database.DB = testutil.OpenTestGORM(pool)
	database.Pool = pool
	t.Cleanup(func() { database.DB = nil; database.Pool = nil })
	seedManagementScopeFixtures(t, pool, orgID)

	e := hcpTestEcho(nil)
	code, body := hcpGET(t, e, makeIdentityHeader(orgID),
		"/api/cost-management/v1/recommendations/openshift/hcp?limit=50")
	require.Equal(t, http.StatusOK, code, "body: %v", body)
	byWorkload := map[string]map[string]interface{}{}
	for _, item := range hcpDataItems(t, body) {
		m := item.(map[string]interface{})
		byWorkload[m["workload"].(string)] = m
	}
	require.Contains(t, byWorkload, "etcd")
	require.Contains(t, byWorkload, "kube-apiserver")
	require.NotContains(t, byWorkload, "metrics-scraper", "management rows stay out of the default scope")
	require.NotContains(t, byWorkload, "dedi-wl")
	require.NotContains(t, byWorkload, "orphan-topo")
}

// TestHCPScopeParam_InvalidRejected proves unknown filter[scope] values are
// a 400 (never silently ignored — a dropped scope would surface rows under
// the wrong tab) on both the list and detail routes.
func TestHCPScopeParam_InvalidRejected(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	orgID := testutil.TestOrgID + "-hcp-scope-bad"
	database.DB = testutil.OpenTestGORM(pool)
	database.Pool = pool
	t.Cleanup(func() { database.DB = nil; database.Pool = nil })
	seedManagementScopeFixtures(t, pool, orgID)

	e := hcpTestEcho(nil)
	code, _ := hcpGET(t, e, makeIdentityHeader(orgID),
		"/api/cost-management/v1/recommendations/openshift/hcp?filter[scope]=nonsense")
	assert.Equal(t, http.StatusBadRequest, code, "list rejects unknown scope values")

	var plbID string
	require.NoError(t, pool.QueryRow(context.Background(),
		`SELECT container_id FROM recommendation_sets WHERE org_id = $1 AND workload = 'pl-b'`,
		orgID).Scan(&plbID))
	req := httptest.NewRequest(http.MethodGet,
		"/api/cost-management/v1/recommendations/openshift/hcp/"+plbID+"?filter[scope]=nonsense", nil)
	req.Header.Set("X-Rh-Identity", makeIdentityHeader(orgID))
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusBadRequest, rec.Code, "detail rejects unknown scope values")

	// Strict single-value selector: comma lists and repeated params leak
	// unknown values if only the first entry is inspected (#694 review).
	for _, bad := range []string{
		"filter[scope]=management,garbage",
		"filter[scope]=management&filter[scope]=default",
		"filter[exact:scope]=management",
		"exclude[scope]=management",
	} {
		code, body := hcpGET(t, e, makeIdentityHeader(orgID),
			"/api/cost-management/v1/recommendations/openshift/hcp?"+bad)
		assert.Equal(t, http.StatusBadRequest, code,
			"scope variant %q must be rejected, not partially served; body: %v", bad, body)
	}
}

// TestHCPList_ManagementScope_OrgIsolation proves the management fragment's
// EXISTS stays in-org (#694 review S2): a second org with the SAME cluster
// UUID and SAME namespace names — but hosted topology — must leave the
// first org's scopes untouched, and its own row must not serve here.
func TestHCPList_ManagementScope_OrgIsolation(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	orgA := testutil.TestOrgID + "-hcp-mgmt-isoA"
	orgB := testutil.TestOrgID + "-hcp-mgmt-isoB"
	database.DB = testutil.OpenTestGORM(pool)
	database.Pool = pool
	t.Cleanup(func() { database.DB = nil; database.Pool = nil })
	seedManagementScopeFixtures(t, pool, orgA)

	// Org B: same cluster UUID, same two sensitive namespace names, all
	// HOSTED topology — none of it may join org A's management scope.
	ctx := context.Background()
	require.NoError(t, pgrec.EnsureIngestClusterRow(ctx, pool, orgB, "src-b1", hcpTestMC1, "mc1", time.Now().UTC()))
	require.NoError(t, pgrec.UpdateClusterTopology(ctx, pool, orgB, "src-b1", hcpTestMC1, topology.TopologyHosted))
	hcpSeedRec(t, ctx, pool, orgB, hcpTestMC1, "mgmt-ns2", "collider", "", "99999999-9999-9999-9999-999999999996", 999999)

	e := hcpTestEcho(nil)
	code, body := hcpGET(t, e, makeIdentityHeader(orgA),
		"/api/cost-management/v1/recommendations/openshift/hcp?filter[scope]=management&group_by[hosted_cluster_id]=*")
	require.Equal(t, http.StatusOK, code, "body: %v", body)
	assert.Equal(t, float64(0), body["meta"].(map[string]interface{})["count"],
		"management rows carry no hosted_cluster_id: grouped-by-hosted is empty under management scope")
	assert.Empty(t, hcpDataItems(t, body), "nothing leaks; org B's collider must not appear")

	code, body = hcpGET(t, e, makeIdentityHeader(orgA),
		"/api/cost-management/v1/recommendations/openshift/hcp?filter[scope]=management&limit=50")
	require.Equal(t, http.StatusOK, code, "body: %v", body)
	assert.Equal(t, float64(5), body["meta"].(map[string]interface{})["count"],
		"org A's management count is unchanged by org B's same-UUID/same-namespace rows")
	for _, item := range hcpDataItems(t, body) {
		assert.NotEqual(t, "collider", item.(map[string]interface{})["workload"],
			"cross-org row must never serve")
	}

	// Org B, converse direction: hosted topology means ITS mgmt-ns2 row is
	// not management-scoped for org B either.
	code, body = hcpGET(t, e, makeIdentityHeader(orgB),
		"/api/cost-management/v1/recommendations/openshift/hcp?filter[scope]=management&limit=50")
	require.Equal(t, http.StatusOK, code, "body: %v", body)
	assert.Equal(t, float64(0), body["meta"].(map[string]interface{})["count"],
		"org B sees no management rows (its topology is hosted), not org A's")
}

// TestHCPList_RBACAdversarial proves the hosted filter never grants access:
// a caller scoped to MC1 cannot reach MC2's HC through the HC filter, and a
// project-scoped caller outside HCP namespaces sees nothing.
func TestHCPList_RBACAdversarial(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	orgID := testutil.TestOrgID + "-hcp-rbac"
	database.DB = testutil.OpenTestGORM(pool)
	database.Pool = pool
	t.Cleanup(func() { database.DB = nil; database.Pool = nil })
	seedHCPServerFixtures(t, pool, orgID)

	cfg := config.GetConfig()
	orig := cfg.RBACEnabled
	cfg.RBACEnabled = true
	t.Cleanup(func() { cfg.RBACEnabled = orig })

	clusterScoped := hcpTestEcho(map[string][]string{"openshift.cluster": {hcpTestMC1}})
	code, body := hcpGET(t, clusterScoped, makeIdentityHeader(orgID),
		"/api/cost-management/v1/recommendations/openshift/hcp?limit=50&filter[hosted_cluster_id]="+hcpTestHC2)
	require.Equal(t, http.StatusOK, code)
	assert.Empty(t, hcpDataItems(t, body), "MC1-scoped caller must not reach MC2's HC via the filter")

	projectScoped := hcpTestEcho(map[string][]string{
		"openshift.cluster": {"*"},
		"openshift.project": {"tenant-app"},
	})
	code, body = hcpGET(t, projectScoped, makeIdentityHeader(orgID),
		"/api/cost-management/v1/recommendations/openshift/hcp?limit=50")
	require.Equal(t, http.StatusOK, code)
	assert.Empty(t, hcpDataItems(t, body), "callers outside HCP namespaces see nothing")
}

// TestHCPDisabledPlugin_Routes404 proves the disabled-plugin guards shadow
// the surface instead of falling through to :recommendation-id (ADR-0168).
func TestHCPDisabledPlugin_Routes404(t *testing.T) {
	t.Setenv("ROS_ENABLED_PLUGINS", "container")
	config.ResetForTest()
	_ = config.GetConfig()
	t.Cleanup(func() { config.ResetForTest(); _ = config.GetConfig() })

	e := echo.New()
	v1 := e.Group("/api/cost-management/v1")
	api.RegisterV1RoutesForTest(v1, nil)

	for _, path := range []string{
		"/api/cost-management/v1/recommendations/openshift/hcp",
		"/api/cost-management/v1/recommendations/openshift/hcp/some-id",
		// W4 fleet-capacity paths (#392): the /hcp/* wildcard guard covers
		// them when the plugin is off — no new guard lines.
		"/api/cost-management/v1/recommendations/openshift/hcp/fleet-capacity",
		"/api/cost-management/v1/recommendations/openshift/hcp/fleet-capacity/history",
	} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		rec := httptest.NewRecorder()
		e.ServeHTTP(rec, req)
		assert.Equal(t, http.StatusNotFound, rec.Code, path)
		assert.True(t, strings.Contains(rec.Body.String(), "hcp"), "guard names the plugin: %s", path)
	}
}

// TestHCPList_ManagementAndIncompleteFlags proves the #695 flag contract:
// management is a topology fact (cluster_topology = 'management') served as
// an explicit boolean on every row; incomplete stays a data-quality fact
// (evidenced namespace + hosted_cluster_id empty) and never fires on
// management-scope rows, whose namespaces sit outside hcp_namespaces by
// construction. The flags are independent: the default-scope kube-apiserver
// row is BOTH management: and incomplete:true (HCP API pods run on the
// management cluster), while associated rows are management-only.
func TestHCPList_ManagementAndIncompleteFlags(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	orgID := testutil.TestOrgID + "-hcp-flags"
	database.DB = testutil.OpenTestGORM(pool)
	database.Pool = pool
	t.Cleanup(func() { database.DB = nil; database.Pool = nil })
	seedManagementScopeFixtures(t, pool, orgID)
	t.Setenv("ROS_ENABLED_PLUGINS", "container,hcp")
	config.ResetForTest()
	_ = config.GetConfig()
	t.Cleanup(func() { config.ResetForTest(); _ = config.GetConfig() })

	e := hcpTestEcho(nil)

	// Management scope: every row management:true, no incomplete anywhere,
	// and cluster_alias keeps the two management clusters distinguishable.
	code, body := hcpGET(t, e, makeIdentityHeader(orgID),
		"/api/cost-management/v1/recommendations/openshift/hcp?filter[scope]=management&limit=50")
	require.Equal(t, http.StatusOK, code, "body: %v", body)
	aliases := map[string]bool{}
	for _, item := range hcpDataItems(t, body) {
		m := item.(map[string]interface{})
		aliases[m["cluster_alias"].(string)] = true
		alias, workload := m["cluster_alias"], m["workload"].(string)
		require.Equal(t, true, m["management"], "workload %s (cluster %s) must serve the topology fact", workload, alias)
		if _, hasIncomplete := m["incomplete"]; hasIncomplete {
			t.Errorf("workload %s: incomplete must never fire in management scope (got %v)", workload, m["incomplete"])
		}
	}
	require.True(t, aliases["mc1"] && aliases["mc4"], "multiple management clusters stay distinguishable via cluster_alias: %v", aliases)

	// Default scope. NB: two distinct etcd rows exist (MC1 and MC2), so rows
	// are keyed by namespace, never by workload.
	byNS := map[string]map[string]interface{}{}
	code, body = hcpGET(t, e, makeIdentityHeader(orgID),
		"/api/cost-management/v1/recommendations/openshift/hcp?limit=50")
	require.Equal(t, http.StatusOK, code, "body: %v", body)
	for _, item := range hcpDataItems(t, body) {
		m := item.(map[string]interface{})
		byNS[m["project"].(string)+"|"+m["workload"].(string)] = m
	}

	mc1Etcd := byNS[hcpTestNS1+"|etcd"]
	require.NotNil(t, mc1Etcd, "associated row on the management-topped MC1 must serve; body: %v", body)
	require.Equal(t, true, mc1Etcd["management"], "MC1 topology fact served even when associated")
	require.Equal(t, hcpTestHC1, mc1Etcd["hosted_cluster_id"], "associated row keeps the frozen ID")
	if _, has := mc1Etcd["incomplete"]; has {
		t.Errorf("associated MC1 row must not fire incomplete (got %v)", mc1Etcd["incomplete"])
	}

	kas := byNS[hcpTestNS1+"|kube-apiserver"]
	require.NotNil(t, kas, "evidenced unassociated row must serve")
	require.Equal(t, true, kas["management"], "management-topped row serves the topology fact")
	require.Equal(t, true, kas["incomplete"], "evidenced+unassociated row keeps the data-quality fact")

	mc2Etcd := byNS[hcpTestNS2+"|etcd"]
	require.NotNil(t, mc2Etcd, "associOCted row on the hosted-topology MC2 must serve")
	require.Equal(t, false, mc2Etcd["management"], "hosted-topology row serves the topology fact explicitly")
	if _, has := mc2Etcd["incomplete"]; has {
		t.Errorf("associated MC2 row must not fire incomplete (got %v)", mc2Etcd["incomplete"])
	}
}

// TestHCPList_CSVManagementColumn proves the CSV carries the management
// column beside hosted_cluster_id/incomplete (same shared header), with
// row values matching the JSON derivation.
func TestHCPList_CSVManagementColumn(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	orgID := testutil.TestOrgID + "-hcp-flags-csv"
	database.DB = testutil.OpenTestGORM(pool)
	database.Pool = pool
	t.Cleanup(func() { database.DB = nil; database.Pool = nil })
	seedManagementScopeFixtures(t, pool, orgID)
	t.Setenv("ROS_ENABLED_PLUGINS", "container,hcp")
	config.ResetForTest()
	_ = config.GetConfig()
	t.Cleanup(func() { config.ResetForTest(); _ = config.GetConfig() })

	e := hcpTestEcho(nil)
	req := httptest.NewRequest(http.MethodGet,
		"/api/cost-management/v1/recommendations/openshift/hcp?limit=50&format=csv", nil)
	req.Header.Set("X-Rh-Identity", makeIdentityHeader(orgID))
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())

	lines := strings.Split(strings.TrimSpace(rec.Body.String()), "\n")
	require.Greater(t, len(lines), 1, "csv must have header + rows, got: %q", rec.Body.String())
	header := strings.Split(lines[0], ",")
	require.Equal(t, "hosted_cluster_id", header[len(header)-3], "management sits right before incomplete")
	require.Equal(t, "management", header[len(header)-2], "management column appended to the shared header")
	require.Equal(t, "incomplete", header[len(header)-1], "incomplete stays the final column")

	byKas := ""
	for _, line := range lines[1:] {
		if strings.Contains(line, "kube-apiserver") {
			byKas = line
			break
		}
	}
	require.NotEmpty(t, byKas, "default-scope CSV must include the kube-apiserver row")
	kasCols := strings.Split(byKas, ",")
	require.Equal(t, "true", kasCols[len(kasCols)-2], "management-topped kas row: management=true in CSV")
	require.Equal(t, "true", kasCols[len(kasCols)-1], "evidenced+unassociated kas row: incomplete=true in CSV")
}

// TestHCPDetail_ManagementFlags proves the detail response derives the same
// two facts as the list (assertions are content-level so they hold through
// the #696 native-first rebuild of the handler).
func TestHCPDetail_ManagementFlags(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	orgID := testutil.TestOrgID + "-hcp-flags-detail"
	database.DB = testutil.OpenTestGORM(pool)
	database.Pool = pool
	t.Cleanup(func() { database.DB = nil; database.Pool = nil })
	seedManagementScopeFixtures(t, pool, orgID)
	t.Setenv("ROS_ENABLED_PLUGINS", "container,hcp")
	config.ResetForTest()
	_ = config.GetConfig()
	t.Cleanup(func() { config.ResetForTest(); _ = config.GetConfig() })

	var kasID, mc1EtcdID, mc2EtcdID, plbID string
	lookup := func(workload string, cluster string) string {
		var id string
		q := `SELECT container_id FROM recommendation_sets WHERE org_id = $1 AND workload = $2`
		args := []interface{}{orgID, workload}
		if cluster != "" {
			q += ` AND cluster_uuid = $3`
			args = append(args, cluster)
		}
		require.NoError(t, pool.QueryRow(context.Background(), q, args...).Scan(&id))
		return id
	}
	kasID = lookup("kube-apiserver", "")
	mc1EtcdID = lookup("etcd", hcpTestMC1)
	mc2EtcdID = lookup("etcd", hcpTestMC2)
	plbID = lookup("pl-b", "")

	e := hcpTestEcho(nil)

	code, body := hcpGET(t, e, makeIdentityHeader(orgID), "/api/cost-management/v1/recommendations/openshift/hcp/"+kasID)
	require.Equal(t, http.StatusOK, code, "body: %v", body)
	require.Equal(t, true, body["management"], "kas detail serves the topology fact")
	require.Equal(t, true, body["incomplete"], "kas detail keeps the data-quality fact")

	code, body = hcpGET(t, e, makeIdentityHeader(orgID), "/api/cost-management/v1/recommendations/openshift/hcp/"+mc1EtcdID)
	require.Equal(t, http.StatusOK, code, "body: %v", body)
	require.Equal(t, true, body["management"], "MC1 etcd detail serves the topology fact")
	if _, has := body["incomplete"]; has {
		t.Errorf("associated MC1 etcd detail must not fire incomplete (got %v)", body["incomplete"])
	}

	code, body = hcpGET(t, e, makeIdentityHeader(orgID), "/api/cost-management/v1/recommendations/openshift/hcp/"+mc2EtcdID)
	require.Equal(t, http.StatusOK, code, "body: %v", body)
	require.Equal(t, false, body["management"], "MC2 hosted detail serves the topology fact explicitly")

	code, body = hcpGET(t, e, makeIdentityHeader(orgID), "/api/cost-management/v1/recommendations/openshift/hcp/"+plbID+"?filter[scope]=management")
	require.Equal(t, http.StatusOK, code, "body: %v", body)
	require.Equal(t, true, body["management"], "management-scope detail serves the topology fact")
	if _, has := body["incomplete"]; has {
		t.Errorf("management-scope detail must not fire incomplete (got %v)", body["incomplete"])
	}
}

// TestHCPDetail_ExplanationAndProjectionParity proves the #696 rebuild: the
// HCP detail resolves through the native detail path with the HCP gates —
// same shape as container detail (docs-site contract) instead of the legacy
// synth blob. Content assertions:
//   - include=explanation serves the same explanation object on HCP detail
//     that the plain /recommendations/openshift detail serves for the same
//     row id (both short/cost), opted-out by default on both.
//   - filter[term]/filter[engine] fold the detail projection exactly like
//     the plain native detail.
//   - HCP facts survive: hosted_cluster_id omit-when-empty, management
//     served explicitly from clusters topology.
func TestHCPDetail_ExplanationAndProjectionParity(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	database.DB = testutil.OpenTestGORM(pool)
	database.Pool = pool
	t.Cleanup(func() { database.DB = nil; database.Pool = nil })
	ctx := context.Background()

	t.Setenv("ROS_ENABLED_PLUGINS", "container,hcp")
	config.ResetForTest()
	_ = config.GetConfig()
	t.Cleanup(func() { config.ResetForTest(); _ = config.GetConfig() })

	// HCP-eligible clusters row over the digest-seeded test container:
	// management topology keeps the #695 fact assertions meaningful here.
	require.NoError(t, pgrec.EnsureIngestClusterRow(ctx, pool, testutil.TestOrgID, "src-native", testutil.TestClusterUUID, "native-mc", time.Now().UTC()))
	require.NoError(t, pgrec.UpdateHCPNamespaces(ctx, pool, testutil.TestOrgID, "src-native", testutil.TestClusterUUID, []string{testutil.TestNamespace}))
	require.NoError(t, pgrec.UpdateClusterTopology(ctx, pool, testutil.TestOrgID, "src-native", testutil.TestClusterUUID, topology.TopologyManagement))

	start := testutil.RecentStart()
	testutil.SeedDigestSeriesFrom(t, pool, start, 7, 200, 10, 524288, 1024)
	recs, err := engine.RecommendAllWorkloads(ctx, pool, testutil.TestOrgID, testutil.TestClusterUUID, start, start.AddDate(0, 0, 6), engine.OOMConfig{})
	require.NoError(t, err)
	require.NotEmpty(t, recs)
	require.NoError(t, engine.WriteRecommendationsAndRefreshOrg(ctx, pool, recs))

	id := model.NativeContainerID(testutil.TestClusterUUID, testutil.TestNamespace, testutil.TestWorkload, testutil.TestWorkloadType, testutil.TestContainer)
	e := echo.New()
	v1 := e.Group("/api/cost-management/v1")
	v1.Use(ros_middleware.Identity)
	// Register the production plain-detail and HCP routes explicitly:
	// RegisterV1RoutesForTest intentionally binds the parameterized id route
	// to the native LIST handler (data/links wrapper, no explanation), so it
	// cannot prove the same-shape contract this test asserts.
	v1.GET("/recommendations/openshift/hcp/:recommendation-id", api.GetHCPRecommendationSet)
	v1.GET("/recommendations/openshift/:recommendation-id", api.GetRecommendationSetWithFallback)
	plainURL := "/api/cost-management/v1/recommendations/openshift/" + id
	hcpURL := "/api/cost-management/v1/recommendations/openshift/hcp/" + id

	explainOf := func(detail map[string]interface{}) (interface{}, bool) {
		recsMap, ok := detail["recommendations"].(map[string]interface{})
		if !ok {
			return nil, false
		}
		terms, ok := recsMap["recommendation_terms"].(map[string]interface{})
		if !ok {
			return nil, false
		}
		shortTerm, ok := terms["short_term"].(map[string]interface{})
		if !ok {
			return nil, false
		}
		engines, ok := shortTerm["recommendation_engines"].(map[string]interface{})
		if !ok {
			return nil, false
		}
		cost, ok := engines["cost"].(map[string]interface{})
		if !ok {
			return nil, false
		}
		return cost["explanation"], true
	}

	t.Run("explanation parity on the same id", func(t *testing.T) {
		code, plain := hcpGET(t, e, makeIdentityHeader(testutil.TestOrgID), plainURL+"?include=explanation")
		require.Equal(t, http.StatusOK, code, "plain detail failed: %v", plain)
		plainExplan, okPlain := explainOf(plain)
		require.True(t, okPlain, "plain detail must expose short_term/cost (body: %v)", plain)
		require.NotNil(t, plainExplan, "plain detail must explain this row")

		code, hcp := hcpGET(t, e, makeIdentityHeader(testutil.TestOrgID), hcpURL+"?include=explanation")
		require.Equal(t, http.StatusOK, code, "hcp detail failed: %v", hcp)
		hcpExplan, okHCP := explainOf(hcp)
		require.True(t, okHCP, "HCP detail must expose short_term/cost (body: %v)", hcp)
		require.NotNil(t, hcpExplan, "HCP detail must serve the same explanation the container detail serves (same shape contract)")
		plainBytes, err := json.Marshal(plainExplan)
		require.NoError(t, err)
		hcpBytes, err := json.Marshal(hcpExplan)
		require.NoError(t, err)
		assert.JSONEq(t, string(plainBytes), string(hcpBytes), "identical explanation object on both surfaces")

		// Opt-in preserved on the HCP surface.
		code, hcpOptOut := hcpGET(t, e, makeIdentityHeader(testutil.TestOrgID), hcpURL)
		require.Equal(t, http.StatusOK, code, "body: %v", hcpOptOut)
		explOptOut, _ := explainOf(hcpOptOut)
		assert.Nil(t, explOptOut, "explanation stays opt-out by default")
	})

	t.Run("term and engine projection folds the detail", func(t *testing.T) {
		code, body := hcpGET(t, e, makeIdentityHeader(testutil.TestOrgID),
			hcpURL+"?include=explanation&filter[term]=short_term&filter[engine]=cost")
		require.Equal(t, http.StatusOK, code, "body: %v", body)
		recsMap := body["recommendations"].(map[string]interface{})
		terms, ok := recsMap["recommendation_terms"].(map[string]interface{})
		require.True(t, ok)
		require.Len(t, terms, 1, "filter[term] folds detail to one term, as container detail does: %v", terms)
		shortTerm, ok := terms["short_term"].(map[string]interface{})
		require.True(t, ok)
		engines, ok := shortTerm["recommendation_engines"].(map[string]interface{})
		require.True(t, ok)
		require.Len(t, engines, 1, "filter[engine] folds detail to one engine")
		require.Contains(t, engines, "cost")
	})

	t.Run("HCP facts survive the native rebuild", func(t *testing.T) {
		code, body := hcpGET(t, e, makeIdentityHeader(testutil.TestOrgID), hcpURL+"?include=explanation")
		require.Equal(t, http.StatusOK, code, "body: %v", body)
		require.Equal(t, "native-mc", body["cluster_alias"], "alias resolution comes from the clusters row")
		require.Equal(t, true, body["management"], "management-topology row serves the #695 topology fact")
		if _, has := body["hosted_cluster_id"]; has {
			t.Errorf("un-associated detail must omit hosted_cluster_id (got %v)", body["hosted_cluster_id"])
		}
		// Evidenced (namespace in hcp_namespaces) but the association pass
		// never ran: the data-quality fact fires — the #695 "both flags
		// true is correct" case on the native path.
		require.Equal(t, true, body["incomplete"], "evidenced+unassociated detail keeps the data-quality fact")
	})
}

// TestHCPList_NotificationCodesSlimArray (#880): list rows carry the
// ADR-0293 slim shape — recommendations.notification_codes, deduplicated
// across engines and terms — and the per-engine notifications maps are
// slimmed off list rows (full maps stay detail-only). Codes are seeded
// adversarially: 77 in BOTH engines of the short term (dedup bait) and 1
// and 3 distinct elsewhere, so a missing dedup or an engine-scoped union
// cannot green the assertion.
func TestHCPList_NotificationCodesSlimArray(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	orgID := testutil.TestOrgID + "-hcp-notifcodes"
	database.DB = testutil.OpenTestGORM(pool)
	database.Pool = pool
	t.Cleanup(func() { database.DB = nil; database.Pool = nil })
	seedHCPServerFixtures(t, pool, orgID)

	_, err := pool.Exec(context.Background(), `
		UPDATE recommendation_sets SET notification_codes = CASE
			WHEN term = 'short' AND engine = 'cost' THEN '{77,1}'::smallint[]
			WHEN term = 'short' AND engine = 'performance' THEN '{77}'::smallint[]
			WHEN term = 'medium' AND engine = 'cost' THEN '{3}'::smallint[]
			ELSE NULL END
		WHERE org_id = $1`, orgID)
	require.NoError(t, err)

	e := hcpTestEcho(nil)
	code, body := hcpGET(t, e, makeIdentityHeader(orgID),
		"/api/cost-management/v1/recommendations/openshift/hcp?limit=50")
	require.Equal(t, http.StatusOK, code, "body: %v", body)
	items := hcpDataItems(t, body)
	require.NotEmpty(t, items)
	for _, item := range items {
		m := item.(map[string]interface{})
		recs, ok := m["recommendations"].(map[string]interface{})
		require.True(t, ok, "row must carry recommendations: %v", m)
		raw, ok := recs["notification_codes"].([]interface{})
		require.True(t, ok, "HCP list row must carry top-level notification_codes (#880): %v", recs)
		vals := make([]int, 0, len(raw))
		for _, v := range raw {
			f, isNum := v.(float64)
			require.True(t, isNum, "codes must be numbers: %v", v)
			vals = append(vals, int(f))
		}
		assert.ElementsMatch(t, []int{1, 3, 77}, vals,
			"each code once across engines and terms")
		terms, ok := recs["recommendation_terms"].(map[string]interface{})
		require.True(t, ok)
		for _, term := range terms {
			engines, ok := term.(map[string]interface{})["recommendation_engines"].(map[string]interface{})
			if !ok {
				continue
			}
			for name, eng := range engines {
				_, hasMaps := eng.(map[string]interface{})["notifications"]
				assert.False(t, hasMaps,
					"engine %s notifications maps must be slimmed off HCP list rows (ADR-0293: detail-only)", name)
			}
		}
	}
}

// TestHCPDetail_KeepsEngineNotifications pins the D1 boundary of #880:
// slimming is list-only. The HCP detail serves the native shape (#696
// native-first), whose contract is maps-only on engines — "Notifications
// live on each engine only" (DetailRecommendations) — while the slim
// notification_codes array is the LIST contract (asserted by the list
// test above).
func TestHCPDetail_KeepsEngineNotifications(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	orgID := testutil.TestOrgID + "-hcp-notifcodes-detail"
	database.DB = testutil.OpenTestGORM(pool)
	database.Pool = pool
	t.Cleanup(func() { database.DB = nil; database.Pool = nil })
	seedHCPServerFixtures(t, pool, orgID)

	_, err := pool.Exec(context.Background(), `
		UPDATE recommendation_sets SET notification_codes = '{77,1}'
		WHERE org_id = $1 AND term = 'short' AND engine = 'cost'`, orgID)
	require.NoError(t, err)

	var etcdID string
	require.NoError(t, pool.QueryRow(context.Background(),
		`SELECT container_id FROM recommendation_sets WHERE org_id = $1 AND cluster_uuid = $2 AND workload = 'etcd'`,
		orgID, hcpTestMC1).Scan(&etcdID))

	e := hcpTestEcho(nil)
	code, body := hcpGET(t, e, makeIdentityHeader(orgID),
		"/api/cost-management/v1/recommendations/openshift/hcp/"+etcdID)
	require.Equal(t, http.StatusOK, code, "body: %v", body)
	recs, ok := body["recommendations"].(map[string]interface{})
	require.True(t, ok, "detail must carry recommendations: %v", body)
	short, ok := recs["recommendation_terms"].(map[string]interface{})["short_term"].(map[string]interface{})
	require.True(t, ok, "detail must carry short_term: %v", recs)
	cost, ok := short["recommendation_engines"].(map[string]interface{})["cost"].(map[string]interface{})
	require.True(t, ok, "detail must carry the cost engine: %v", short)
	notifs, ok := cost["notifications"].(map[string]interface{})
	require.True(t, ok, "detail keeps full engine notifications maps (D1: slimming is list-only): %v", cost)
	for _, seeded := range []string{"1", "77"} {
		_, has := notifs[seeded]
		assert.True(t, has, "seeded code %s renders its map entry: %v", seeded, notifs)
	}
}

// TestHCPList_GroupedCSVNamespace is the namespace half of #1222. The pin table
// in csv_page_size_census_test.go listed /hcp as already serving CSV while both
// grouped branches returned JSON — this test is what makes the pin true.
func TestHCPList_GroupedCSVNamespace(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	orgID := testutil.TestOrgID + "-hcp-group-csv-ns"
	database.DB = testutil.OpenTestGORM(pool)
	database.Pool = pool
	t.Cleanup(func() { database.DB = nil; database.Pool = nil })
	seedHCPServerFixtures(t, pool, orgID)

	e := hcpTestEcho(nil)
	req := httptest.NewRequest(http.MethodGet,
		"/api/cost-management/v1/recommendations/openshift/hcp?group_by[namespace]=*&format=csv&limit=1", nil)
	req.Header.Set("X-Rh-Identity", makeIdentityHeader(orgID))
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Contains(t, rec.Header().Get(echo.HeaderContentType), "text/csv")

	rows, err := csv.NewReader(strings.NewReader(rec.Body.String())).ReadAll()
	require.NoError(t, err)
	require.Len(t, rows, 3, "header + the two HCP namespaces")
	assert.Equal(t, []string{"namespace", "count", "estimated_savings_value", "estimated_savings_units"}, rows[0])

	counts := map[string]string{}
	for _, row := range rows[1:] {
		counts[row[0]] = row[1]
	}
	assert.Equal(t, "2", counts[hcpTestNS1], "assoc + unassoc rows, matching the JSON rollup")
	assert.Equal(t, "1", counts[hcpTestNS2])
}

// TestHCPList_GroupedCSVHosted is the hosted_cluster_id half of #1222.
func TestHCPList_GroupedCSVHosted(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	orgID := testutil.TestOrgID + "-hcp-group-csv-hc"
	database.DB = testutil.OpenTestGORM(pool)
	database.Pool = pool
	t.Cleanup(func() { database.DB = nil; database.Pool = nil })
	seedHCPServerFixtures(t, pool, orgID)

	e := hcpTestEcho(nil)
	req := httptest.NewRequest(http.MethodGet,
		"/api/cost-management/v1/recommendations/openshift/hcp?group_by[hosted_cluster_id]=*&format=csv&limit=1", nil)
	req.Header.Set("X-Rh-Identity", makeIdentityHeader(orgID))
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Contains(t, rec.Header().Get(echo.HeaderContentType), "text/csv")

	rows, err := csv.NewReader(strings.NewReader(rec.Body.String())).ReadAll()
	require.NoError(t, err)
	require.Len(t, rows, 3, "header + the two associated hosted clusters")
	assert.Equal(t, []string{
		"hosted_cluster_id", "count", "estimated_savings_value", "estimated_savings_units",
	}, rows[0])

	byHC := map[string][]string{}
	for _, row := range rows[1:] {
		byHC[row[0]] = row
	}
	require.Contains(t, byHC, hcpTestHC1)
	require.Contains(t, byHC, hcpTestHC2)
	assert.Equal(t, "1", byHC[hcpTestHC1][1])
	assert.Equal(t, "3000.00", byHC[hcpTestHC1][2], "pinned cents converted once, as the JSON rollup serves them")
	assert.Equal(t, "1500.00", byHC[hcpTestHC2][2])
}
