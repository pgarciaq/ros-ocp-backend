// EXPLAIN ANALYZE audit for ros-ocp-backend hot query paths.
//
// Usage:
//
//	PGPASSWORD=postgres go run ./scripts/explain-audit \
//	  -db-host localhost -db-port 25432 -db-name ros_explain
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	gormPG "gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	database "github.com/redhatinsights/ros-ocp-backend/internal/db"
)

const (
	orgLarge  = "org-large"
	orgMedium = "org-medium"
	limit     = 10
)

type queryCase struct {
	Category string
	Name     string
	OrgID    string
	SQL      string
	Args     []any
}

type queryResult struct {
	queryCase
	ExecMS        float64
	PlanningMS    float64
	ActualRows    int64
	EstimatedRows int64
	ScanType      string // Index Scan, Seq Scan, Bitmap Heap Scan, etc.
	Issues        []string
	PlanSnippet   string
}

var (
	reExecTime   = regexp.MustCompile(`Execution Time: ([0-9.]+) ms`)
	rePlanTime   = regexp.MustCompile(`Planning Time: ([0-9.]+) ms`)
	reActualRows = regexp.MustCompile(`actual rows=(\d+)`)
	reSeqScan    = regexp.MustCompile(`Seq Scan on (\S+)`)
	reIndexScan  = regexp.MustCompile(`Index Scan using (\S+) on (\S+)`)
	reBitmapScan = regexp.MustCompile(`Bitmap Heap Scan on (\S+)`)
	reSort       = regexp.MustCompile(`Sort`)
)

func main() {
	host := flag.String("db-host", envOr("DB_HOST", "localhost"), "PostgreSQL host")
	port := flag.String("db-port", envOr("DB_PORT", "25432"), "PostgreSQL port")
	name := flag.String("db-name", envOr("DB_NAME", "ros_explain"), "PostgreSQL database")
	user := flag.String("db-user", envOr("DB_USER", "postgres"), "PostgreSQL user")
	pass := flag.String("db-password", envOr("DB_PASSWORD", "postgres"), "PostgreSQL password")
	seedOnly := flag.Bool("seed-only", false, "Run seed SQL only")
	skipSeed := flag.Bool("skip-seed", false, "Skip seeding (data already loaded)")
	flag.Parse()

	connStr := fmt.Sprintf("postgres://%s:%s@%s:%s/%s?sslmode=disable", *user, *pass, *host, *port, *name)
	ctx := context.Background()

	pool, err := pgxpool.New(ctx, connStr)
	if err != nil {
		fatal("connect: %v", err)
	}
	defer pool.Close()

	if !*skipSeed {
		fmt.Println("Seeding database (this may take several minutes)...")
		seedSQL, err := os.ReadFile("scripts/explain-audit/seed.sql")
		if err != nil {
			fatal("read seed.sql: %v", err)
		}
		t0 := time.Now()
		if _, err := pool.Exec(ctx, string(seedSQL)); err != nil {
			fatal("seed: %v", err)
		}
		fmt.Printf("Seed completed in %.1fs\n", time.Since(t0).Seconds())
	}

	if *seedOnly {
		printCounts(ctx, pool)
		return
	}

	gormDB, err := gorm.Open(gormPG.Open(connStr), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		fatal("gorm: %v", err)
	}
	database.DB = gormDB

	printCounts(ctx, pool)

	cases := buildQueryCases(ctx, pool, gormDB)
	var results []queryResult
	for _, qc := range cases {
		r := runExplain(ctx, pool, qc)
		results = append(results, r)
		fmt.Printf("  [%s] %s: %.1f ms (%s)\n", r.Category, r.Name, r.ExecMS, r.ScanType)
	}

	printReport(results)
}

