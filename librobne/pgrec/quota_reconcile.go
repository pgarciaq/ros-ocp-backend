package pgrec

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/redhatinsights/ros-ocp-backend/librobne/quota"
)

// NamespaceQuotaRecommendationKey is the existing upsert identity for a
// namespace quota recommendation. The same shape identifies a latest digest
// row in the reconciliation population.
type NamespaceQuotaRecommendationKey struct {
	OrgID       string
	ClusterUUID string
	Namespace   string
	QuotaName   string
}

// ClusterQuotaRecommendationKey is the existing upsert identity for a cluster
// quota recommendation.
type ClusterQuotaRecommendationKey struct {
	OrgID            string
	ClusterUUID      string
	ClusterQuotaName string
}

// ReconciledQuotaUsedInput is the complete deterministic reconciliation
// population. Digest keys describe the authoritative latest-digest population;
// recommendation keys describe the current recommendation-set population after
// the idempotent write (existing keys plus keys derived from the digest). The
// recommendation slices contain only rows derived from authoritative digests.
type ReconciledQuotaUsedInput struct {
	NamespaceRecommendations    []quota.QuotaRec
	ClusterRecommendations      []quota.ClusterQuotaRec
	NamespaceDigestKeys         []NamespaceQuotaRecommendationKey
	NamespaceRecommendationKeys []NamespaceQuotaRecommendationKey
	ClusterDigestKeys           []ClusterQuotaRecommendationKey
	ClusterRecommendationKeys   []ClusterQuotaRecommendationKey
}

// ReconciledQuotaUsedResult exposes dry-run, change, and idempotence state.
// Rows counts the authoritative recommendations presented for reconciliation;
// ChangedRows counts actual INSERT/UPDATE effects. A dry run always reports
// Changed=false because it writes nothing.
type ReconciledQuotaUsedResult struct {
	ResultSHA256 string
	DryRun       bool
	Changed      bool

	NamespaceRows        int
	ClusterRows          int
	NamespaceChangedRows int
	ClusterChangedRows   int

	NamespaceChangedUnknown int `json:"-"`
	ClusterChangedUnknown   int `json:"-"`

	NamespaceDigestKeys         []NamespaceQuotaRecommendationKey
	NamespaceRecommendationKeys []NamespaceQuotaRecommendationKey
	ClusterDigestKeys           []ClusterQuotaRecommendationKey
	ClusterRecommendationKeys   []ClusterQuotaRecommendationKey
}

type canonicalReconciledQuotaUsedV1 struct {
	Version                     string                            `json:"version"`
	NamespaceDigestKeys         []NamespaceQuotaRecommendationKey `json:"namespace_digest_keys"`
	NamespaceRecommendationKeys []NamespaceQuotaRecommendationKey `json:"namespace_recommendation_keys"`
	NamespaceRecommendations    []quota.QuotaRec                  `json:"namespace_recommendations"`
	ClusterDigestKeys           []ClusterQuotaRecommendationKey   `json:"cluster_digest_keys"`
	ClusterRecommendationKeys   []ClusterQuotaRecommendationKey   `json:"cluster_recommendation_keys"`
	ClusterRecommendations      []quota.ClusterQuotaRec           `json:"cluster_recommendations"`
}

const reconciledQuotaUsedHashVersion = "v1"

func namespaceKeyLess(a, b NamespaceQuotaRecommendationKey) bool {
	if a.OrgID != b.OrgID {
		return a.OrgID < b.OrgID
	}
	if a.ClusterUUID != b.ClusterUUID {
		return a.ClusterUUID < b.ClusterUUID
	}
	if a.Namespace != b.Namespace {
		return a.Namespace < b.Namespace
	}
	return a.QuotaName < b.QuotaName
}

