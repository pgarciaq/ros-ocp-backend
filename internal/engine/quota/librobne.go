package quota

import libquota "github.com/redhatinsights/ros-ocp-backend/librobne/quota"

const (
	QuotaRecTypeTighten               = libquota.QuotaRecTypeTighten
	QuotaRecTypeRaise                 = libquota.QuotaRecTypeRaise
	QuotaRecTypeOptimal               = libquota.QuotaRecTypeOptimal
	QuotaRecTypeNone                  = libquota.QuotaRecTypeNone
	QuotaRecTypeUnknown               = libquota.QuotaRecTypeUnknown
	QuotaRiskHigh                     = libquota.QuotaRiskHigh
	QuotaRiskMedium                   = libquota.QuotaRiskMedium
	QuotaRiskLow                      = libquota.QuotaRiskLow
	QuotaRiskNone                     = libquota.QuotaRiskNone
	QuotaRiskUnknown                  = libquota.QuotaRiskUnknown
	QuotaReasonUsedUnknown            = libquota.QuotaReasonUsedUnknown
	QuotaReasonObjectCountUsedUnknown = libquota.QuotaReasonObjectCountUsedUnknown
	QuotaContainerTerm                = libquota.QuotaContainerTerm
	QuotaContainerEngine              = libquota.QuotaContainerEngine
	NotifQuotaNearCapacity            = libquota.NotifQuotaNearCapacity
	NotifQuotaOversized               = libquota.NotifQuotaOversized
	NotifQuotaBlocking                = libquota.NotifQuotaBlocking
	NotifClusterQuotaAtCapacity       = libquota.NotifClusterQuotaAtCapacity
)

type QuotaRecConfig = libquota.QuotaRecConfig
type NamespaceQuotaSnapshot = libquota.NamespaceQuotaSnapshot
type ContainerQuotaAggregate = libquota.ContainerQuotaAggregate
type QuotaRec = libquota.QuotaRec
type QuotaResourceBundle = libquota.QuotaResourceBundle
type QuotaUtilizationBP = libquota.QuotaUtilizationBP
type QuotaCapacityFreed = libquota.QuotaCapacityFreed
type ClusterQuotaSnapshot = libquota.ClusterQuotaSnapshot
type NamespaceQuotaClusterAggregate = libquota.NamespaceQuotaClusterAggregate
type ClusterQuotaRec = libquota.ClusterQuotaRec
type UsedValue = libquota.UsedValue
type UsedSemantics = libquota.UsedSemantics
type UsedInputMask = libquota.UsedInputMask
type NamespaceRoster = libquota.NamespaceRoster

const (
	UsedSemanticsLegacy     = libquota.UsedSemanticsLegacy
	UsedSemanticsPresenceV1 = libquota.UsedSemanticsPresenceV1
	UsedInputCPURequest     = libquota.UsedInputCPURequest
	UsedInputCPULimit       = libquota.UsedInputCPULimit
	UsedInputMemoryRequest  = libquota.UsedInputMemoryRequest
	UsedInputMemoryLimit    = libquota.UsedInputMemoryLimit
	UsedInputStorageRequest = libquota.UsedInputStorageRequest
	UsedInputPods           = libquota.UsedInputPods
	UsedInputObjectCount    = libquota.UsedInputObjectCount
)

var (
	ComputeQuotaRecommendation        = libquota.ComputeQuotaRecommendation
	ComputeClusterQuotaRecommendation = libquota.ComputeClusterQuotaRecommendation
	QuotaNotificationCodes            = libquota.QuotaNotificationCodes
	ClusterQuotaNotificationCodes     = libquota.ClusterQuotaNotificationCodes
	UtilizationBP                     = libquota.UtilizationBP
	BPToPercentInt                    = libquota.BPToPercentInt
	ParseNamespaceRoster              = libquota.ParseNamespaceRoster
	AggregateNamespaceQuotaForRoster  = libquota.AggregateNamespaceQuotaForRoster
	DefaultQuotaRecConfig             = libquota.DefaultQuotaRecConfig
	KnownUsed                         = libquota.KnownUsed
	UnknownUsed                       = libquota.UnknownUsed
	UsedFromStored                    = libquota.UsedFromStored
	UsedInputMaskFromInt16            = libquota.UsedInputMaskFromInt16
)