func buildQueryCases(ctx context.Context, pool *pgxpool.Pool, db *gorm.DB) []queryCase {
	var cases []queryCase

	largeCluster := mustScalar(ctx, pool, `
		SELECT cluster_uuid::text FROM clusters c
		WHERE c.org_id = $1 ORDER BY c.id LIMIT 1`, orgLarge)
	largeNS := mustScalar(ctx, pool, `
		SELECT namespace FROM recommendation_sets WHERE org_id = $1 LIMIT 1`, orgLarge)
	sampleContainers := mustStrings(ctx, pool, `
		SELECT DISTINCT namespace, workload, container_name
		FROM recommendation_sets WHERE org_id = $1 AND stale = false
		ORDER BY namespace, workload, container_name
		LIMIT 510`, orgLarge)

	// --- Container list: offset pagination ---
	for _, pg := range []struct {
		name   string
		offset int
	}{
		{"offset_page_1", 0},
		{"offset_page_100", 990},
		{"offset_page_500", 4990},
	} {
		sql, args := nativeListSQL(pg.offset, "", "", "", false, "", "", "")
		cases = append(cases, queryCase{"container_list", pg.name, orgLarge, sql, args})
	}

	// --- Container list: keyset ---
	sql, args := nativeListSQL(0, "", "", "", true, "", "", "")
	cases = append(cases, queryCase{"container_list", "keyset_page_1", orgLarge, sql, args})
	if len(sampleContainers) >= 11 {
		ns, wl, cn := sampleContainers[10][0], sampleContainers[10][1], sampleContainers[10][2]
		sql, args = nativeListSQL(0, "", "", "", true, ns, wl, cn)
		cases = append(cases, queryCase{"container_list", "keyset_page_2", orgLarge, sql, args})
	}

	// --- Filters ---
	sql, args = nativeListSQL(0, fmt.Sprintf("rs.cluster_uuid = '%s'", largeCluster), "", "", false, "", "", "")
	cases = append(cases, queryCase{"container_list", "filter_cluster", orgLarge, sql, args})
	sql, args = nativeListSQL(0, "", fmt.Sprintf("rs.namespace = '%s'", largeNS), "", false, "", "", "")
	cases = append(cases, queryCase{"container_list", "filter_namespace", orgLarge, sql, args})
	sql, args = nativeListSQL(0, "", "", "rs.workload_type = 'deployment'", false, "", "", "")
	cases = append(cases, queryCase{"container_list", "filter_workload_type", orgLarge, sql, args})

	// --- Count queries ---
	cases = append(cases, queryCase{"container_count", "org_recommendation_stats_lookup", orgLarge,
		`SELECT container_count FROM org_recommendation_stats WHERE org_id = $1`, []any{orgLarge}})
	cases = append(cases, queryCase{"container_count", "distinct_subquery_count", orgLarge, `
		SELECT COUNT(*) FROM (
			SELECT DISTINCT rs.cluster_uuid, rs.namespace, rs.workload, rs.container_name
			FROM recommendation_sets rs
			WHERE rs.org_id = $1 AND rs.stale = false
		) dc`, []any{orgLarge}})

	// --- Digest lookback ---
	startDate := "2026-05-10"
	endDate := "2026-05-24"
	cases = append(cases, queryCase{"digest", "container_digests_all_hours", orgLarge, `
		SELECT bucket_date, namespace, workload, container_name
		FROM daily_container_digests
		WHERE org_id = $1 AND cluster_uuid = $2::uuid
		  AND bucket_date >= $3 AND bucket_date <= $4
		  AND schedule_type = 'all_hours'
		ORDER BY namespace, workload, workload_type, container_name, bucket_date`,
		[]any{orgLarge, largeCluster, startDate, endDate}})
	cases = append(cases, queryCase{"digest", "container_digests_business_hours", orgLarge, `
		SELECT bucket_date, namespace, workload, container_name
		FROM daily_container_digests
		WHERE org_id = $1 AND cluster_uuid = $2::uuid
		  AND bucket_date >= $3 AND bucket_date <= $4
		  AND schedule_type = 'business_hours'
		ORDER BY namespace, workload, workload_type, container_name, bucket_date`,
		[]any{orgLarge, largeCluster, startDate, endDate}})
	cases = append(cases, queryCase{"digest", "namespace_digests_lookback", orgLarge, `
		SELECT bucket_date, namespace
		FROM daily_namespace_digests
		WHERE org_id = $1 AND cluster_uuid = $2::uuid
		  AND bucket_date >= $3 AND bucket_date <= $4
		  AND schedule_type = 'all_hours'`, []any{orgLarge, largeCluster, startDate, endDate}})
	cases = append(cases, queryCase{"digest", "recommend_all_streaming", orgLarge, `
		SELECT namespace, workload, container_name, bucket_date
		FROM daily_container_digests
		WHERE org_id = $1 AND cluster_uuid = $2::uuid
		  AND bucket_date >= $3 AND bucket_date <= $4
		  AND schedule_type = 'all_hours'
		ORDER BY namespace, workload, workload_type, container_name, bucket_date`,
		[]any{orgLarge, largeCluster, startDate, endDate}})

	// --- Node recommendations ---
	clustersLarge := mustStringsFlat(ctx, pool, `
		SELECT cluster_uuid::text FROM clusters c WHERE c.org_id = $1`, orgLarge)
	cases = append(cases, queryCase{"node", "list_nodes_for_cluster", orgLarge, `
		WITH filtered AS (
			SELECT nr.* FROM node_recommendations nr
			WHERE nr.org_id = $1 AND nr.cluster_uuid::text = ANY($2) AND nr.cluster_uuid = $3
		),
		node_page AS (
			SELECT f.cluster_uuid, f.node,
				MAX(CASE WHEN f.term = 'medium' AND f.engine = 'cost' THEN f.estimated_savings_cents END) AS sort_savings
			FROM filtered f GROUP BY f.cluster_uuid, f.node
			ORDER BY sort_savings DESC NULLS LAST, f.node ASC LIMIT 10 OFFSET 0
		)
		SELECT f.* FROM filtered f
		JOIN node_page p ON p.cluster_uuid = f.cluster_uuid AND p.node = f.node
		ORDER BY sort_savings DESC NULLS LAST, f.term, f.engine`,
		[]any{orgLarge, clustersLarge, largeCluster}})

	// --- Namespace list ---
	cases = append(cases, queryCase{"namespace", "list_org", orgLarge, namespaceListSQL(10, 0, false, ""), []any{orgLarge}})
	cases = append(cases, queryCase{"namespace", "filter_cluster", orgLarge, namespaceListSQL(10, 0, false, largeCluster), []any{orgLarge, largeCluster}})

	// --- PVC ---
	cases = append(cases, queryCase{"pvc", "list_org", orgLarge, `
		SELECT cluster_uuid, namespace, persistentvolumeclaim, usage_ratio, estimated_savings_cents
		FROM pvc_recommendation_sets WHERE org_id = $1 AND term = 'medium'
		ORDER BY usage_ratio DESC LIMIT 20 OFFSET 0`, []any{orgLarge}})
	cases = append(cases, queryCase{"pvc", "count_org", orgLarge, `
		SELECT COUNT(*) FROM pvc_recommendation_sets WHERE org_id = $1 AND term = 'medium'`, []any{orgLarge}})

	// --- VM recommendations and their readers (#1188 cost line) ---
	// Measured before the fix so the identical statements can be re-run after it.
	// The four list shapes are: the unqualified read, the cluster grant, a
	// request's single-namespace filter, and the grant set the fix composes in.
	vmClusters := clustersLarge
	vmName := mustScalar(ctx, pool, `
		SELECT vm_name FROM vm_recommendations
		WHERE org_id = $1 AND cluster_uuid::text = $2 AND term = 'medium_term' AND engine = 'cost'
		ORDER BY vm_name, namespace LIMIT 1`, orgLarge, largeCluster)
	vmNS := mustScalar(ctx, pool, `
		SELECT namespace FROM vm_recommendations
		WHERE org_id = $1 AND cluster_uuid::text = $2 AND term = 'medium_term' AND engine = 'cost'
		  AND vm_name = $3
		ORDER BY namespace LIMIT 1`, orgLarge, largeCluster, vmName)
	vmNamespaceSet := mustStringsFlat(ctx, pool, `
		SELECT namespace FROM (
			SELECT DISTINCT namespace FROM vm_recommendations
			WHERE org_id = $1 AND cluster_uuid::text = $2
		) ns ORDER BY namespace LIMIT 10`, orgLarge, largeCluster)

	sql, args = vmListSQL(false, nil, "", nil)
	cases = append(cases, queryCase{"vm_list", "unqualified_page_1", orgLarge, sql, args})
	sql, args = vmListSQL(false, vmClusters, "", nil)
	cases = append(cases, queryCase{"vm_list", "cluster_grant_page_1", orgLarge, sql, args})
	sql, args = vmListSQL(false, vmClusters, vmNS, nil)
	cases = append(cases, queryCase{"vm_list", "namespace_equality", orgLarge, sql, args})
	sql, args = vmListSQL(false, vmClusters, "", vmNamespaceSet)
	cases = append(cases, queryCase{"vm_list", "namespace_grant_set", orgLarge, sql, args})
	sql, args = vmListSQL(true, vmClusters, "", vmNamespaceSet)
	cases = append(cases, queryCase{"vm_list", "namespace_grant_set_before_text_cast", orgLarge, sql, args})
	cases = append(cases, queryCase{"vm_list", "count_org", orgLarge,
		`SELECT COUNT(*) FROM vm_recommendations WHERE org_id = $1`, []any{orgLarge}})
	cases = append(cases, queryCase{"vm_list", "count_namespace_grant_set", orgLarge,
		`SELECT COUNT(*) FROM vm_recommendations WHERE org_id = $1 AND namespace = ANY($2)`,
		[]any{orgLarge, vmNamespaceSet}})

	// Grouped list (handlers_vm_recs_group.go): the count and one page per
	// group column, both over the same cluster set.
	for _, g := range []struct{ name, col string }{
		{"cluster", "cluster_uuid"},
		{"project", "namespace"},
	} {
		cases = append(cases, queryCase{"vm_grouped", "by_" + g.name + "_count", orgLarge,
			`SELECT COUNT(DISTINCT ` + g.col + `) FROM vm_recommendations v
			 WHERE v.org_id = $1 AND v.cluster_uuid = ANY($2::uuid[])`,
			[]any{orgLarge, vmClusters}})
		cases = append(cases, queryCase{"vm_grouped", "by_" + g.name + "_page", orgLarge, `
			SELECT g.group_key, g.row_count, g.savings_cents, ''::text AS cluster_alias
			FROM (
				SELECT ` + g.col + ` AS group_key, COUNT(*) AS row_count,
					COALESCE(SUM(v.estimated_savings_cents), 0) AS savings_cents
				FROM vm_recommendations v
				WHERE v.org_id = $1 AND v.cluster_uuid = ANY($2::uuid[])
				GROUP BY ` + g.col + `
			) g ORDER BY g.group_key ASC LIMIT 11 OFFSET 0`,
			[]any{orgLarge, vmClusters}})
	}

	// Detail history (vm_rec_history.go): count then page, the two statements
	// every history request runs.
	{
		histArgs := []any{orgLarge, vmClusters, vmName, vmNS, "medium_term", "cost"}
		cases = append(cases, queryCase{"vm_history", "count", orgLarge, `
			SELECT COUNT(*) FROM vm_recommendation_history
			WHERE org_id = $1 AND cluster_id = ANY($2) AND vm_name = $3 AND namespace = $4
			  AND term = $5 AND engine = $6`, histArgs})
		cases = append(cases, queryCase{"vm_history", "page", orgLarge, `
			SELECT id, org_id, cluster_id, vm_name, namespace, term, engine,
				recommended_vcpu, recommended_memory_gib, recommended_instance_type,
				gpu_classification, recommended_gpu_action, category, confidence, created_at
			FROM vm_recommendation_history
			WHERE org_id = $1 AND cluster_id = ANY($2) AND vm_name = $3 AND namespace = $4
			  AND term = $5 AND engine = $6
			ORDER BY created_at DESC LIMIT 21 OFFSET 0`, histArgs})

		// Hourly activity (handlers_vm_hourly.go): the window read, then the
		// re-anchor probe the route runs only when the window comes back empty.
		cases = append(cases, queryCase{"vm_hourly", "window_7d", orgLarge, `
			SELECT report_date, hour,
				   cpu_usage_p95_mc, mem_usage_p95_kib, sample_count,
				   disk_read_iops_p95, disk_write_iops_p95
			FROM hourly_vm_digests
			WHERE org_id = $1
			  AND cluster_uuid = $2::uuid
			  AND namespace = $3
			  AND vm_name = $4
			  AND report_date >= $5::date
			ORDER BY report_date, hour`,
			[]any{orgLarge, largeCluster, vmNS, vmName, "2026-05-18"}})
		cases = append(cases, queryCase{"vm_hourly", "latest_report_date_probe", orgLarge, `
			SELECT MAX(report_date) FROM hourly_vm_digests
			WHERE org_id = $1 AND cluster_uuid = $2::uuid AND namespace = $3 AND vm_name = $4`,
			[]any{orgLarge, largeCluster, vmNS, vmName}})
	}

	// Instance-type catalog and its preference summary: the two reads the #1188
	// deny skips for a cluster-grain-denied caller.
	cases = append(cases, queryCase{"vm_instance_types", "catalog", orgLarge, `
		SELECT name, series, vcpu, memory_gib, gpus, collected_at
		FROM cluster_instance_types
		WHERE org_id = $1 AND cluster_uuid = $2::uuid
		ORDER BY name`, []any{orgLarge, largeCluster}})
	cases = append(cases, queryCase{"vm_instance_types", "preferences", orgLarge, `
		SELECT preferences, vm_preferences FROM cluster_vm_preferences_meta
		WHERE org_id = $1 AND cluster_uuid = $2::uuid`, []any{orgLarge, largeCluster}})

	// --- Savings summary ---
	cases = append(cases, queryCase{"savings", "by_plugin", orgLarge, `
		SELECT
			COALESCE((SELECT SUM(estimated_savings_cents)::float / 100.0 FROM recommendation_sets
				WHERE org_id = $1 AND term = 'medium' AND engine = 'cost' AND stale = false), 0),
			COALESCE((SELECT SUM(estimated_savings_cents)::float / 100.0 FROM node_recommendations
				WHERE org_id = $1 AND term = 'medium' AND engine = 'cost'), 0),
			COALESCE((SELECT SUM(estimated_savings_cents)::float / 100.0 FROM pvc_recommendation_sets
				WHERE org_id = $1 AND term = 'medium'), 0)`, []any{orgLarge}})
	cases = append(cases, queryCase{"savings", "by_cluster", orgLarge, fleetByClusterSQL(), []any{orgLarge, "cost"}})

	// --- History ---
	cases = append(cases, queryCase{"history", "list_org_paginated", orgLarge, `
		SELECT h.recorded_at, h.namespace, h.workload, h.container_name, h.term, h.engine
		FROM recommendation_history h
		WHERE h.org_id = $1
		ORDER BY h.recorded_at DESC LIMIT 10 OFFSET 0`, []any{orgLarge}})
	if len(sampleContainers) > 0 {
		ns, wl, cn := sampleContainers[0][0], sampleContainers[0][1], sampleContainers[0][2]
		cases = append(cases, queryCase{"history", "filter_container", orgLarge, `
			SELECT h.recorded_at, h.rec_cpu_request_millicores
			FROM recommendation_history h
			WHERE h.org_id = $1 AND h.namespace = $2 AND h.workload = $3 AND h.container_name = $4
			ORDER BY h.recorded_at DESC LIMIT 30`, []any{orgLarge, ns, wl, cn}})
	}

	// --- Quality ---
	cases = append(cases, queryCase{"quality", "lookup_sample", orgLarge, `
		SELECT oom_events_after_rec, stability_pct, adoption_detected
		FROM recommendation_quality
		WHERE org_id = $1 LIMIT 100`, []any{orgLarge}})

	// --- Thresholds ---
	cases = append(cases, queryCase{"threshold", "tenant_override", orgLarge, `
		SELECT thresholds FROM recommendation_thresholds
		WHERE org_id = $1 AND recommendation_type = 'container'`, []any{orgLarge}})
	cases = append(cases, queryCase{"threshold", "missing_fallback", orgMedium, `
		SELECT thresholds FROM recommendation_thresholds
		WHERE org_id = $1 AND recommendation_type = 'container'`, []any{orgMedium}})

	// --- MarkAdopted batch ---
	if len(sampleContainers) >= 500 {
		nsArr, wlArr, cnArr := make([]string, 500), make([]string, 500), make([]string, 500)
		for i := 0; i < 500; i++ {
			nsArr[i], wlArr[i], cnArr[i] = sampleContainers[i][0], sampleContainers[i][1], sampleContainers[i][2]
		}
		cases = append(cases, queryCase{"adoption", "mark_adopted_500", orgLarge, `
			UPDATE recommendation_sets rs
			SET recommendation_applied_at = $3,
				notification_codes = array_append(array_remove(notification_codes, $4::smallint), $4::smallint)
			FROM unnest($5::text[], $6::text[], $7::text[]) AS t(namespace, workload, container_name)
			WHERE rs.org_id = $1 AND rs.cluster_uuid = $2
				AND rs.namespace = t.namespace AND rs.workload = t.workload AND rs.container_name = t.container_name
				AND rs.recommendation_applied_at IS NULL`,
			[]any{orgLarge, largeCluster, time.Now().UTC(), int16(3), nsArr, wlArr, cnArr}})
	}

	gpuStart := "2026-04-25"
	gpuEnd := "2026-05-24"
	gpuCutoff := time.Now().UTC().Add(-7 * 24 * time.Hour)

	// --- GPU MIG (QueryGPURecommendations per cluster) ---
	cases = append(cases, queryCase{"gpu_mig", "digest_lookback_cluster", orgLarge, `
		SELECT interval_start, namespace, workload, container_name,
			COALESCE(gpu_model_name, ''), COALESCE(gpu_profile_name, ''),
			COALESCE(node_name, ''),
			COALESCE(fb_usage_min_mib, 0), COALESCE(fb_usage_max_mib, 0), COALESCE(fb_usage_avg_mib, 0),
			COALESCE(tensor_pipe_active_min, 0), COALESCE(tensor_pipe_active_max, 0), COALESCE(tensor_pipe_active_avg, 0),
			COALESCE(dram_active_min, 0), COALESCE(dram_active_max, 0), COALESCE(dram_active_avg, 0),
			COALESCE(sm_active_min, 0), COALESCE(sm_active_max, 0), COALESCE(sm_active_avg, 0)
		FROM gpu_container_digests
		WHERE org_id = $1 AND cluster_uuid = $2
		  AND interval_start >= $3 AND interval_start <= $4
		  AND schedule_type = 'all_hours'
		ORDER BY namespace, workload, container_name, interval_start`,
		[]any{orgLarge, largeCluster, gpuStart, gpuEnd}})

	// --- GPU time-slicing triple pagination ---
	cases = append(cases, queryCase{"gpu_timeslicing", "count_triples", orgLarge, gpuTripleCountSQL(), []any{gpuStart, gpuEnd, clustersLarge, "", "", gpuCutoff, orgLarge}})
	cases = append(cases, queryCase{"gpu_timeslicing", "list_triples_page", orgLarge, gpuTripleListSQL(), []any{gpuStart, gpuEnd, clustersLarge, "", "", gpuCutoff, orgLarge, 10, 0}})

	// --- Snapshot staleness ---
	cases = append(cases, queryCase{"snapshot", "list_org", orgLarge, `
		SELECT cluster_uuid, namespace, snapshot_name, recommendation_type, age_days
		FROM snapshot_recommendation_sets
		WHERE org_id = $1
		ORDER BY age_days DESC LIMIT 20 OFFSET 0`, []any{orgLarge}})
	cases = append(cases, queryCase{"snapshot", "count_org", orgLarge, `
		SELECT COUNT(*) FROM snapshot_recommendation_sets WHERE org_id = $1`, []any{orgLarge}})
	cases = append(cases, queryCase{"snapshot", "classify_inventory", orgLarge, `
		SELECT DISTINCT ON (namespace, snapshot_name)
			namespace, snapshot_name, source_pvc_name,
			volume_snapshot_class, storageclass, creation_timestamp,
			restore_size_bytes, source_pvc_exists, restored_pvc_count, labels
		FROM snapshot_inventory
		WHERE org_id = $1 AND cluster_uuid = $2
			AND ingested_at >= NOW() - (6 * INTERVAL '1 hour')
		ORDER BY namespace, snapshot_name, ingested_at DESC`, []any{orgLarge, largeCluster}})
	cases = append(cases, queryCase{"snapshot", "reconcile_freshness_gate", orgLarge, `
		SELECT
			(SELECT COUNT(*) FROM snapshot_inventory
			 WHERE org_id = $1 AND cluster_uuid = $2::uuid
			   AND ingested_at >= NOW() - (6 * INTERVAL '1 hour')),
			(SELECT COUNT(*) FROM snapshot_inventory
			 WHERE org_id = $1 AND cluster_uuid = $2::uuid
			   AND ingested_at >= NOW() - (48 * INTERVAL '1 hour'))`, []any{orgLarge, largeCluster}})

	// --- Business hours dual-stream ---
	cases = append(cases, queryCase{"business_hours", "digest_single_cluster_bh", orgLarge, `
		SELECT bucket_date, namespace, workload, container_name
		FROM daily_container_digests
		WHERE org_id = $1 AND cluster_uuid = $2::uuid
		  AND bucket_date >= $3 AND bucket_date <= $4
		  AND schedule_type = 'business_hours'
		ORDER BY namespace, workload, workload_type, container_name, bucket_date`,
		[]any{orgLarge, largeCluster, startDate, endDate}})
	cases = append(cases, queryCase{"business_hours", "digest_multi_cluster_bh", orgLarge, `
		SELECT bucket_date, cluster_uuid::text, namespace, workload, container_name
		FROM daily_container_digests
		WHERE org_id = $1 AND cluster_uuid = ANY($2::uuid[])
		  AND bucket_date >= $3 AND bucket_date <= $4
		  AND schedule_type = 'business_hours'
		ORDER BY cluster_uuid, namespace, workload, workload_type, container_name, bucket_date`,
		[]any{orgLarge, clustersLarge, startDate, endDate}})
	cases = append(cases, queryCase{"business_hours", "schedule_lookup", orgLarge, `
		SELECT org_id, cluster_uuid, namespace, enabled, timezone, start_time, end_time
		FROM business_hours_schedules
		WHERE org_id = $1`, []any{orgLarge}})
	cases = append(cases, queryCase{"business_hours", "dual_list_all_terms", orgLarge, `
		SELECT rs.namespace, rs.workload, rs.container_name, rs.term, rs.engine
		FROM recommendation_sets rs
		WHERE rs.org_id = $1 AND rs.stale = false
		  AND rs.namespace = $2 AND rs.workload = $3 AND rs.container_name = $4
		ORDER BY rs.term, rs.engine`, func() []any {
		if len(sampleContainers) == 0 {
			return []any{orgLarge, "", "", ""}
		}
		return []any{orgLarge, sampleContainers[0][0], sampleContainers[0][1], sampleContainers[0][2]}
	}()})

	// --- Term / engine filters ---
	for _, tc := range []struct {
		name   string
		filter string
	}{
		{"term_short", "rs.term = 'short'"},
		{"term_medium", "rs.term = 'medium'"},
		{"term_long", "rs.term = 'long'"},
		{"engine_cost", "rs.engine = 'cost'"},
		{"engine_performance", "rs.engine = 'performance'"},
		{"term_short_engine_performance", "rs.term = 'short' AND rs.engine = 'performance'"},
	} {
		sql, args := nativeListSQL(0, "", "", tc.filter, true, "", "", "")
		cases = append(cases, queryCase{"term_filter", tc.name, orgLarge, sql, args})
	}

	// --- Node utilization (CPU/memory metrics, not sizing recs) ---
	cases = append(cases, queryCase{"node_utilization", "count_distinct_nodes", orgLarge, `
		SELECT COUNT(*) FROM (
			SELECT DISTINCT nr.cluster_uuid, nr.node
			FROM node_recommendations nr
			WHERE nr.org_id = $1 AND nr.cluster_uuid::text = ANY($2)
		) node_keys`, []any{orgLarge, clustersLarge}})
	cases = append(cases, queryCase{"node_utilization", "list_page", orgLarge, nodeUtilListSQL(), []any{orgLarge, clustersLarge, "medium", "cost", 10, 0}})

	_ = db // GORM path available via model package

	return cases
}