func clusterKeyLess(a, b ClusterQuotaRecommendationKey) bool {
	if a.OrgID != b.OrgID {
		return a.OrgID < b.OrgID
	}
	if a.ClusterUUID != b.ClusterUUID {
		return a.ClusterUUID < b.ClusterUUID
	}
	return a.ClusterQuotaName < b.ClusterQuotaName
}

func sortedNamespaceKeys(keys []NamespaceQuotaRecommendationKey) []NamespaceQuotaRecommendationKey {
	out := append([]NamespaceQuotaRecommendationKey(nil), keys...)
	sort.Slice(out, func(i, j int) bool { return namespaceKeyLess(out[i], out[j]) })
	return dedupeSortedNamespaceKeys(out)
}

func dedupeSortedNamespaceKeys(keys []NamespaceQuotaRecommendationKey) []NamespaceQuotaRecommendationKey {
	if len(keys) < 2 {
		return keys
	}
	out := keys[:1]
	for _, key := range keys[1:] {
		if key == out[len(out)-1] {
			continue
		}
		out = append(out, key)
	}
	return out
}

func sortedClusterKeys(keys []ClusterQuotaRecommendationKey) []ClusterQuotaRecommendationKey {
	out := append([]ClusterQuotaRecommendationKey(nil), keys...)
	sort.Slice(out, func(i, j int) bool { return clusterKeyLess(out[i], out[j]) })
	return dedupeSortedClusterKeys(out)
}

func dedupeSortedClusterKeys(keys []ClusterQuotaRecommendationKey) []ClusterQuotaRecommendationKey {
	if len(keys) < 2 {
		return keys
	}
	out := keys[:1]
	for _, key := range keys[1:] {
		if key == out[len(out)-1] {
			continue
		}
		out = append(out, key)
	}
	return out
}

func sortedNamespaceRecommendations(recs []quota.QuotaRec) ([]quota.QuotaRec, error) {
	out := append([]quota.QuotaRec(nil), recs...)
	sort.Slice(out, func(i, j int) bool {
		return namespaceKeyLess(namespaceKeyForRec(out[i]), namespaceKeyForRec(out[j]))
	})
	for i := 1; i < len(out); i++ {
		if namespaceKeyForRec(out[i-1]) == namespaceKeyForRec(out[i]) {
			key := namespaceKeyForRec(out[i])
			return nil, fmt.Errorf("duplicate namespace recommendation key %s/%s/%s/%s",
				key.OrgID, key.ClusterUUID, key.Namespace, key.QuotaName)
		}
	}
	for i := range out {
		out[i].Snapshot.LastObservedAt = out[i].Snapshot.LastObservedAt.UTC().Round(0)
		// Hash the effective persisted savings state, not the raw transient
		// flag. Priced zero and unpriced zero differ (0 versus NULL), while
		// nonzero legacy rows are priced by compatibility regardless of flag.
		out[i].SavingsPriced = out[i].PricedSavingsCents() != nil
	}
	return out, nil
}

func sortedClusterRecommendations(recs []quota.ClusterQuotaRec) ([]quota.ClusterQuotaRec, error) {
	out := append([]quota.ClusterQuotaRec(nil), recs...)
	sort.Slice(out, func(i, j int) bool {
		return clusterKeyLess(clusterKeyForRec(out[i]), clusterKeyForRec(out[j]))
	})
	for i := 1; i < len(out); i++ {
		if clusterKeyForRec(out[i-1]) == clusterKeyForRec(out[i]) {
			key := clusterKeyForRec(out[i])
			return nil, fmt.Errorf("duplicate cluster recommendation key %s/%s/%s",
				key.OrgID, key.ClusterUUID, key.ClusterQuotaName)
		}
	}
	for i := range out {
		out[i].Snapshot.LastObservedAt = out[i].Snapshot.LastObservedAt.UTC().Round(0)
		// Keep namespace and cluster canonicalization identical: the hash
		// covers the effective SQL value, including priced zero versus NULL.
		out[i].SavingsPriced = out[i].PricedSavingsCents() != nil
	}
	return out, nil
}

