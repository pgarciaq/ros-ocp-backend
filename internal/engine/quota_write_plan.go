package engine

import (
	"fmt"
	"sort"

	"github.com/redhatinsights/ros-ocp-backend/internal/engine/quota"
	"github.com/redhatinsights/ros-ocp-backend/librobne/pgrec"
)

func namespaceCurrentKeys(
	orgID, clusterUUID string, states []quota.NamespaceQuotaCurrentState,
) map[pgrec.NamespaceQuotaRecommendationKey]struct{} {
	out := make(map[pgrec.NamespaceQuotaRecommendationKey]struct{}, len(states))
	for _, state := range states {
		out[pgrec.NamespaceQuotaRecommendationKey{
			OrgID: orgID, ClusterUUID: clusterUUID,
			Namespace: state.Snapshot.Namespace, QuotaName: state.Snapshot.QuotaName,
		}] = struct{}{}
	}
	return out
}

func clusterCurrentKeys(
	orgID, clusterUUID string, states []quota.ClusterQuotaCurrentState,
) map[pgrec.ClusterQuotaRecommendationKey]struct{} {
	out := make(map[pgrec.ClusterQuotaRecommendationKey]struct{}, len(states))
	for _, state := range states {
		out[pgrec.ClusterQuotaRecommendationKey{
			OrgID: orgID, ClusterUUID: clusterUUID,
			ClusterQuotaName: state.Snapshot.ClusterQuotaName,
		}] = struct{}{}
	}
	return out
}

func namespaceInsertableKeys(
	recs []quota.QuotaRec,
	existing, carried map[pgrec.NamespaceQuotaRecommendationKey]struct{},
) map[pgrec.NamespaceQuotaRecommendationKey]struct{} {
	out := make(map[pgrec.NamespaceQuotaRecommendationKey]struct{}, len(recs))
	for _, rec := range recs {
		key := pgrec.NamespaceQuotaRecommendationKey{
			OrgID: rec.OrgID, ClusterUUID: rec.ClusterUUID,
			Namespace: rec.Namespace, QuotaName: rec.QuotaName,
		}
		_, inCurrent := existing[key]
		_, inEarlier := carried[key]
		if !inCurrent && !inEarlier {
			out[key] = struct{}{}
		}
	}
	return out
}

func clusterInsertableKeys(
	recs []quota.ClusterQuotaRec,
	existing, carried map[pgrec.ClusterQuotaRecommendationKey]struct{},
) map[pgrec.ClusterQuotaRecommendationKey]struct{} {
	out := make(map[pgrec.ClusterQuotaRecommendationKey]struct{}, len(recs))
	for _, rec := range recs {
		key := pgrec.ClusterQuotaRecommendationKey{
			OrgID: rec.OrgID, ClusterUUID: rec.ClusterUUID,
			ClusterQuotaName: rec.ClusterQuotaName,
		}
		_, inCurrent := existing[key]
		_, inEarlier := carried[key]
		if !inCurrent && !inEarlier {
			out[key] = struct{}{}
		}
	}
	return out
}

func carriedNamespaceKeysSurvive(
	carried, current map[pgrec.NamespaceQuotaRecommendationKey]struct{},
) error {
	for key := range carried {
		if _, ok := current[key]; !ok {
			return fmt.Errorf("%w: namespace %s/%s existed in an earlier snapshot",
				pgrec.ErrQuotaCurrentConflict, key.Namespace, key.QuotaName)
		}
	}
	return nil
}

func carriedClusterKeysSurvive(
	carried, current map[pgrec.ClusterQuotaRecommendationKey]struct{},
) error {
	for key := range carried {
		if _, ok := current[key]; !ok {
			return fmt.Errorf("%w: cluster quota %s existed in an earlier snapshot",
				pgrec.ErrQuotaCurrentConflict, key.ClusterQuotaName)
		}
	}
	return nil
}

func sortNamespaceWriteSet(genuine, repairs []quota.QuotaRec) ([]quota.QuotaRec, error) {
	out := make([]quota.QuotaRec, 0, len(genuine)+len(repairs))
	out = append(out, genuine...)
	out = append(out, repairs...)
	sort.Slice(out, func(i, j int) bool {
		if out[i].Namespace != out[j].Namespace {
			return out[i].Namespace < out[j].Namespace
		}
		return out[i].QuotaName < out[j].QuotaName
	})
	for i := 1; i < len(out); i++ {
		if out[i-1].OrgID == out[i].OrgID && out[i-1].ClusterUUID == out[i].ClusterUUID &&
			out[i-1].Namespace == out[i].Namespace && out[i-1].QuotaName == out[i].QuotaName {
			return nil, fmt.Errorf("duplicate namespace recommendation key %s/%s/%s/%s",
				out[i].OrgID, out[i].ClusterUUID, out[i].Namespace, out[i].QuotaName)
		}
	}
	return out, nil
}

func sortClusterWriteSet(genuine, repairs []quota.ClusterQuotaRec) ([]quota.ClusterQuotaRec, error) {
	out := make([]quota.ClusterQuotaRec, 0, len(genuine)+len(repairs))
	out = append(out, genuine...)
	out = append(out, repairs...)
	sort.Slice(out, func(i, j int) bool { return out[i].ClusterQuotaName < out[j].ClusterQuotaName })
	for i := 1; i < len(out); i++ {
		if out[i-1].OrgID == out[i].OrgID && out[i-1].ClusterUUID == out[i].ClusterUUID &&
			out[i-1].ClusterQuotaName == out[i].ClusterQuotaName {
			return nil, fmt.Errorf("duplicate cluster recommendation key %s/%s/%s",
				out[i].OrgID, out[i].ClusterUUID, out[i].ClusterQuotaName)
		}
	}
	return out, nil
}
