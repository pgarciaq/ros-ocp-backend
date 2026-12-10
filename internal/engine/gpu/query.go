package gpu

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/redhatinsights/ros-ocp-backend/internal/costdata"
	"github.com/redhatinsights/ros-ocp-backend/internal/db"
	"github.com/redhatinsights/ros-ocp-backend/internal/engine/core"
	"github.com/redhatinsights/ros-ocp-backend/internal/ingestion"
	"github.com/redhatinsights/ros-ocp-backend/internal/logging"
	libgpu "github.com/redhatinsights/ros-ocp-backend/librobne/gpu"
	"github.com/redhatinsights/ros-ocp-backend/librobne/node"
)

// GPUQueryFilters narrows gpu_container_digests rows (optional).
type GPUQueryFilters struct {
	NodeNameExact string
	GPUModelExact string
	// ScheduleType selects digest_schedule_type. Empty defaults to all_hours.
	ScheduleType string
}

func gpuDigestScheduleType(f *GPUQueryFilters) string {
	if f != nil && strings.TrimSpace(f.ScheduleType) != "" {
		return strings.TrimSpace(f.ScheduleType)
	}
	return "all_hours"
}

type containerID struct {
	ClusterUUID   string
	Namespace     string
	Workload      string
	ContainerName string
}

// PageGPUKey identifies a container on a page for scoped GPU digest lookups.
type PageGPUKey struct {
	ClusterUUID   string
	Namespace     string
	Workload      string
	ContainerName string
}

// QueryGPURecommendations reads gpu_container_digests for the given cluster and
// time range, then calls RecommendGPU for each container × term.
// Returns:
//   - recs: map keyed by GPUContainerKey → []*GPURec (one per term)
//   - nodeMap: map keyed by GPUContainerKey → last-seen node name
//   - nodeLastSeen: map keyed by node name → most recent interval_start for that node
func QueryGPURecommendations(ctx context.Context, pool *pgxpool.Pool, orgID, clusterUUID string, start, end time.Time, terms []core.TermConfig, digestFilters *GPUQueryFilters) (map[GPUContainerKey][]*GPURec, map[GPUContainerKey]string, map[string]time.Time, error) {
	return queryGPURecommendations(ctx, pool, orgID, clusterUUID, start, end, terms, digestFilters, nil)
}

// QueryGPURecommendationsForContainers loads GPU digest rows for specific containers on a page.
func QueryGPURecommendationsForContainers(
	ctx context.Context,
	pool *pgxpool.Pool,
	orgID, clusterUUID string,
	pageKeys []PageGPUKey,
	start, end time.Time,
	terms []core.TermConfig,
	digestFilters *GPUQueryFilters,
) (map[GPUContainerKey][]*GPURec, map[GPUContainerKey]string, map[string]time.Time, error) {
	if len(pageKeys) == 0 {
		return nil, nil, nil, nil
	}
	namespaces := make([]string, 0, len(pageKeys))
	workloads := make([]string, 0, len(pageKeys))
	containers := make([]string, 0, len(pageKeys))
	for _, key := range pageKeys {
		if key.ClusterUUID != "" && key.ClusterUUID != clusterUUID {
			continue
		}
		if key.Namespace == "" || key.Workload == "" || key.ContainerName == "" {
			continue
		}
		namespaces = append(namespaces, key.Namespace)
		workloads = append(workloads, key.Workload)
		containers = append(containers, key.ContainerName)
	}
	if len(namespaces) == 0 {
		return nil, nil, nil, nil
	}
	return queryGPURecommendations(ctx, pool, orgID, clusterUUID, start, end, terms, digestFilters, &gpuContainerFilter{
		namespaces: namespaces,
		workloads:  workloads,
		containers: containers,
	})
}

type gpuContainerFilter struct {
	namespaces []string
	workloads  []string
	containers []string
}

// queryGPURecommendations is queryGPURecommendationsDetailed without the
// workload kinds, which only the callers that persist rows need.
func queryGPURecommendations(
	ctx context.Context,
	pool *pgxpool.Pool,
	orgID, clusterUUID string,
	start, end time.Time,
	terms []core.TermConfig,
	digestFilters *GPUQueryFilters,
	containerFilter *gpuContainerFilter,
) (map[GPUContainerKey][]*GPURec, map[GPUContainerKey]string, map[string]time.Time, error) {
	recs, nodeMap, _, nodeLastSeen, err := queryGPURecommendationsDetailed(
		ctx, pool, orgID, clusterUUID, start, end, terms, digestFilters, containerFilter)
	return recs, nodeMap, nodeLastSeen, err
}