func nativeListSQL(offset int, clusterFilter, nsFilter, wtFilter string, keyset bool, afterNS, afterWL, afterCN string) (string, []any) {
	lim := limit           // sole caller benchmarks with the shared page size
	const orgID = orgLarge // sole caller benchmarks the large org
	filters := " AND rs.stale = false"
	args := []any{orgID}
	idx := 2
	if clusterFilter != "" {
		filters += " AND " + clusterFilter
	}
	if nsFilter != "" {
		filters += " AND " + nsFilter
	}
	if wtFilter != "" {
		filters += " AND " + wtFilter
	}
	keysetFilter := ""
	if keyset && afterNS != "" {
		keysetFilter = fmt.Sprintf(" AND (rs.namespace, rs.workload, rs.container_name) > ($%d, $%d, $%d)", idx, idx+1, idx+2)
		args = append(args, afterNS, afterWL, afterCN)
	}
	pageLimit := lim + 1
	var pageClause string
	if keyset {
		pageClause = fmt.Sprintf(" LIMIT %d", pageLimit)
	} else {
		pageClause = fmt.Sprintf(" OFFSET %d LIMIT %d", offset, pageLimit)
	}
	sql := fmt.Sprintf(`
		SELECT rs.org_id, rs.cluster_uuid, rs.namespace, rs.workload, rs.container_name, rs.term, rs.engine
		FROM recommendation_sets rs
		JOIN (
			SELECT dc.cluster_uuid, dc.namespace, dc.workload, dc.container_name
			FROM (
				SELECT DISTINCT rs.cluster_uuid, rs.namespace, rs.workload, rs.container_name
				FROM recommendation_sets rs
				WHERE rs.org_id = $1%s%s
			) dc
			ORDER BY dc.namespace, dc.workload, dc.container_name%s
		) page ON page.cluster_uuid = rs.cluster_uuid
			AND page.namespace = rs.namespace AND page.workload = rs.workload AND page.container_name = rs.container_name
		WHERE rs.stale = false
		ORDER BY rs.namespace, rs.workload, rs.container_name, rs.term, rs.engine`, filters, keysetFilter, pageClause)
	return sql, args
}