func namespaceKeyForRec(rec quota.QuotaRec) NamespaceQuotaRecommendationKey {
	return NamespaceQuotaRecommendationKey{
		OrgID:       rec.OrgID,
		ClusterUUID: rec.ClusterUUID,
		Namespace:   rec.Namespace,
		QuotaName:   rec.QuotaName,
	}
}

func clusterKeyForRec(rec quota.ClusterQuotaRec) ClusterQuotaRecommendationKey {
	return ClusterQuotaRecommendationKey{
		OrgID:            rec.OrgID,
		ClusterUUID:      rec.ClusterUUID,
		ClusterQuotaName: rec.ClusterQuotaName,
	}
}

// BuildReconciledQuotaUsedResult canonicalizes the four sets and the full
// formula results, then hashes them. The input slices are never mutated.
//
// Canonicalization (v1): key arrays are sorted and deduplicated by their
// existing upsert identities; recommendation rows are sorted by the same
// identities and duplicates are rejected. The remaining recommendation fields
// are JSON-encoded in struct field order with timestamps normalized to UTC and
// monotonic readings removed. The hash input is domain-separated and starts
// with the version byte. This covers every persisted reconciliation field plus
// transient formula provenance used by savings/public-type reconstruction.
func BuildReconciledQuotaUsedResult(in ReconciledQuotaUsedInput, dryRun bool) (ReconciledQuotaUsedResult, error) {
	nsRecs, err := sortedNamespaceRecommendations(in.NamespaceRecommendations)
	if err != nil {
		return ReconciledQuotaUsedResult{}, err
	}
	clRecs, err := sortedClusterRecommendations(in.ClusterRecommendations)
	if err != nil {
		return ReconciledQuotaUsedResult{}, err
	}

	result := ReconciledQuotaUsedResult{
		DryRun:                      dryRun,
		NamespaceRows:               len(nsRecs),
		ClusterRows:                 len(clRecs),
		NamespaceDigestKeys:         sortedNamespaceKeys(in.NamespaceDigestKeys),
		NamespaceRecommendationKeys: sortedNamespaceKeys(in.NamespaceRecommendationKeys),
		ClusterDigestKeys:           sortedClusterKeys(in.ClusterDigestKeys),
		ClusterRecommendationKeys:   sortedClusterKeys(in.ClusterRecommendationKeys),
	}

	canonical := canonicalReconciledQuotaUsedV1{
		Version:                     reconciledQuotaUsedHashVersion,
		NamespaceDigestKeys:         result.NamespaceDigestKeys,
		NamespaceRecommendationKeys: result.NamespaceRecommendationKeys,
		NamespaceRecommendations:    nsRecs,
		ClusterDigestKeys:           result.ClusterDigestKeys,
		ClusterRecommendationKeys:   result.ClusterRecommendationKeys,
		ClusterRecommendations:      clRecs,
	}
	payload, err := json.Marshal(canonical)
	if err != nil {
		return ReconciledQuotaUsedResult{}, fmt.Errorf("marshal reconciled quota-used result: %w", err)
	}
	hashInput := make([]byte, 0, len(reconciledQuotaUsedHashVersion)+1+len(payload))
	hashInput = append(hashInput, reconciledQuotaUsedHashVersion...)
	hashInput = append(hashInput, '\n')
	hashInput = append(hashInput, payload...)
	digest := sha256.Sum256(hashInput)
	result.ResultSHA256 = reconciledQuotaUsedHashVersion + ":" + hex.EncodeToString(digest[:])
	return result, nil
}

// ReconciledQuotaUsedExistingKeys is the current-state key snapshot taken in
// the same REPEATABLE READ transaction as the reconciliation writes. Keys in
// these sets must be conditionally updated; keys absent from them may only be
// inserted. This split prevents PostgreSQL 16 upsert resurrection after a
// concurrent delete.
type ReconciledQuotaUsedExistingKeys struct {
	Namespace map[NamespaceQuotaRecommendationKey]struct{}
	Cluster   map[ClusterQuotaRecommendationKey]struct{}
}

