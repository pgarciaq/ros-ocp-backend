package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/api"
	"github.com/redhatinsights/ros-ocp-backend/internal/api/middleware"
	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	"github.com/redhatinsights/ros-ocp-backend/internal/engine"
	"github.com/redhatinsights/ros-ocp-backend/internal/ingestion"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
	"github.com/redhatinsights/ros-ocp-backend/librobne/pgrec"
)

const t9ParityOrg = "1234567"

type t9ParityGrain struct {
	route, key, envelope string
	list, detail         echo.HandlerFunc
}

var t9ParityGrains = []t9ParityGrain{
	{"quota", "quota_name", "quota_recommendations", api.GetQuotaRecommendations, api.GetQuotaRecommendationDetail},
	{"cluster-quota", "cluster_quota_name", "cluster_quota_recommendations", api.GetClusterQuotaRecommendations, api.GetClusterQuotaRecommendationDetail},
}

func TestQuotaServerRobnePostgresParity(t *testing.T) {
	if testing.Short() {
		t.Skip("SKIP-NO-PG: quota parity requires PostgreSQL")
	}
	const cluster = testutil.TestClusterUUID
	ctx := t.Context()
	wall := time.Now().UTC()
	month := time.Date(wall.Year(), wall.Month(), 1, 0, 0, 0, 0, time.UTC)
	// The CLI timestamp is in the server's UTC pricing month but in the
	// preceding month in the caller's offset. Pin the data to that boundary.
	now := month.Add(time.Hour)
	callerNow := now.In(time.FixedZone("UTC-08", -8*60*60))
	require.NotEqual(t, now.Month(), callerNow.Month())
	day := month.AddDate(0, 0, -1)
	hours := int64(month.AddDate(0, 1, 0).Sub(month) / time.Hour)
	nsCSV, clusterCSV := t9ParityQuotaCSVs(day)
	containerCSV := dayCSV("paid", "api", cluster, day.AddDate(0, 0, -2))
	for _, d := range []time.Time{day.AddDate(0, 0, -1), day} {
		_, rows, _ := strings.Cut(dayCSV("paid", "api", cluster, d), "\n")
		containerCSV += rows
	}

	pathAEnv(t)
	// The processor uses the live clock; robne is evaluated at the pricing
	// boundary above. Disable upstream container decay on both sides so
	// those clocks cannot yield different container inputs to quota.
	t.Setenv("ROS_TERMS_CONTAINER_MEDIUM_DECAY_HALFLIFE_HOURS", "0")
	require.NoError(t, os.WriteFile("robne.yaml", []byte(fmt.Sprintf(`
org_id: %q
cluster_uuid: %q
plugin_terms:
  container:
    - name: medium
      window_days: 7
      min_data_days: 3
      decay_half_life_hours: 0
      replica_target_utilization_pct: 70
`, t9ParityOrg, cluster)), 0o600))
	input := t.TempDir()
	for name, body := range map[string]string{
		"ocp_ros_usage.csv":           containerCSV,
		"ocp_ros_namespace_usage.csv": nsCSV,
		"ocp_ros_cluster_quota.csv":   clusterCSV,
	} {
		require.NoError(t, os.WriteFile(filepath.Join(input, name), []byte(body), 0o600))
	}
	card := filepath.Join(t.TempDir(), "rates.json")
	require.NoError(t, os.WriteFile(card, []byte(fmt.Sprintf(`{
		"currency":"USD","markup_percent":12.345,"clusters":{%q:{
			"markup_percent":12.345,
			"cpu":{"default_dollars_per_core_hour":0.020004995},
			"memory":{"default_dollars_per_gib_hour":0.010000005},
			"storage":{"default_dollars_per_gib_month":0.100000005}
		}}}`, cluster)), 0o600))
	costServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/cost-management/v1/effective_rates/" && r.URL.Query().Get("cluster_id") != "" {
			assert.Equal(t, cluster, r.URL.Query().Get("cluster_id"))
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"cluster_id":%q,"money_scale":"microcents","markup_pct":12345,
			"currency":"USD","configured_rates":{
				"cpu_core_usage_per_hour":{"supplementary":2000500},
				"memory_gb_usage_per_hour":{"supplementary":1000001},
				"storage_gb_request_per_month":{"supplementary":10000001}
			},"namespace_aggregates":{}}`, cluster)
	}))
	t.Cleanup(costServer.Close)
	t.Setenv("KOKU_MASU_URL", costServer.URL)
	t.Setenv("ROS_SAVINGS_ESTIMATES_ENABLED", "true")
	config.ResetForTest()
	t.Cleanup(config.ResetForTest)

	app := echo.New()
	app.Use(middleware.Identity)
	app.Use(func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			c.Set("user.permissions", map[string][]string{"*": {}})
			return next(c)
		}
	})
	for _, grain := range t9ParityGrains {
		path := "/api/cost-management/v1/recommendations/openshift/" + grain.route
		app.GET(path, grain.list)
		app.GET(path+"/detail", grain.detail)
	}

	flags := commonFlags{inputs: []string{input}, plugins: "quota,cluster-quota",
		noUserConfig: true, now: callerNow.Format(time.RFC3339), rateCardPath: card}
	var serverRows, serverDigests map[string]t9ParityFields
	t.Run("server_processor", func(t *testing.T) {
		pool := t9ParityDB(t)
		require.NoError(t, pgrec.EnsureAccountCluster(ctx, pool, t9ParityOrg, cluster, wall))
		_, err := ingestion.ParseAndDigestCSV(ctx, pool, strings.NewReader(containerCSV), t9ParityOrg, cluster)
		require.NoError(t, err)
		recs, err := engine.RecommendAllWorkloads(ctx, pool, t9ParityOrg, cluster, day.AddDate(0, 0, -2), day, engine.OOMBumpParams())
		require.NoError(t, err)
		require.NotEmpty(t, recs, "paid quota must have a real container recommendation input")
		require.NoError(t, engine.WriteRecommendations(ctx, pool, recs))
		require.NoError(t, ingestion.ProcessNamespaceCSVToDigests(ctx, pool, strings.NewReader(nsCSV), t9ParityOrg, cluster))
		require.NoError(t, ingestion.ProcessClusterQuotaCSV(ctx, pool, strings.NewReader(clusterCSV), t9ParityOrg, cluster))
		require.NoError(t, engine.RunQuotaRecommendations(ctx, pool, t9ParityOrg, cluster))
		require.NoError(t, engine.RunClusterQuotaRecommendations(ctx, pool, t9ParityOrg, cluster))
		serverRows, serverDigests = t9ParityDBRows(t, pool)
		t9AssertParityFixture(t, serverRows, hours)

		readback := flags
		readback.inputs = []string{poolDSN(t, pool, "")}
		result, err := executeRecommend(readback)
		require.NoError(t, err)
		t9AssertParityWire(t, app, result, serverRows)
	})

	t.Run("robne_file_and_postgres", func(t *testing.T) {
		require.NotEmpty(t, serverRows, "server fixture did not produce baseline rows")
		pool := t9ParityDB(t)
		file, err := executeRecommend(flags)
		require.NoError(t, err)
		dsn := poolDSN(t, pool, "")
		write := flags
		write.output = dsn
		fileToDB, err := executeRecommend(write)
		require.NoError(t, err)
		cliRows, cliDigests := t9ParityDBRows(t, pool)
		t9CompareParityRows(t, "file-to-PostgreSQL digests", serverDigests, cliDigests)
		t9CompareParityRows(t, "file-to-PostgreSQL recommendations", serverRows, cliRows)

		// Re-read PostgreSQL digests and write existing keys through the CLI.
		write.inputs = []string{dsn}
		dbToDB, err := executeRecommend(write)
		require.NoError(t, err)
		readbackRows, _ := t9ParityDBRows(t, pool)
		t9CompareParityRows(t, "PostgreSQL-to-PostgreSQL recommendations", serverRows, readbackRows)
		for name, result := range map[string]recommendResult{
			"files": file, "files_to_postgres": fileToDB, "postgres_to_postgres": dbToDB,
		} {
			t.Run(name, func(t *testing.T) { t9AssertParityWire(t, app, result, serverRows) })
		}
	})
}

func t9ParityDB(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool := testutil.SetupTestDB(t)
	require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, pool))
	return pool
}

func t9ParityQuotaCSVs(day time.Time) (string, string) {
	var ns, cluster strings.Builder
	ns.WriteString("interval_start,interval_end,namespace,quota_name,cpu_usage_namespace_avg,memory_usage_namespace_avg," +
		"cpu_request_namespace_sum,cpu_request_namespace_used,cpu_limit_namespace_sum," +
		"memory_request_namespace_sum,memory_request_namespace_used,memory_limit_namespace_sum," +
		"storage_request_namespace_hard,storage_request_namespace_used,pods_namespace_hard,pods_namespace_used," +
		"object_count_namespace_hard,object_count_namespace_used\n")
	cluster.WriteString("interval_start,interval_end,cluster_quota_name,namespaces," +
		"cpu_request_hard,cpu_request_used,cpu_limit_hard,memory_request_hard,memory_request_used,memory_limit_hard," +
		"storage_request_hard,storage_request_used,pods_hard,pods_used,object_count_hard,object_count_used\n")
	for _, row := range []struct{ name, values string }{
		// A column with an empty cell, an explicit zero, and an omitted
		// limit column coexist. Masks upsert based on input, never values.
		{"unknown", "2,,,,,,1073741824,0,,,40,0"},
		{"priced-zero", ",,,,,,,,100,5,,"},
		{"raise", "2,,,,,,1073741824,1073741824,,,40,"},
		// CPU, memory and storage all free capacity. Missing internal object
		// count changes the final verdict without vetoing public pricing.
		{"paid", "400,0.5,,8589934592,536870912,,10737418240,2147483648,100,5,40,"},
	} {
		for h := range 24 {
			start := day.Add(time.Duration(h) * time.Hour)
			end := start.Add(time.Hour)
			const layout = "2006-01-02 15:04:05 +0000 UTC"
			fmt.Fprintf(&ns, "%s,%s,%s,%s,0,0,%s\n", start.Format(layout), end.Format(layout), row.name, row.name, row.values)
			fmt.Fprintf(&cluster, "%s,%s,%s,%s,%s\n", start.Format(layout), end.Format(layout), row.name, row.name, row.values)
		}
	}
	return ns.String(), cluster.String()
}

type t9ParityFields map[string]json.RawMessage

func t9ParityDBRows(t *testing.T, pool *pgxpool.Pool) (current, digest map[string]t9ParityFields) {
	t.Helper()
	rows, err := pool.Query(t.Context(), `
		SELECT false, 'quota/' || quota_name, to_jsonb(q) - ARRAY['id','updated_at','created_at','currency'] FROM quota_recommendation_sets q
		UNION ALL SELECT false, 'cluster-quota/' || cluster_quota_name, to_jsonb(q) - ARRAY['id','updated_at','created_at'] FROM cluster_quota_recommendation_sets q
		UNION ALL SELECT true, 'quota/' || quota_name || '/' || report_date, to_jsonb(q) - ARRAY['id','updated_at','created_at'] FROM daily_namespace_quota_digests q
		UNION ALL SELECT true, 'cluster-quota/' || cluster_quota_name || '/' || report_date, to_jsonb(q) - ARRAY['id','updated_at','created_at'] FROM daily_cluster_quota_digests q`)
	require.NoError(t, err)
	defer rows.Close()
	current = map[string]t9ParityFields{}
	digest = map[string]t9ParityFields{}
	for rows.Next() {
		var isDigest bool
		var name string
		var data t9ParityFields
		require.NoError(t, rows.Scan(&isDigest, &name, &data))
		if isDigest {
			require.NotContains(t, digest, name)
			// Both readers treat a missing hard limit as zero/non-applicable.
			// Digest writers historically differ in how they store that hard
			// sentinel. Never normalize used, provenance, or derived fields.
			for field, value := range data {
				if strings.HasSuffix(field, "_hard") && string(value) == "null" {
					data[field] = json.RawMessage("0")
				}
			}
			digest[name] = data
		} else {
			require.NotContains(t, current, name)
			current[name] = data
		}
	}
	require.NoError(t, rows.Err())
	require.Len(t, current, 8)
	require.Len(t, digest, 16, "the interval ending at midnight belongs to the next report date")
	return current, digest
}

func t9CompareParityRows(t *testing.T, path string, want, got map[string]t9ParityFields) {
	t.Helper()
	for name, row := range want {
		require.Contains(t, got, name, path)
		for column, value := range row {
			assert.Equal(t, string(value), string(got[name][column]), "%s: %s.%s", path, name, column)
		}
	}
}

func t9AssertParityFixture(t *testing.T, rows map[string]t9ParityFields, hours int64) {
	t.Helper()
	for _, grain := range t9ParityGrains {
		cpuUsed, storageUsed := "cpu_request_used", "storage_request_used"
		cpuFreed, memoryFreed, storageFreed := "savings_cpu_millicores_freed", "savings_memory_bytes_freed", "savings_storage_bytes_freed"
		if grain.route == "quota" {
			cpuUsed, storageUsed = "cpu_request_used_millicores", "storage_request_used_bytes"
			cpuFreed, memoryFreed, storageFreed = "cpu_freed_millicores", "memory_freed_bytes", "storage_freed_bytes"
		}
		for _, want := range []struct {
			name, typ, risk, reason, cpu, storage, objects, savings, complete string
		}{
			{"unknown", "unknown", "unknown", "used_unknown", "null", "0", "0", "null", "false"},
			{"priced-zero", "tighten", "low", "tighten", "null", "null", "null", "0", "true"},
			{"raise", "raise", "high", "raise", "null", "1073741824", "null", "null", "false"},
			{"paid", "unknown", "unknown", "object_count_used_unknown", "500", "2147483648", "null", "", "true"},
		} {
			row := rows[grain.route+"/"+want.name]
			for key, expected := range map[string]string{
				"recommendation_type": strconv.Quote(want.typ), "risk_level": strconv.Quote(want.risk),
				"expl_recommendation_reason": strconv.Quote(want.reason), "capacity_complete": want.complete,
				cpuUsed: want.cpu, storageUsed: want.storage, "object_count_used": want.objects,
				"used_semantics": "1", "used_input_mask": "117",
			} {
				assert.Equal(t, expected, string(row[key]), "%s/%s: %s", grain.route, want.name, key)
			}
			if want.savings == "" {
				intField := func(key string) int64 {
					n, err := strconv.ParseInt(string(row[key]), 10, 64)
					require.NoError(t, err, "%s/%s: %s", grain.route, want.name, key)
					require.Positive(t, n, "fixture must exercise %s", key)
					return n
				}
				const gib int64 = 1 << 30
				cpu := intField(cpuFreed) * 2001 * hours
				mem := intField(memoryFreed) * 1000001 * hours / gib
				storage := intField(storageFreed) * 10000001 / gib
				want.savings = strconv.FormatInt((cpu+mem+storage+500000)/1000000, 10)
			}
			assert.Equal(t, want.savings, string(row["estimated_savings_cents"]), "%s/%s: pricing", grain.route, want.name)
		}
	}
}

func t9AssertParityWire(t *testing.T, app *echo.Echo, result recommendResult, dbRows map[string]t9ParityFields) {
	t.Helper()
	var cliJSON, cliQuotaCSV, cliClusterCSV bytes.Buffer
	require.NoError(t, writeJSON(&cliJSON, result))
	require.NoError(t, writeQuotaCSV(&cliQuotaCSV, result.QuotaRecs))
	require.NoError(t, writeClusterQuotaCSV(&cliClusterCSV, result.ClusterQuotaRecs))
	cliReasons := map[string]string{}
	for _, rec := range result.QuotaRecs {
		cliReasons["quota/"+rec.QuotaName] = toQuotaExplainOut(rec).RecommendationReason
	}
	for _, rec := range result.ClusterQuotaRecs {
		cliReasons["cluster-quota/"+rec.ClusterQuotaName] = toClusterQuotaExplainOut(rec).RecommendationReason
	}

	for _, grain := range t9ParityGrains {
		path := "/api/cost-management/v1/recommendations/openshift/" + grain.route
		cliRows := t9DecodeRows(t, cliJSON.Bytes(), grain.envelope)
		apiRows := t9DecodeRows(t, t9ParityGET(t, app, path), "data")
		require.Len(t, cliRows, 4, grain.route)
		require.Len(t, apiRows, 4, grain.route)
		apiByName := map[string]t9ParityFields{}
		for _, row := range apiRows {
			apiByName[string(row[grain.key])] = row
		}
		cliCSV := cliQuotaCSV.Bytes()
		if grain.route == "cluster-quota" {
			cliCSV = cliClusterCSV.Bytes()
		}
		apiCells := t9ParityCSVRows(t, t9ParityGET(t, app, path+"?format=csv"), grain.key)
		cliCells := t9ParityCSVRows(t, cliCSV, grain.key)
		for _, cli := range cliRows {
			name, err := strconv.Unquote(string(cli[grain.key]))
			require.NoError(t, err)
			label := grain.route + "/" + name
			list := apiByName[string(cli[grain.key])]
			require.NotNil(t, list, label)
			query := url.Values{"cluster_uuid": {testutil.TestClusterUUID}, grain.key: {name}, "include": {"explanation"}}
			if grain.route == "quota" {
				query.Set("namespace", name)
			}
			var detail t9ParityFields
			require.NoError(t, json.Unmarshal(t9ParityGET(t, app, path+"/detail?"+query.Encode()), &detail))
			for _, key := range []string{"recommendation_type", "risk_level", "quota_used", "quota_hard", "quota_recommended", "estimated_savings"} {
				assert.Equal(t, string(list[key]), string(detail[key]), "%s API list vs detail: %s", label, key)
			}
			var explanation t9ParityFields
			require.NoError(t, json.Unmarshal(detail["explanation"], &explanation), label)
			assert.Equal(t, strconv.Quote(cliReasons[label]), string(explanation["recommendation_reason"]), "%s reason", label)
			assert.Equal(t, string(dbRows[label]["expl_recommendation_reason"]), string(explanation["recommendation_reason"]), "%s persisted reason", label)
			t9CompareParityWire(t, label, cli, list, cliCells[name], apiCells[name], dbRows[label])
		}
	}
}

func t9ParityGET(t *testing.T, app *echo.Echo, path string) []byte {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	identity := `{"identity":{"org_id":"1234567","type":"User","user":{"is_org_admin":true}},"entitlements":{"cost_management":{"is_entitled":true}}}`
	req.Header.Set("x-rh-identity", base64.StdEncoding.EncodeToString([]byte(identity)))
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, "%s: %s", path, rec.Body.String())
	return rec.Body.Bytes()
}

func t9ParityCSVRows(t *testing.T, raw []byte, key string) map[string]map[string]string {
	t.Helper()
	header, rows := t9ReadCSV(t, raw)
	require.Len(t, rows, 4)
	out := map[string]map[string]string{}
	for _, row := range rows {
		fields := map[string]string{}
		for i, col := range header {
			require.NotContains(t, col, "object_count", "internal object count must not be public")
			fields[col] = row[i]
		}
		require.NotEmpty(t, fields[key])
		out[fields[key]] = fields
	}
	return out
}

func t9CompareParityWire(t *testing.T, label string, cli, api t9ParityFields, cliCSV, apiCSV map[string]string, db t9ParityFields) {
	t.Helper()
	for _, field := range []string{"recommendation_type", "risk_level"} {
		token := string(db[field])
		assert.Equal(t, token, string(cli[field]), "%s CLI %s", label, field)
		assert.Equal(t, token, string(api[field]), "%s API %s", label, field)
		assert.Equal(t, token, strconv.Quote(cliCSV[field]), "%s CLI CSV %s", label, field)
		assert.Equal(t, token, strconv.Quote(apiCSV[field]), "%s API CSV %s", label, field)
	}
	for _, kind := range []string{"hard", "used", "recommended"} {
		var group t9ParityFields
		if raw, ok := api["quota_"+kind]; ok {
			require.NoError(t, json.Unmarshal(raw, &group))
		}
		require.NotContains(t, group, "object_count")
		for _, resource := range []struct{ name, apiUnit, cliUnit string }{
			{"cpu_request", "_millicores", "_mc"}, {"cpu_limit", "_millicores", "_mc"},
			{"memory_request", "_bytes", "_bytes"}, {"memory_limit", "_bytes", "_bytes"},
			{"storage_request", "_bytes", "_bytes"}, {"pods", "", ""},
		} {
			apiName := resource.name + resource.apiUnit
			cliName := resource.name + "_" + kind + resource.cliUnit
			dbName := resource.name + "_" + kind
			if strings.HasPrefix(label, "quota/") {
				dbName += resource.apiUnit
			}
			server, ok := group[apiName]
			cliValue, cliHas := cli[cliName]
			assert.NotContains(t, cli, "object_count_"+kind)
			apiCell, apiHasColumn := apiCSV["quota_"+kind+"_"+apiName]
			cliCell, cliHasColumn := cliCSV[cliName]
			require.True(t, apiHasColumn && cliHasColumn, "%s: CSV column %s", label, cliName)
			switch {
			case kind == "used":
				stored := string(db[dbName])
				// Limit used columns are absent in the fixture. The other
				// four columns are sent even for resources with no hard quota.
				wantPresent := !strings.HasSuffix(resource.name, "_limit")
				want := ""
				if wantPresent {
					want = stored
				}
				assert.Equal(t, wantPresent, ok, "%s API: presence of %s", label, cliName)
				assert.Equal(t, wantPresent, cliHas, "%s CLI: presence of %s", label, cliName)
				assert.Equal(t, want, string(server), "%s API: %s", label, cliName)
				assert.Equal(t, want, string(cliValue), "%s CLI: %s", label, cliName)
				if want == "null" {
					want = ""
				}
				assert.Equal(t, want, apiCell, "%s API CSV %s", label, cliName)
				assert.Equal(t, want, cliCell, "%s CLI CSV %s", label, cliName)
			case ok:
				assert.Equal(t, string(db[dbName]), string(server), "%s SQL %s", label, cliName)
				assert.Equal(t, string(server), string(cliValue), "%s: %s", label, cliName)
				assert.Equal(t, string(server), apiCell, "%s API CSV %s", label, cliName)
				assert.Equal(t, string(server), cliCell, "%s CLI CSV %s", label, cliName)
			default:
				// Flat CLI hard/recommended fields historically use zero
				// where the stored API omits an unset hard/recommended field.
				assert.Equal(t, "null", string(db[dbName]), "%s SQL %s", label, cliName)
				assert.Equal(t, "0", string(cliValue), "%s CLI %s", label, cliName)
				assert.Equal(t, "", apiCell, "%s API CSV %s", label, cliName)
				assert.Equal(t, "0", cliCell, "%s CLI CSV %s", label, cliName)
			}
		}
	}
	cents := string(db["estimated_savings_cents"])
	assert.Equal(t, cents, string(cli["estimated_savings_cents"]), "%s CLI JSON cents", label)
	if cents == "null" {
		assert.NotContains(t, api, "estimated_savings", label)
		assert.Empty(t, cliCSV["estimated_savings_cents"], label)
		assert.Empty(t, apiCSV["estimated_savings_value"], label)
		assert.Empty(t, apiCSV["estimated_savings_units"], label)
	} else {
		n, err := strconv.ParseInt(cents, 10, 64)
		require.NoError(t, err, label)
		dollars := fmt.Sprintf("%d.%02d", n/100, n%100)
		assert.JSONEq(t, fmt.Sprintf(`{"value":%q,"units":"USD"}`, dollars), string(api["estimated_savings"]), label)
		assert.Equal(t, cents, cliCSV["estimated_savings_cents"], label)
		assert.Equal(t, dollars, apiCSV["estimated_savings_value"], label)
		assert.Equal(t, "USD", apiCSV["estimated_savings_units"], label)
	}
}