func namespaceListSQL(lim, offset int, keyset bool, clusterFilter string) string {
	filter := ""
	if clusterFilter != "" {
		filter = " AND ns.cluster_uuid = $2"
	}
	if keyset {
		return fmt.Sprintf(`
			SELECT ns.namespace_name, ns.term, ns.engine
			FROM namespace_recommendation_sets ns
			JOIN (
				SELECT page.cluster_uuid, page.namespace_name FROM (
					SELECT DISTINCT ns.cluster_uuid, ns.namespace_name
					FROM namespace_recommendation_sets ns
					WHERE ns.org_id = $1 AND ns.term IS NOT NULL AND ns.stale = false%s
					AND (ns.namespace_name, ns.cluster_uuid) > ($3, $4)
				) page ORDER BY page.namespace_name, page.cluster_uuid LIMIT %d
			) p ON p.cluster_uuid = ns.cluster_uuid AND p.namespace_name = ns.namespace_name
			WHERE ns.stale = false ORDER BY ns.namespace_name, ns.term`, filter, lim+1)
	}
	return fmt.Sprintf(`
		SELECT ns.namespace_name, ns.term, ns.engine
		FROM namespace_recommendation_sets ns
		JOIN (
			SELECT dn.cluster_uuid, dn.namespace_name, dn.ros_ns_page_sort FROM (
				SELECT DISTINCT ON (ns.cluster_uuid, ns.namespace_name)
					ns.cluster_uuid, ns.namespace_name, ns.updated_at AS ros_ns_page_sort
				FROM namespace_recommendation_sets ns
				WHERE ns.org_id = $1 AND ns.term IS NOT NULL AND ns.stale = false%s
				ORDER BY ns.cluster_uuid, ns.namespace_name, ns.updated_at DESC, ns.term ASC, ns.engine ASC
			) dn ORDER BY dn.ros_ns_page_sort DESC, dn.cluster_uuid, dn.namespace_name
			OFFSET %d LIMIT %d
		) page ON page.cluster_uuid = ns.cluster_uuid AND page.namespace_name = ns.namespace_name
		WHERE ns.stale = false ORDER BY ns.updated_at DESC, ns.term`, filter, offset, lim+1)
}