// WriteReconciledQuotaUsed writes the supplied authoritative and synthetic
// repair recommendations namespace-before-cluster through the caller's
// transaction. A dry run builds the deterministic result without touching the
// database. Snapshot-existing rows use a conditional semantic UPDATE; an
// identical row is verified with SELECT FOR UPDATE and counts as a successful
// no-op. Snapshot-absent rows use a plain INSERT so concurrent inserts fail.
func WriteReconciledQuotaUsed(
	ctx context.Context,
	tx pgx.Tx,
	in ReconciledQuotaUsedInput,
	existing ReconciledQuotaUsedExistingKeys,
	dryRun bool,
) (ReconciledQuotaUsedResult, error) {
	result, err := BuildReconciledQuotaUsedResult(in, dryRun)
	if err != nil {
		return ReconciledQuotaUsedResult{}, err
	}
	if dryRun {
		return result, nil
	}
	if tx == nil {
		return ReconciledQuotaUsedResult{}, fmt.Errorf("write reconciled quota-used: nil transaction")
	}
	if len(in.NamespaceRecommendations) == 0 && len(in.ClusterRecommendations) == 0 {
		return result, nil
	}

	nsRecs, err := sortedNamespaceRecommendations(in.NamespaceRecommendations)
	if err != nil {
		return ReconciledQuotaUsedResult{}, err
	}
	clRecs, err := sortedClusterRecommendations(in.ClusterRecommendations)
	if err != nil {
		return ReconciledQuotaUsedResult{}, err
	}

	nsChanged, nsUnknown, err := execNamespaceReconcileBatches(ctx, tx, nsRecs, existing.Namespace)
	if err != nil {
		return ReconciledQuotaUsedResult{}, err
	}
	clChanged, clUnknown, err := execClusterReconcileBatches(ctx, tx, clRecs, existing.Cluster)
	if err != nil {
		return ReconciledQuotaUsedResult{}, err
	}
	result.NamespaceChangedRows = nsChanged
	result.ClusterChangedRows = clChanged
	result.NamespaceChangedUnknown = nsUnknown
	result.ClusterChangedUnknown = clUnknown
	result.Changed = nsChanged > 0 || clChanged > 0
	return result, nil
}

// reconciliationSemanticSets returns the data assignments shared with the
// normal writer plus the corresponding null-safe comparisons. updated_at is
// intentionally excluded: reconciliation must not rewrite an unchanged row.
func reconciliationSemanticSets(assignments []string) (sets []string, distinct []string, identical []string) {
	sets = make([]string, 0, len(assignments))
	distinct = make([]string, 0, len(assignments))
	identical = make([]string, 0, len(assignments))
	for _, assignment := range assignments {
		column, value, ok := strings.Cut(assignment, " = ")
		if !ok || column == "updated_at" {
			continue
		}
		sets = append(sets, assignment)
		distinct = append(distinct, column+" IS DISTINCT FROM "+value)
		identical = append(identical, column+" IS NOT DISTINCT FROM "+value)
	}
	return sets, distinct, identical
}

