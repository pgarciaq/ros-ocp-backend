package main

import (
	"context"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	"github.com/redhatinsights/ros-ocp-backend/internal/logging"
	"github.com/redhatinsights/ros-ocp-backend/librobne/advisory"
	"github.com/redhatinsights/ros-ocp-backend/librobne/bhschedule"
	"github.com/redhatinsights/ros-ocp-backend/librobne/container"
	"github.com/redhatinsights/ros-ocp-backend/librobne/csv"
	"github.com/redhatinsights/ros-ocp-backend/librobne/engine"
	"github.com/redhatinsights/ros-ocp-backend/librobne/gpu"
	"github.com/redhatinsights/ros-ocp-backend/librobne/namespace"
	"github.com/redhatinsights/ros-ocp-backend/librobne/node"
	"github.com/redhatinsights/ros-ocp-backend/librobne/pgdigest"
	"github.com/redhatinsights/ros-ocp-backend/librobne/pgrec"
	"github.com/redhatinsights/ros-ocp-backend/librobne/pvc"
	"github.com/redhatinsights/ros-ocp-backend/librobne/quota"
	"github.com/redhatinsights/ros-ocp-backend/librobne/snapshot"
	"github.com/redhatinsights/ros-ocp-backend/librobne/types"
	"github.com/redhatinsights/ros-ocp-backend/librobne/vm"
	"github.com/spf13/cobra"
)

func newRecommendCmd() *cobra.Command {
	var f commonFlags
	cmd := &cobra.Command{
		Use:   "recommend",
		Args:  cobra.NoArgs,
		Short: "Compute recommendations from ROS CSV or stored digests",
		Long: `Compute recommendations from ROS CSV or stored digests.

JSON envelope "version" is per-run (max plugin sibling this invocation:
10 when business hours is on; 11 when node, gpu, or vm is also on;
12 when hcp is on; 13 when hcp_advisories are emitted). It does not identify
this binary. Run robne version for binary identity and the plugin → envelope
capability table.`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runRecommend(f)
		},
	}
	bindCommonFlags(cmd, &f, true, true)
	cmd.Flags().StringVar(&f.output, "output", "", "postgres:// or postgresql:// URL for a CLI-owned database (use case c)")
	cmd.Flags().StringVar(&f.pgURLFile, "pg-url-file", "", "file containing a postgres URL (password off argv)")
	cmd.Flags().BoolVar(&f.applySchema, "apply-schema", false, "bootstrap or upgrade embedded migrations on a dedicated database")
	return cmd
}

func runRecommend(f commonFlags) error {
	result, err := executeRecommend(f)
	if err != nil {
		return err
	}
	return writeRecs(os.Stdout, result, f.format)
}

func executeRecommend(f commonFlags) (recommendResult, error) {
	var out recommendResult
	primaryInput, extraInputs := splitInputs(f.inputs)
	_ = primaryInput
	_ = extraInputs
	if isPostgresURL(splitPrimary(f.inputs)) {
		if f.applySchema {
			return out, fmt.Errorf("recompute does not migrate; use files with --output postgres:// and --apply-schema to bootstrap a dedicated database")
		}
		if err := rejectMismatchedPostgres(f); err != nil {
			return out, err
		}
		return executePathA(context.Background(), f)
	}
	if f.output != "" || f.pgURLFile != "" {
		return executePathB(context.Background(), f)
	}
	return computeRecommendations(f)
}

func rejectMismatchedPostgres(f commonFlags) error {
	if f.output == "" && f.pgURLFile == "" {
		return nil
	}
	in, err := pathADSN(f)
	if err != nil {
		return err
	}
	out, err := resolvePostgresDSN(f.output, f.pgURLFile)
	if err != nil {
		return err
	}
	if !samePostgresDB(in, out) {
		return fmt.Errorf("--input and --output PostgreSQL URLs must be the same database")
	}
	return nil
}

func pathADSN(f commonFlags) (string, error) {
	if f.pgURLFile != "" {
		return resolvePostgresDSN("postgres://", f.pgURLFile)
	}
	return resolvePostgresDSN(splitPrimary(f.inputs), "")
}

func persistRecommendations(ctx context.Context, f commonFlags, result recommendResult) error {
	if err := requirePostgresIdentity(result.OrgID, result.ClusterID); err != nil {
		return err
	}
	dsn, err := resolvePostgresDSN(f.output, f.pgURLFile)
	if err != nil {
		return err
	}
	pool, err := openCLIPool(ctx, dsn, f.applySchema)
	if err != nil {
		return err
	}
	defer pool.Close()
	if err := persistAllDigestsOnPool(ctx, pool, result); err != nil {
		return err
	}
	return persistRecsOnPool(ctx, pool, result)
}

func openCLIPool(ctx context.Context, dsn string, applySchema bool) (*pgxpool.Pool, error) {
	pool, err := openPostgres(ctx, dsn, applySchema)
	if err != nil {
		return nil, err
	}
	if err := pgrec.AssertCLIOwned(ctx, pool); err != nil {
		pool.Close()
		return nil, err
	}
	return pool, nil
}

// logDigestShrinkSkips surfaces #1231 shrink-guard refusals from the librobne
// digest writers on the robne CLI: librobne has no metrics dependency, so it
// only counts and returns — the CLI logs (there is no counter to increment).
func logDigestShrinkSkips(entity string, skipped int) {
	if skipped > 0 {
		logging.GetLogger().Warnf("%s: refused %d less-complete digest delivery day(s) (sample_count shrink, #1231)", entity, skipped)
	}
}

func persistDigestsOnPool(ctx context.Context, pool *pgxpool.Pool, result recommendResult) error {
	if err := requirePostgresIdentity(result.OrgID, result.ClusterID); err != nil {
		return err
	}
	if err := pgrec.EnsureAccountCluster(ctx, pool, result.OrgID, result.ClusterID, result.Now); err != nil {
		return err
	}
	if topo, ok := resolveManifestTopology(result.Manifest); ok {
		if err := pgrec.UpdateClusterTopology(ctx, pool, result.OrgID, pgrec.SourceID, result.ClusterID, topo); err != nil {
			return err
		}
	}
	skipped, err := pgdigest.WriteContainerDigests(ctx, pool, result.OrgID, result.ClusterID, result.Digests)
	if err != nil {
		return err
	}
	logDigestShrinkSkips("container digests", skipped)
	bhSkipped, err := pgdigest.WriteContainerDigestsWithSchedule(ctx, pool, result.OrgID, result.ClusterID, pgdigest.ScheduleBusinessHours, result.BHDigests)
	if err != nil {
		return err
	}
	logDigestShrinkSkips("container digests (business hours)", bhSkipped)
	return nil
}

func persistAllDigestsOnPool(ctx context.Context, pool *pgxpool.Pool, result recommendResult) error {
	if err := persistDigestsOnPool(ctx, pool, result); err != nil {
		return err
	}
	nsSkipped, err := pgdigest.WriteNamespaceDigests(ctx, pool, result.OrgID, result.ClusterID, result.NamespaceDigests)
	if err != nil {
		return err
	}
	logDigestShrinkSkips("namespace digests", nsSkipped)
	nsBHSkipped, err := pgdigest.WriteNamespaceDigestsWithSchedule(ctx, pool, result.OrgID, result.ClusterID, pgdigest.ScheduleBusinessHours, result.BHNamespaceDigests)
	if err != nil {
		return err
	}
	logDigestShrinkSkips("namespace digests (business hours)", nsBHSkipped)
	if err := pgdigest.WriteNodeDigests(ctx, pool, result.OrgID, result.ClusterID, result.NodeDigests); err != nil {
		return err
	}
	if err := pgdigest.WriteGPUContainerDigests(ctx, pool, result.OrgID, result.ClusterID, result.GPUDigests, result.GPUDigestKinds); err != nil {
		return err
	}
	pvcSkipped, err := pgdigest.WritePVCDigests(ctx, pool, result.OrgID, result.ClusterID, result.PVCDigests)
	if err != nil {
		return err
	}
	logDigestShrinkSkips("pvc digests", pvcSkipped)
	if err := pgdigest.WriteVMDigests(ctx, pool, result.OrgID, result.ClusterID, result.VMDigests); err != nil {
		return err
	}
	if err := pgdigest.WriteNodeDigestsWithSchedule(ctx, pool, result.OrgID, result.ClusterID, pgdigest.ScheduleBusinessHours, result.BHNodeDigests); err != nil {
		return err
	}
	if err := pgdigest.WriteGPUContainerDigestsWithSchedule(ctx, pool, result.OrgID, result.ClusterID, pgdigest.ScheduleBusinessHours, result.BHGPUDigests, result.BHGPUDigestKinds); err != nil {
		return err
	}
	if err := pgdigest.WriteVMDigestsWithSchedule(ctx, pool, result.OrgID, result.ClusterID, pgdigest.ScheduleBusinessHours, result.BHVMDigests); err != nil {
		return err
	}
	if err := pgdigest.WriteNamespaceQuotaDigests(ctx, pool, result.OrgID, result.ClusterID, result.QuotaDigests); err != nil {
		return err
	}
	return pgdigest.WriteClusterQuotaDigests(ctx, pool, result.OrgID, result.ClusterID, result.ClusterQuotaDigests)
}

func persistRecsOnPool(ctx context.Context, pool *pgxpool.Pool, result recommendResult) error {
	if err := requirePostgresIdentity(result.OrgID, result.ClusterID); err != nil {
		return err
	}
	if err := pgrec.EnsureAccountCluster(ctx, pool, result.OrgID, result.ClusterID, result.Now); err != nil {
		return err
	}
	if topo, ok := resolveManifestTopology(result.Manifest); ok {
		if err := pgrec.UpdateClusterTopology(ctx, pool, result.OrgID, pgrec.SourceID, result.ClusterID, topo); err != nil {
			return err
		}
	}
	cycleStart := time.Now()
	if err := pgrec.WriteRecommendations(ctx, pool, result.Recs); err != nil {
		return err
	}
	if err := pgrec.WriteNamespaceRecommendations(ctx, pool, result.NamespaceRecs); err != nil {
		return err
	}
	if err := pgrec.WriteNodeRecommendations(ctx, pool, result.OrgID, result.ClusterID, result.NodeRecs, result.ValidTerms); err != nil {
		return err
	}
	gpuWrites := make([]pgrec.GPURecWrite, len(result.GPURecs))
	for i, row := range result.GPURecs {
		gpuWrites[i] = pgrec.GPURecWrite{
			Namespace:     row.Namespace,
			Workload:      row.Workload,
			WorkloadType:  row.WorkloadType,
			ContainerName: row.ContainerName,
			NodeName:      row.NodeName,
			Rec:           row.Rec,
		}
	}
	if err := pgrec.WriteGPURecs(ctx, pool, result.OrgID, result.ClusterID, gpuWrites, result.Now); err != nil {
		return err
	}
	if pluginEnabled(result.plugins, "gpu") || len(result.GPUTimeslicing) > 0 {
		if err := pgrec.WriteNodeGPUTimeslicingRecs(ctx, pool, result.OrgID, result.ClusterID, result.GPUTimeslicing, result.ValidTerms, result.GPUNodeLastSeen); err != nil {
			return err
		}
	}
	if err := pgrec.WritePVCRecommendations(ctx, pool, result.PVCRecs, result.ValidTerms); err != nil {
		return err
	}
	if err := pgrec.WriteVMRecommendations(ctx, pool, result.VMRecs, result.ValidTerms); err != nil {
		return err
	}
	if err := pgrec.WriteQuotaRecommendations(ctx, pool, result.QuotaRecs); err != nil {
		return err
	}
	if err := pgrec.WriteClusterQuotaRecommendations(ctx, pool, result.ClusterQuotaRecs); err != nil {
		return err
	}
	if err := pgrec.RefreshOrgMetadata(ctx, pool, result.OrgID); err != nil {
		return err
	}
	if len(result.Recs) == 0 {
		return nil
	}
	_, err := pgrec.MarkUnreportedContainersStale(ctx, pool, result.OrgID, result.ClusterID, cycleStart)
	return err
}