// vmAliasJoinSQL mirrors model.ClusterAliasJoin for vm_recommendations (#1090).
// It is part of the VM list statement's cost: one LATERAL probe per candidate
// row, so an audit that dropped it would measure a query nobody runs.
const vmAliasJoinSQL = `
		LEFT JOIN LATERAL (
			SELECT c.cluster_alias FROM clusters c
			WHERE c.org_id = vm_recommendations.org_id
			  AND c.cluster_uuid = vm_recommendations.cluster_uuid
			ORDER BY c.last_reported_at DESC NULLS LAST
			LIMIT 1
		) ca ON true`

// vmListSQL reproduces ListVMRecommendations' statement for the #1188 cost line.
// clusterUUIDs nil plus an empty namespace reproduces the unqualified read a
// wildcard caller makes; the equality reproduces a request's filter[project];
// namespaceSet reproduces the grant predicate the fix composes in.
//
// The projection is narrowed to the keyset index's columns plus id, category and
// estimated_savings_cents: wide enough that no index covers it — so the plan
// keeps the heap access the real 57-column statement has — and short enough to
// read. The ORDER BY and the LATERAL alias join are the handler's, verbatim.
func vmListSQL(uuidCast bool, clusterUUIDs []string, namespace string, namespaceSet []string) (string, []any) {
	where := "\n\t\tWHERE org_id = $1"
	args := []any{orgLarge}
	idx := 2
	if len(clusterUUIDs) > 0 {
		// uuidCast reproduces the pre-fix `cluster_uuid::text = ANY($n)` form so
		// the same case can be re-measured after the #1188 cast fix.
		if uuidCast {
			where += fmt.Sprintf(" AND cluster_uuid::text = ANY($%d)", idx)
		} else {
			where += fmt.Sprintf(" AND cluster_uuid = ANY($%d::uuid[])", idx)
		}
		args = append(args, clusterUUIDs)
		idx++
	}
	if namespace != "" {
		where += fmt.Sprintf(" AND namespace = $%d", idx)
		args = append(args, namespace)
		idx++
	}
	if len(namespaceSet) > 0 {
		where += fmt.Sprintf(" AND namespace = ANY($%d)", idx)
		args = append(args, namespaceSet)
	}
	return `
		SELECT id, cluster_uuid, vm_name, namespace, term, engine, category, estimated_savings_cents,
			COALESCE(ca.cluster_alias, vm_recommendations.cluster_uuid::text)
		FROM vm_recommendations` + vmAliasJoinSQL + where + `
		ORDER BY vm_name ASC NULLS LAST, cluster_uuid ASC, vm_name ASC, namespace ASC, term ASC, engine ASC
		LIMIT ` + fmt.Sprint(limit+1) + ` OFFSET 0`, args
}

