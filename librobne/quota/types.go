package quota

import (
	"time"

	"github.com/redhatinsights/ros-ocp-backend/librobne/types"
)

const (
	QuotaRecTypeTighten  = "tighten"
	QuotaRecTypeRaise    = "raise"
	QuotaRecTypeOptimal  = "optimal"
	QuotaRecTypeNone     = "none"
	QuotaRecTypeUnknown  = "unknown"
	QuotaRiskHigh        = "high"
	QuotaRiskMedium      = "medium"
	QuotaRiskLow         = "low"
	QuotaRiskNone        = "none"
	QuotaRiskUnknown     = "unknown"
	QuotaContainerTerm   = "medium"
	QuotaContainerEngine = "cost"

	QuotaReasonUsedUnknown            = "used_unknown"
	QuotaReasonObjectCountUsedUnknown = "object_count_used_unknown"
)

func DefaultQuotaRecConfig() QuotaRecConfig {
	return QuotaRecConfig{
		HeadroomBasisPoints:   11000,
		HighRiskThresholdBP:   9000,
		MediumRiskThresholdBP: 7000,
	}
}

// QuotaRecConfig holds quota recommendation thresholds (basis points).
// Currency is deposited by the product; an empty value is left empty
// (librobne does not invent a default currency).
type QuotaRecConfig struct {
	HeadroomBasisPoints   int
	HighRiskThresholdBP   int
	MediumRiskThresholdBP int
	Currency              string
}

// NamespaceQuotaSnapshot is the latest hard/used quota per namespace from digests.
type NamespaceQuotaSnapshot struct {
	Namespace               string
	QuotaName               string
	CPURequestHardMC        int64
	CPULimitHardMC          int64
	MemoryRequestHardBytes  int64
	MemoryLimitHardBytes    int64
	CPURequestUsedMC        UsedValue
	CPULimitUsedMC          UsedValue
	MemoryRequestUsedBytes  UsedValue
	MemoryLimitUsedBytes    UsedValue
	StorageRequestHardBytes int64
	StorageRequestUsedBytes UsedValue
	PodsHard                int64
	PodsUsed                UsedValue
	ObjectCountHard         int64
	ObjectCountUsed         UsedValue
	UsedSemantics           UsedSemantics
	UsedInput               UsedInputMask
	LastObservedAt          time.Time
}

// ContainerQuotaAggregate sums container recommendations per namespace.
// Initialized is false for the zero value and for an absent namespace map
// entry. Known is per-resource: a resource's scalar sum is exact only when
// Initialized && ResourceKnown(bit).
type ContainerQuotaAggregate struct {
	Initialized           bool
	Known                 UsedInputMask
	CPURequestSumMC       int64
	CPULimitSumMC         int64
	MemoryRequestSumBytes int64
	MemoryLimitSumBytes   int64
}

// ResourceKnown reports whether this aggregate's resource sum is complete.
func (a ContainerQuotaAggregate) ResourceKnown(bit UsedInputMask) bool {
	return a.Initialized && a.Known.Has(bit)
}

// QuotaRec is the output of the quota recommendation engine.
type QuotaRec struct {
	OrgID                 string
	ClusterUUID           string
	Namespace             string
	QuotaName             string
	Snapshot              NamespaceQuotaSnapshot
	Recommended           QuotaResourceBundle
	HeadroomBP            int
	Utilization           QuotaUtilizationBP
	CapacityFreed         QuotaCapacityFreed
	EstimatedSavingsCents int64
	// SavingsPriced is transient pricing provenance. It distinguishes an
	// eligible zero savings value from an unpriced/ineligible row; it is not a
	// database column. ApplyQuotaSavings sets it for every row it prices.
	SavingsPriced      bool
	Currency           string
	RecommendationType string
	RiskLevel          string
	NotificationCodes  []int16
	// RecommendedKnown records which recommended values are exact. It is
	// transient formula provenance, not a new database column.
	RecommendedKnown UsedInputMask
	// CapacityComplete reports whether every participating public capacity /
	// savings operand is known. Object count does not clear it.
	CapacityComplete bool
	// PublicRecommendationType is the pre-verdict classification of the public
	// operands alone. It is independent of the final verdict, which object-count
	// presence can force to unknown. It is transient formula provenance, not a
	// database column; ApplyQuotaSavings still requires CapacityComplete.
	PublicRecommendationType string
	Expl                     types.QuotaExplanationFactors
}

// QuotaResourceBundle holds quota hard, used, or recommended values.
type QuotaResourceBundle struct {
	CPURequestMillicores int64
	CPULimitMillicores   int64
	MemoryRequestBytes   int64
	MemoryLimitBytes     int64
	StorageRequestBytes  int64
	Pods                 int64
}