func executePathA(ctx context.Context, f commonFlags) (recommendResult, error) {
	var out recommendResult
	loaded, err := loadRecommendConfig(f)
	if err != nil {
		return out, err
	}
	cardFile, err := loadInvocationRateCard(f)
	if err != nil {
		return out, err
	}
	plugins := resolvedPlugins(loaded.cfg, f.plugins)
	explicit := pluginsExplicit(loaded.cfg, f.plugins)
	if pluginEnabled(plugins, "snapshot") && explicit {
		return out, fmt.Errorf("snapshot has no digest table; Path A (--input postgres://) does not SELECT snapshot inventory")
	}
	if pluginEnabled(plugins, "hcp") && explicit {
		return out, fmt.Errorf("hcp has no digest table; Path A (--input postgres://) does not SELECT fleet-capacity snapshots — use file input (KMO disconnected-mode payload)")
	}
	if !explicit {
		plugins = dropPlugin(plugins, "snapshot")
		plugins = dropPlugin(plugins, "hcp")
	}
	if err := requirePostgresIdentity(loaded.cfg.OrgID, loaded.cfg.ClusterUUID); err != nil {
		return out, err
	}
	dsn, err := pathADSN(f)
	if err != nil {
		return out, err
	}
	pool, err := openCLIPool(ctx, dsn, false)
	if err != nil {
		return out, err
	}
	defer pool.Close()

	maxDate, maxErr := pgdigest.MaxAnyDigestDate(ctx, pool, loaded.cfg.OrgID, loaded.cfg.ClusterUUID)
	now, err := parseNow(f.now, loaded.cfg, maxDate)
	if err != nil {
		if maxErr != nil {
			return out, maxErr
		}
		return out, err
	}
	start, end := digestWindow([]types.TermConfig{{WindowDays: maxEffectiveLookbackDays(loaded.cfg)}}, now)
	fl := fileLoad{
		cfg:             loaded.cfg,
		plugins:         plugins,
		pluginsExplicit: explicit,
		clusterID:       loaded.cfg.ClusterUUID,
		orgID:           loaded.cfg.OrgID,
		now:             now,
	}
	if err := loadPathADigests(ctx, pool, &fl, start, end); err != nil {
		return out, err
	}
	pruneEmptyPathAPlugins(&fl)
	if len(fl.plugins) == 0 {
		return out, fmt.Errorf("no digest rows for org_id=%s cluster_uuid=%s", loaded.cfg.OrgID, loaded.cfg.ClusterUUID)
	}
	if err := requirePathABusinessHoursDigests(fl); err != nil {
		return out, err
	}
	plugins = fl.plugins
	if pluginEnabled(plugins, "container") {
		if len(fl.containerDigests) == 0 {
			return out, fmt.Errorf("no digest rows for org_id=%s cluster_uuid=%s", loaded.cfg.OrgID, loaded.cfg.ClusterUUID)
		}
		out, err = recommendFromDigests(loaded.cfg, loaded.cfg.OrgID, loaded.cfg.ClusterUUID, now, fl.containerDigests, nil, 0, fl.manifest, cardFile)
		if err != nil {
			return out, err
		}
	} else {
		out.ClusterID = loaded.cfg.ClusterUUID
		out.OrgID = loaded.cfg.OrgID
		out.Now = now
	}
	out.plugins = plugins
	if err := attachFileOnlyRecs(&out, fl); err != nil {
		return out, err
	}
	if err := attachBusinessHoursRecs(&out, fl, cardFile); err != nil {
		return out, err
	}
	if err := applyQuotaSavingsForInvocation(&out, cardFile, fl.clusterID, out.Now); err != nil {
		return out, err
	}
	out.ValidTerms = termNamesFromFile(loaded.cfg, loaded.cfg.OrgID, loaded.cfg.ClusterUUID, now)
	if f.output != "" || f.pgURLFile != "" {
		if err := persistRecsOnPool(ctx, pool, out); err != nil {
			return out, err
		}
	}
	return out, nil
}

func loadPathADigests(ctx context.Context, q pgdigest.Querier, fl *fileLoad, start, end time.Time) error {
	wantC := pluginEnabled(fl.plugins, "container")
	wantNS := pluginEnabled(fl.plugins, "namespace")
	wantNode := pluginEnabled(fl.plugins, "node")
	wantGPU := pluginEnabled(fl.plugins, "gpu")
	wantPVC := pluginEnabled(fl.plugins, "pvc")
	wantVM := pluginEnabled(fl.plugins, "vm")
	wantQuota := pluginEnabled(fl.plugins, "quota")
	wantCRQ := pluginEnabled(fl.plugins, "cluster-quota")
	orgID, cluster := fl.orgID, fl.clusterID

	if wantC || wantQuota || wantCRQ {
		digests, err := pgdigest.ReadContainerDigests(ctx, q, orgID, cluster, start, end)
		if err != nil {
			return err
		}
		fl.containerDigests = digests
	}
	if wantNS {
		grouped, err := pgdigest.ReadNamespaceDigests(ctx, q, orgID, cluster, start, end)
		if err != nil {
			return err
		}
		if len(grouped) == 0 && fl.pluginsExplicit {
			return fmt.Errorf("no namespace digest rows for org_id=%s cluster_uuid=%s", orgID, cluster)
		}
		fl.namespaceGrouped = grouped
		// #1234: namespace OOM evidence lives in the container digest
		// stream; read it whenever namespace output is selected, even when
		// the container/quota plugins are not.
		oomCounts, err := pgdigest.ReadNamespaceOOMCountsBySchedule(
			ctx, q, orgID, cluster, start, end, pgdigest.ScheduleAllHours,
		)
		if err != nil {
			return fmt.Errorf("load namespace OOM counts schedule_type=%s: %w", pgdigest.ScheduleAllHours, err)
		}
		namespace.MergeOOMCounts(fl.namespaceGrouped, oomCounts)
	}
	if businessHoursEnabled(fl.cfg) {
		fl.bhEnabled = true
		s := scheduleFromYAML(fl.cfg.BusinessHours)
		if err := s.InitLocation(); err != nil {
			return err
		}
		fl.bhSchedule = s
		if wantC || wantQuota || wantCRQ {
			bh, err := pgdigest.ReadContainerDigestsBySchedule(ctx, q, orgID, cluster, start, end, pgdigest.ScheduleBusinessHours)
			if err != nil {
				return err
			}
			fl.containerBHDigests = bh
		}
		if wantNS {
			bhNS, err := pgdigest.ReadNamespaceDigestsBySchedule(ctx, q, orgID, cluster, start, end, pgdigest.ScheduleBusinessHours)
			if err != nil {
				return err
			}
			fl.namespaceBHGrouped = bhNS
			// BH namespace OOM comes only from the BH container stream;
			// the all-hours aggregate must not leak in.
			oomCounts, err := pgdigest.ReadNamespaceOOMCountsBySchedule(
				ctx, q, orgID, cluster, start, end, pgdigest.ScheduleBusinessHours,
			)
			if err != nil {
				return fmt.Errorf("load namespace OOM counts schedule_type=%s: %w", pgdigest.ScheduleBusinessHours, err)
			}
			namespace.MergeOOMCounts(fl.namespaceBHGrouped, oomCounts)
		}
	}
	// Node digests are also the GPU card inventory (#1167 S15-01): a
	// GPU-only run needs them to bound time-slicing by physical cards. The
	// empty-input hard error and the BH node read stay node-plugin-only.
	if wantNode || wantGPU {
		rows, err := pgdigest.ReadNodeDigests(ctx, q, orgID, cluster, start, end)
		if err != nil {
			return err
		}
		if len(rows) == 0 && wantNode && fl.pluginsExplicit {
			return fmt.Errorf("no node digest rows for org_id=%s cluster_uuid=%s", orgID, cluster)
		}
		fl.nodeDigests = rows
		if wantNode && fl.bhEnabled {
			bh, err := pgdigest.ReadNodeDigestsWithSchedule(ctx, q, orgID, cluster, start, end, pgdigest.ScheduleBusinessHours)
			if err != nil {
				return err
			}
			fl.nodeBHDigests = bh
		}
	}
	if wantGPU {
		grouped, kinds, err := pgdigest.ReadGPUContainerDigestsWithKinds(ctx, q, orgID, cluster, start, end, pgdigest.ScheduleAllHours)
		if err != nil {
			return err
		}
		if len(grouped) == 0 && fl.pluginsExplicit {
			return fmt.Errorf("no GPU digest rows for org_id=%s cluster_uuid=%s", orgID, cluster)
		}
		fl.gpuGrouped = grouped
		fl.gpuKinds = kinds
		attachGPUNodeMaps(fl)
		if fl.bhEnabled {
			bh, bhKinds, err := pgdigest.ReadGPUContainerDigestsWithKinds(ctx, q, orgID, cluster, start, end, pgdigest.ScheduleBusinessHours)
			if err != nil {
				return err
			}
			fl.gpuBHGrouped = bh
			fl.gpuBHKinds = bhKinds
			fl.gpuBHNodeMap, fl.gpuBHNodeLastSeen = gpuNodeMapsFromGrouped(bh)
		}
	}
	if wantPVC {
		grouped, err := pgdigest.ReadPVCDigests(ctx, q, orgID, cluster, start, end)
		if err != nil {
			return err
		}
		if len(grouped) == 0 && fl.pluginsExplicit {
			return fmt.Errorf("no PVC digest rows for org_id=%s cluster_uuid=%s", orgID, cluster)
		}
		fl.pvcGrouped = grouped
	}
	if wantVM {
		rows, err := pgdigest.ReadVMDigests(ctx, q, orgID, cluster, start, end)
		if err != nil {
			return err
		}
		if len(rows) == 0 && fl.pluginsExplicit {
			return fmt.Errorf("no VM digest rows for org_id=%s cluster_uuid=%s", orgID, cluster)
		}
		fl.vmDigests = rows
		if fl.bhEnabled {
			bh, err := pgdigest.ReadVMDigestsWithSchedule(ctx, q, orgID, cluster, start, end, pgdigest.ScheduleBusinessHours)
			if err != nil {
				return err
			}
			fl.vmBHDigests = bh
		}
	}
	if wantQuota || wantCRQ {
		daily, err := pgdigest.ReadNamespaceQuotaDigests(ctx, q, orgID, cluster, start, end)
		if err != nil {
			return err
		}
		if wantQuota && len(daily) == 0 && fl.pluginsExplicit {
			return fmt.Errorf("no namespace quota digest rows for org_id=%s cluster_uuid=%s", orgID, cluster)
		}
		fl.quotaDaily = daily
		fl.quotaSnapshots = csv.LatestNamespaceQuotaFromDaily(daily)
	}
	if wantCRQ {
		daily, err := pgdigest.ReadClusterQuotaDigests(ctx, q, orgID, cluster, start, end)
		if err != nil {
			return err
		}
		if len(daily) == 0 && fl.pluginsExplicit {
			return fmt.Errorf("no cluster quota digest rows for org_id=%s cluster_uuid=%s", orgID, cluster)
		}
		fl.clusterQuotaDaily = daily
		fl.clusterQuotaSnapshots = csv.LatestClusterQuotaFromDaily(daily)
	}
	return nil
}

