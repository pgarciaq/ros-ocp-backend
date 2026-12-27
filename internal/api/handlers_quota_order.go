package api

const (
	quotaDefaultOrderBy  = "namespace"
	quotaDefaultOrderHow = "asc"
)

// Sort keys stay nullable. NULL means the row has no value for this sort
// dimension; both directions put it last, and the cursor records that state
// explicitly instead of turning it into a known zero (#1233 D8).
const (
	quotaRiskOrderExpr = `CASE risk_level WHEN 'high' THEN 3 WHEN 'medium' THEN 2 WHEN 'low' THEN 1 WHEN 'unknown' THEN NULL ELSE 0 END`

	quotaNamespaceUtilizationOrderExpr = `GREATEST(
		cpu_request_utilization_bp,
		cpu_limit_utilization_bp,
		memory_request_utilization_bp,
		memory_limit_utilization_bp,
		utilization_storage_request_bp,
		utilization_pods_bp
	)`

	quotaClusterUtilizationOrderExpr = `GREATEST(
		utilization_cpu_request_percent,
		utilization_memory_request_percent,
		utilization_storage_request_percent,
		utilization_pods_percent
	)`
)

var quotaAllowedOrderBy = map[string]string{
	"namespace":                 "namespace",
	"quota_name":                "quota_name",
	"utilization":               quotaNamespaceUtilizationOrderExpr,
	"estimated_monthly_savings": quotaNamespaceSavingsSortKeySQL(),
	"risk_level":                quotaRiskOrderExpr,
}

var clusterQuotaAllowedOrderBy = map[string]string{
	"cluster_quota_name":        "cluster_quota_name",
	"utilization":               quotaClusterUtilizationOrderExpr,
	"estimated_monthly_savings": quotaClusterSavingsSortKeySQL(),
	"risk_level":                quotaRiskOrderExpr,
}

const clusterQuotaDefaultOrderBy = "cluster_quota_name"