// QuotaUtilizationBP holds utilization ratios in basis points (used or recommended vs hard).
type QuotaUtilizationBP struct {
	CPURequestBP     *int
	CPULimitBP       *int
	MemoryRequestBP  *int
	MemoryLimitBP    *int
	StorageRequestBP *int
	PodsBP           *int
	ObjectCountBP    *int
}

// QuotaCapacityFreed holds capacity that could be reclaimed by tightening quota.
type QuotaCapacityFreed struct {
	CPUMillicores int64
	MemoryBytes   int64
	StorageBytes  int64
	PodsFreed     int64
}

// ClusterQuotaSnapshot is the latest hard/used per ClusterResourceQuota from digests.
type ClusterQuotaSnapshot struct {
	ClusterQuotaName        string
	Namespaces              string
	CPURequestHardMC        int64
	CPULimitHardMC          int64
	MemoryRequestHardBytes  int64
	MemoryLimitHardBytes    int64
	CPURequestUsedMC        UsedValue
	CPULimitUsedMC          UsedValue
	MemoryRequestUsedBytes  UsedValue
	MemoryLimitUsedBytes    UsedValue
	StorageRequestHardBytes int64
	StorageRequestUsedBytes UsedValue
	PodsHard                int64
	PodsUsed                UsedValue
	ObjectCountHard         int64
	ObjectCountUsed         UsedValue
	UsedSemantics           UsedSemantics
	UsedInput               UsedInputMask
	LastObservedAt          time.Time
}

// NamespaceQuotaClusterAggregate sums namespace quota recommendations for
// selected namespaces. The zero value is uninitialized/unknown; it is never a
// known zero. A resource's scalar sum is exact only when
// Initialized && ResourceKnown(bit).
type NamespaceQuotaClusterAggregate struct {
	Initialized                   bool
	Known                         UsedInputMask
	CPURequestRecommendedMC       int64
	CPULimitRecommendedMC         int64
	MemoryRequestRecommendedBytes int64
	MemoryLimitRecommendedBytes   int64
}

var namespaceAggregateBits = []UsedInputMask{
	UsedInputCPURequest,
	UsedInputCPULimit,
	UsedInputMemoryRequest,
	UsedInputMemoryLimit,
}

// ResourceKnown reports whether this aggregate's resource sum is complete.
func (a NamespaceQuotaClusterAggregate) ResourceKnown(bit UsedInputMask) bool {
	return a.Initialized && a.Known.Has(bit)
}

// Recommended returns the exact recommended value for bit, or unknown when
// the aggregate or that resource is incomplete.
func (a NamespaceQuotaClusterAggregate) Recommended(bit UsedInputMask) UsedValue {
	if !a.ResourceKnown(bit) {
		return UnknownUsed()
	}
	switch bit {
	case UsedInputCPURequest:
		return KnownUsed(a.CPURequestRecommendedMC)
	case UsedInputCPULimit:
		return KnownUsed(a.CPULimitRecommendedMC)
	case UsedInputMemoryRequest:
		return KnownUsed(a.MemoryRequestRecommendedBytes)
	case UsedInputMemoryLimit:
		return KnownUsed(a.MemoryLimitRecommendedBytes)
	default:
		return UnknownUsed()
	}
}

// Add merges another namespace member aggregate. The first initialized member
// is copied; after that an unknown member clears only its own resource and
// zeroes that resource's partial scalar sum. The operation is order-
// independent, and an uninitialized member is ignored.
func (a *NamespaceQuotaClusterAggregate) Add(member NamespaceQuotaClusterAggregate) {
	if !member.Initialized {
		return
	}
	if !a.Initialized {
		*a = member
		return
	}
	for _, bit := range namespaceAggregateBits {
		switch {
		case !a.Known.Has(bit):
			a.clearRecommended(bit)
		case !member.Known.Has(bit):
			a.clearRecommended(bit)
		default:
			a.addRecommended(bit, member)
		}
	}
}

// AddRecommendation adds a namespace recommendation using its transient
// RecommendedKnown provenance. Unknown recommended values are not summed.
func (a *NamespaceQuotaClusterAggregate) AddRecommendation(rec QuotaRec) {
	member := NamespaceQuotaClusterAggregate{
		Initialized: true,
		Known:       rec.RecommendedKnown,
	}
	if rec.RecommendedKnown.Has(UsedInputCPURequest) {
		member.CPURequestRecommendedMC = rec.Recommended.CPURequestMillicores
	}
	if rec.RecommendedKnown.Has(UsedInputCPULimit) {
		member.CPULimitRecommendedMC = rec.Recommended.CPULimitMillicores
	}
	if rec.RecommendedKnown.Has(UsedInputMemoryRequest) {
		member.MemoryRequestRecommendedBytes = rec.Recommended.MemoryRequestBytes
	}
	if rec.RecommendedKnown.Has(UsedInputMemoryLimit) {
		member.MemoryLimitRecommendedBytes = rec.Recommended.MemoryLimitBytes
	}
	a.Add(member)
}