func gpuNodeMapsFromGrouped(grouped map[gpu.GPUContainerKey][]gpu.GPUDigestRow) (map[gpu.GPUContainerKey]string, map[string]time.Time) {
	nodeMap := make(map[gpu.GPUContainerKey]string, len(grouped))
	lastSeen := make(map[string]time.Time)
	for k, days := range grouped {
		for _, d := range days {
			if d.NodeName == "" {
				continue
			}
			nodeMap[k] = d.NodeName
			if prev, ok := lastSeen[d.NodeName]; !ok || d.IntervalStart.After(prev) {
				lastSeen[d.NodeName] = d.IntervalStart
			}
		}
	}
	return nodeMap, lastSeen
}

func attachGPUNodeMaps(fl *fileLoad) {
	fl.gpuNodeMap, fl.gpuNodeLastSeen = gpuNodeMapsFromGrouped(fl.gpuGrouped)
	fl.gpuNodeCards = nodeGPUCards(fl.nodeDigests)
}

// nodeGPUCards maps each node to its current GPU card count from the node
// digests. It is the inventory that bounds node-level time-slicing savings
// (#1002); an absent node (node plugin not loaded, or no verified count) stays
// unknown and counts as one card.
//
// The definition is not decided here: gpu.NodeGPUCardsNow owns it — latest day
// wins, only a count the writer marked physical is a card count, an unknown
// inventory bounds to one. This function reads the same rows as the server and
// hands them over, which is what makes the CLI and the server agree when the
// columns disagree across days (#1163, V21-LEG3-S16-04). The old per-node
// maximum over the window is exactly the staleness the P1 was.
func nodeGPUCards(digests []node.DigestRow) map[string]int {
	if len(digests) == 0 {
		return nil
	}
	inventory := gpu.NodeGPUCardsNow(digests)
	if len(inventory) == 0 {
		return nil
	}
	cards := make(map[string]int, len(inventory))
	for name, inv := range inventory {
		cards[name] = inv.Bound()
	}
	return cards
}

func executePathB(ctx context.Context, f commonFlags) (recommendResult, error) {
	var out recommendResult
	fl, err := loadFiles(f)
	if err != nil {
		return out, err
	}
	cardFile, err := loadInvocationRateCard(f)
	if err != nil {
		return out, err
	}
	if err := requirePostgresIdentity(fl.orgID, fl.clusterID); err != nil {
		return out, err
	}
	dsn, err := resolvePostgresDSN(f.output, f.pgURLFile)
	if err != nil {
		return out, err
	}
	pool, err := openCLIPool(ctx, dsn, f.applySchema)
	if err != nil {
		return out, err
	}
	defer pool.Close()

	fileOut := digestResultFromLoad(fl)
	if err := persistAllDigestsOnPool(ctx, pool, fileOut); err != nil {
		return out, err
	}
	if pluginEnabled(fl.plugins, "container") && len(fl.containerDigests) > 0 {
		maxDate, err := pgdigest.MaxBucketDate(ctx, pool, fl.orgID, fl.clusterID)
		if err != nil {
			return out, err
		}
		now := fl.now
		if !maxDate.IsZero() && f.now == "" {
			now = maxDate
		}
		start, end := digestWindow([]types.TermConfig{{WindowDays: maxEffectiveLookbackDays(fl.cfg)}}, now)
		digests, err := pgdigest.ReadContainerDigests(ctx, pool, fl.orgID, fl.clusterID, start, end)
		if err != nil {
			return out, err
		}
		if len(digests) == 0 {
			return out, fmt.Errorf("no digest rows for org_id=%s cluster_uuid=%s", fl.orgID, fl.clusterID)
		}
		out, err = recommendFromDigests(fl.cfg, fl.orgID, fl.clusterID, now, digests, fl.containerMeta, fl.skipped, fl.manifest, cardFile)
		if err != nil {
			return out, err
		}
		if fl.bhEnabled {
			bhDigests, err := pgdigest.ReadContainerDigestsBySchedule(ctx, pool, fl.orgID, fl.clusterID, start, end, pgdigest.ScheduleBusinessHours)
			if err != nil {
				return out, err
			}
			fl.containerBHDigests = bhDigests
			// #760: the sleep evidence legs live in their own table —
			// persisted alongside the digests above, then read back so the
			// DB-output path exercises the same read the server performs.
			if len(fl.sleepBHLegs) > 0 || len(fl.sleepOffLegs) > 0 {
				if err := pgdigest.WriteSleepEvidence(ctx, pool, fl.orgID, fl.clusterID, fl.sleepBHLegs, fl.sleepOffLegs, fl.sleepContainerHours, bhschedule.Fingerprint(fl.bhSchedule)); err != nil {
					return out, err
				}
			}
			// #831 review F3: attest (and read) exactly the sleep
			// evaluation window — the digest lookback above spans up to
			// 90 days, and a stale row outside the sleep window would
			// suppress advice long after the sleep-relevant evidence
			// rebuilt. Same window the advisory iterates (policy days,
			// UTC-midnight truncated). #847: attestation rides the hours
			// rows (workload-grain, AND-collapsed in the coverage
			// assembly) — not a window-wide boolean.
			sleepPol := sleepPolicyFromYAML(fl.cfg.SleepAdvisory)
			sleepEnd := now.UTC().Truncate(24 * time.Hour)
			sleepStart := sleepEnd.AddDate(0, 0, -sleepPol.WindowDays)
			bhLegs, offLegs, offLegacyLegs, hoursRows, err := pgdigest.ReadSleepEvidence(ctx, pool, fl.orgID, fl.clusterID, sleepStart, sleepEnd, bhschedule.Fingerprint(fl.bhSchedule))
			if err != nil {
				return out, err
			}
			fl.sleepBHLegs = bhLegs
			fl.sleepOffLegs = offLegs
			fl.sleepOffLegacyLegs = offLegacyLegs
			fl.sleepCoverage = coverageFromHoursRows(hoursRows)
		}
	} else {
		out.ClusterID = fl.clusterID
		out.OrgID = fl.orgID
		out.Now = fl.now
		out.SkippedRows = fl.skipped
	}
	out.plugins = fl.plugins
	if pluginEnabled(fl.plugins, "hcp") {
		caps, err := computeHCPCapacity(fl, fl.now, fl.clusterID)
		if err != nil {
			return out, err
		}
		out.HCPCapacity = caps
	}
	// W8 non-prod sleep advisory (#721): independent of the HCP capacity
	// plugin — gated on the multi-payload context + the BH schedule +
	// the dual digests. Silent when any input is absent.
	if advs := computeSleepAdvisory(fl); len(advs) > 0 {
		out.HCPAdvisories = advs
	}
	// W3 unused-hosted-cluster advisory (#722): both lanes (standard +
	// pool-zero short) over the primary digests and the context facts.
	if advs := computeZombieAdvisory(fl); len(advs) > 0 {
		out.HCPAdvisories = append(out.HCPAdvisories, advs...)
		sortAdvisoryOut(out.HCPAdvisories)
	}
	// W2 headroom advisory (#723): H && C && !N over the SLO rows, the
	// context CP evidence, and the computed node recommendations.
	if advs := computeHeadroomAdvisory(fl); len(advs) > 0 {
		out.HCPAdvisories = append(out.HCPAdvisories, advs...)
		sortAdvisoryOut(out.HCPAdvisories)
	}
	// W5 api-tax advisory (#724): the hottest webhook over the primary
	// payload's api-tax rows (cluster-scoped, no HC attribution).
	if advs := computeAPITaxAdvisory(fl); len(advs) > 0 {
		out.HCPAdvisories = append(out.HCPAdvisories, advs...)
		sortAdvisoryOut(out.HCPAdvisories)
	}
	if err := attachFileOnlyRecs(&out, fl); err != nil {
		return out, err
	}
	if err := attachBusinessHoursRecs(&out, fl, cardFile); err != nil {
		return out, err
	}
	if err := applyQuotaSavingsForInvocation(&out, cardFile, fl.clusterID, out.Now); err != nil {
		return out, err
	}
	out.ValidTerms = termNamesFromFile(fl.cfg, fl.orgID, fl.clusterID, out.Now)
	if err := persistRecsOnPool(ctx, pool, out); err != nil {
		return out, err
	}
	return out, nil
}

type loadedConfig struct {
	cfg fileConfig
}

func loadRecommendConfig(f commonFlags) (loadedConfig, error) {
	var out loadedConfig
	// #1234: GetConfig() loads .env in initConfig, so the CLI preflight must
	// observe the same values before validation. Otherwise a .env-only invalid
	// pin bypasses this returned-error path and exits through log.Fatalf when
	// the CLI later builds an engine config.
	config.LoadDotenv()
	// Surface raw OOM env validation as a normal CLI error before any
	// config.GetConfig() call can exit the process via log.Fatalf.
	if err := config.ValidateOOMBumpEnv(); err != nil {
		return out, err
	}
	env, err := overlayEnvFromOS(f.noUserConfig)
	if err != nil {
		return out, err
	}
	cfg, err := loadFileConfig(env, f.configPath)
	if err != nil {
		return out, err
	}
	if err := validatePlugins(cfg, f.plugins); err != nil {
		return out, err
	}
	out.cfg = cfg
	return out, nil
}