// queryGPURecommendationsDetailed is queryGPURecommendations plus each
// container's workload kind. The kind lives only in the digest rows, so it is
// read here rather than derived from the container key (#1129).
func queryGPURecommendationsDetailed(
	ctx context.Context,
	pool *pgxpool.Pool,
	orgID, clusterUUID string,
	start, end time.Time,
	terms []core.TermConfig,
	digestFilters *GPUQueryFilters,
	containerFilter *gpuContainerFilter,
) (map[GPUContainerKey][]*GPURec, map[GPUContainerKey]string, map[GPUContainerKey]string, map[string]time.Time, error) {
	gpuSettings, err := ResolveGPUThresholdSettings(ctx, pool, orgID)
	if err != nil {
		return nil, nil, nil, nil, fmt.Errorf("load gpu thresholds: %w", err)
	}
	gpuIdleCfg := LoadGPUIdleConfig(ctx, pool, orgID)
	query := `
		SELECT interval_start, namespace, workload, container_name,
			COALESCE(workload_type, ''),
			COALESCE(gpu_model_name, ''), COALESCE(gpu_profile_name, ''),
			COALESCE(node_name, ''),
			COALESCE(fb_usage_min_mib, 0), COALESCE(fb_usage_max_mib, 0), COALESCE(fb_usage_avg_mib, 0),
			COALESCE(tensor_pipe_active_min, 0), COALESCE(tensor_pipe_active_max, 0), COALESCE(tensor_pipe_active_avg, 0),
			COALESCE(dram_active_min, 0), COALESCE(dram_active_max, 0), COALESCE(dram_active_avg, 0),
			COALESCE(sm_active_min, 0), COALESCE(sm_active_max, 0), COALESCE(sm_active_avg, 0),
			COALESCE(gpu_count, 1)
		FROM gpu_container_digests
		WHERE org_id = $1 AND cluster_uuid = $2
		  AND interval_start >= $3 AND interval_start <= $4
		  AND schedule_type = $5`
	args := []interface{}{orgID, clusterUUID, start.UTC().Format("2006-01-02"), end.UTC().Format("2006-01-02"), gpuDigestScheduleType(digestFilters)}
	argPos := 6
	if containerFilter != nil && len(containerFilter.namespaces) > 0 {
		query += fmt.Sprintf(`
		  AND (namespace, workload, container_name) IN (
			SELECT u.n, u.w, u.cn
			FROM unnest($%d::text[], $%d::text[], $%d::text[]) AS u(n, w, cn)
		  )`, argPos, argPos+1, argPos+2)
		args = append(args, containerFilter.namespaces, containerFilter.workloads, containerFilter.containers)
		argPos += 3
	}
	if digestFilters != nil {
		if strings.TrimSpace(digestFilters.NodeNameExact) != "" {
			query += fmt.Sprintf(" AND node_name = $%d", argPos)
			args = append(args, digestFilters.NodeNameExact)
			argPos++
		}
		if strings.TrimSpace(digestFilters.GPUModelExact) != "" {
			query += fmt.Sprintf(" AND gpu_model_name = $%d", argPos)
			args = append(args, digestFilters.GPUModelExact)
		}
	}
	query += `
		ORDER BY namespace, workload, container_name, interval_start`
	rows, err := pool.Query(ctx, query, args...)
	if err != nil {
		return nil, nil, nil, nil, fmt.Errorf("query gpu_container_digests: %w", err)
	}
	defer rows.Close()

	grouped := make(map[containerID][]GPUDigestRow, 32)
	lastNode := make(map[containerID]string, 32)
	// kindByKey holds the workload kind that a persisted row will carry. The
	// digest's natural key omits workload_type, so a container can hold rows
	// written under different kinds; the latest non-empty value wins, an empty
	// value never erases a known kind, and a tie at the same interval falls to
	// the lexicographically smaller kind so the choice does not depend on row
	// order. /gpu/mig hashes its item id from this string, so it has to stay
	// stable across runs (#1129).
	kindByKey := make(map[containerID]gpuKindMark, 32)
	nodeLastSeen := make(map[string]time.Time, 8)
	for rows.Next() {
		var d GPUDigestRow
		var ns, wl, cn, wlType string
		err := rows.Scan(
			&d.IntervalStart, &ns, &wl, &cn, &wlType,
			&d.GPUModelName, &d.GPUProfileName,
			&d.NodeName,
			&d.FBUsageMinMiB, &d.FBUsageMaxMiB, &d.FBUsageAvgMiB,
			&d.TensorPipeActiveMin, &d.TensorPipeActiveMax, &d.TensorPipeActiveAvg,
			&d.DRAMActiveMin, &d.DRAMActiveMax, &d.DRAMActiveAvg,
			&d.SMActiveMin, &d.SMActiveMax, &d.SMActiveAvg,
			&d.GPUCount,
		)
		if err != nil {
			return nil, nil, nil, nil, fmt.Errorf("scan GPU digest row: %w", err)
		}
		key := containerID{Namespace: ns, Workload: wl, ContainerName: cn}
		grouped[key] = append(grouped[key], d)
		if wlType != "" {
			prev, seen := kindByKey[key]
			switch {
			case !seen:
				kindByKey[key] = gpuKindMark{kind: wlType, at: d.IntervalStart}
			case d.IntervalStart.After(prev.at):
				kindByKey[key] = gpuKindMark{kind: wlType, at: d.IntervalStart}
			case d.IntervalStart.Equal(prev.at) && wlType < prev.kind:
				kindByKey[key] = gpuKindMark{kind: wlType, at: d.IntervalStart}
			}
		}
		if d.NodeName != "" {
			lastNode[key] = d.NodeName
			if prev, ok := nodeLastSeen[d.NodeName]; !ok || d.IntervalStart.After(prev) {
				nodeLastSeen[d.NodeName] = d.IntervalStart
			}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, nil, nil, fmt.Errorf("iterate GPU digest rows: %w", err)
	}

	if len(grouped) == 0 {
		return nil, nil, nil, nil, nil
	}

	result := make(map[GPUContainerKey][]*GPURec, len(grouped))
	nodeMapOut := make(map[GPUContainerKey]string, len(lastNode))
	kindMapOut := make(map[GPUContainerKey]string, len(kindByKey))
	for key, allDigests := range grouped {
		gk := GPUContainerKey{Namespace: key.Namespace, Workload: key.Workload, ContainerName: key.ContainerName}
		nodeMapOut[gk] = lastNode[key]
		kindMapOut[gk] = kindByKey[key].kind
		latest := latestGPUDigest(allDigests)
		for _, tc := range terms {
			windowDigests := filterGPUByWindow(allDigests, latest.IntervalStart, tc.WindowDays)
			if len(windowDigests) < tc.MinDataDays {
				continue
			}
			rec := RecommendGPUWithSettings(windowDigests, gpuSettings, gpuIdleCfg)
			if rec != nil {
				rec.Term = tc.Name
				result[gk] = append(result[gk], rec)
			}
		}
	}

	logging.GetLogger().WithField("cluster_uuid", clusterUUID).Infof(
		"QueryGPURecommendations: %d containers with GPU data, %d container-term recommendations",
		len(grouped), countGPURecs(result))
	return result, nodeMapOut, kindMapOut, nodeLastSeen, nil
}

// gpuKindMark is the workload kind seen at a given digest interval.
type gpuKindMark struct {
	kind string
	at   time.Time
}

func countGPURecs(m map[GPUContainerKey][]*GPURec) int {
	n := 0
	for _, recs := range m {
		n += len(recs)
	}
	return n
}

// nodeGPUCardsSQL is the node card-inventory read: one LATERAL probe per name,
// each a backward index scan over the node's digest days with LIMIT 1. It is a
// constant so the plan test reads the shipped statement rather than a copy
// (#1189).
const nodeGPUCardsSQL = `
	SELECT d.node, d.bucket_date, d.node_gpu_cards, d.node_gpu_count, d.node_gpu_cards_physical
	FROM unnest($5::text[]) AS k(node)
	CROSS JOIN LATERAL (
		SELECT node, bucket_date, node_gpu_cards, node_gpu_count, node_gpu_cards_physical
		FROM daily_node_digests
		WHERE org_id = $1
		  AND cluster_uuid = $2
		  AND node = k.node
		  AND bucket_date >= $3 AND bucket_date <= $4
		  AND schedule_type = 'all_hours'
		ORDER BY bucket_date DESC
		LIMIT 1
	) d`

// nodeGPUCardsNames is the node list a caller's set becomes: empty names and
// duplicates dropped, order preserved. Shared with the plan test, which passes
// a repeated node and asserts it costs one probe.
func nodeGPUCardsNames(nodes []string) []string {
	names := make([]string, 0, len(nodes))
	seen := make(map[string]struct{}, len(nodes))
	for _, n := range nodes {
		if n == "" {
			continue
		}
		if _, ok := seen[n]; ok {
			continue
		}
		seen[n] = struct{}{}
		names = append(names, n)
	}
	return names
}

// nodeGPUCardsArgs is the argument list of nodeGPUCardsSQL, shared with the
// plan test so the two cannot drift.
func nodeGPUCardsArgs(orgID, clusterUUID string, start, end time.Time, names []string) []any {
	return []any{orgID, clusterUUID, start.Format("2006-01-02"), end.Format("2006-01-02"), names}
}

// QueryNodeGPUCards returns the card bound for each named node, from the
// all-hours node digests. This is the inventory that bounds node-level GPU
// savings: a node cannot save more GPU spend than its cards are worth, and
// time-slicing routinely produces more candidate containers than the node has
// cards (#1002).
//
// The definition — latest digest wins, only a verified physical count counts, a
// MIG slice day has none, an unknown inventory bounds to one card — lives in
// gpu.NodeGPUCardsNow (#1163). This function reads the latest digest row per
// node and hands it over; it does not re-derive any of it. A present entry is
// therefore always >= 1, and a node absent from the map has no GPU evidence at
// all (callers bound that to one card the same way).
//
// nodes is the set the caller is about to price, and it is required: there is
// no "every node in the cluster" mode (#1189). Every call site already holds
// the set — a page's triples, the recommendation query's container→node map,
// the detail page's one node — and the whole-cluster read is what the old
// shape cost. Empty names and duplicates are dropped here, so callers can pass
// what they hold without deduplicating; an empty set issues no query.
//
// The read is one index probe per node: a LATERAL subquery per name, each a
// backward scan with LIMIT 1 over a digest index that orders one node's days by
// bucket_date — the primary key (org, cluster, node, bucket_date, schedule_type)
// or the 000186 index (org, cluster, schedule_type, bucket_date, node), whichever
// the planner picks. The plan is a Nested Loop over unnest, so the window length
// does not change the rows touched. Reading the whole window and reducing it
// with DISTINCT ON — the shape that shipped with #1163 — was O(node-days):
// 28.2 ms at 1,000 nodes over 30 days and 95.3 ms over 90 days on a
// production-shaped month partition (150,000 node-days, 20 tenants), against
// 5.5 ms and 5.2 ms for this form. No supporting index: one was measured and
// rejected on #1163 (it cannot serve this ordering, the planner ignores it, and
// it adds ~79 B per node-day).
func QueryNodeGPUCards(ctx context.Context, pool *pgxpool.Pool, orgID, clusterUUID string, start, end time.Time, nodes []string) (map[string]int, error) {
	names := nodeGPUCardsNames(nodes)
	if len(names) == 0 {
		return map[string]int{}, nil
	}

	rows, err := pool.Query(ctx, nodeGPUCardsSQL, nodeGPUCardsArgs(orgID, clusterUUID, start, end, names)...)
	if err != nil {
		return nil, fmt.Errorf("query node gpu card counts: %w", err)
	}
	defer rows.Close()

	digests := make([]node.DigestRow, 0, 16)
	for rows.Next() {
		var d node.DigestRow
		if err := rows.Scan(&d.Node, &d.BucketDate, &d.NodeGPUCards, &d.NodeGPUCount, &d.NodeGPUCardsPhysical); err != nil {
			return nil, fmt.Errorf("scan node gpu card count: %w", err)
		}
		digests = append(digests, d)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate node gpu card counts: %w", err)
	}

	inventory := libgpu.NodeGPUCardsNow(digests)
	cards := make(map[string]int, len(inventory))
	for name, inv := range inventory {
		cards[name] = inv.Bound()
	}
	return cards, nil
}

// ContainerNodes returns the distinct node names a container→node map reports,
// sorted. It is the node set QueryNodeGPUCards takes: the callers that hold a
// map instead of a node list (the persist path and the node list) already have
// exactly these names, so nothing needs to query for them (#1189).
func ContainerNodes(nodeMap map[GPUContainerKey]string) []string {
	out := make([]string, 0, len(nodeMap))
	seen := make(map[string]struct{}, len(nodeMap))
	for _, name := range nodeMap {
		if name == "" {
			continue
		}
		if _, ok := seen[name]; ok {
			continue
		}
		seen[name] = struct{}{}
		out = append(out, name)
	}
	slices.Sort(out)
	return out
}

// MarkContainersWithGPU sets has_gpu = TRUE and gpu_model_name on recommendation_sets
// rows whose containers have data in gpu_container_digests. This enables SQL-level
// filtering on has_gpu and gpu_model_name for correct pagination.
func MarkContainersWithGPU(ctx context.Context, pool *pgxpool.Pool, orgID, clusterUUID string) error {
	_, err := pool.Exec(ctx, `
		UPDATE recommendation_sets rs
		SET has_gpu = TRUE,
		    gpu_model_name = COALESCE(g_latest.gpu_model_name, '')
		FROM (
			SELECT DISTINCT ON (namespace, workload, container_name)
				namespace, workload, container_name, gpu_model_name
			FROM gpu_container_digests
			WHERE org_id = $1
			  AND cluster_uuid = $2
			  AND schedule_type = 'all_hours'
			ORDER BY namespace, workload, container_name, interval_start DESC
		) g_latest
		WHERE rs.org_id = $1
		  AND rs.cluster_uuid = $2
		  AND g_latest.namespace = rs.namespace
		  AND g_latest.workload = rs.workload
		  AND g_latest.container_name = rs.container_name
		  AND (rs.has_gpu = FALSE OR rs.gpu_model_name != COALESCE(g_latest.gpu_model_name, ''))`,
		orgID, clusterUUID)
	if err != nil {
		return fmt.Errorf("mark containers with GPU: %w", err)
	}

	_, err = pool.Exec(ctx, `
		UPDATE recommendation_sets rs
		SET has_gpu = FALSE, gpu_model_name = '', gpu_classification = '',
		    gpu_idle_state = 'active', gpu_idle_since = NULL,
		    gpu_idle_duration_days = NULL, gpu_estimated_waste_cents = 0
		WHERE rs.org_id = $1
		  AND rs.cluster_uuid = $2
		  AND rs.has_gpu = TRUE
		  AND NOT EXISTS (
			SELECT 1 FROM gpu_container_digests g
			WHERE g.org_id = rs.org_id
			  AND g.cluster_uuid = rs.cluster_uuid
			  AND g.namespace = rs.namespace
			  AND g.workload = rs.workload
			  AND g.container_name = rs.container_name
			  AND g.schedule_type = 'all_hours'
		  )`, orgID, clusterUUID)
	if err != nil {
		return fmt.Errorf("unmark containers without GPU: %w", err)
	}
	return nil
}

const gpuClassificationUpdateSQL = `
	UPDATE recommendation_sets
	SET gpu_classification = $6,
	    gpu_idle_state = $8,
	    gpu_idle_since = $9,
	    gpu_idle_duration_days = $10,
	    gpu_estimated_waste_cents = $11,
	    estimated_gpu_savings_cents = $12,
	    expl_gpu_sm_active_avg_bp = $13,
	    expl_gpu_tensor_active_avg_bp = $14,
	    expl_gpu_dram_active_avg_bp = $15,
	    expl_gpu_fb_usage_max_mib = $16,
	    expl_gpu_fb_p98_mib = $17,
	    expl_gpu_recommended_profile = $18,
	    expl_gpu_current_profile = $19,
	    expl_gpu_has_profiling_data = $20,
	    expl_gpu_memory_bound = $21
	WHERE org_id = $1
	  AND cluster_uuid = $2
	  AND namespace = $3
	  AND workload = $4
	  AND container_name = $5
	  AND term = $7`

type gpuClassificationWrite struct {
	orgID, clusterUUID, namespace, workload, containerName string
	term, classification, idleState                        string
	idleSince                                              *time.Time
	idleDurationDays                                       int
	wasteCents                                             int64
	gpuSavingsCents                                        *int64
	expl                                                   core.GPUExplanationFactors
}

func queueGPUClassificationUpdate(batch *pgx.Batch, w gpuClassificationWrite) {
	batch.Queue(gpuClassificationUpdateSQL,
		append([]any{
			w.orgID, w.clusterUUID, w.namespace, w.workload, w.containerName,
			w.classification, w.term,
			w.idleState, w.idleSince, w.idleDurationDays, w.wasteCents, w.gpuSavingsCents,
		}, core.AppendGPUExplArgs(nil, w.expl)...)...,
	)
}

func flushGPUClassificationBatch(ctx context.Context, sender db.PgxBatchSender, batch *pgx.Batch, chunk []gpuClassificationWrite) error {
	if len(chunk) == 0 {
		return nil
	}
	br := sender.SendBatch(ctx, batch)
	defer func() { _ = br.Close() }()

	for i := range chunk {
		w := chunk[i]
		if _, err := br.Exec(); err != nil {
			return fmt.Errorf("store GPU classification for %s/%s/%s term=%s: %w",
				w.namespace, w.workload, w.containerName, w.term, err)
		}
	}
	return nil
}

// StoreGPUClassifications computes GPU classifications and idle/zombie state for all
// GPU containers in a cluster and stores them on recommendation_sets. This runs after
// MarkContainersWithGPU so has_gpu and gpu_model_name are set.
func StoreGPUClassifications(ctx context.Context, pool *pgxpool.Pool, orgID, clusterUUID string, terms []core.TermConfig, costData *costdata.ClusterCostData) error {
	now := time.Now().UTC()
	start := now.AddDate(0, 0, -core.MaxWindowDays(terms, 30))

	gpuRecs, _, _, err := QueryGPURecommendations(ctx, pool, orgID, clusterUUID, start, now, terms, nil)
	if err != nil {
		return fmt.Errorf("query GPU recommendations for classification: %w", err)
	}
	if len(gpuRecs) == 0 {
		return nil
	}

	gpuMonthlyRate := GPUMonthlyRate(costData)
	writes := make([]gpuClassificationWrite, 0, len(gpuRecs)*len(terms))
	for key, recs := range gpuRecs {
		for _, rec := range recs {
			classification := string(rec.Classification)
			if classification == "" {
				classification = string(GPUClassNoProfiling)
			}
			wasteCents := int64(0)
			if rec.GPUIdleState != core.IdleStateActive && gpuMonthlyRate > 0 {
				wasteCents = core.MicroCentsToCents(gpuMonthlyRate)
			}
			writes = append(writes, gpuClassificationWrite{
				orgID:            orgID,
				clusterUUID:      clusterUUID,
				namespace:        key.Namespace,
				workload:         key.Workload,
				containerName:    key.ContainerName,
				term:             rec.Term,
				classification:   classification,
				idleState:        core.IdleStateForWrite(rec.GPUIdleState),
				idleSince:        rec.GPUIdleSince,
				idleDurationDays: rec.GPUIdleDurationDays,
				wasteCents:       wasteCents,
				gpuSavingsCents:  ComputeGPUSavingsCents(rec, costData),
				expl:             gpuExplFromRec(*rec, rec.FBP98MiB),
			})
		}
	}

	// Deterministic write order so concurrent classification stores lock rows
	// in the same sequence (deadlock prevention, mirroring digest flushes).
	sortGPUClassificationWrites(writes)

	return ingestion.WithDeadlockRetry("store_gpu_classifications", func() error {
		return storeGPUClassificationsTx(ctx, pool, writes)
	})
}

// sortGPUClassificationWrites orders classification writes deterministically
// (namespace, workload, container, term) so concurrent stores lock rows in
// the same sequence.
func sortGPUClassificationWrites(writes []gpuClassificationWrite) {
	slices.SortFunc(writes, func(a, b gpuClassificationWrite) int {
		if a.namespace != b.namespace {
			return strings.Compare(a.namespace, b.namespace)
		}
		if a.workload != b.workload {
			return strings.Compare(a.workload, b.workload)
		}
		if a.containerName != b.containerName {
			return strings.Compare(a.containerName, b.containerName)
		}
		return strings.Compare(a.term, b.term)
	})
}

// storeGPUClassificationsTx writes pre-sorted classification updates in one transaction.
func storeGPUClassificationsTx(ctx context.Context, pool *pgxpool.Pool, writes []gpuClassificationWrite) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin tx for GPU classifications: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	for chunkStart := 0; chunkStart < len(writes); chunkStart += db.MaxPgxBatchQueue {
		chunkEnd := min(chunkStart+db.MaxPgxBatchQueue, len(writes))
		chunk := writes[chunkStart:chunkEnd]
		batch := &pgx.Batch{}
		for _, w := range chunk {
			queueGPUClassificationUpdate(batch, w)
		}
		if err := flushGPUClassificationBatch(ctx, tx, batch, chunk); err != nil {
			return err
		}
	}

	return tx.Commit(ctx)
}