func fleetByClusterSQL() string {
	return `
		WITH rec_clusters AS (
			SELECT DISTINCT cluster_uuid::text FROM recommendation_sets
			WHERE org_id = $1 AND term = 'medium' AND engine = $2 AND stale = false
			UNION SELECT DISTINCT cluster_uuid::text FROM node_recommendations
			WHERE org_id = $1 AND term = 'medium' AND engine = $2
			UNION SELECT DISTINCT cluster_uuid::text FROM pvc_recommendation_sets
			WHERE org_id = $1 AND term = 'medium'
		),
		container_savings AS (
			SELECT cluster_uuid::text, COALESCE(SUM(estimated_savings_cents),0)::float/100 AS savings
			FROM recommendation_sets WHERE org_id = $1 AND term = 'medium' AND engine = $2 AND stale = false
			GROUP BY cluster_uuid
		),
		node_savings AS (
			SELECT cluster_uuid::text, COALESCE(SUM(estimated_savings_cents),0)::float/100 AS savings
			FROM node_recommendations WHERE org_id = $1 AND term = 'medium' AND engine = $2
			GROUP BY cluster_uuid
		)
		SELECT rc.cluster_uuid, COALESCE(cs.savings,0)+COALESCE(ns.savings,0)
		FROM rec_clusters rc
		LEFT JOIN container_savings cs ON cs.cluster_uuid = rc.cluster_uuid
		LEFT JOIN node_savings ns ON ns.cluster_uuid = rc.cluster_uuid
		ORDER BY 2 DESC`
}

func gpuTripleCountSQL() string {
	return `
SELECT COUNT(*) FROM (
  SELECT g.cluster_uuid, g.node_name, g.gpu_model_name
  FROM gpu_container_digests g
  INNER JOIN (
    SELECT g3.cluster_uuid, g3.node_name
    FROM gpu_container_digests g3
    WHERE g3.org_id = $7
      AND g3.interval_start >= $1::date AND g3.interval_start <= $2::date
      AND g3.cluster_uuid::text = ANY($3::text[])
      AND g3.schedule_type = 'all_hours'
    GROUP BY g3.cluster_uuid, g3.node_name
    HAVING MAX(g3.interval_start) >= $6::timestamptz
  ) fresh ON fresh.cluster_uuid = g.cluster_uuid AND fresh.node_name = g.node_name
  WHERE g.org_id = $7
    AND g.interval_start >= $1::date AND g.interval_start <= $2::date
    AND g.cluster_uuid::text = ANY($3::text[])
    AND g.schedule_type = 'all_hours'
    AND ($4::text = '' OR LOWER(TRIM(g.node_name)) = LOWER(TRIM($4)))
    AND ($5::text = '' OR STRPOS(LOWER(g.gpu_model_name), LOWER($5)) > 0)
  GROUP BY g.cluster_uuid, g.node_name, g.gpu_model_name
) sub`
}