func loadFiles(f commonFlags) (fileLoad, error) {
	var out fileLoad
	loaded, err := loadRecommendConfig(f)
	if err != nil {
		return out, err
	}
	out.cfg = loaded.cfg
	out.plugins = resolvedPlugins(out.cfg, f.plugins)
	explicit := pluginsExplicit(out.cfg, f.plugins)
	out.pluginsExplicit = explicit
	csvLoaded, err := csv.Load(splitPrimary(f.inputs))
	if err != nil {
		return out, err
	}
	printLoadWarnings(csvLoaded)
	reportUnparseableRows(csvLoaded.RowsSkipped)
	out.capacityRows = csvLoaded.HCPCapacityRows
	out.plugins, err = applyFilePlugins(out.plugins, explicit, csvLoaded)
	if err != nil {
		return out, err
	}
	if len(out.plugins) == 0 {
		return out, fmt.Errorf("no ROS input for any shipped plugin")
	}
	wantC := pluginEnabled(out.plugins, "container")
	wantNS := pluginEnabled(out.plugins, "namespace")
	wantNode := pluginEnabled(out.plugins, "node")
	wantGPU := pluginEnabled(out.plugins, "gpu")
	wantPVC := pluginEnabled(out.plugins, "pvc")
	wantVM := pluginEnabled(out.plugins, "vm")
	wantQuota := pluginEnabled(out.plugins, "quota")
	wantCRQ := pluginEnabled(out.plugins, "cluster-quota")
	wantSnap := pluginEnabled(out.plugins, "snapshot")
	clusterID, err := resolveClusterIDFromLoad(out.cfg, csvLoaded)
	if err != nil {
		return out, err
	}
	// W1 review W3: a manifest from another cluster beside this payload's
	// CSVs must fail fast — silently applying its HCP list would scope
	// guardrails wrong with no error. Compared case-insensitively (UUID
	// spellings); empty either side skips (single CSV, pre-#406 manifests).
	if m := csvLoaded.Manifest; m != nil && m.ClusterUUID != "" && clusterID != "" &&
		!strings.EqualFold(m.ClusterUUID, clusterID) {
		return out, fmt.Errorf("manifest cluster_id %q does not match payload cluster %q (mixed payload dir?)", m.ClusterUUID, clusterID)
	}
	var maxEnd time.Time
	needContainerDigests := wantC || ((wantQuota || wantCRQ) && len(csvLoaded.Rows) > 0)
	if needContainerDigests {
		digests, ds, err := csv.DailyDigests(csvLoaded.Rows)
		if err != nil {
			return out, err
		}
		out.containerDigests = digests
		if wantC {
			out.containerMeta = ds.Meta
		} else {
			out.containerMeta = map[types.ContainerKey]csv.RowMeta{}
		}
		maxEnd = ds.MaxEnd
	} else {
		out.containerMeta = map[types.ContainerKey]csv.RowMeta{}
	}
	if wantNS || wantQuota || (wantCRQ && len(csvLoaded.NamespaceRows) > 0) {
		grouped, ds, err := csv.DailyNamespaceDigests(csvLoaded.NamespaceRows)
		if err != nil {
			return out, err
		}
		out.namespaceGrouped = toNamespaceKeys(grouped)
		if ds.MaxEnd.After(maxEnd) {
			maxEnd = ds.MaxEnd
		}
	}
	if wantNS {
		// Namespace-only runs do not build container digests, but their default
		// clock must still see the raw container rows' newest interval end.
		// Otherwise adding the container plugin changes now and every
		// time-dependent namespace result even though the OOM evidence matches.
		if !needContainerDigests {
			for _, r := range csvLoaded.Rows {
				end := r.IntervalEnd
				if end.IsZero() {
					end = r.IntervalStart
				}
				if maxEnd.IsZero() || end.After(maxEnd) {
					maxEnd = end
				}
			}
		}
		// #1234: raw container rows are the OOM evidence source. Aggregate
		// independently of container-plugin selection so namespace-only runs
		// match container-plus-namespace runs.
		namespace.MergeOOMCounts(out.namespaceGrouped,
			csv.NamespaceOOMCountsByDay(csvLoaded.Rows, nil))
	}
	if err := loadBusinessHoursDigests(&out, csvLoaded); err != nil {
		return out, err
	}
	if wantQuota || (wantCRQ && len(csvLoaded.NamespaceRows) > 0) {
		out.quotaDaily = csv.DailyNamespaceQuotaDigests(csvLoaded.NamespaceRows)
		out.quotaSnapshots = csv.LatestNamespaceQuotaSnapshots(csvLoaded.NamespaceRows)
	}
	if wantCRQ {
		out.clusterQuotaDaily = csv.DailyClusterQuotaDigests(csvLoaded.ClusterQuotaRows)
		out.clusterQuotaSnapshots = csv.LatestClusterQuotaSnapshots(csvLoaded.ClusterQuotaRows)
		for _, r := range csvLoaded.ClusterQuotaRows {
			end := r.IntervalEnd
			if end.IsZero() {
				end = r.IntervalStart
			}
			if maxEnd.IsZero() || end.After(maxEnd) {
				maxEnd = end
			}
		}
	}
	if wantNode || wantGPU {
		if maxEnd.IsZero() {
			for _, r := range csvLoaded.Rows {
				end := r.IntervalEnd
				if end.IsZero() {
					end = r.IntervalStart
				}
				if maxEnd.IsZero() || end.After(maxEnd) {
					maxEnd = end
				}
			}
		}
	}
	// GPU-only runs still need node digests: they are the physical card
	// inventory the time-slicing bound consumes (#1167 S15-01). Node
	// recommendations remain gated by the node plugin in attachFileOnlyRecs.
	if wantNode || wantGPU {
		th := node.DefaultThresholdSettings()
		out.nodeDigests = csv.DailyNodeDigests(csvLoaded.Rows, th.AllocatableFactor)
	}
	if wantGPU {
		ds := csv.DailyGPUDigests(csvLoaded.Rows)
		out.gpuGrouped = ds.Grouped
		out.gpuKinds = ds.Kinds
		out.gpuNodeMap = ds.NodeMap
		out.gpuNodeLastSeen = ds.NodeLastSeen
		out.gpuNodeCards = nodeGPUCards(out.nodeDigests)
	}
	if wantPVC {
		grouped, ds := csv.DailyPVCDigests(csvLoaded.PVCRows)
		out.pvcGrouped = grouped
		if ds.MaxEnd.After(maxEnd) {
			maxEnd = ds.MaxEnd
		}
	}
	if wantVM {
		digests, ds := csv.DailyVMDigests(csvLoaded.VMRows, csvLoaded.VMPVCRows, csvLoaded.VMGPURows)
		out.vmDigests = digests
		if ds.MaxEnd.After(maxEnd) {
			maxEnd = ds.MaxEnd
		}
	}
	if wantSnap {
		out.snapshotRows = csvLoaded.SnapshotRows

		for _, r := range csvLoaded.SnapshotRows {
			end := r.IntervalEnd
			if end.IsZero() {
				end = r.IntervalStart
			}
			if end.IsZero() {
				end = r.CreationTimestamp
			}
			if maxEnd.IsZero() || end.After(maxEnd) {
				maxEnd = end
			}
		}
	}
	var now time.Time
	if maxEnd.IsZero() {
		// No digest-backed entity: the engine clock cannot resolve from
		// interval_end. Capacity-only input uses the capacity clock
		// (flag > YAML > wall — round-9 W8; parseNow would hard-error
		// "cannot resolve engine clock" here).
		now, err = resolveCapacityNow(f.now, out.cfg)
	} else {
		now, err = parseNow(f.now, out.cfg, maxEnd)
	}
	if err != nil {
		return out, err
	}
	out.clusterID = clusterID
	out.orgID = out.cfg.OrgID
	out.now = now
	out.skipped = csvLoaded.RowsSkipped
	out.manifest = csvLoaded.Manifest
	// Advisory inputs (#722-#724): SLO + api-tax rows ride any payload;
	// identity joins happen inside the advisories, so rows naming other
	// clusters are invisible by design.
	out.sloRows = csvLoaded.SLORows
	out.apiTaxRows = csvLoaded.APITaxRows
	// Advisory context payloads (#721, option d): each extra --input loads
	// independently; only the cross-cluster facts are consumed. The
	// per-payload manifest/CSV consistency guard applies to each context
	// load exactly as it does to the primary (a mismatched context payload
	// fails fast rather than mislabeling facts).
	if _, extra := splitInputs(f.inputs); len(extra) > 0 {
		if err := loadAdvisoryContext(&out, f, extra, clusterID); err != nil {
			return out, err
		}
	}

	return out, nil
}

type fileLoad struct {
	cfg             fileConfig
	plugins         []string
	pluginsExplicit bool
	clusterID       string
	orgID           string
	now             time.Time
	skipped         int
	manifest        *csv.Manifest
	capacityRows    []csv.HCPCapacityRow
	bhEnabled       bool
	bhSchedule      bhschedule.Schedule
	// Advisory context (#721 option d): facts from the extra --input
	// payloads, joined on the primary's cluster identity. The tier is
	// latest-wins over the context topologies' entries whose
	// hostedClusterID matches the primary cluster; worker nodes sum the
	// latest spec_replicas per pool for that HC.
	hcContextLoaded bool
	hcTier          string
	hcWorkerNodes   int
	// #722/#723 headroom context: management digests and association
	// namespaces from all context payloads (headroom's C leg and window
	// proof). Zombie uses the selected management scope below instead.
	hcContextDigests  []types.KeyedDigest
	hcAssocNamespaces []string
	// Zombie association scope (#1167): selected only when exactly one
	// management scope is a candidate for the primary.
	hcZombieContextDigests   []types.KeyedDigest
	hcZombieAssocNamespaces  []string
	hcZombieAssocMapNonEmpty bool
	hcNodepoolRows           []csv.NodepoolRow
	hcSnapshotFresh          bool
	// #723 window proof: the latest complete snapshot's observation time
	// for the primary and the strict incarnation rule.
	hcSnapshotObserved   time.Time
	hcSnapshotUID        string
	hcSnapshotSeen       bool
	hcSnapshotConsistent bool
	// SLO + api-tax rows (#722 API context, #723 H leg, #724): primary
	// payload rows plus context rows, identity-joined inside the
	// advisories. Advisory inputs are plugin-independent (#721 lesson).
	sloRows            []csv.SLORow
	apiTaxRows         []csv.APITaxRow
	containerDigests   []types.KeyedDigest
	containerBHDigests []types.KeyedDigest
	// #760 sleep evidence legs: in-window and off-window p50s (exact
	// complements, 0/1 window filters — never the fractional
	// ScheduleWeight blend).
	sleepBHLegs        []types.KeyedDigest
	sleepOffLegs       []types.KeyedDigest
	sleepOffLegacyLegs []types.KeyedDigest
	// sleepContainerHours (#827): per-container-day observed-hour counts —
	// the DB write's hours input.
	sleepContainerHours []pgdigest.EvidenceHours
	// sleepCoverage (#827): per-(day, ns, wl) observed-hour counts per
	// leg, MIN over containers — the coverage input to
	// SleepCandidateWithCoverage.
	sleepCoverage         advisory.DayCoverage
	containerMeta         map[types.ContainerKey]csv.RowMeta
	namespaceGrouped      map[namespace.NamespaceKey][]types.DigestRow
	namespaceBHGrouped    map[namespace.NamespaceKey][]types.DigestRow
	nodeDigests           []node.DigestRow
	nodeBHDigests         []node.DigestRow
	gpuGrouped            map[gpu.GPUContainerKey][]gpu.GPUDigestRow
	gpuBHGrouped          map[gpu.GPUContainerKey][]gpu.GPUDigestRow
	gpuKinds              map[gpu.GPUContainerKey]string
	gpuBHKinds            map[gpu.GPUContainerKey]string
	gpuNodeMap            map[gpu.GPUContainerKey]string
	gpuBHNodeMap          map[gpu.GPUContainerKey]string
	gpuNodeLastSeen       map[string]time.Time
	gpuBHNodeLastSeen     map[string]time.Time
	gpuNodeCards          map[string]int
	pvcGrouped            map[pvc.PVCKey][]pvc.PVCDigestRow
	vmDigests             []vm.DailyVMDigest
	vmBHDigests           []vm.DailyVMDigest
	quotaSnapshots        []quota.NamespaceQuotaSnapshot
	quotaDaily            []quota.NamespaceQuotaSnapshot
	clusterQuotaSnapshots []quota.ClusterQuotaSnapshot
	clusterQuotaDaily     []quota.ClusterQuotaSnapshot
	snapshotRows          []csv.SnapshotRow
}