var (
	namespaceReconcileSets, namespaceReconcileDistinct, namespaceReconcileIdentical = reconciliationSemanticSets(quotaRecommendationUpdateAssignments)
	clusterReconcileSets, clusterReconcileDistinct, clusterReconcileIdentical       = reconciliationSemanticSets(clusterQuotaRecommendationUpdateAssignments)

	namespaceReconcileUpdateSQL = `UPDATE quota_recommendation_sets SET ` +
		strings.Join(namespaceReconcileSets, ", ") + `, updated_at = NOW() ` +
		`WHERE org_id = @org_id AND cluster_uuid = CAST(@cluster_uuid AS uuid) ` +
		`AND namespace = @namespace AND quota_name = @quota_name AND (` +
		strings.Join(namespaceReconcileDistinct, " OR ") + `)`
	clusterReconcileUpdateSQL = `UPDATE cluster_quota_recommendation_sets SET ` +
		strings.Join(clusterReconcileSets, ", ") + `, updated_at = NOW() ` +
		`WHERE org_id = @org_id AND cluster_uuid = CAST(@cluster_uuid AS uuid) ` +
		`AND cluster_quota_name = @cluster_quota_name AND (` +
		strings.Join(clusterReconcileDistinct, " OR ") + `)`

	namespaceReconcileVerifySQL = `SELECT 1 FROM quota_recommendation_sets ` +
		`WHERE org_id = @org_id AND cluster_uuid = CAST(@cluster_uuid AS uuid) ` +
		`AND namespace = @namespace AND quota_name = @quota_name AND ` +
		strings.Join(namespaceReconcileIdentical, " AND ") + ` FOR UPDATE`
	clusterReconcileVerifySQL = `SELECT 1 FROM cluster_quota_recommendation_sets ` +
		`WHERE org_id = @org_id AND cluster_uuid = CAST(@cluster_uuid AS uuid) ` +
		`AND cluster_quota_name = @cluster_quota_name AND ` +
		strings.Join(clusterReconcileIdentical, " AND ") + ` FOR UPDATE`
)

type reconcileBatchRow struct {
	insert bool
	index  int
}

func wrapReconcileWriteError(grain, identity string, err error) error {
	switch {
	case isUniqueViolation(err):
		return fmt.Errorf("%w: %s %s was concurrently inserted", ErrQuotaCurrentConflict, grain, identity)
	case isSerializationFailure(err):
		return fmt.Errorf("%w: write %s %s: %v", ErrQuotaCurrentConflict, grain, identity, err)
	default:
		return fmt.Errorf("write reconciled %s %s: %w", grain, identity, err)
	}
}

func execNamespaceReconcileBatches(
	ctx context.Context,
	tx pgx.Tx,
	recs []quota.QuotaRec,
	existing map[NamespaceQuotaRecommendationKey]struct{},
) (int, int, error) {
	changed, unknown := 0, 0
	for start := 0; start < len(recs); start += maxPgxBatchQueue {
		end := min(start+maxPgxBatchQueue, len(recs))
		batch := &pgx.Batch{}
		rows := make([]reconcileBatchRow, 0, end-start)
		for i, rec := range recs[start:end] {
			key := namespaceKeyForRec(rec)
			upsert := quotaRecommendationUpsert(rec)
			if _, ok := existing[key]; ok {
				batch.Queue(namespaceReconcileUpdateSQL, upsert.args)
				rows = append(rows, reconcileBatchRow{index: start + i})
				continue
			}
			batch.Queue(quotaRecommendationInsertSQL, upsert.args)
			rows = append(rows, reconcileBatchRow{insert: true, index: start + i})
		}

		br := tx.SendBatch(ctx, batch)
		var verify []reconcileBatchRow
		for _, row := range rows {
			tag, err := br.Exec()
			rec := recs[row.index]
			identity := rec.Namespace + "/" + rec.QuotaName
			if err != nil {
				_ = br.Close()
				return 0, 0, wrapReconcileWriteError("namespace quota", identity, err)
			}
			switch {
			case row.insert && tag.RowsAffected() != 1:
				_ = br.Close()
				return 0, 0, fmt.Errorf("%w: namespace quota %s insert affected %d rows",
					ErrQuotaCurrentConflict, identity, tag.RowsAffected())
			case row.insert, tag.RowsAffected() == 1:
				changed++
				if rec.RecommendationType == quota.QuotaRecTypeUnknown {
					unknown++
				}
			case tag.RowsAffected() == 0:
				verify = append(verify, row)
			default:
				_ = br.Close()
				return 0, 0, fmt.Errorf("namespace quota %s conditional update affected %d rows", identity, tag.RowsAffected())
			}
		}
		if err := br.Close(); err != nil {
			return 0, 0, fmt.Errorf("write reconciled namespace quota rows %d..%d: %w", start, end, err)
		}

		for _, row := range verify {
			rec := recs[row.index]
			// A conditional update can report zero either because the row is
			// unchanged or because it disappeared after the snapshot. Lock and
			// compare every semantic column before accepting the former.
			upsert := quotaRecommendationUpsert(rec)
			var one int
			if err := tx.QueryRow(ctx, namespaceReconcileVerifySQL, upsert.args).Scan(&one); err != nil {
				return 0, 0, fmt.Errorf("%w: namespace quota %s/%s vanished or changed after snapshot: %v",
					ErrQuotaCurrentConflict, rec.Namespace, rec.QuotaName, err)
			}
		}
	}
	return changed, unknown, nil
}

