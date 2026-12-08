// Kruize vs Native Engine Comparison Tool
//
// This CLI tool compares resource optimization recommendations produced by two
// independent engines that share the same input data:
//
//   - Native Go engine: ingestion.ProcessCSVToDigests -> engine.RecommendAllWorkloads
//   - Kruize (Java):    createPerformanceProfile -> createExperiment -> updateResults -> updateRecommendations
//
// Prerequisites:
//   - Build the Kruize image: cd ~/dev/koku/autotune && ./build.sh -i kruize:local
//   - Generate nise data:     nise report ocp --ros-ocp-info --static-report-file <yaml> --ocp-cluster-id <id> --insights-upload <dir> --daily-reports
//   - Docker daemon running (testcontainers spins up PostgreSQL and Kruize containers)
//
// Usage:
//
//	go run ./cmd/compare/ <nise-ros-csv-path> [cluster-id] [org-id] [cluster-uuid]
//
// Output: comparison.csv with side-by-side recommendations and percentage differences.
package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/golang-migrate/migrate/v4"
	_ "github.com/golang-migrate/migrate/v4/database/postgres"
	_ "github.com/golang-migrate/migrate/v4/source/file"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redhatinsights/ros-ocp-backend/internal/engine"
	"github.com/redhatinsights/ros-ocp-backend/internal/ingestion"
	"github.com/redhatinsights/ros-ocp-backend/internal/types/kruizePayload"
	libcsv "github.com/redhatinsights/ros-ocp-backend/librobne/csv"
	libgpu "github.com/redhatinsights/ros-ocp-backend/librobne/gpu"
	"github.com/redhatinsights/ros-ocp-backend/librobne/pgrec"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
	"github.com/testcontainers/testcontainers-go/wait"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintf(os.Stderr, "Usage: %s <nise-ros-csv-path> [cluster-id] [org-id] [cluster-uuid]\n", os.Args[0])
		os.Exit(1)
	}
	csvPath := os.Args[1]
	clusterID := "comparison-cluster-1"
	clusterUUID := "a1b2c3d4-e5f6-7890-abcd-ef1234567890"
	orgID := "org1234567"
	if len(os.Args) > 2 {
		clusterID = os.Args[2]
	}
	if len(os.Args) > 3 {
		orgID = os.Args[3]
	}
	if len(os.Args) > 4 {
		clusterUUID = os.Args[4]
	}

	ctx := context.Background()

	fmt.Println("=== Kruize vs Native Engine Comparison Tool ===")
	fmt.Printf("CSV: %s\nCluster: %s (UUID: %s)\nOrg: %s\n\n", csvPath, clusterID, clusterUUID, orgID)

	// Step 1: Transform nise CSV to native format
	fmt.Println("[1/7] Transforming nise CSV to native engine format...")
	nativeCSV, hasGPUColumns, err := transformNiseCSV(csvPath)
	if err != nil {
		fatal("transform CSV: %v", err)
	}
	fmt.Printf("  Transformed %d data rows\n", bytes.Count(nativeCSV, []byte("\n"))-1)
	if !hasGPUColumns {
		fmt.Println("  No GPU columns in source CSV (accelerator_*): no MIG recommendations can be produced")
	}

	// Step 2: Start native PostgreSQL
	fmt.Println("[2/7] Starting native engine PostgreSQL...")
	nativePool, nativeTeardown, err := startNativePostgres(ctx)
	if err != nil {
		fatal("native postgres: %v", err)
	}
	deferCleanup(nativeTeardown)
	fmt.Println("  Native PostgreSQL ready")

	// Step 3: Run native engine pipeline
	fmt.Println("[3/7] Running native engine pipeline...")
	native, err := runNativeEngine(ctx, nativePool, nativeCSV, orgID, clusterUUID)
	if err != nil {
		fatal("native engine: %v", err)
	}
	fmt.Printf("  Native engine produced %d container recommendations\n", len(native.ContainerRecs))
	switch {
	case !hasGPUColumns:
		fmt.Println("  GPU/MIG: skipped (source CSV carries no GPU columns)")
	case len(native.ServerMIG)+len(native.CLIMIG) == 0:
		fmt.Println("  GPU/MIG: GPU columns present but no MIG recommendation produced (need >=1 day of GPU data on a MIG-capable model)")
	default:
		fmt.Printf("  GPU/MIG rows persisted: server=%d cli=%d\n", len(native.ServerMIG), len(native.CLIMIG))
	}

	// Step 4: Start Kruize + its PostgreSQL
	fmt.Println("[4/7] Starting Kruize + PostgreSQL...")
	kruizeURL, kruizeTeardown, err := startKruize(ctx)
	if err != nil {
		fatal("kruize: %v", err)
	}
	deferCleanup(kruizeTeardown)
	fmt.Printf("  Kruize ready at %s\n", kruizeURL)

	// Step 5: Run Kruize pipeline
	fmt.Println("[5/7] Running Kruize pipeline...")
	kruizeRecs, err := runKruizePipeline(kruizeURL, csvPath, clusterUUID, orgID)
	if err != nil {
		fmt.Fprintf(os.Stderr, "  WARNING: Kruize pipeline error: %v\n", err)
		kruizeRecs = nil
	} else {
		fmt.Printf("  Kruize produced %d recommendations\n", len(kruizeRecs))
	}

	// Step 6: Generate comparison
	fmt.Println("[6/7] Generating comparison spreadsheet...")
	outputPath := "comparison.csv"
	migMismatches, err := writeComparison(outputPath, native.ContainerRecs, kruizeRecs, native.ServerMIG, native.CLIMIG, clusterID)
	if err != nil {
		fatal("comparison output: %v", err)
	}
	fmt.Printf("  Written to %s\n", outputPath)

	// Step 7: Print summary
	fmt.Println("[7/7] Summary:")
	printSummary(native.ContainerRecs, kruizeRecs)
	printMIGSummary(native.ServerMIG, native.CLIMIG, migMismatches)

	runCleanups()

	// MIG is a server-vs-CLI check of one input and one body of math: a
	// divergence is a defect, not an engine difference. Fail after the CSV is
	// written so the mismatched row stays inspectable.
	if migMismatches > 0 {
		fatal("GPU/MIG comparison found %d mismatched row(s); see %s", migMismatches, outputPath)
	}
}

// cleanups are the resources this run created: PostgreSQL pools, containers
// and the shared Kruize Docker network. They live in a registry rather than in
// defers because fatal() exits through os.Exit, which skips defers — and with
// the testcontainers reaper disabled (TESTCONTAINERS_RYUK_DISABLED=1, the
// documented rootless-podman setup) nothing else removes the network, so the
// next run failed at step 4 with "network kruize-compare-net already exists".
var cleanups []func()