func toNamespaceKeys(grouped map[string][]types.DigestRow) map[namespace.NamespaceKey][]types.DigestRow {
	out := make(map[namespace.NamespaceKey][]types.DigestRow, len(grouped))
	for ns, rows := range grouped {
		out[namespace.NamespaceKey{Namespace: ns}] = rows
	}
	return out
}

// hcpNamespacesFromManifest returns known HCP namespaces from a loaded
// payload manifest, or nil when absent/pre-#406: guardrails stay off
// rather than erroring on payloads that predate topology facts.
func hcpNamespacesFromManifest(m *csv.Manifest) []string {
	if m == nil {
		return nil
	}
	return m.Topology.HostedControlPlaneNamespaces
}

func digestResultFromLoad(fl fileLoad) recommendResult {
	return recommendResult{
		Digests:             fl.containerDigests,
		BHDigests:           fl.containerBHDigests,
		NamespaceDigests:    fl.namespaceGrouped,
		BHNamespaceDigests:  fl.namespaceBHGrouped,
		NodeDigests:         fl.nodeDigests,
		BHNodeDigests:       fl.nodeBHDigests,
		GPUDigests:          fl.gpuGrouped,
		BHGPUDigests:        fl.gpuBHGrouped,
		GPUDigestKinds:      fl.gpuKinds,
		BHGPUDigestKinds:    fl.gpuBHKinds,
		PVCDigests:          fl.pvcGrouped,
		VMDigests:           fl.vmDigests,
		BHVMDigests:         fl.vmBHDigests,
		QuotaDigests:        fl.quotaDaily,
		ClusterQuotaDigests: fl.clusterQuotaDaily,
		ClusterID:           fl.clusterID,
		OrgID:               fl.orgID,
		Now:                 fl.now,
		SkippedRows:         fl.skipped,
		Manifest:            fl.manifest,
		plugins:             fl.plugins,
	}
}

// loadInvocationRateCard loads the rate card exactly once per top-level
// command invocation. A nil card means no pricing outcome; an explicitly
// supplied malformed card fails here.
func loadInvocationRateCard(f commonFlags) (*rateCardFile, error) {
	env, err := overlayEnvFromOS(f.noUserConfig)
	if err != nil {
		return nil, err
	}
	return loadRateCardFile(env, f.rateCardPath)
}

// applyQuotaSavingsForInvocation prices both quota grains with the shared
// librobne algebra. Quota-only runs reach this path too. UTC month selection
// keeps server/CLI parity independent of the host timezone.
func applyQuotaSavingsForInvocation(out *recommendResult, cardFile *rateCardFile, clusterID string, now time.Time) error {
	if cardFile == nil {
		return nil
	}
	rates, err := quotaSavingsRatesForCluster(cardFile, clusterID)
	if err != nil {
		return err
	}
	hours := types.HoursInMonth(now.UTC().Year(), now.UTC().Month())
	quota.ApplyQuotaSavings(out.QuotaRecs, rates, hours)
	quota.ApplyClusterQuotaSavings(out.ClusterQuotaRecs, rates, hours)
	return nil
}

func recommendFromDigests(
	cfg fileConfig,
	orgID, clusterID string,
	now time.Time,
	digests []types.KeyedDigest,
	meta map[types.ContainerKey]csv.RowMeta,
	skipped int,
	manifest *csv.Manifest,
	cardFile *rateCardFile,
) (recommendResult, error) {
	var out recommendResult
	ec := engineConfigFromFile(cfg, orgID, clusterID, now)
	ec.Terms = effectiveEngineTerms("container", cfg)
	// W1 guardrails (#584 Path 1): known HCP namespaces from the payload
	// manifest route container groups to the controlplane floor profile.
	// Nil manifest (single CSV) or empty facts = guardrails off, never error.
	ec.HCPNamespaces = hcpNamespacesFromManifest(manifest)
	if len(digests) > 0 {
		ec.ClusterLastReported = digests[len(digests)-1].Row.BucketDate
		for _, d := range digests {
			if d.Row.BucketDate.After(ec.ClusterLastReported) {
				ec.ClusterLastReported = d.Row.BucketDate
			}
		}
	}
	var recs []types.ContainerRec
	err := engine.RecommendWorkloads(context.Background(), digests, ec, func(batch []types.ContainerRec) error {
		recs = append(recs, batch...)
		return nil
	})
	if err != nil {
		return out, err
	}
	hours := types.HoursInMonth(now.Year(), now.Month())
	if err := applySavings(recs, cardFile, clusterID, meta, hours); err != nil {
		return out, err
	}
	out.Recs = recs
	out.Digests = digests
	out.ClusterID = clusterID
	out.OrgID = orgID
	out.Now = now
	out.SkippedRows = skipped
	out.ValidTerms = termNamesFromFile(cfg, orgID, clusterID, now)
	return out, nil
}

func computeRecommendations(f commonFlags) (recommendResult, error) {
	var out recommendResult
	fl, err := loadFiles(f)
	if err != nil {
		return out, err
	}
	cardFile, err := loadInvocationRateCard(f)
	if err != nil {
		return out, err
	}
	if pluginEnabled(fl.plugins, "container") {
		out, err = recommendFromDigests(fl.cfg, fl.orgID, fl.clusterID, fl.now, fl.containerDigests, fl.containerMeta, fl.skipped, fl.manifest, cardFile)
		if err != nil {
			return out, err
		}
	} else {
		out.ClusterID = fl.clusterID
		out.OrgID = fl.orgID
		out.Now = fl.now
		out.SkippedRows = fl.skipped
	}
	out.plugins = fl.plugins
	if pluginEnabled(fl.plugins, "hcp") {
		caps, err := computeHCPCapacity(fl, fl.now, fl.clusterID)
		if err != nil {
			return out, err
		}
		out.HCPCapacity = caps
	}
	// W8 non-prod sleep advisory (#721): independent of the HCP capacity
	// plugin — gated on the multi-payload context + the BH schedule +
	// the dual digests. Silent when any input is absent.
	if advs := computeSleepAdvisory(fl); len(advs) > 0 {
		out.HCPAdvisories = advs
	}
	// W3 unused-hosted-cluster advisory (#722): both lanes (standard +
	// pool-zero short) over the primary digests and the context facts.
	if advs := computeZombieAdvisory(fl); len(advs) > 0 {
		out.HCPAdvisories = append(out.HCPAdvisories, advs...)
		sortAdvisoryOut(out.HCPAdvisories)
	}
	// W2 headroom advisory (#723): H && C && !N over the SLO rows, the
	// context CP evidence, and the computed node recommendations.
	if advs := computeHeadroomAdvisory(fl); len(advs) > 0 {
		out.HCPAdvisories = append(out.HCPAdvisories, advs...)
		sortAdvisoryOut(out.HCPAdvisories)
	}
	// W5 api-tax advisory (#724): the hottest webhook over the primary
	// payload's api-tax rows (cluster-scoped, no HC attribution).
	if advs := computeAPITaxAdvisory(fl); len(advs) > 0 {
		out.HCPAdvisories = append(out.HCPAdvisories, advs...)
		sortAdvisoryOut(out.HCPAdvisories)
	}
	if err := attachFileOnlyRecs(&out, fl); err != nil {
		return out, err
	}
	if err := attachBusinessHoursRecs(&out, fl, cardFile); err != nil {
		return out, err
	}
	if err := applyQuotaSavingsForInvocation(&out, cardFile, fl.clusterID, out.Now); err != nil {
		return out, err
	}
	out.ValidTerms = termNamesFromFile(fl.cfg, fl.orgID, fl.clusterID, out.Now)
	return out, nil
}

func recommendNamespaces(fl fileLoad) ([]namespace.NamespaceRec, error) {
	return recommendNamespacesWithSchedule(fl, fl.namespaceGrouped, namespace.ScheduleAllHours)
}

func (fl fileLoad) namespaceEngineConfig(scheduleType string) namespace.NamespaceEngineConfig {
	ec := engineConfigFromFile(fl.cfg, fl.orgID, fl.clusterID, fl.now)
	return namespace.NamespaceEngineConfig{
		OrgID:              fl.orgID,
		ClusterUUID:        fl.clusterID,
		End:                fl.now,
		ScheduleType:       scheduleType,
		Terms:              effectiveEngineTerms("namespace", fl.cfg),
		Sizing:             ec.Sizing,
		Now:                fl.now,
		StalenessThreshold: ec.StalenessThreshold,
		OOMBaseBump:        ec.OOMBaseBump,
		OOMMaxBump:         ec.OOMMaxBump,
	}
}

func recommendNamespacesWithSchedule(fl fileLoad, grouped map[namespace.NamespaceKey][]types.DigestRow, scheduleType string) ([]namespace.NamespaceRec, error) {
	cfg := fl.namespaceEngineConfig(scheduleType)
	for _, rows := range grouped {
		for _, row := range rows {
			if cfg.ClusterLastReported.IsZero() || row.BucketDate.After(cfg.ClusterLastReported) {
				cfg.ClusterLastReported = row.BucketDate
			}
		}
	}
	return namespace.RecommendNamespaces(context.Background(), grouped, cfg)
}