func gpuTripleListSQL() string {
	return `
SELECT g.cluster_uuid::text, g.node_name, g.gpu_model_name
FROM gpu_container_digests g
INNER JOIN (
  SELECT g3.cluster_uuid, g3.node_name
  FROM gpu_container_digests g3
  WHERE g3.org_id = $7
    AND g3.interval_start >= $1::date AND g3.interval_start <= $2::date
    AND g3.cluster_uuid::text = ANY($3::text[])
    AND g3.schedule_type = 'all_hours'
  GROUP BY g3.cluster_uuid, g3.node_name
  HAVING MAX(g3.interval_start) >= $6::timestamptz
) fresh ON fresh.cluster_uuid = g.cluster_uuid AND fresh.node_name = g.node_name
WHERE g.org_id = $7
  AND g.interval_start >= $1::date AND g.interval_start <= $2::date
  AND g.cluster_uuid::text = ANY($3::text[])
  AND g.schedule_type = 'all_hours'
  AND ($4::text = '' OR LOWER(TRIM(g.node_name)) = LOWER(TRIM($4)))
  AND ($5::text = '' OR STRPOS(LOWER(g.gpu_model_name), LOWER($5)) > 0)
GROUP BY g.cluster_uuid, g.node_name, g.gpu_model_name
ORDER BY g.node_name ASC NULLS LAST, g.cluster_uuid::text ASC, g.gpu_model_name ASC
LIMIT $8 OFFSET $9`
}

func nodeUtilListSQL() string {
	return `
		WITH filtered AS (
			SELECT nr.* FROM node_recommendations nr
			WHERE nr.org_id = $1 AND nr.cluster_uuid::text = ANY($2)
		),
		node_page AS (
			SELECT f.cluster_uuid, f.node,
				MAX(CASE WHEN f.term = $3 AND f.engine = $4
					THEN f.estimated_savings_cents END) AS sort_savings
			FROM filtered f
			GROUP BY f.cluster_uuid, f.node
			ORDER BY sort_savings DESC NULLS LAST, f.node ASC
			LIMIT $5 OFFSET $6
		)
		SELECT f.node, f.cluster_uuid, f.term, f.engine
		FROM filtered f
		INNER JOIN node_page np ON f.cluster_uuid = np.cluster_uuid AND f.node = np.node
		ORDER BY np.sort_savings DESC NULLS LAST, f.node, f.term, f.engine`
}

func runExplain(ctx context.Context, pool *pgxpool.Pool, qc queryCase) queryResult {
	r := queryResult{queryCase: qc}
	rows, err := pool.Query(ctx, "EXPLAIN (ANALYZE, BUFFERS, FORMAT TEXT) "+qc.SQL, qc.Args...)
	if err != nil {
		r.Issues = append(r.Issues, "ERROR: "+err.Error())
		return r
	}
	defer rows.Close()
	var planLines []string
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err == nil {
			planLines = append(planLines, line)
		}
	}
	plan := strings.Join(planLines, "\n")
	r.PlanSnippet = truncatePlan(plan, 8)

	if m := reExecTime.FindStringSubmatch(plan); len(m) == 2 {
		_, _ = fmt.Sscanf(m[1], "%f", &r.ExecMS)
	}
	if m := rePlanTime.FindStringSubmatch(plan); len(m) == 2 {
		_, _ = fmt.Sscanf(m[1], "%f", &r.PlanningMS)
	}

	// Top-level scan detection
	if loc := reSeqScan.FindStringSubmatch(plan); len(loc) == 2 {
		r.ScanType = "Seq Scan on " + loc[1]
	} else if loc := reIndexScan.FindStringSubmatch(plan); len(loc) == 3 {
		r.ScanType = "Index Scan on " + loc[2] + " (" + loc[1] + ")"
	} else if loc := reBitmapScan.FindStringSubmatch(plan); len(loc) == 2 {
		r.ScanType = "Bitmap Heap Scan on " + loc[1]
	}

	// Row estimate accuracy at root
	if m := reActualRows.FindAllStringSubmatch(plan, -1); len(m) > 0 {
		_, _ = fmt.Sscanf(m[len(m)-1][1], "%d", &r.ActualRows)
	}

	analyzeIssues(&r, plan)
	return r
}

func analyzeIssues(r *queryResult, plan string) {
	if r.ExecMS > 100 {
		r.Issues = append(r.Issues, fmt.Sprintf("SLOW: execution time %.1f ms > 100ms threshold", r.ExecMS))
	}
	for _, m := range reSeqScan.FindAllStringSubmatch(plan, -1) {
		table := m[1]
		if isLargeTable(table) {
			r.Issues = append(r.Issues, "Seq Scan on large table: "+table)
		}
	}
	if reSort.MatchString(plan) && r.ExecMS > 50 {
		r.Issues = append(r.Issues, "Sort operation in plan (may be expensive at scale)")
	}
	if strings.Contains(plan, "Offset") && r.ExecMS > 50 {
		r.Issues = append(r.Issues, "OFFSET pagination detected in plan")
	}
}

func isLargeTable(name string) bool {
	large := []string{"recommendation_sets", "daily_container_digests", "recommendation_history",
		"namespace_recommendation_sets", "daily_namespace_digests", "node_recommendations", "pvc_recommendation_sets",
		"gpu_container_digests", "snapshot_recommendation_sets", "snapshot_inventory"}
	for _, t := range large {
		if strings.HasPrefix(name, t) {
			return true
		}
	}
	return false
}