// GPUSavingsLookupKey builds the map key for persisted GPU savings (namespace/workload/container/term).
func GPUSavingsLookupKey(namespace, workload, container, term string) string {
	return namespace + "/" + workload + "/" + container + "/" + term
}

// LoadPersistedGPUSavings reads estimated_gpu_savings_cents from recommendation_sets for GPU containers.
func LoadPersistedGPUSavings(ctx context.Context, pool *pgxpool.Pool, orgID, clusterUUID string) (map[string]*int64, error) {
	rows, err := pool.Query(ctx, `
		SELECT namespace, workload, container_name, term, estimated_gpu_savings_cents
		FROM recommendation_sets
		WHERE org_id = $1 AND cluster_uuid = $2::uuid AND has_gpu = true`,
		orgID, clusterUUID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make(map[string]*int64)
	for rows.Next() {
		var ns, wl, cn, term string
		var cents *int64
		if err := rows.Scan(&ns, &wl, &cn, &term, &cents); err != nil {
			return nil, err
		}
		out[GPUSavingsLookupKey(ns, wl, cn, term)] = cents
	}
	return out, rows.Err()
}

// GPUTimeslicingCrossRef holds denormalized node time-slicing cross-reference fields from recommendation_sets.
type GPUTimeslicingCrossRef struct {
	Node     string
	Replicas int
}

// LoadPersistedGPUTimeslicingCrossRefs reads time_slicing_node and time_slicing_replicas for GPU containers.
func LoadPersistedGPUTimeslicingCrossRefs(ctx context.Context, pool *pgxpool.Pool, orgID, clusterUUID string) (map[string]GPUTimeslicingCrossRef, error) {
	rows, err := pool.Query(ctx, `
		SELECT namespace, workload, container_name, term, time_slicing_node, time_slicing_replicas
		FROM recommendation_sets
		WHERE org_id = $1 AND cluster_uuid = $2::uuid AND has_gpu = true
		  AND time_slicing_node <> '' AND time_slicing_replicas > 0`,
		orgID, clusterUUID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make(map[string]GPUTimeslicingCrossRef)
	for rows.Next() {
		var ns, wl, cn, term, node string
		var replicas int
		if err := rows.Scan(&ns, &wl, &cn, &term, &node, &replicas); err != nil {
			return nil, err
		}
		out[GPUSavingsLookupKey(ns, wl, cn, term)] = GPUTimeslicingCrossRef{
			Node:     node,
			Replicas: replicas,
		}
	}
	return out, rows.Err()
}

// gpuExplFromRec maps GPURec fields to GPUExplanationFactors for persistence.
func gpuExplFromRec(rec GPURec, fbP98MiB int32) core.GPUExplanationFactors {
	return core.GPUExplanationFactors{
		SMActiveAvgBP:      int32(rec.SMActiveAvg * float32(BasisPointsScale)),
		TensorActiveAvgBP:  int32(rec.TensorPipeActiveAvg * float32(BasisPointsScale)),
		DRAMActiveAvgBP:    int32(rec.DRAMActiveAvg * float32(BasisPointsScale)),
		FBUsageMaxMiB:      int32(rec.FBUsageMaxMiB),
		FBP98MiB:           fbP98MiB,
		RecommendedProfile: rec.RecommendedGPUProfile,
		CurrentProfile:     rec.CurrentGPUProfile,
		HasProfilingData:   rec.HasProfilingData,
		MemoryBound:        rec.MemoryBoundDetected,
	}
}