func loadBusinessHoursDigests(fl *fileLoad, csvLoaded csv.LoadResult) error {
	if !businessHoursEnabled(fl.cfg) {
		return nil
	}
	s := scheduleFromYAML(fl.cfg.BusinessHours)
	if err := s.InitLocation(); err != nil {
		return err
	}
	fl.bhEnabled = true
	fl.bhSchedule = s
	weightFn := func(t time.Time) float64 {
		return bhschedule.ScheduleWeight(t, s)
	}
	// #760 sleep evidence legs: pure 0/1 window filters — exact complements
	// through the canonical weighted machinery (weight <= 0 skips the
	// sample), matching the server's hcp_sleep_evidence semantics. NOT
	// gated on the hcp plugin: the sleep advisory is independent of the
	// HCP capacity plugin (the plugin list prunes hcp when the payload
	// lacks capacity rows — the advisory must still evaluate).
	inWindow := func(t time.Time) float64 {
		if bhschedule.InBusinessHours(t, s) {
			return 1
		}
		return 0
	}
	offWindow := func(t time.Time) float64 {
		if bhschedule.InBusinessHours(t, s) {
			return 0
		}
		return 1
	}
	bhLegs, _, err := csv.DailyDigestsWeighted(csvLoaded.Rows, inWindow)
	if err != nil {
		return err
	}
	offLegs, _, err := csv.DailyDigestsWeighted(csvLoaded.Rows, offWindow)
	if err != nil {
		return err
	}
	// #835: the per-container-day hour-grain activity statistic rides the
	// off leg — the same value the server writer computes at ingestion, so
	// the CSV path, the DB write and the server evidence agree.
	csv.AttachHourP75Max(offLegs, csvLoaded.Rows, offWindow)
	fl.sleepBHLegs = bhLegs
	fl.sleepOffLegs = offLegs
	// #827: per-container-day observed hours — computed once from the raw
	// rows; the workload-grain MIN collapse feeds the advisory, the list
	// itself rides the DB write.
	fl.sleepContainerHours = csvContainerHours(csvLoaded.Rows, s)
	fl.sleepCoverage = coverageFromHoursRows(fl.sleepContainerHours)
	if pluginEnabled(fl.plugins, "container") || pluginEnabled(fl.plugins, "quota") || pluginEnabled(fl.plugins, "cluster-quota") {
		digests, _, err := csv.DailyDigestsWeighted(csvLoaded.Rows, weightFn)
		if err != nil {
			return err
		}
		fl.containerBHDigests = digests
	}
	if pluginEnabled(fl.plugins, "namespace") {
		grouped, _, err := csv.DailyNamespaceDigestsWeighted(csvLoaded.NamespaceRows, weightFn)
		if err != nil {
			return err
		}
		fl.namespaceBHGrouped = toNamespaceKeys(grouped)
		// #1234: retain container/days by BH weight, but only positive-weight
		// samples contribute OOM evidence, matching server BH ingestion. Raw
		// container rows are independent of whether the container plugin is
		// selected.
		namespace.MergeOOMCounts(fl.namespaceBHGrouped,
			csv.NamespaceOOMCountsByDay(csvLoaded.Rows, weightFn))
	}
	if pluginEnabled(fl.plugins, "node") {
		th := node.DefaultThresholdSettings()
		fl.nodeBHDigests = csv.DailyNodeDigestsWeighted(csvLoaded.Rows, th.AllocatableFactor, weightFn)
	}
	if pluginEnabled(fl.plugins, "gpu") {
		ds := csv.DailyGPUDigestsWeighted(csvLoaded.Rows, func(r csv.Row) float64 {
			return bhschedule.ScheduleWeight(r.IntervalStart, s)
		})
		fl.gpuBHGrouped = ds.Grouped
		fl.gpuBHKinds = ds.Kinds
		fl.gpuBHNodeMap = ds.NodeMap
		fl.gpuBHNodeLastSeen = ds.NodeLastSeen
	}
	if pluginEnabled(fl.plugins, "vm") {
		digests, _ := csv.DailyVMDigestsWeighted(csvLoaded.VMRows, nil, csvLoaded.VMGPURows, weightFn)
		fl.vmBHDigests = digests
	}
	return nil
}

func requirePathABusinessHoursDigests(fl fileLoad) error {
	if !fl.bhEnabled {
		return nil
	}
	if pluginEnabled(fl.plugins, "container") && len(fl.containerBHDigests) == 0 {
		return fmt.Errorf("no business_hours digest rows for org_id=%s cluster_uuid=%s", fl.orgID, fl.clusterID)
	}
	if pluginEnabled(fl.plugins, "namespace") && namespaceDaysEmpty(fl.namespaceBHGrouped) {
		return fmt.Errorf("no business_hours namespace digest rows for org_id=%s cluster_uuid=%s", fl.orgID, fl.clusterID)
	}
	if !fl.pluginsExplicit {
		return nil
	}
	if pluginEnabled(fl.plugins, "node") && len(fl.nodeBHDigests) == 0 {
		return fmt.Errorf("no business_hours node digest rows for org_id=%s cluster_uuid=%s", fl.orgID, fl.clusterID)
	}
	if pluginEnabled(fl.plugins, "gpu") && len(fl.gpuBHGrouped) == 0 {
		return fmt.Errorf("no business_hours GPU digest rows for cluster_uuid=%s", fl.clusterID)
	}
	if pluginEnabled(fl.plugins, "vm") && len(fl.vmBHDigests) == 0 {
		return fmt.Errorf("no business_hours VM digest rows for org_id=%s cluster_uuid=%s", fl.orgID, fl.clusterID)
	}
	return nil
}

func namespaceDaysEmpty(m map[namespace.NamespaceKey][]types.DigestRow) bool {
	for _, days := range m {
		if len(days) > 0 {
			return false
		}
	}
	return true
}

func attachBusinessHoursRecs(out *recommendResult, fl fileLoad, cardFile *rateCardFile) error {
	if !fl.bhEnabled {
		return nil
	}
	out.businessHours = true
	out.BHDigests = fl.containerBHDigests
	out.BHNamespaceDigests = fl.namespaceBHGrouped
	if pluginEnabled(fl.plugins, "container") {
		bhOut, err := recommendFromDigests(fl.cfg, fl.orgID, fl.clusterID, fl.now, fl.containerBHDigests, fl.containerMeta, 0, fl.manifest, cardFile)
		if err != nil {
			return err
		}
		out.BHRecs = bhOut.Recs
	}
	if pluginEnabled(fl.plugins, "namespace") {
		recs, err := recommendNamespacesWithSchedule(fl, fl.namespaceBHGrouped, namespace.ScheduleBusinessHours)
		if err != nil {
			return err
		}
		out.BHNamespaceRecs = recs
	}
	out.BHNodeDigests = fl.nodeBHDigests
	out.BHGPUDigests = fl.gpuBHGrouped
	out.BHGPUDigestKinds = fl.gpuBHKinds
	out.BHVMDigests = fl.vmBHDigests
	if pluginEnabled(fl.plugins, "node") {
		out.BHNodeRecs = recommendNodesFrom(fl, fl.nodeBHDigests)
	}
	if pluginEnabled(fl.plugins, "gpu") {
		recs, ts := recommendGPUsFrom(fl, fl.gpuBHGrouped, fl.gpuBHNodeMap, fl.gpuBHNodeLastSeen, fl.gpuBHKinds)
		out.BHGPURecs = recs
		out.BHGPUTimeslicing = ts
	}
	if pluginEnabled(fl.plugins, "vm") {
		recs, err := recommendVMsFrom(fl, fl.vmBHDigests)
		if err != nil {
			return err
		}
		out.BHVMRecs = recs
	}
	return nil
}

func attachFileOnlyRecs(out *recommendResult, fl fileLoad) error {
	if pluginEnabled(fl.plugins, "namespace") {
		nsRecs, err := recommendNamespaces(fl)
		if err != nil {
			return err
		}
		out.NamespaceRecs = nsRecs
	}
	if pluginEnabled(fl.plugins, "node") {
		out.NodeRecs = recommendNodes(fl)
	}
	if pluginEnabled(fl.plugins, "gpu") {
		gpuRecs, ts := recommendGPUs(fl)
		out.GPURecs = gpuRecs
		out.GPUTimeslicing = ts
		out.GPUNodeLastSeen = fl.gpuNodeLastSeen
	}
	if pluginEnabled(fl.plugins, "pvc") {
		recs, err := recommendPVCs(fl)
		if err != nil {
			return err
		}
		out.PVCRecs = recs
	}
	if pluginEnabled(fl.plugins, "vm") {
		recs, err := recommendVMs(fl)
		if err != nil {
			return err
		}
		out.VMRecs = recs
	}
	// Container recommendations feed both quota grains. Resolve their
	// per-namespace aggregates once per invocation, including the quota-only
	// no-savings path, and reuse the same map for every roster.
	var containerAggs map[string]quota.ContainerQuotaAggregate
	containerAggsResolved := false
	resolveContainerAggs := func() (map[string]quota.ContainerQuotaAggregate, error) {
		if containerAggsResolved {
			return containerAggs, nil
		}
		containerRecs := out.Recs
		if len(containerRecs) == 0 && len(fl.containerDigests) > 0 {
			computed, err := recommendContainerRecsNoSavings(fl)
			if err != nil {
				return nil, err
			}
			containerRecs = computed
		}
		containerAggs = containerQuotaAggregates(containerRecs)
		containerAggsResolved = true
		return containerAggs, nil
	}
	if pluginEnabled(fl.plugins, "quota") {
		aggs, err := resolveContainerAggs()
		if err != nil {
			return err
		}
		out.QuotaRecs = recommendQuotas(fl, aggs)
	}
	if pluginEnabled(fl.plugins, "cluster-quota") {
		aggs, err := resolveContainerAggs()
		if err != nil {
			return err
		}
		out.ClusterQuotaRecs = recommendClusterQuotas(fl, aggs)
	}
	if pluginEnabled(fl.plugins, "snapshot") {
		inv := csv.LatestSnapshotInventory(fl.snapshotRows)
		recs := snapshot.ClassifySnapshotInventory(inv, fl.orgID, fl.clusterID, snapshot.DefaultSnapshotSettings(), fl.now)
		if recs == nil {
			recs = []snapshot.SnapshotRec{}
		}
		sort.Slice(recs, func(i, j int) bool {
			if recs[i].Namespace != recs[j].Namespace {
				return recs[i].Namespace < recs[j].Namespace
			}
			return recs[i].SnapshotName < recs[j].SnapshotName
		})
		out.SnapshotRecs = recs
	}
	return nil
}

func recommendNodes(fl fileLoad) []node.Rec {
	return recommendNodesFrom(fl, fl.nodeDigests)
}

func recommendNodesFrom(fl fileLoad, digests []node.DigestRow) []node.Rec {
	th := node.DefaultThresholdSettings()
	topo, _ := resolveManifestTopology(fl.manifest)
	recs := node.RecommendNodes(digests, node.RecConfigFromThresholds(th), th, effectiveEngineTerms("node", fl.cfg), topo)
	sort.Slice(recs, func(i, j int) bool {
		if recs[i].Node != recs[j].Node {
			return recs[i].Node < recs[j].Node
		}
		if recs[i].Term != recs[j].Term {
			return recs[i].Term < recs[j].Term
		}
		return recs[i].Engine < recs[j].Engine
	})
	return recs
}

func recommendGPUs(fl fileLoad) ([]gpuRecRow, []gpu.TimeslicingRec) {
	return recommendGPUsFrom(fl, fl.gpuGrouped, fl.gpuNodeMap, fl.gpuNodeLastSeen, fl.gpuKinds)
}