func execClusterReconcileBatches(
	ctx context.Context,
	tx pgx.Tx,
	recs []quota.ClusterQuotaRec,
	existing map[ClusterQuotaRecommendationKey]struct{},
) (int, int, error) {
	changed, unknown := 0, 0
	for start := 0; start < len(recs); start += maxPgxBatchQueue {
		end := min(start+maxPgxBatchQueue, len(recs))
		batch := &pgx.Batch{}
		rows := make([]reconcileBatchRow, 0, end-start)
		for i, rec := range recs[start:end] {
			key := clusterKeyForRec(rec)
			upsert := clusterQuotaRecommendationUpsert(rec)
			if _, ok := existing[key]; ok {
				batch.Queue(clusterReconcileUpdateSQL, upsert.args)
				rows = append(rows, reconcileBatchRow{index: start + i})
				continue
			}
			batch.Queue(clusterQuotaRecommendationInsertSQL, upsert.args)
			rows = append(rows, reconcileBatchRow{insert: true, index: start + i})
		}

		br := tx.SendBatch(ctx, batch)
		var verify []reconcileBatchRow
		for _, row := range rows {
			tag, err := br.Exec()
			rec := recs[row.index]
			identity := rec.ClusterQuotaName
			if err != nil {
				_ = br.Close()
				return 0, 0, wrapReconcileWriteError("cluster quota", identity, err)
			}
			switch {
			case row.insert && tag.RowsAffected() != 1:
				_ = br.Close()
				return 0, 0, fmt.Errorf("%w: cluster quota %s insert affected %d rows",
					ErrQuotaCurrentConflict, identity, tag.RowsAffected())
			case row.insert, tag.RowsAffected() == 1:
				changed++
				if rec.RecommendationType == quota.QuotaRecTypeUnknown {
					unknown++
				}
			case tag.RowsAffected() == 0:
				verify = append(verify, row)
			default:
				_ = br.Close()
				return 0, 0, fmt.Errorf("cluster quota %s conditional update affected %d rows", identity, tag.RowsAffected())
			}
		}
		if err := br.Close(); err != nil {
			return 0, 0, fmt.Errorf("write reconciled cluster quota rows %d..%d: %w", start, end, err)
		}

		for _, row := range verify {
			rec := recs[row.index]
			upsert := clusterQuotaRecommendationUpsert(rec)
			var one int
			if err := tx.QueryRow(ctx, clusterReconcileVerifySQL, upsert.args).Scan(&one); err != nil {
				return 0, 0, fmt.Errorf("%w: cluster quota %s vanished or changed after snapshot: %v",
					ErrQuotaCurrentConflict, rec.ClusterQuotaName, err)
			}
		}
	}
	return changed, unknown, nil
}