// deferCleanup registers fn to run on the way out, success or fatal.
func deferCleanup(fn func()) {
	cleanups = append(cleanups, fn)
}

// runCleanups runs the registered cleanups in reverse creation order and
// empties the registry, so a second call is a no-op.
func runCleanups() {
	for i := len(cleanups) - 1; i >= 0; i-- {
		cleanups[i]()
	}
	cleanups = nil
}

func fatal(format string, args ...any) {
	runCleanups()
	fmt.Fprintf(os.Stderr, "FATAL: "+format+"\n", args...)
	os.Exit(1)
}

// transformNiseCSV reads a nise-generated ROS CSV (operator format) and selects
// the columns required by the native engine's CSV parser. Since the native parser
// was updated to accept operator column names directly (Phase 4 prerequisite),
// no renaming is needed -- columns are passed through as-is.
//
// The second return reports whether the source carried GPU identity at all. A
// CSV without accelerator_model_name cannot produce GPU digests, so the caller
// can say "this input has no GPU data" instead of leaving "no MIG rows" to be
// read as a recommendation bug (#1130).
func transformNiseCSV(path string) ([]byte, bool, error) {
	f, err := os.Open(filepath.Clean(path)) //nolint:gosec // G304: explicit CLI-supplied CSV path
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = f.Close() }()

	reader := csv.NewReader(f)
	header, err := reader.Read()
	if err != nil {
		return nil, false, fmt.Errorf("reading header: %w", err)
	}

	// Columns the native parser requires or accepts (in output order).
	// oom_count is optional -- included when present in source CSV. The GPU
	// columns are the operator names librobne/csv/parse.go indexes; dropping
	// them here left gpu_container_digests empty and MIG invisible (#1130).
	wantedCols := []string{
		"interval_start", "interval_end", "namespace", "workload",
		"workload_type", "container_name", "pod",
		"cpu_request_container_avg", "cpu_limit_container_avg",
		"cpu_usage_container_avg", "cpu_throttle_container_avg",
		"memory_request_container_avg", "memory_limit_container_avg",
		"memory_usage_container_avg", "memory_rss_usage_container_avg",
		"oom_count",
		"node", "gpu_uuid",
		"accelerator_model_name", "accelerator_profile_name",
		"accelerator_frame_buffer_usage_min", "accelerator_frame_buffer_usage_max",
		"accelerator_frame_buffer_usage_avg",
		"tensor_pipe_active_min", "tensor_pipe_active_max", "tensor_pipe_active_avg",
		"dram_active_min", "dram_active_max", "dram_active_avg",
		"sm_active_min", "sm_active_max", "sm_active_avg",
	}

	// Build index: find which source columns exist
	srcIndices := map[string]int{}
	for i, h := range header {
		srcIndices[h] = i
	}

	// Verify required columns
	required := []string{"interval_start", "interval_end", "namespace", "workload", "container_name",
		"cpu_request_container_avg", "cpu_usage_container_avg",
		"memory_request_container_avg", "memory_usage_container_avg"}
	for _, r := range required {
		if _, ok := srcIndices[r]; !ok {
			return nil, false, fmt.Errorf("missing required column %q in nise CSV", r)
		}
	}

	hasGPUColumns := false
	for _, col := range wantedCols {
		if !strings.HasPrefix(col, "accelerator_") && !strings.HasPrefix(col, "tensor_pipe_") &&
			!strings.HasPrefix(col, "dram_") && !strings.HasPrefix(col, "sm_") && col != "gpu_uuid" {
			continue
		}
		if _, ok := srcIndices[col]; ok {
			hasGPUColumns = true
			break
		}
	}

	// Filter wantedCols to only those present in the source CSV
	var outputCols []string
	var outputIndices []int
	for _, col := range wantedCols {
		if idx, ok := srcIndices[col]; ok {
			outputCols = append(outputCols, col)
			outputIndices = append(outputIndices, idx)
		}
	}

	var buf bytes.Buffer
	writer := csv.NewWriter(&buf)
	_ = writer.Write(outputCols)

	for {
		record, err := reader.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, false, fmt.Errorf("reading row: %w", err)
		}

		row := make([]string, len(outputCols))
		for i, idx := range outputIndices {
			if idx < len(record) {
				row[i] = record[idx]
			}
		}
		_ = writer.Write(row)
	}
	writer.Flush()

	return buf.Bytes(), hasGPUColumns, nil
}

// startNativePostgres spins up a PostgreSQL 16 testcontainer, applies schema
// migrations, and creates monthly partitions for daily_container_digests covering
// 6 months back to 3 months ahead of the current date.
func startNativePostgres(ctx context.Context) (*pgxpool.Pool, func(), error) {
	pgC, err := postgres.Run(ctx, "postgres:16",
		postgres.WithDatabase("rosocp"),
		postgres.WithUsername("postgres"),
		postgres.WithPassword("postgres"),
		testcontainers.WithWaitStrategy(wait.ForLog("database system is ready to accept connections").
			WithOccurrence(2).WithStartupTimeout(60*time.Second)),
	)
	if err != nil {
		return nil, nil, fmt.Errorf("start postgres: %w", err)
	}

	connStr, err := pgC.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		_ = pgC.Terminate(ctx)
		return nil, nil, fmt.Errorf("connection string: %w", err)
	}

	// Run migrations
	migrationsDir, err := filepath.Abs("migrations")
	if err != nil {
		_ = pgC.Terminate(ctx)
		return nil, nil, fmt.Errorf("migrations path: %w", err)
	}
	m, err := migrate.New("file://"+migrationsDir, connStr)
	if err != nil {
		_ = pgC.Terminate(ctx)
		return nil, nil, fmt.Errorf("init migrate: %w", err)
	}
	if err := m.Up(); err != nil && err != migrate.ErrNoChange {
		_ = pgC.Terminate(ctx)
		return nil, nil, fmt.Errorf("run migrations: %w", err)
	}

	pool, err := pgxpool.New(ctx, connStr)
	if err != nil {
		_ = pgC.Terminate(ctx)
		return nil, nil, fmt.Errorf("connect pool: %w", err)
	}

	// Create partitions for the past 6 months + future 3 months to cover any nise data range
	_, err = pool.Exec(ctx, `
		DO $$ DECLARE
			month_start DATE; month_end DATE; part_name TEXT;
		BEGIN
			FOR i IN -6..3 LOOP
				month_start := date_trunc('month', CURRENT_DATE) + (i || ' months')::interval;
				month_end   := month_start + '1 month'::interval;
				part_name   := 'daily_container_digests_' || to_char(month_start, 'YYYYMM');
				IF NOT EXISTS (SELECT 1 FROM pg_class WHERE relname = part_name) THEN
					EXECUTE format(
						'CREATE TABLE IF NOT EXISTS %I PARTITION OF daily_container_digests FOR VALUES FROM (%L) TO (%L)',
						part_name, month_start, month_end
					);
				END IF;
			END LOOP;
		END $$;
	`)
	if err != nil {
		pool.Close()
		_ = pgC.Terminate(ctx)
		return nil, nil, fmt.Errorf("create partitions: %w", err)
	}

	teardown := func() {
		pool.Close()
		_ = pgC.Terminate(ctx)
	}
	return pool, teardown, nil
}