func printReport(results []queryResult) {
	fmt.Println("\n" + strings.Repeat("=", 80))
	fmt.Println("EXPLAIN ANALYZE AUDIT REPORT — ros-ocp-backend")
	fmt.Println(strings.Repeat("=", 80))

	byCategory := map[string][]queryResult{}
	for _, r := range results {
		byCategory[r.Category] = append(byCategory[r.Category], r)
	}
	cats := make([]string, 0, len(byCategory))
	for c := range byCategory {
		cats = append(cats, c)
	}
	sort.Strings(cats)

	var slowQueries []queryResult

	for _, cat := range cats {
		fmt.Printf("\n## %s\n\n", strings.ToUpper(cat))
		fmt.Printf("| Query | Time (ms) | Scan | Actual Rows | Issues |\n")
		fmt.Printf("|-------|-----------|------|-------------|--------|\n")
		for _, r := range byCategory[cat] {
			issues := strings.Join(r.Issues, "; ")
			if issues == "" {
				issues = "—"
			}
			fmt.Printf("| %s | %.1f | %s | %d | %s |\n", r.Name, r.ExecMS, r.ScanType, r.ActualRows, issues)
			if r.ExecMS > 100 {
				slowQueries = append(slowQueries, r)
			}
		}
	}

	// Offset vs keyset comparison
	fmt.Println("\n## OFFSET vs KEYSET PAGINATION COMPARISON")
	offsetTimes := map[string]float64{}
	keysetTimes := map[string]float64{}
	for _, r := range results {
		if r.Category != "container_list" {
			continue
		}
		if strings.HasPrefix(r.Name, "offset_page_") {
			offsetTimes[r.Name] = r.ExecMS
		}
		if strings.HasPrefix(r.Name, "keyset_page_") {
			keysetTimes[r.Name] = r.ExecMS
		}
	}
	for _, pg := range []string{"page_1", "page_100", "page_500"} {
		off := offsetTimes["offset_"+pg]
		if off > 0 {
			fmt.Printf("- offset_%s: %.1f ms\n", pg, off)
		}
	}
	for _, pg := range []string{"page_1", "page_2"} {
		k := keysetTimes["keyset_"+pg]
		if k > 0 {
			fmt.Printf("- keyset_%s: %.1f ms\n", pg, k)
		}
	}
	if offsetTimes["offset_page_500"] > 0 && keysetTimes["keyset_page_2"] > 0 {
		ratio := offsetTimes["offset_page_500"] / keysetTimes["keyset_page_2"]
		fmt.Printf("\nDeep offset (page 500) is %.1fx slower than keyset page 2 (%.1f ms vs %.1f ms)\n",
			ratio, offsetTimes["offset_page_500"], keysetTimes["keyset_page_2"])
	}

	fmt.Println("\n## FINDINGS SUMMARY")
	if len(slowQueries) == 0 {
		fmt.Println("- No queries exceeded 100ms on org-large dataset.")
	} else {
		fmt.Printf("- **%d queries exceeded 100ms** on org-large:\n", len(slowQueries))
		for _, r := range slowQueries {
			fmt.Printf("  - [%s] %s: %.1f ms\n", r.Category, r.Name, r.ExecMS)
		}
	}

	fmt.Println("\n## RECOMMENDATIONS")
	printRecommendations(results, offsetTimes, keysetTimes)
}

func printRecommendations(results []queryResult, offsetTimes, keysetTimes map[string]float64) {
	recs := []string{}

	if offsetTimes["offset_page_500"] > keysetTimes["keyset_page_2"]*2 {
		recs = append(recs, "Deprecate offset pagination for container list API; keyset pagination (`idx_rs_keyset_page`) keeps latency flat regardless of page depth.")
	}
	if offsetTimes["offset_page_500"] > 100 {
		recs = append(recs, "Deep offset pagination (page 500+) scans and discards ~5000 container keys before returning 10 rows. This is O(offset) by design.")
	}

	for _, r := range results {
		if r.Category == "digest" && r.ExecMS > 50 {
			recs = append(recs, fmt.Sprintf("Digest query '%s' took %.1fms — verify `idx_daily_container_digests_lookback (org_id, cluster_uuid, schedule_type, bucket_date)` is used.", r.Name, r.ExecMS))
		}
		if r.Category == "container_count" && r.Name == "distinct_subquery_count" && r.ExecMS > 50 {
			recs = append(recs, "Pre-computed `org_recommendation_stats.container_count` avoids expensive COUNT(DISTINCT ...) on every list request.")
		}
		if r.Category == "savings" && r.ExecMS > 100 {
			recs = append(recs, "Fleet savings summary runs 4+ correlated subqueries per plugin plus a multi-CTE cluster breakdown. Consider materialized per-org savings or a single UNION ALL aggregation.")
		}
		if r.Category == "history" && strings.Contains(strings.Join(r.Issues, " "), "Seq Scan") {
			recs = append(recs, "Add index on recommendation_history (org_id, namespace, workload, container_name, recorded_at DESC) for container-specific history lookups.")
		}
	}

	// Deduplicate
	seen := map[string]bool{}
	for i, rec := range recs {
		if seen[rec] {
			continue
		}
		seen[rec] = true
		fmt.Printf("%d. %s\n", i+1, rec)
	}
	if len(recs) == 0 {
		fmt.Println("All hot paths perform within acceptable bounds on the seeded org-large dataset.")
	}
}

func printCounts(ctx context.Context, pool *pgxpool.Pool) {
	tables := []string{
		"recommendation_sets", "namespace_recommendation_sets", "node_recommendations",
		"pvc_recommendation_sets", "daily_container_digests", "daily_namespace_digests",
		"gpu_container_digests", "snapshot_recommendation_sets", "snapshot_inventory",
		"recommendation_history", "org_recommendation_stats",
	}
	fmt.Println("\nTable row counts:")
	for _, t := range tables {
		n := mustScalar(ctx, pool, fmt.Sprintf("SELECT COUNT(*)::text FROM %s", t))
		fmt.Printf("  %s: %s\n", t, n)
	}
	for _, org := range []string{"org-small", "org-medium", "org-large"} {
		n := mustScalar(ctx, pool, `
			SELECT container_count::text || ' containers, ' || namespace_count::text || ' namespaces'
			FROM org_recommendation_stats WHERE org_id = $1`, org)
		fmt.Printf("  %s stats: %s\n", org, n)
	}
}

func mustScalar(ctx context.Context, pool *pgxpool.Pool, sql string, args ...any) string {
	var s string
	if err := pool.QueryRow(ctx, sql, args...).Scan(&s); err != nil {
		fatal("query %s: %v", truncate(sql, 60), err)
	}
	return s
}

func mustStrings(ctx context.Context, pool *pgxpool.Pool, sql string, args ...any) [][]string {
	rows, err := pool.Query(ctx, sql, args...)
	if err != nil {
		fatal("query: %v", err)
	}
	defer rows.Close()
	var out [][]string
	for rows.Next() {
		var a, b, c string
		if err := rows.Scan(&a, &b, &c); err != nil {
			fatal("scan: %v", err)
		}
		out = append(out, []string{a, b, c})
	}
	return out
}

func mustStringsFlat(ctx context.Context, pool *pgxpool.Pool, sql string, args ...any) []string {
	rows, err := pool.Query(ctx, sql, args...)
	if err != nil {
		fatal("query: %v", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			fatal("scan: %v", err)
		}
		out = append(out, s)
	}
	return out
}

func truncatePlan(plan string, maxLines int) string {
	lines := strings.Split(plan, "\n")
	if len(lines) <= maxLines {
		return plan
	}
	return strings.Join(lines[:maxLines], "\n") + "\n  ..."
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func fatal(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "FATAL: "+format+"\n", args...)
	os.Exit(1)
}