// QueryReconciledQuotaUsedRecommendationKeys reads the current recommendation
// set identities for one tenant/cluster. It does not touch history or digests.
func QueryReconciledQuotaUsedRecommendationKeys(
	ctx context.Context,
	q quotaQueryer,
	orgID, clusterUUID string,
) ([]NamespaceQuotaRecommendationKey, []ClusterQuotaRecommendationKey, error) {
	nsRows, err := q.Query(ctx, `
		SELECT org_id, cluster_uuid::text, namespace, quota_name
		FROM quota_recommendation_sets
		WHERE org_id = $1 AND cluster_uuid = $2::uuid`, orgID, clusterUUID)
	if err != nil {
		return nil, nil, fmt.Errorf("query namespace recommendation keys: %w", err)
	}
	var nsKeys []NamespaceQuotaRecommendationKey
	for nsRows.Next() {
		var key NamespaceQuotaRecommendationKey
		if err := nsRows.Scan(&key.OrgID, &key.ClusterUUID, &key.Namespace, &key.QuotaName); err != nil {
			nsRows.Close()
			return nil, nil, fmt.Errorf("scan namespace recommendation key: %w", err)
		}
		nsKeys = append(nsKeys, key)
	}
	if err := nsRows.Err(); err != nil {
		nsRows.Close()
		return nil, nil, err
	}
	nsRows.Close()

	clRows, err := q.Query(ctx, `
		SELECT org_id, cluster_uuid::text, cluster_quota_name
		FROM cluster_quota_recommendation_sets
		WHERE org_id = $1 AND cluster_uuid = $2::uuid`, orgID, clusterUUID)
	if err != nil {
		return nil, nil, fmt.Errorf("query cluster recommendation keys: %w", err)
	}
	var clKeys []ClusterQuotaRecommendationKey
	for clRows.Next() {
		var key ClusterQuotaRecommendationKey
		if err := clRows.Scan(&key.OrgID, &key.ClusterUUID, &key.ClusterQuotaName); err != nil {
			clRows.Close()
			return nil, nil, fmt.Errorf("scan cluster recommendation key: %w", err)
		}
		clKeys = append(clKeys, key)
	}
	if err := clRows.Err(); err != nil {
		clRows.Close()
		return nil, nil, err
	}
	clRows.Close()
	return sortedNamespaceKeys(nsKeys), sortedClusterKeys(clKeys), nil
}

// UnionNamespaceRecommendationKeys returns the set union of current keys and
// keys about to be written. It is exported so the root reconciler can attest
// the post-write population without a second read.
func UnionNamespaceRecommendationKeys(
	current, derived []NamespaceQuotaRecommendationKey,
) []NamespaceQuotaRecommendationKey {
	return sortedNamespaceKeys(append(append([]NamespaceQuotaRecommendationKey(nil), current...), derived...))
}

// UnionClusterRecommendationKeys is the cluster analogue of
// UnionNamespaceRecommendationKeys.
func UnionClusterRecommendationKeys(
	current, derived []ClusterQuotaRecommendationKey,
) []ClusterQuotaRecommendationKey {
	return sortedClusterKeys(append(append([]ClusterQuotaRecommendationKey(nil), current...), derived...))
}

// NamespaceKeysForRecommendations exposes the existing upsert identity of
// formula outputs without importing root engine packages.
func NamespaceKeysForRecommendations(recs []quota.QuotaRec) []NamespaceQuotaRecommendationKey {
	keys := make([]NamespaceQuotaRecommendationKey, 0, len(recs))
	for _, rec := range recs {
		keys = append(keys, namespaceKeyForRec(rec))
	}
	return sortedNamespaceKeys(keys)
}

// ClusterKeysForRecommendations exposes the existing upsert identity of
// cluster formula outputs.
func ClusterKeysForRecommendations(recs []quota.ClusterQuotaRec) []ClusterQuotaRecommendationKey {
	keys := make([]ClusterQuotaRecommendationKey, 0, len(recs))
	for _, rec := range recs {
		keys = append(keys, clusterKeyForRec(rec))
	}
	return sortedClusterKeys(keys)
}