// nativeRun is what the native half of the harness produces: container
// recommendations from the engine, plus the MIG rows written by the two writers
// that must agree (#1130).
type nativeRun struct {
	ContainerRecs []engine.ContainerRec
	ServerMIG     []migRow
	CLIMIG        []migRow
}

// cliClusterUUID is the second tenant the CLI writer uses so both MIG writers
// can be read back from gpu_mig_recommendation_sets in one run. The table key
// includes cluster_uuid; writing both writers under one UUID would let the
// later upsert overwrite the earlier side and hide a divergence.
const cliClusterUUID = "c11c11c1-1111-4111-8111-111111111111"

// runNativeEngine ingests the transformed CSV into daily digests via the native
// pipeline, runs RecommendAllWorkloads for the container comparison, then
// produces MIG rows through both writers: the server path
// (PersistGPUMIGRecommendationSets, which re-queries digests) and the CLI path
// (in-memory librobne recs -> pgrec.WriteGPURecs). Kruize has no MIG model, so
// MIG is server-vs-CLI (#1130).
func runNativeEngine(ctx context.Context, pool *pgxpool.Pool, csvData []byte, orgID, clusterID string) (nativeRun, error) {
	var out nativeRun
	if err := ingestion.ProcessCSVToDigests(ctx, pool, bytes.NewReader(csvData), orgID, clusterID); err != nil {
		return out, fmt.Errorf("ingest: %w", err)
	}

	// Determine date range from the digests (aggregates are NULL when no rows exist).
	var minD, maxD sql.NullTime
	err := pool.QueryRow(ctx, `SELECT MIN(bucket_date), MAX(bucket_date) FROM daily_container_digests WHERE org_id=$1 AND cluster_uuid=$2`, orgID, clusterID).Scan(&minD, &maxD)
	if err != nil {
		return out, fmt.Errorf("query date range: %w", err)
	}
	if !minD.Valid || !maxD.Valid {
		return out, fmt.Errorf("no digest rows for org=%s cluster=%s", orgID, clusterID)
	}
	minDate, maxDate := minD.Time, maxD.Time

	recs, err := engine.RecommendAllWorkloads(ctx, pool, orgID, clusterID, minDate, maxDate, engine.OOMConfig{})
	if err != nil {
		return out, fmt.Errorf("recommend: %w", err)
	}
	out.ContainerRecs = recs

	// One term set for both MIG writers: a difference in windows is not a
	// writer defect and would only add noise to the comparison.
	gpuTerms := engine.DefaultTermsForPlugin("gpu")

	// Server path: re-query the digests and persist with the org's threshold
	// settings. `end` follows the data, not wall clock, so historical nise
	// payloads still produce rows.
	if err := engine.PersistGPUMIGRecommendationSetsAt(ctx, pool, orgID, clusterID, gpuTerms, nil, maxDate.AddDate(0, 0, 1)); err != nil {
		return out, fmt.Errorf("persist server MIG: %w", err)
	}
	if out.ServerMIG, err = readMIGRows(ctx, pool, orgID, clusterID); err != nil {
		return out, fmt.Errorf("read server MIG: %w", err)
	}

	// CLI path: the same CSV through in-memory librobne digests and the CLI's
	// MIG writer, under its own tenant.
	if err := writeCLIMIGRows(ctx, pool, csvData, orgID, cliClusterUUID, gpuTerms, maxDate); err != nil {
		return out, fmt.Errorf("persist CLI MIG: %w", err)
	}
	if out.CLIMIG, err = readMIGRows(ctx, pool, orgID, cliClusterUUID); err != nil {
		return out, fmt.Errorf("read CLI MIG: %w", err)
	}
	return out, nil
}

// migRow is the identity and comparison shape read back from
// gpu_mig_recommendation_sets.
type migRow struct {
	Namespace          string
	Workload           string
	WorkloadType       string
	Container          string
	Term               string
	GPUModel           string
	RecommendedProfile string
	CurrentProfile     string
	Classification     string
	Confidence         float32
}