// AddMissing records an explicitly selected namespace with no authoritative
// digest row. It initializes the aggregate and clears all four recommended
// resources, so a missing member can never silently disappear.
func (a *NamespaceQuotaClusterAggregate) AddMissing() {
	if !a.Initialized {
		*a = NamespaceQuotaClusterAggregate{Initialized: true}
		return
	}
	for _, bit := range namespaceAggregateBits {
		a.clearRecommended(bit)
	}
}

func (a *NamespaceQuotaClusterAggregate) clearRecommended(bit UsedInputMask) {
	a.Known &^= bit
	switch bit {
	case UsedInputCPURequest:
		a.CPURequestRecommendedMC = 0
	case UsedInputCPULimit:
		a.CPULimitRecommendedMC = 0
	case UsedInputMemoryRequest:
		a.MemoryRequestRecommendedBytes = 0
	case UsedInputMemoryLimit:
		a.MemoryLimitRecommendedBytes = 0
	}
}

func (a *NamespaceQuotaClusterAggregate) addRecommended(bit UsedInputMask, member NamespaceQuotaClusterAggregate) {
	switch bit {
	case UsedInputCPURequest:
		a.CPURequestRecommendedMC += member.CPURequestRecommendedMC
	case UsedInputCPULimit:
		a.CPULimitRecommendedMC += member.CPULimitRecommendedMC
	case UsedInputMemoryRequest:
		a.MemoryRequestRecommendedBytes += member.MemoryRequestRecommendedBytes
	case UsedInputMemoryLimit:
		a.MemoryLimitRecommendedBytes += member.MemoryLimitRecommendedBytes
	}
}

// ClusterQuotaRec is the output of the cluster-quota recommendation engine.
type ClusterQuotaRec struct {
	OrgID                            string
	ClusterUUID                      string
	ClusterQuotaName                 string
	Namespaces                       string
	Snapshot                         ClusterQuotaSnapshot
	Recommended                      QuotaResourceBundle
	StorageRecommendedBytes          int64
	PodsRecommended                  int64
	UtilizationCPURequestPercent     *int
	UtilizationMemoryRequestPercent  *int
	UtilizationStorageRequestPercent *int
	UtilizationPodsPercent           *int
	CapacityFreed                    QuotaCapacityFreed
	EstimatedSavingsCents            int64
	// SavingsPriced is transient pricing provenance. It distinguishes an
	// eligible zero savings value from an unpriced/ineligible row; it is not a
	// database column. ApplyClusterQuotaSavings sets it for every row it prices.
	SavingsPriced      bool
	RecommendationType string
	RiskLevel          string
	NotificationCodes  []int16
	// RecommendedKnown records which recommended values are exact. It is
	// transient formula provenance, not a new database column.
	RecommendedKnown UsedInputMask
	// CapacityComplete reports whether every participating public capacity /
	// savings operand is known. Object count does not clear it.
	CapacityComplete bool
	// PublicRecommendationType is the pre-verdict classification of the public
	// operands alone. It is independent of the final verdict, which object-count
	// presence can force to unknown. It is transient formula provenance, not a
	// database column; ApplyClusterQuotaSavings still requires CapacityComplete.
	PublicRecommendationType string
	Expl                     types.ClusterQuotaExplanationFactors
}

// HasHardLimits reports whether the snapshot has any hard quota limit set.
func (s NamespaceQuotaSnapshot) HasHardLimits() bool {
	return s.CPURequestHardMC > 0 || s.CPULimitHardMC > 0 ||
		s.MemoryRequestHardBytes > 0 || s.MemoryLimitHardBytes > 0 ||
		s.StorageRequestHardBytes > 0 || s.PodsHard > 0 || s.ObjectCountHard > 0
}

func (s NamespaceQuotaSnapshot) hasHardLimits() bool {
	return s.HasHardLimits()
}

// HasHardLimits reports whether the snapshot has any hard quota limit set.
func (s ClusterQuotaSnapshot) HasHardLimits() bool {
	return s.CPURequestHardMC > 0 || s.CPULimitHardMC > 0 ||
		s.MemoryRequestHardBytes > 0 || s.MemoryLimitHardBytes > 0 ||
		s.StorageRequestHardBytes > 0 || s.PodsHard > 0 || s.ObjectCountHard > 0
}

func (s ClusterQuotaSnapshot) hasHardLimits() bool {
	return s.HasHardLimits()
}