func recommendGPUsFrom(fl fileLoad, grouped map[gpu.GPUContainerKey][]gpu.GPUDigestRow, nodeMap map[gpu.GPUContainerKey]string, nodeLastSeen map[string]time.Time, kinds map[gpu.GPUContainerKey]string) ([]gpuRecRow, []gpu.TimeslicingRec) {
	settings := gpu.DefaultGPUThresholdSettings()
	byKey := make(map[gpu.GPUContainerKey][]*gpu.GPURec, len(grouped))
	var rows []gpuRecRow
	for key, days := range grouped {
		if len(days) == 0 {
			continue
		}
		latest := days[len(days)-1].IntervalStart
		for _, d := range days {
			if d.IntervalStart.After(latest) {
				latest = d.IntervalStart
			}
		}
		for _, tc := range effectiveEngineTerms("gpu", fl.cfg) {
			window := gpu.FilterGPUByWindow(days, latest, tc.WindowDays)
			if len(window) < tc.MinDataDays {
				continue
			}
			rec := gpu.RecommendGPUWithSettings(window, settings)
			if rec == nil {
				continue
			}
			rec.Term = tc.Name
			byKey[key] = append(byKey[key], rec)
			rows = append(rows, gpuRecRow{
				Namespace:     key.Namespace,
				Workload:      key.Workload,
				WorkloadType:  kinds[key],
				ContainerName: key.ContainerName,
				NodeName:      nodeMap[key],
				Rec:           *rec,
			})
		}
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].Namespace != rows[j].Namespace {
			return rows[i].Namespace < rows[j].Namespace
		}
		if rows[i].Workload != rows[j].Workload {
			return rows[i].Workload < rows[j].Workload
		}
		if rows[i].ContainerName != rows[j].ContainerName {
			return rows[i].ContainerName < rows[j].ContainerName
		}
		return rows[i].Rec.Term < rows[j].Rec.Term
	})
	groups := gpu.GroupGPURecsByNodeAndModel(byKey, nodeMap, nodeLastSeen, fl.gpuNodeCards, fl.clusterID)
	tsPtrs := make([]*gpu.TimeslicingRec, 0, len(groups))
	for _, g := range groups {
		if rec := gpu.ComputeNodeTimeslicingRecWithSettings(g, nil, fl.now, settings); rec != nil {
			tsPtrs = append(tsPtrs, rec)
		}
	}
	// The node bound is applied once, across models and terms (#1163), the same
	// post-pass the server runs, so the two paths cannot differ.
	gpu.BoundNodeTimeslicingRecs(tsPtrs, fl.gpuNodeCards)
	ts := make([]gpu.TimeslicingRec, 0, len(tsPtrs))
	for _, rec := range tsPtrs {
		ts = append(ts, *rec)
	}
	sort.Slice(ts, func(i, j int) bool {
		if ts[i].NodeName != ts[j].NodeName {
			return ts[i].NodeName < ts[j].NodeName
		}
		if ts[i].GPUModel != ts[j].GPUModel {
			return ts[i].GPUModel < ts[j].GPUModel
		}
		return ts[i].Term < ts[j].Term
	})
	return rows, ts
}