// readMIGRows reads one tenant's persisted MIG rows, ordered so the output CSV
// is stable between runs.
func readMIGRows(ctx context.Context, pool *pgxpool.Pool, orgID, clusterUUID string) ([]migRow, error) {
	rows, err := pool.Query(ctx, `
		SELECT namespace, workload, workload_type, container_name, term,
		       gpu_model_name, recommended_gpu_profile, current_gpu_profile,
		       gpu_classification, confidence
		FROM gpu_mig_recommendation_sets
		WHERE org_id = $1 AND cluster_uuid = $2::uuid
		ORDER BY namespace, workload, workload_type, container_name, term`,
		orgID, clusterUUID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []migRow
	for rows.Next() {
		var r migRow
		if err := rows.Scan(&r.Namespace, &r.Workload, &r.WorkloadType, &r.Container, &r.Term,
			&r.GPUModel, &r.RecommendedProfile, &r.CurrentProfile, &r.Classification, &r.Confidence); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// writeCLIMIGRows reproduces the `robne` CLI's GPU path on the transformed CSV:
// parse rows, digest them in memory, recommend per term, and persist through
// pgrec.WriteGPURecs (the CLI's MIG writer).
func writeCLIMIGRows(ctx context.Context, pool *pgxpool.Pool, csvData []byte, orgID, clusterUUID string, terms []engine.TermConfig, lastReported time.Time) error {
	rows, _, err := libcsv.ParseRows(bytes.NewReader(csvData))
	if err != nil {
		return fmt.Errorf("parse CSV for CLI digest: %w", err)
	}
	ds := libcsv.DailyGPUDigests(rows)

	settings := libgpu.DefaultGPUThresholdSettings()
	var writes []pgrec.GPURecWrite
	for key, days := range ds.Grouped {
		if len(days) == 0 {
			continue
		}
		latest := libgpu.LatestGPUDigest(days).IntervalStart
		for _, tc := range terms {
			window := libgpu.FilterGPUByWindow(days, latest, tc.WindowDays)
			if len(window) < tc.MinDataDays {
				continue
			}
			rec := libgpu.RecommendGPUWithSettings(window, settings)
			if rec == nil {
				continue
			}
			rec.Term = tc.Name
			writes = append(writes, pgrec.GPURecWrite{
				Namespace:     key.Namespace,
				Workload:      key.Workload,
				WorkloadType:  ds.Kinds[key],
				ContainerName: key.ContainerName,
				NodeName:      ds.NodeMap[key],
				Rec:           *rec,
			})
		}
	}
	return pgrec.WriteGPURecs(ctx, pool, orgID, clusterUUID, writes, lastReported)
}

// startKruize creates a shared Docker network, starts a dedicated PostgreSQL for
// Kruize, generates a cdappconfig.json with connection details, and launches the
// kruize:local container. Returns the Kruize API base URL.
func startKruize(ctx context.Context) (string, func(), error) {
	net, err := testcontainers.GenericNetwork(ctx, testcontainers.GenericNetworkRequest{ //nolint:staticcheck // SA1019: network.New mints UUID names; this tool needs the fixed kruize-compare-net name
		NetworkRequest: testcontainers.NetworkRequest{Name: "kruize-compare-net"}, //nolint:staticcheck // SA1019: see above
	})
	if err != nil {
		return "", nil, fmt.Errorf("create network: %w", err)
	}

	pgAlias := "kruize-db"

	kruizePG, err := postgres.Run(ctx, "postgres:16",
		postgres.WithDatabase("kruizeDB"),
		postgres.WithUsername("kruize"),
		postgres.WithPassword("kruize"),
		testcontainers.WithWaitStrategy(wait.ForLog("database system is ready to accept connections").
			WithOccurrence(2).WithStartupTimeout(60*time.Second)),
		testcontainers.CustomizeRequest(testcontainers.GenericContainerRequest{
			ContainerRequest: testcontainers.ContainerRequest{
				Networks:       []string{"kruize-compare-net"},
				NetworkAliases: map[string][]string{"kruize-compare-net": {pgAlias}},
			},
		}),
	)
	if err != nil {
		_ = net.Remove(ctx)
		return "", nil, fmt.Errorf("start kruize postgres: %w", err)
	}

	// Generate cdappconfig.json (same format as scripts/cdappconfig.json)
	cdAppConfig := map[string]any{
		"database": map[string]any{
			"adminPassword": "kruize",
			"adminUsername": "kruize",
			"hostname":      pgAlias,
			"name":          "kruizeDB",
			"password":      "kruize",
			"port":          5432,
			"username":      "kruize",
			"sslMode":       "disable",
		},
	}
	cdAppConfigJSON, _ := json.MarshalIndent(cdAppConfig, "", "  ")

	tmpDir, err := os.MkdirTemp("", "kruize-config-*")
	if err != nil {
		_ = kruizePG.Terminate(ctx)
		_ = net.Remove(ctx)
		return "", nil, fmt.Errorf("tmpdir: %w", err)
	}
	cdAppCfgPath := filepath.Join(tmpDir, "cdappconfig.json")
	_ = os.WriteFile(cdAppCfgPath, cdAppConfigJSON, 0644) //nolint:gosec // G306: non-secret generated Kruize config in a fresh tmpDir

	req := testcontainers.ContainerRequest{
		Image:        "kruize:local",
		ExposedPorts: []string{"8080/tcp"},
		Networks:     []string{"kruize-compare-net"},
		Env: map[string]string{
			"LOGGING_LEVEL":                 "info",
			"ROOT_LOGGING_LEVEL":            "error",
			"DB_CONFIG_FILE":                "/tmp/cdappconfig.json",
			"dbdriver":                      "jdbc:postgresql://",
			"database_name":                 "kruizeDB",
			"clustertype":                   "kubernetes",
			"k8stype":                       "minikube",
			"authtype":                      "",
			"monitoringagent":               "prometheus",
			"monitoringservice":             "prometheus-k8s",
			"monitoringendpoint":            "prometheus-k8s",
			"savetodb":                      "true",
			"local":                         "true",
			"LOG_ALL_HTTP_REQ_AND_RESPONSE": "true",
			"hibernate_dialect":             "org.hibernate.dialect.PostgreSQLDialect",
			"hibernate_driver":              "org.postgresql.Driver",
			"hibernate_c3p0minsize":         "2",
			"hibernate_c3p0maxsize":         "5",
			"hibernate_c3p0timeout":         "300",
			"hibernate_c3p0maxstatements":   "50",
			"hibernate_hbm2ddlauto":         "update",
			"hibernate_showsql":             "false",
			"hibernate_timezone":            "UTC",
			"plots":                         "true",
		},
		Files: []testcontainers.ContainerFile{
			{HostFilePath: cdAppCfgPath, ContainerFilePath: "/tmp/cdappconfig.json", FileMode: 0644},
		},
		WaitingFor: wait.ForHTTP("/health").WithPort("8080/tcp").WithStartupTimeout(180 * time.Second),
	}

	kruizeC, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		ContainerRequest: req,
		Started:          true,
	})
	if err != nil {
		// Try to get logs for debugging
		if kruizeC != nil {
			logs, _ := kruizeC.Logs(ctx)
			if logs != nil {
				logBytes, _ := io.ReadAll(logs)
				fmt.Fprintf(os.Stderr, "Kruize container logs:\n%s\n", string(logBytes))
			}
		}
		_ = kruizePG.Terminate(ctx)
		_ = net.Remove(ctx)
		_ = os.RemoveAll(tmpDir)
		return "", nil, fmt.Errorf("start kruize: %w", err)
	}

	kruizeHost, _ := kruizeC.Host(ctx)
	kruizePort, _ := kruizeC.MappedPort(ctx, "8080")
	kruizeURL := fmt.Sprintf("http://%s:%s", kruizeHost, kruizePort.Port())

	teardown := func() {
		_ = kruizeC.Terminate(ctx)
		_ = kruizePG.Terminate(ctx)
		_ = net.Remove(ctx)
		_ = os.RemoveAll(tmpDir)
	}

	return kruizeURL, teardown, nil
}

// kruizeRec holds one Kruize recommendation for comparison.
type kruizeRec struct {
	Namespace    string
	Workload     string
	WorkloadType string
	Container    string
	Term         string
	Engine       string
	CPUReqMC     int64
	CPULimMC     int64
	MemReqKiB    int64
	MemLimKiB    int64
}

// runKruizePipeline drives the full Kruize recommendation lifecycle:
// 1. Creates a performance profile from resource_optimization_openshift.json
// 2. Parses the nise CSV to discover workloads and group data by interval
// 3. Creates one Kruize experiment per workload
// 4. Sends metric data for each 15-minute interval via updateResults
// 5. Fetches final recommendations via updateRecommendations.
func runKruizePipeline(kruizeURL, niseCSVPath, clusterUUID, orgID string) ([]kruizeRec, error) {
	client := &http.Client{Timeout: 120 * time.Second}

	// Step 1: Create performance profile
	fmt.Println("  Creating performance profile...")
	profileJSON, err := os.ReadFile("resource_optimization_openshift.json")
	if err != nil {
		return nil, fmt.Errorf("read profile: %w", err)
	}
	resp, err := client.Post(kruizeURL+"/createPerformanceProfile", "application/json", bytes.NewReader(profileJSON))
	if err != nil {
		return nil, fmt.Errorf("create profile: %w", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != 201 && resp.StatusCode != 200 {
		fmt.Printf("  Profile creation status: %d - %s\n", resp.StatusCode, string(body))
	}

	// Step 2: Parse nise CSV to build experiments
	f, err := os.Open(filepath.Clean(niseCSVPath)) //nolint:gosec // G304: explicit CLI-supplied CSV path
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()

	reader := csv.NewReader(f)
	header, err := reader.Read()
	if err != nil {
		return nil, fmt.Errorf("read header: %w", err)
	}
	colIdx := map[string]int{}
	for i, h := range header {
		colIdx[h] = i
	}

	type workloadKey struct {
		namespace, workload, workloadType string
	}
	type intervalData struct {
		containers []map[string]interface{}
	}

	workloadContainers := map[workloadKey]map[string]string{}
	intervalGroups := map[string]*intervalData{} // key: interval_end

	for {
		record, err := reader.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}

		col := func(name string) string {
			if idx, ok := colIdx[name]; ok && idx < len(record) {
				return record[idx]
			}
			return ""
		}

		ns := col("namespace")
		workload := col("workload")
		wlType := col("workload_type")
		container := col("container_name")
		intervalEnd := col("interval_end")
		imageName := col("image_name")

		wk := workloadKey{ns, workload, wlType}
		if workloadContainers[wk] == nil {
			workloadContainers[wk] = map[string]string{}
		}
		workloadContainers[wk][container] = imageName

		if intervalGroups[intervalEnd] == nil {
			intervalGroups[intervalEnd] = &intervalData{}
		}

		row := map[string]interface{}{
			"namespace":       ns,
			"k8s_object_type": wlType,
			"k8s_object_name": workload,
			"container_name":  container,
			"image_name":      imageName,
			"interval_start":  col("interval_start"),
			"interval_end":    intervalEnd,
		}
		// Add all metric columns
		metricCols := []string{
			"cpu_request_container_avg", "cpu_request_container_sum",
			"cpu_limit_container_avg", "cpu_limit_container_sum",
			"cpu_usage_container_avg", "cpu_usage_container_min", "cpu_usage_container_max", "cpu_usage_container_sum",
			"cpu_throttle_container_avg", "cpu_throttle_container_max", "cpu_throttle_container_sum",
			"memory_request_container_avg", "memory_request_container_sum",
			"memory_limit_container_avg", "memory_limit_container_sum",
			"memory_usage_container_avg", "memory_usage_container_min", "memory_usage_container_max", "memory_usage_container_sum",
			"memory_rss_usage_container_avg", "memory_rss_usage_container_min", "memory_rss_usage_container_max", "memory_rss_usage_container_sum",
		}
		for _, mc := range metricCols {
			row[mc] = col(mc)
		}

		intervalGroups[intervalEnd].containers = append(intervalGroups[intervalEnd].containers, row)
	}

	// Step 3: Create experiments (one per workload)
	experimentNames := map[workloadKey]string{}
	for wk, containers := range workloadContainers {
		// The kind is part of the workload's identity: two objects may share a
		// namespace and name with different kinds (a legal Kubernetes state), and
		// without it they would target one experiment and merge their metrics.
		expName := fmt.Sprintf("%s|%s|%s|%s|%s", orgID, clusterUUID, wk.namespace, wk.workload, wk.workloadType)
		experimentNames[wk] = expName

		containerList := []map[string]string{}
		for cn, img := range containers {
			containerList = append(containerList, map[string]string{
				"container_name":       cn,
				"container_image_name": img,
			})
		}

		payload, err := kruizePayload.GetCreateExperimentPayload(
			expName,
			fmt.Sprintf("%s;%s", orgID, clusterUUID),
			containerList,
			map[string]string{
				"namespace":       wk.namespace,
				"k8s_object_type": wk.workloadType,
				"k8s_object_name": wk.workload,
			},
		)
		if err != nil {
			return nil, fmt.Errorf("create experiment payload: %w", err)
		}

		fmt.Printf("  Creating experiment: %s\n", expName)
		resp, err := client.Post(kruizeURL+"/createExperiment", "application/json", bytes.NewReader(payload))
		if err != nil {
			return nil, fmt.Errorf("create experiment %s: %w", expName, err)
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != 201 {
			fmt.Printf("    Status %d: %s\n", resp.StatusCode, truncate(string(body), 200))
		}
	}

	// Step 4: Update results - build Kruize payloads directly
	fmt.Println("  Sending metrics to Kruize...")

	// Sort intervals chronologically
	intervalKeys := make([]string, 0, len(intervalGroups))
	for k := range intervalGroups {
		intervalKeys = append(intervalKeys, k)
	}
	sort.Strings(intervalKeys)

	var maxEndTime time.Time
	sentCount := 0
	for _, intervalEnd := range intervalKeys {
		ig := intervalGroups[intervalEnd]

		byWorkload := map[workloadKey][]map[string]interface{}{}
		for _, row := range ig.containers {
			wk := workloadKey{
				namespace:    row["namespace"].(string),
				workload:     row["k8s_object_name"].(string),
				workloadType: row["k8s_object_type"].(string),
			}
			byWorkload[wk] = append(byWorkload[wk], row)
		}

		for wk, rows := range byWorkload {
			expName := experimentNames[wk]

			iStart, _ := parseNiseTimestamp(rows[0]["interval_start"].(string))
			iEnd, _ := parseNiseTimestamp(intervalEnd)
			iStartISO := iStart.UTC().Format("2006-01-02T15:04:05.000Z")
			iEndISO := iEnd.UTC().Format("2006-01-02T15:04:05.000Z")

			// Build container metrics manually
			var containers []map[string]any
			for _, row := range rows {
				c := buildKruizeContainerMetrics(row)
				containers = append(containers, c)
			}

			payload := []map[string]any{{
				"version":             "1.0",
				"experiment_name":     expName,
				"interval_start_time": iStartISO,
				"interval_end_time":   iEndISO,
				"kubernetes_objects": []map[string]any{{
					"type":       wk.workloadType,
					"name":       wk.workload,
					"namespace":  wk.namespace,
					"containers": containers,
				}},
			}}

			payloadJSON, _ := json.Marshal(payload)
			resp, err := client.Post(kruizeURL+"/updateResults", "application/json", bytes.NewReader(payloadJSON))
			if err != nil {
				fmt.Printf("    WARNING: updateResults failed for %s: %v\n", expName, err)
				continue
			}
			body, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode == 201 {
				sentCount++
			} else if resp.StatusCode != 400 || sentCount == 0 {
				// Only log first few 400s to avoid flooding
				fmt.Printf("    WARNING: updateResults %d for %s: %s\n", resp.StatusCode, expName, truncate(string(body), 200))
			}
		}

		t, err := parseNiseTimestamp(intervalEnd)
		if err == nil && t.After(maxEndTime) {
			maxEndTime = t
		}
	}
	fmt.Printf("  Sent %d metric batches successfully\n", sentCount)

	if maxEndTime.IsZero() {
		return nil, fmt.Errorf("no valid interval timestamps found")
	}

	// Step 5: Fetch recommendations
	fmt.Println("  Fetching Kruize recommendations...")
	var results []kruizeRec

	for wk, expName := range experimentNames {
		endTimeStr := maxEndTime.UTC().Format("2006-01-02T15:04:05.000Z")
		reqURL := fmt.Sprintf("%s/updateRecommendations?experiment_name=%s&interval_end_time=%s",
			kruizeURL, expName, endTimeStr)

		req, _ := http.NewRequest("POST", reqURL, nil)
		resp, err := client.Do(req)
		if err != nil {
			fmt.Printf("    WARNING: updateRecommendations failed for %s: %v\n", expName, err)
			continue
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()

		if resp.StatusCode == 400 {
			fmt.Printf("    Kruize returned 400 for %s: %s\n", expName, truncate(string(body), 200))
			continue
		}

		var listRecs []kruizePayload.ListRecommendations
		if err := json.Unmarshal(body, &listRecs); err != nil {
			fmt.Printf("    WARNING: unmarshal failed for %s: %v\n", expName, err)
			continue
		}

		for _, lr := range listRecs {
			for _, ko := range lr.Kubernetes_objects {
				for _, cont := range ko.Containers {
					recs := extractKruizeTermRecs(cont.Recommendations, wk.namespace, wk.workload, wk.workloadType, cont.Container_name)
					results = append(results, recs...)
				}
			}
		}
	}

	return results, nil
}

// buildKruizeContainerMetrics converts a single nise CSV row into the nested
// JSON structure that Kruize's /updateResults endpoint expects, mapping nise
// column names (e.g. cpu_usage_container_avg) to Kruize metric names
// (e.g. cpuUsage) with aggregation_info (sum, avg, min, max).
func buildKruizeContainerMetrics(row map[string]interface{}) map[string]any {
	s := func(key string) string {
		if v, ok := row[key]; ok {
			return fmt.Sprintf("%v", v)
		}
		return ""
	}

	metricsMap := []struct {
		name                           string
		sumKey, avgKey, minKey, maxKey string
		format                         string
	}{
		{"cpuRequest", "cpu_request_container_sum", "cpu_request_container_avg", "", "", "cores"},
		{"cpuLimit", "cpu_limit_container_sum", "cpu_limit_container_avg", "", "", "cores"},
		{"cpuUsage", "cpu_usage_container_sum", "cpu_usage_container_avg", "cpu_usage_container_min", "cpu_usage_container_max", "cores"},
		{"cpuThrottle", "cpu_throttle_container_sum", "cpu_throttle_container_avg", "", "cpu_throttle_container_max", "cores"},
		{"memoryRequest", "memory_request_container_sum", "memory_request_container_avg", "", "", "bytes"},
		{"memoryLimit", "memory_limit_container_sum", "memory_limit_container_avg", "", "", "bytes"},
		{"memoryUsage", "memory_usage_container_sum", "memory_usage_container_avg", "memory_usage_container_min", "memory_usage_container_max", "bytes"},
		{"memoryRSS", "memory_rss_usage_container_sum", "memory_rss_usage_container_avg", "memory_rss_usage_container_min", "memory_rss_usage_container_max", "bytes"},
	}

	var metrics []map[string]any
	for _, m := range metricsMap {
		sumVal := s(m.sumKey)
		avgVal := s(m.avgKey)
		if sumVal == "" || avgVal == "" {
			continue
		}
		aggInfo := map[string]any{
			"sum":    sumVal,
			"avg":    avgVal,
			"format": m.format,
		}
		if m.minKey != "" {
			aggInfo["min"] = s(m.minKey)
		}
		if m.maxKey != "" {
			aggInfo["max"] = s(m.maxKey)
		}
		metrics = append(metrics, map[string]any{
			"name":    m.name,
			"results": map[string]any{"aggregation_info": aggInfo},
		})
	}

	return map[string]any{
		"container_image_name": s("image_name"),
		"container_name":       s("container_name"),
		"metrics":              metrics,
	}
}

func extractKruizeTermRecs(rec kruizePayload.Recommendation, ns, wl, wlType, container string) []kruizeRec {
	var results []kruizeRec

	for _, recData := range rec.Data {
		terms := map[string]kruizePayload.RecommendationTerm{
			"short_term":  recData.RecommendationTerms.Short_term,
			"medium_term": recData.RecommendationTerms.Medium_term,
			"long_term":   recData.RecommendationTerms.Long_term,
		}

		for termName, term := range terms {
			if term.RecommendationEngines == nil {
				continue
			}

			for _, engPair := range []struct {
				name string
				eng  kruizePayload.RecommendationEngineObject
			}{
				{"cost", term.RecommendationEngines.Cost},
				{"performance", term.RecommendationEngines.Performance},
			} {
				cfg := engPair.eng.Config
				kr := kruizeRec{
					Namespace:    ns,
					Workload:     wl,
					WorkloadType: wlType,
					Container:    container,
					Term:         termName,
					Engine:       engPair.name,
					CPUReqMC:     coresToMillicores(cfg.Requests.Cpu.Amount),
					CPULimMC:     coresToMillicores(cfg.Limits.Cpu.Amount),
					MemReqKiB:    bytesToKiB(cfg.Requests.Memory.Amount),
					MemLimKiB:    bytesToKiB(cfg.Limits.Memory.Amount),
				}
				results = append(results, kr)
			}
		}
	}
	return results
}

func coresToMillicores(cores float64) int64 {
	return int64(math.Round(cores * 1000))
}

func bytesToKiB(b float64) int64 {
	if b == 0 {
		return 0
	}
	// Kruize may return MiB - check magnitude
	// If format is "MiB", multiply by 1024
	// Otherwise assume bytes
	return int64(math.Round(b / 1024))
}

type comparisonRow struct {
	ClusterID       string
	Namespace       string
	Workload        string
	WorkloadType    string
	Container       string
	Term            string
	Engine          string
	NativeCPUReqMC  int64
	NativeCPULimMC  int64
	NativeMemReqKiB int64
	NativeMemLimKiB int64
	KruizeCPUReqMC  int64
	KruizeCPULimMC  int64
	KruizeMemReqKiB int64
	KruizeMemLimKiB int64
	CPUReqDiffPct   string
	MemReqDiffPct   string

	// MIG rows carry the server and CLI sides of one gpu_mig_recommendation_sets
	// row; container rows leave these empty (#1130).
	RowKind   string
	ServerMIG *migRow
	CLIMIG    *migRow
	MIGMatch  string
}

// migComparisonKey is the identity a MIG row must match on. workload_type is
// part of it on purpose: the #1129 defect dropped the kind on one writer and
// the row then matched nothing, silently.
type migComparisonKey struct {
	namespace, workload, workloadType, container, term string
}

func migKeyOf(r migRow) migComparisonKey {
	return migComparisonKey{r.Namespace, r.Workload, r.WorkloadType, r.Container, r.Term}
}

// migRowsAgree compares the fields the harness promises are identical across
// the server and CLI writers. Savings, idle state and notification codes are
// cost/settings-dependent by design and are out of scope.
func migRowsAgree(server, cli migRow) bool {
	return server.GPUModel == cli.GPUModel &&
		server.RecommendedProfile == cli.RecommendedProfile &&
		server.CurrentProfile == cli.CurrentProfile &&
		server.Classification == cli.Classification &&
		math.Abs(float64(server.Confidence-cli.Confidence)) < 1e-6
}

// writeComparison joins native and Kruize recommendations by (namespace, workload,
// workload type, container, term, engine), normalizing term names ("short_term" ->
// "short"), and writes a CSV with both engines' values and percentage differences.
// MIG rows are appended as row_kind=gpu_mig, joined on identity without engine,
// and the returned count is the number of MIG rows that did not match.
func writeComparison(
	path string,
	nativeRecs []engine.ContainerRec,
	kruizeRecs []kruizeRec,
	serverMIG, cliMIG []migRow,
	clusterID string,
) (int, error) {
	type recKey struct {
		ns, wl, wlType, container, term, engine string
	}

	// Normalize term names: native uses "short"/"medium"/"long",
	// Kruize uses "short_term"/"medium_term"/"long_term"
	normTerm := func(t string) string {
		switch t {
		case "short", "short_term":
			return "short"
		case "medium", "medium_term":
			return "medium"
		case "long", "long_term":
			return "long"
		}
		return t
	}

	kruizeMap := map[recKey]*kruizeRec{}
	for i := range kruizeRecs {
		kr := &kruizeRecs[i]
		k := recKey{kr.Namespace, kr.Workload, kr.WorkloadType, kr.Container, normTerm(kr.Term), kr.Engine}
		kruizeMap[k] = kr
	}

	var rows []comparisonRow
	matched := map[recKey]bool{}
	for _, nr := range nativeRecs {
		nt := normTerm(nr.Term)
		cr := comparisonRow{
			ClusterID:       clusterID,
			Namespace:       nr.Namespace,
			Workload:        nr.Workload,
			WorkloadType:    nr.WorkloadType,
			Container:       nr.ContainerName,
			Term:            nt,
			Engine:          nr.Engine,
			NativeCPUReqMC:  nr.RecCPURequestMC,
			NativeCPULimMC:  nr.RecCPULimitMC,
			NativeMemReqKiB: nr.RecMemRequestKiB,
			NativeMemLimKiB: nr.RecMemLimitKiB,
			RowKind:         "container",
		}

		k := recKey{nr.Namespace, nr.Workload, nr.WorkloadType, nr.ContainerName, nt, nr.Engine}
		if kr, ok := kruizeMap[k]; ok {
			cr.KruizeCPUReqMC = kr.CPUReqMC
			cr.KruizeCPULimMC = kr.CPULimMC
			cr.KruizeMemReqKiB = kr.MemReqKiB
			cr.KruizeMemLimKiB = kr.MemLimKiB
			cr.CPUReqDiffPct = diffPct(cr.NativeCPUReqMC, cr.KruizeCPUReqMC)
			cr.MemReqDiffPct = diffPct(cr.NativeMemReqKiB, cr.KruizeMemReqKiB)
			matched[k] = true
		} else {
			cr.CPUReqDiffPct = "N/A"
			cr.MemReqDiffPct = "N/A"
		}

		rows = append(rows, cr)
	}

	// Add kruize-only recs not matched to any native rec
	for _, kr := range kruizeRecs {
		k := recKey{kr.Namespace, kr.Workload, kr.WorkloadType, kr.Container, normTerm(kr.Term), kr.Engine}
		if !matched[k] {
			rows = append(rows, comparisonRow{
				ClusterID:       clusterID,
				Namespace:       kr.Namespace,
				Workload:        kr.Workload,
				WorkloadType:    kr.WorkloadType,
				Container:       kr.Container,
				Term:            normTerm(kr.Term),
				Engine:          kr.Engine,
				KruizeCPUReqMC:  kr.CPUReqMC,
				KruizeCPULimMC:  kr.CPULimMC,
				KruizeMemReqKiB: kr.MemReqKiB,
				KruizeMemLimKiB: kr.MemLimKiB,
				CPUReqDiffPct:   "N/A",
				MemReqDiffPct:   "N/A",
				RowKind:         "container",
			})
		}
	}

	migRows, mismatches := joinMIGRows(clusterID, serverMIG, cliMIG)
	rows = append(rows, migRows...)

	f, err := os.Create(filepath.Clean(path)) //nolint:gosec // G304: explicit CLI-supplied output path
	if err != nil {
		return 0, err
	}
	defer func() { _ = f.Close() }()

	w := csv.NewWriter(f)
	_ = w.Write([]string{
		"cluster_id", "namespace", "workload", "workload_type", "container", "term", "engine",
		"native_cpu_request_mc", "native_cpu_limit_mc", "native_mem_request_kib", "native_mem_limit_kib",
		"kruize_cpu_request_mc", "kruize_cpu_limit_mc", "kruize_mem_request_kib", "kruize_mem_limit_kib",
		"cpu_request_diff_pct", "mem_request_diff_pct",
		"row_kind",
		"server_gpu_model", "server_recommended_profile", "server_current_profile",
		"server_classification", "server_confidence", "server_workload_type",
		"cli_gpu_model", "cli_recommended_profile", "cli_current_profile",
		"cli_classification", "cli_confidence", "cli_workload_type",
		"mig_match",
	})

	for _, r := range rows {
		record := []string{
			r.ClusterID, r.Namespace, r.Workload, r.WorkloadType, r.Container, r.Term, r.Engine,
			fmt.Sprintf("%d", r.NativeCPUReqMC), fmt.Sprintf("%d", r.NativeCPULimMC),
			fmt.Sprintf("%d", r.NativeMemReqKiB), fmt.Sprintf("%d", r.NativeMemLimKiB),
			fmt.Sprintf("%d", r.KruizeCPUReqMC), fmt.Sprintf("%d", r.KruizeCPULimMC),
			fmt.Sprintf("%d", r.KruizeMemReqKiB), fmt.Sprintf("%d", r.KruizeMemLimKiB),
			r.CPUReqDiffPct, r.MemReqDiffPct,
			r.RowKind,
		}
		if r.RowKind == "gpu_mig" {
			// Container sizing does not apply; leave those columns empty so a
			// zero cannot be read as a recommendation.
			record[7], record[8], record[9], record[10] = "", "", "", ""
			record[11], record[12], record[13], record[14] = "", "", "", ""
			record[15], record[16] = "", ""
			record = append(record, migRecord(r.ServerMIG, r.CLIMIG, r.MIGMatch)...)
		} else {
			record = append(record, "", "", "", "", "", "", "", "", "", "", "", "", "")
		}
		_ = w.Write(record)
	}
	w.Flush()
	return mismatches, w.Error()
}

// joinMIGRows pairs the two writers' rows on identity. A row that does not
// pair is reported as server_only or cli_only instead of being dropped.
func joinMIGRows(clusterID string, serverMIG, cliMIG []migRow) ([]comparisonRow, int) {
	serverByKey := make(map[migComparisonKey]migRow, len(serverMIG))
	for _, r := range serverMIG {
		serverByKey[migKeyOf(r)] = r
	}
	cliByKey := make(map[migComparisonKey]migRow, len(cliMIG))
	for _, r := range cliMIG {
		cliByKey[migKeyOf(r)] = r
	}

	keys := make([]migComparisonKey, 0, len(serverByKey)+len(cliByKey))
	seen := map[migComparisonKey]bool{}
	for _, r := range serverMIG {
		k := migKeyOf(r)
		if !seen[k] {
			seen[k] = true
			keys = append(keys, k)
		}
	}
	for _, r := range cliMIG {
		k := migKeyOf(r)
		if !seen[k] {
			seen[k] = true
			keys = append(keys, k)
		}
	}

	mismatches := 0
	out := make([]comparisonRow, 0, len(keys))
	for _, k := range keys {
		s, sok := serverByKey[k]
		c, cok := cliByKey[k]
		row := comparisonRow{
			ClusterID:    clusterID,
			Namespace:    k.namespace,
			Workload:     k.workload,
			WorkloadType: k.workloadType,
			Container:    k.container,
			Term:         k.term,
			RowKind:      "gpu_mig",
		}
		switch {
		case sok && cok:
			row.ServerMIG = &s
			row.CLIMIG = &c
			if migRowsAgree(s, c) {
				row.MIGMatch = "match"
			} else {
				row.MIGMatch = "profile_mismatch"
				mismatches++
			}
		case sok:
			row.ServerMIG = &s
			row.MIGMatch = "server_only"
			mismatches++
		default:
			row.CLIMIG = &c
			row.MIGMatch = "cli_only"
			mismatches++
		}
		out = append(out, row)
	}
	return out, mismatches
}

// migRecord renders the MIG columns from the two sides, blank where absent.
func migRecord(server, cli *migRow, status string) []string {
	rec := []string{"", "", "", "", "", "", "", "", "", "", "", "", status}
	if server != nil {
		rec[0], rec[1], rec[2] = server.GPUModel, server.RecommendedProfile, server.CurrentProfile
		rec[3], rec[4], rec[5] = server.Classification, fmt.Sprintf("%.4f", server.Confidence), server.WorkloadType
	}
	if cli != nil {
		rec[6], rec[7], rec[8] = cli.GPUModel, cli.RecommendedProfile, cli.CurrentProfile
		rec[9], rec[10], rec[11] = cli.Classification, fmt.Sprintf("%.4f", cli.Confidence), cli.WorkloadType
	}
	return rec
}

func diffPct(native, kruize int64) string {
	if kruize == 0 {
		if native == 0 {
			return "0.0%"
		}
		return "N/A"
	}
	pct := (float64(native) - float64(kruize)) / float64(kruize) * 100
	return fmt.Sprintf("%.1f%%", pct)
}

func printMIGSummary(serverMIG, cliMIG []migRow, mismatches int) {
	fmt.Printf("  GPU/MIG recommendations: server=%d cli=%d\n", len(serverMIG), len(cliMIG))
	if len(serverMIG)+len(cliMIG) == 0 {
		fmt.Println("  GPU/MIG: no rows to compare")
		return
	}
	if mismatches == 0 {
		fmt.Println("  GPU/MIG: server and CLI sides match")
		return
	}
	fmt.Printf("  GPU/MIG: %d mismatched row(s) — see comparison.csv\n", mismatches)
}

func printSummary(nativeRecs []engine.ContainerRec, kruizeRecs []kruizeRec) {
	fmt.Printf("  Native recommendations: %d\n", len(nativeRecs))
	fmt.Printf("  Kruize recommendations: %d\n", len(kruizeRecs))

	if len(nativeRecs) > 0 {
		fmt.Println("\n  Native engine results (first 5):")
		for i, r := range nativeRecs {
			if i >= 5 {
				break
			}
			fmt.Printf("    %s/%s/%s [%s/%s]: CPU req=%dmc lim=%dmc, Mem req=%dKiB lim=%dKiB\n",
				r.Namespace, r.Workload, r.ContainerName, r.Term, r.Engine,
				r.RecCPURequestMC, r.RecCPULimitMC, r.RecMemRequestKiB, r.RecMemLimitKiB)
		}
	}

	if len(kruizeRecs) > 0 {
		fmt.Println("\n  Kruize results (first 5):")
		for i, r := range kruizeRecs {
			if i >= 5 {
				break
			}
			fmt.Printf("    %s/%s/%s [%s/%s]: CPU req=%dmc lim=%dmc, Mem req=%dKiB lim=%dKiB\n",
				r.Namespace, r.Workload, r.Container, r.Term, r.Engine,
				r.CPUReqMC, r.CPULimMC, r.MemReqKiB, r.MemLimKiB)
		}
	}
}

func parseNiseTimestamp(s string) (time.Time, error) {
	formats := []string{
		"2006-01-02 15:04:05 -0700 MST",
		"2006-01-02T15:04:05.000Z",
		"2006-01-02T15:04:05Z",
		time.RFC3339,
	}
	for _, f := range formats {
		if t, err := time.Parse(f, s); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("unable to parse timestamp %q", s)
}

func truncate(s string, maxLen int) string {
	if len(s) <= maxLen {
		return s
	}
	return s[:maxLen] + "..."
}

func init() {
	// Ensure we run from the repo root so migrations/ and resource_optimization_openshift.json are found
	if _, err := os.Stat("migrations"); os.IsNotExist(err) {
		if _, err := os.Stat("../../migrations"); err == nil {
			_ = os.Chdir("../..")
		}
	}
}