func recommendPVCs(fl fileLoad) ([]pvc.PVCRec, error) {
	ec := engineConfigFromFile(fl.cfg, fl.orgID, fl.clusterID, fl.now)
	recs, err := pvc.RecommendPVCs(context.Background(), fl.pvcGrouped, pvc.EngineConfig{
		OrgID:           fl.orgID,
		ClusterUUID:     fl.clusterID,
		Terms:           effectiveEngineTerms("pvc", fl.cfg),
		Settings:        pvc.DefaultThresholdSettings(),
		NotifThresholds: types.NotificationThresholdsFromSizing(ec.Sizing),
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(recs, func(i, j int) bool {
		if recs[i].Namespace != recs[j].Namespace {
			return recs[i].Namespace < recs[j].Namespace
		}
		if recs[i].PVC != recs[j].PVC {
			return recs[i].PVC < recs[j].PVC
		}
		return recs[i].Term < recs[j].Term
	})
	return recs, nil
}

func recommendVMs(fl fileLoad) ([]vm.VMRecommendation, error) {
	return recommendVMsFrom(fl, fl.vmDigests)
}

func recommendVMsFrom(fl fileLoad, digests []vm.DailyVMDigest) ([]vm.VMRecommendation, error) {
	if len(digests) == 0 {
		return nil, nil
	}
	cfg := vm.DefaultVMRecConfig()
	terms := vm.VMTermWindowsFromConfig(effectiveEngineTerms("vm", fl.cfg))
	clusterUUID := parseClusterUUID(fl.clusterID)
	all := make([]vm.Digest, len(digests))
	for i, d := range digests {
		d.OrgID = fl.orgID
		d.ClusterUUID = clusterUUID
		all[i] = d
	}
	clusterCtx := vm.NewClusterContext(vm.BuildClusterLatestDigests(all))
	grouped := make(map[vmIdentity][]vm.Digest)
	for _, d := range all {
		k := vmIdentity{Namespace: d.Namespace, VMName: d.VMName}
		grouped[k] = append(grouped[k], d)
	}
	engines := []string{"cost", "performance"}
	var recs []vm.VMRecommendation
	for _, days := range grouped {
		for _, term := range terms {
			for _, eng := range engines {
				// CLI replay anchors VM windows on the resolved engine clock
				// (--now > YAML now > newest row), not the wall clock: the
				// files are often historical (#1013).
				rec, err := vm.RecommendVM(days, cfg, term, eng, nil, nil, clusterCtx, nil, fl.now)
				if err != nil {
					return nil, err
				}
				if rec == nil {
					continue
				}
				recs = append(recs, *rec)
			}
		}
	}
	sort.Slice(recs, func(i, j int) bool {
		if recs[i].Namespace != recs[j].Namespace {
			return recs[i].Namespace < recs[j].Namespace
		}
		if recs[i].VMName != recs[j].VMName {
			return recs[i].VMName < recs[j].VMName
		}
		if recs[i].Term != recs[j].Term {
			return recs[i].Term < recs[j].Term
		}
		return recs[i].Engine < recs[j].Engine
	})
	return recs, nil
}

func recommendQuotas(
	fl fileLoad,
	containerAggs map[string]quota.ContainerQuotaAggregate,
) []quota.QuotaRec {
	out := quota.RecommendQuotas(
		fl.quotaSnapshots,
		containerAggs,
		fl.orgID,
		fl.clusterID,
		quota.DefaultQuotaRecConfig(),
	)
	sort.Slice(out, func(i, j int) bool {
		if out[i].Namespace != out[j].Namespace {
			return out[i].Namespace < out[j].Namespace
		}
		return out[i].QuotaName < out[j].QuotaName
	})
	return out
}

func recommendContainerRecsNoSavings(fl fileLoad) ([]types.ContainerRec, error) {
	ec := engineConfigFromFile(fl.cfg, fl.orgID, fl.clusterID, fl.now)
	ec.HCPNamespaces = hcpNamespacesFromManifest(fl.manifest)
	if len(fl.containerDigests) > 0 {
		ec.ClusterLastReported = fl.containerDigests[len(fl.containerDigests)-1].Row.BucketDate
		for _, d := range fl.containerDigests {
			if d.Row.BucketDate.After(ec.ClusterLastReported) {
				ec.ClusterLastReported = d.Row.BucketDate
			}
		}
	}
	ec.Terms = effectiveEngineTerms("container", fl.cfg)
	var recs []types.ContainerRec
	err := engine.RecommendWorkloads(context.Background(), fl.containerDigests, ec, func(batch []types.ContainerRec) error {
		recs = append(recs, batch...)
		return nil
	})
	return recs, err
}

func recommendClusterQuotas(
	fl fileLoad,
	containerAggs map[string]quota.ContainerQuotaAggregate,
) []quota.ClusterQuotaRec {
	cfg := quota.DefaultQuotaRecConfig()
	snapshotIndex := quota.IndexNamespaceQuotaSnapshots(fl.quotaSnapshots)
	nsAggs := make(map[string]quota.NamespaceQuotaClusterAggregate, len(fl.clusterQuotaSnapshots))
	for _, snap := range fl.clusterQuotaSnapshots {
		if !snap.HasHardLimits() {
			continue
		}
		nsAggs[snap.ClusterQuotaName] = quota.AggregateNamespaceQuotaForRosterIndexed(
			fl.orgID,
			fl.clusterID,
			quota.ParseNamespaceRoster(snap.Namespaces),
			fl.quotaSnapshots,
			snapshotIndex,
			containerAggs,
			cfg,
		)
	}
	out := quota.RecommendClusterQuotas(
		fl.clusterQuotaSnapshots,
		nsAggs,
		fl.orgID,
		fl.clusterID,
		cfg,
	)
	sort.Slice(out, func(i, j int) bool {
		return out[i].ClusterQuotaName < out[j].ClusterQuotaName
	})
	return out
}

func containerQuotaAggregates(recs []types.ContainerRec) map[string]quota.ContainerQuotaAggregate {
	aggs := make(map[string]quota.ContainerQuotaAggregate)
	for _, r := range recs {
		if r.Term != quota.QuotaContainerTerm || r.Engine != quota.QuotaContainerEngine {
			continue
		}
		a := aggs[r.Namespace]
		a.Initialized = true
		a.Known = a.Known.
			With(quota.UsedInputCPURequest).
			With(quota.UsedInputCPULimit).
			With(quota.UsedInputMemoryRequest).
			With(quota.UsedInputMemoryLimit)
		a.CPURequestSumMC += r.RecCPURequestMC
		a.CPULimitSumMC += r.RecCPULimitMC
		a.MemoryRequestSumBytes += r.RecMemRequestKiB * 1024
		a.MemoryLimitSumBytes += r.RecMemLimitKiB * 1024
		aggs[r.Namespace] = a
	}
	return aggs
}

type vmIdentity struct {
	Namespace string
	VMName    string
}

func termNamesFromFile(cfg fileConfig, orgID, clusterID string, now time.Time) []string {
	ec := engineConfigFromFile(cfg, orgID, clusterID, now)
	names := make([]string, len(ec.Terms))
	for i, tc := range ec.Terms {
		names[i] = tc.Name
	}
	return names
}

func parseClusterUUID(s string) uuid.UUID {
	id, err := uuid.Parse(s)
	if err != nil {
		return uuid.Nil
	}
	return id
}

func applySavings(
	recs []types.ContainerRec,
	file *rateCardFile,
	clusterID string,
	meta map[types.ContainerKey]csv.RowMeta,
	hoursPerMonth int64,
) error {
	if file == nil {
		container.ApplySavingsEstimates(recs, nil, hoursPerMonth)
		return nil
	}
	groups := map[types.ContainerKey][]int{}
	for i := range recs {
		k := types.ContainerKey{
			Namespace:     recs[i].Namespace,
			Workload:      recs[i].Workload,
			WorkloadType:  recs[i].WorkloadType,
			ContainerName: recs[i].ContainerName,
		}
		groups[k] = append(groups[k], i)
	}
	for k, idxs := range groups {
		card, err := rateCardForRow(file, clusterID, meta[k], hoursPerMonth)
		if err != nil {
			return err
		}
		subset := make([]types.ContainerRec, len(idxs))
		for j, idx := range idxs {
			subset[j] = recs[idx]
		}
		container.ApplySavingsEstimates(subset, card, hoursPerMonth)
		for j, idx := range idxs {
			recs[idx] = subset[j]
		}
	}
	return nil
}

func newValidateCmd() *cobra.Command {
	var f commonFlags
	cmd := &cobra.Command{
		Use:   "validate",
		Args:  cobra.NoArgs,
		Short: "Validate ROS CSV input without computing recommendations",
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runValidate(f)
		},
	}
	bindCommonFlags(cmd, &f, false, false)
	return cmd
}

func runValidate(f commonFlags) error {
	if isPostgresURL(splitPrimary(f.inputs)) {
		return fmt.Errorf("validate reads files only (directory, .csv, or .tar.gz), not a PostgreSQL URL")
	}
	env, err := overlayEnvFromOS(f.noUserConfig)
	if err != nil {
		return err
	}
	cfg, err := loadFileConfig(env, f.configPath)
	if err != nil {
		return err
	}
	if err := validatePlugins(cfg, f.plugins); err != nil {
		return err
	}
	plugins := resolvedPlugins(cfg, f.plugins)
	explicit := pluginsExplicit(cfg, f.plugins)
	loaded, err := csv.Load(splitPrimary(f.inputs))
	if err != nil {
		return err
	}
	printLoadWarnings(loaded)
	reportUnparseableRows(loaded.RowsSkipped)
	plugins, err = applyFilePlugins(plugins, explicit, loaded)
	if err != nil {
		return err
	}
	if len(plugins) == 0 {
		return fmt.Errorf("no ROS input for any shipped plugin")
	}
	wantC := pluginEnabled(plugins, "container")
	wantNS := pluginEnabled(plugins, "namespace")
	wantNode := pluginEnabled(plugins, "node")
	wantGPU := pluginEnabled(plugins, "gpu")
	wantPVC := pluginEnabled(plugins, "pvc")
	wantVM := pluginEnabled(plugins, "vm")
	wantQuota := pluginEnabled(plugins, "quota")
	wantCRQ := pluginEnabled(plugins, "cluster-quota")
	wantSnap := pluginEnabled(plugins, "snapshot")
	wantHCP := pluginEnabled(plugins, "hcp")
	clusterID, err := resolveClusterIDFromLoad(cfg, loaded)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(os.Stdout, "files: %d\n", len(loaded.Files)); err != nil {
		return err
	}
	for _, name := range loaded.Files {
		if _, err := fmt.Fprintf(os.Stdout, "  %s\n", name); err != nil {
			return err
		}
	}
	if _, err := fmt.Fprintf(os.Stdout, "rows: %d\n", len(loaded.Rows)); err != nil {
		return err
	}
	if wantNS || wantQuota {
		if _, err := fmt.Fprintf(os.Stdout, "namespace_rows: %d\n", len(loaded.NamespaceRows)); err != nil {
			return err
		}
	}
	if wantPVC {
		if _, err := fmt.Fprintf(os.Stdout, "pvc_rows: %d\n", len(loaded.PVCRows)); err != nil {
			return err
		}
	}
	if wantVM {
		if _, err := fmt.Fprintf(os.Stdout, "vm_rows: %d\n", len(loaded.VMRows)); err != nil {
			return err
		}
	}
	if wantCRQ {
		if _, err := fmt.Fprintf(os.Stdout, "cluster_quota_rows: %d\n", len(loaded.ClusterQuotaRows)); err != nil {
			return err
		}
	}
	if wantSnap {
		if _, err := fmt.Fprintf(os.Stdout, "snapshot_rows: %d\n", len(loaded.SnapshotRows)); err != nil {
			return err
		}
	}
	if wantHCP {
		if _, err := fmt.Fprintf(os.Stdout, "hcp_capacity_rows: %d\n", len(loaded.HCPCapacityRows)); err != nil {
			return err
		}
		// Skipped rows with reasons (observed_at when field 0 parses,
		// else the 1-based row index). Skew is evaluated at compute with
		// the capacity clock, not here (#700 Task 6).
		for _, skip := range loaded.HCPCapacitySkips {
			id := fmt.Sprintf("#%d", skip.Index)
			if skip.ObservedAt != "" {
				if _, perr := time.Parse(time.RFC3339, skip.ObservedAt); perr == nil {
					id = skip.ObservedAt
				}
			}
			if _, err := fmt.Fprintf(os.Stdout, "  skipped row %s: %s\n", id, skip.Reason); err != nil {
				return err
			}
		}
	}
	if _, err := fmt.Fprintf(os.Stdout, "cluster_id: %s\n", clusterID); err != nil {
		return err
	}
	if wantC {
		_, ds, err := csv.DailyDigests(loaded.Rows)
		if err != nil {
			return err
		}
		if !ds.MaxEnd.IsZero() {
			if _, err := fmt.Fprintf(os.Stdout, "max_interval_end: %s\n", ds.MaxEnd.UTC().Format("2006-01-02T15:04:05Z")); err != nil {
				return err
			}
		}
	} else if wantNS || wantQuota {
		_, ds, err := csv.DailyNamespaceDigests(loaded.NamespaceRows)
		if err != nil {
			return err
		}
		if !ds.MaxEnd.IsZero() {
			if _, err := fmt.Fprintf(os.Stdout, "max_interval_end: %s\n", ds.MaxEnd.UTC().Format("2006-01-02T15:04:05Z")); err != nil {
				return err
			}
		}
	} else if wantNode || wantGPU {
		var maxEnd time.Time
		for _, r := range loaded.Rows {
			end := r.IntervalEnd
			if end.IsZero() {
				end = r.IntervalStart
			}
			if maxEnd.IsZero() || end.After(maxEnd) {
				maxEnd = end
			}
		}
		if !maxEnd.IsZero() {
			if _, err := fmt.Fprintf(os.Stdout, "max_interval_end: %s\n", maxEnd.UTC().Format("2006-01-02T15:04:05Z")); err != nil {
				return err
			}
		}
	} else if wantPVC {
		_, ds := csv.DailyPVCDigests(loaded.PVCRows)
		if !ds.MaxEnd.IsZero() {
			if _, err := fmt.Fprintf(os.Stdout, "max_interval_end: %s\n", ds.MaxEnd.UTC().Format("2006-01-02T15:04:05Z")); err != nil {
				return err
			}
		}
	} else if wantVM {
		_, ds := csv.DailyVMDigests(loaded.VMRows, loaded.VMPVCRows, loaded.VMGPURows)
		if !ds.MaxEnd.IsZero() {
			if _, err := fmt.Fprintf(os.Stdout, "max_interval_end: %s\n", ds.MaxEnd.UTC().Format("2006-01-02T15:04:05Z")); err != nil {
				return err
			}
		}
	} else if wantCRQ {
		var maxEnd time.Time
		for _, r := range loaded.ClusterQuotaRows {
			end := r.IntervalEnd
			if end.IsZero() {
				end = r.IntervalStart
			}
			if maxEnd.IsZero() || end.After(maxEnd) {
				maxEnd = end
			}
		}
		if !maxEnd.IsZero() {
			if _, err := fmt.Fprintf(os.Stdout, "max_interval_end: %s\n", maxEnd.UTC().Format("2006-01-02T15:04:05Z")); err != nil {
				return err
			}
		}
	} else if wantSnap {
		var maxEnd time.Time
		for _, r := range loaded.SnapshotRows {
			end := r.IntervalEnd
			if end.IsZero() {
				end = r.IntervalStart
			}
			if end.IsZero() {
				end = r.CreationTimestamp
			}
			if maxEnd.IsZero() || end.After(maxEnd) {
				maxEnd = end
			}
		}
		if !maxEnd.IsZero() {
			if _, err := fmt.Fprintf(os.Stdout, "max_interval_end: %s\n", maxEnd.UTC().Format("2006-01-02T15:04:05Z")); err != nil {
				return err
			}
		}
	}
	if len(loaded.CostOnlySkipped) > 0 {
		if _, err := fmt.Fprintf(os.Stdout, "skipped_cost_only: %v\n", loaded.CostOnlySkipped); err != nil {
			return err
		}
	}
	fmt.Fprintln(os.Stdout, "ok")
	return nil
}

func reportUnparseableRows(n int) {
	if n <= 0 {
		return
	}
	_, _ = fmt.Fprintf(os.Stderr, "skipped %d unparseable rows\n", n)
}

// csvContainerHours computes the #827 per-container-day observed hours from
// raw CSV rows: distinct UTC hour buckets per leg, keyed by the full
// container identity (namespace, workload, workload TYPE, container, day)
// — the same key the server's evidence table uses, so two workloads
// sharing a name across types never merge their samples. The
// workload-grain MIN collapse (coverageFromHoursRows) and the DB write both
// consume this list.
func csvContainerHours(rows []csv.Row, sched bhschedule.Schedule) []pgdigest.EvidenceHours {
	type key struct {
		day    string
		ns, wl string
		wt, cn string
	}
	bhSeen := map[key]map[int]struct{}{}
	offSeen := map[key]map[int]struct{}{}
	for _, r := range rows {
		k := key{day: r.IntervalStart.UTC().Format("2006-01-02"), ns: r.Namespace, wl: r.WorkloadName, wt: r.WorkloadType, cn: r.ContainerName}
		if bhschedule.InBusinessHours(r.IntervalStart, sched) {
			if bhSeen[k] == nil {
				bhSeen[k] = map[int]struct{}{}
			}
			bhSeen[k][r.IntervalStart.UTC().Hour()] = struct{}{}
		} else {
			if offSeen[k] == nil {
				offSeen[k] = map[int]struct{}{}
			}
			offSeen[k][r.IntervalStart.UTC().Hour()] = struct{}{}
		}
	}
	// The union of both legs' container keys: a container absent from one
	// leg's window was unobserved for it — 0 hours for that leg, never
	// skipped (a fully-observed sibling must not mask it in the MIN).
	out := make([]pgdigest.EvidenceHours, 0, len(bhSeen)+len(offSeen))
	seen := map[key]struct{}{}
	emit := func(k key) {
		if _, ok := seen[k]; ok {
			return
		}
		seen[k] = struct{}{}
		// Distinct UTC hour buckets per container-leg: ≤24 by construction.
		out = append(out, pgdigest.EvidenceHours{
			Namespace: k.ns, Workload: k.wl, WorkloadType: k.wt, ContainerName: k.cn,
			Day:      parseDayUTC(k.day),
			BHHours:  int16(len(bhSeen[k])),  //nolint:gosec // G115: hour buckets, ≤24
			OffHours: int16(len(offSeen[k])), //nolint:gosec // G115: hour buckets, ≤24
			// #831/#847: the CSV path is inherently attested — the split
			// and the evaluation share the current schedule.
			Attested: true,
		})
	}
	for k := range bhSeen {
		emit(k)
	}
	for k := range offSeen {
		emit(k)
	}
	return out
}

// parseDayUTC parses the canonical YYYY-MM-DD day key back to UTC midnight
// (the bucket_date convention of the evidence table).
func parseDayUTC(day string) time.Time {
	t, _ := time.ParseInLocation("2006-01-02", day, time.UTC)
	return t
}

// coverageFromHoursRows converts the DB mode's per-container-day hour rows
// into the day-keyed workload-grain coverage map (MIN over containers). The
// rows already carry 0 for a container's absent leg (the read side's
// convention), so the MIN is a plain first-set-then-min — 0 is a real
// value, never "unset".
func coverageFromHoursRows(rows []pgdigest.EvidenceHours) advisory.DayCoverage {
	out := advisory.DayCoverage{}
	for _, r := range rows {
		day := r.Day.UTC().Format("2006-01-02")
		if out[day] == nil {
			out[day] = map[advisory.DayKey]advisory.LegCoverage{}
		}
		dk := advisory.DayKey{NS: r.Namespace, WL: r.Workload}
		if _, ok := out[day][dk]; !ok {
			out[day][dk] = advisory.LegCoverage{BHHours: r.BHHours, OffHours: r.OffHours, Attested: r.Attested}
			continue
		}
		c := out[day][dk]
		c.BHHours = min(c.BHHours, r.BHHours)
		c.OffHours = min(c.OffHours, r.OffHours)
		// #831/#847: the workload-day attestation AND-collapse — the same
		// shape as the server's NOT bool_or(IS DISTINCT FROM) over the
		// workload-day's container rows; a stale sibling cannot be masked
		// by a re-ingested one.
		c.Attested = c.Attested && r.Attested
		out[day][dk] = c
	}
	return out
}
