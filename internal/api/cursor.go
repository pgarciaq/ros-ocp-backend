package api

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
)

// ContainerCursor is the decoded keyset position for container list pagination.
type ContainerCursor struct {
	Namespace     string          `json:"ns"`
	Workload      string          `json:"wl"`
	WorkloadType  string          `json:"wt,omitempty"`
	ContainerName string          `json:"cn"`
	ClusterUUID   string          `json:"cu,omitempty"`
	SortValue     json.RawMessage `json:"sv,omitempty"`
	OrderBy       string          `json:"ob,omitempty"`
}

// NamespaceCursor is the decoded keyset position for namespace list pagination.
type NamespaceCursor struct {
	Namespace   string          `json:"ns"`
	ClusterUUID string          `json:"cu"`
	SortValue   json.RawMessage `json:"sv,omitempty"`
	OrderBy     string          `json:"ob,omitempty"`
	OrderHow    string          `json:"oh,omitempty"`
}

// ClusterCursor is the decoded keyset position for cluster list pagination
// (#978). ClusterUUID is the unconditional final tiebreak; SortValue is the
// active order_by key's value, so a cursor under one sort cannot be mistaken
// for another.
type ClusterCursor struct {
	ClusterUUID string          `json:"cu"`
	SortValue   json.RawMessage `json:"sv,omitempty"`
	OrderBy     string          `json:"ob,omitempty"`
	OrderHow    string          `json:"oh,omitempty"`
}

// EncodeContainerCursor returns an opaque base64url cursor for the next page.
func EncodeContainerCursor(c ContainerCursor) string {
	b, _ := json.Marshal(c)
	return base64.RawURLEncoding.EncodeToString(b)
}

// DecodeContainerCursor decodes an opaque container list cursor.
func DecodeContainerCursor(s string) (ContainerCursor, error) {
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return ContainerCursor{}, fmt.Errorf("invalid after cursor: %w", err)
	}
	var c ContainerCursor
	if err := json.Unmarshal(b, &c); err != nil {
		return ContainerCursor{}, fmt.Errorf("invalid after cursor: %w", err)
	}
	return c, nil
}

// EncodeNamespaceCursor returns an opaque base64url cursor for the next namespace page.
func EncodeNamespaceCursor(c NamespaceCursor) string {
	b, _ := json.Marshal(c)
	return base64.RawURLEncoding.EncodeToString(b)
}

// DecodeNamespaceCursor decodes an opaque namespace list cursor.
func DecodeNamespaceCursor(s string) (NamespaceCursor, error) {
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return NamespaceCursor{}, fmt.Errorf("invalid after cursor: %w", err)
	}
	var c NamespaceCursor
	if err := json.Unmarshal(b, &c); err != nil {
		return NamespaceCursor{}, fmt.Errorf("invalid after cursor: %w", err)
	}
	return c, nil
}

// EncodeClusterCursor returns an opaque base64url cursor for the next cluster page (#978).
func EncodeClusterCursor(c ClusterCursor) string { return encodeCursor(c) }

// DecodeClusterCursor decodes an opaque cluster list cursor.
func DecodeClusterCursor(s string) (ClusterCursor, error) { return decodeCursor[ClusterCursor](s) }

// PVCCursor is the decoded keyset position for PVC list pagination.
type PVCCursor struct {
	ClusterUUID           string `json:"cu"`
	Namespace             string `json:"ns"`
	PersistentVolumeClaim string `json:"pvc"`
	GroupKey              string `json:"gk,omitempty"`
	// GroupLabel is the display label of the last grouped-by-cluster row: the
	// farm alias, or the UUID when the cluster has none. It is the seek value
	// because that view orders by the label (#1090); GroupKey stays the
	// tiebreaker.
	GroupLabel string          `json:"gl,omitempty"`
	SortValue  json.RawMessage `json:"sv,omitempty"`
	OrderBy    string          `json:"ob,omitempty"`
}

// NodeUtilCursor is the decoded keyset position for node utilization list pagination.
type NodeUtilCursor struct {
	ClusterUUID string          `json:"cu"`
	Node        string          `json:"node"`
	SortValue   json.RawMessage `json:"sv,omitempty"`
	OrderBy     string          `json:"ob,omitempty"`
}

// NodeGPUCursor is the decoded keyset position for GPU time-slicing list pagination.
type NodeGPUCursor struct {
	ClusterUUID string          `json:"cu"`
	NodeName    string          `json:"node"`
	GPUModel    string          `json:"gm"`
	Term        string          `json:"term,omitempty"`
	SortValue   json.RawMessage `json:"sv,omitempty"`
	OrderBy     string          `json:"ob,omitempty"`
}

// GPUMIGCursor is the decoded keyset position for GPU MIG list pagination.
type GPUMIGCursor struct {
	ClusterUUID string          `json:"cu"`
	Namespace   string          `json:"ns"`
	Container   string          `json:"cn"`
	GPUModel    string          `json:"gm"`
	Term        string          `json:"term,omitempty"`
	SortValue   json.RawMessage `json:"sv,omitempty"`
	OrderBy     string          `json:"ob,omitempty"`
}

func encodeCursor(v any) string {
	b, _ := json.Marshal(v)
	return base64.RawURLEncoding.EncodeToString(b)
}

func decodeCursor[T any](s string) (T, error) {
	var out T
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return out, fmt.Errorf("invalid after cursor: %w", err)
	}
	if err := json.Unmarshal(b, &out); err != nil {
		return out, fmt.Errorf("invalid after cursor: %w", err)
	}
	return out, nil
}

// EncodePVCCursor returns an opaque base64url cursor for the next PVC page.
func EncodePVCCursor(c PVCCursor) string { return encodeCursor(c) }

// DecodePVCCursor decodes an opaque PVC list cursor.
func DecodePVCCursor(s string) (PVCCursor, error) { return decodeCursor[PVCCursor](s) }

// EncodeNodeUtilCursor returns an opaque base64url cursor for the next node utilization page.
func EncodeNodeUtilCursor(c NodeUtilCursor) string { return encodeCursor(c) }

// DecodeNodeUtilCursor decodes an opaque node utilization list cursor.
func DecodeNodeUtilCursor(s string) (NodeUtilCursor, error) { return decodeCursor[NodeUtilCursor](s) }

// EncodeNodeGPUCursor returns an opaque base64url cursor for the next GPU time-slicing page.
func EncodeNodeGPUCursor(c NodeGPUCursor) string { return encodeCursor(c) }

// DecodeNodeGPUCursor decodes an opaque GPU time-slicing list cursor.
func DecodeNodeGPUCursor(s string) (NodeGPUCursor, error) { return decodeCursor[NodeGPUCursor](s) }

// EncodeGPUMIGCursor returns an opaque base64url cursor for the next GPU MIG page.
func EncodeGPUMIGCursor(c GPUMIGCursor) string { return encodeCursor(c) }

// DecodeGPUMIGCursor decodes an opaque GPU MIG list cursor.
func DecodeGPUMIGCursor(s string) (GPUMIGCursor, error) { return decodeCursor[GPUMIGCursor](s) }

// QuotaCursor is the decoded keyset position for quota list pagination.
//
// SortState, OrderHow, and Mode are explicit because a missing sort value is
// ambiguous on the wire: it could mean known zero, SQL NULL, or a legacy cursor
// written before nullable ordering. The metadata makes those states distinct
// and lets a direction or flat/grouped mode change restart at page 1.
type QuotaCursor struct {
	ClusterUUID string          `json:"cu"`
	Namespace   string          `json:"ns"`
	QuotaName   string          `json:"qn"`
	GroupKey    string          `json:"gk,omitempty"`
	SortValue   json.RawMessage `json:"sv,omitempty"`
	OrderBy     string          `json:"ob,omitempty"`
	SortState   string          `json:"sort_state"`
	OrderHow    string          `json:"order_how"`
	Mode        string          `json:"mode"`
}

// ClusterQuotaCursor is the decoded keyset position for cluster-quota list pagination.
type ClusterQuotaCursor struct {
	ClusterUUID      string          `json:"cu"`
	ClusterQuotaName string          `json:"cqn"`
	GroupKey         string          `json:"gk,omitempty"`
	SortValue        json.RawMessage `json:"sv,omitempty"`
	OrderBy          string          `json:"ob,omitempty"`
	SortState        string          `json:"sort_state"`
	OrderHow         string          `json:"order_how"`
	Mode             string          `json:"mode"`
}

// VMCursor is the decoded keyset position for VM list pagination.
type VMCursor struct {
	ClusterUUID string          `json:"cu"`
	VMName      string          `json:"vm"`
	Namespace   string          `json:"ns"`
	Term        string          `json:"term,omitempty"`
	Engine      string          `json:"eng,omitempty"`
	SortValue   json.RawMessage `json:"sv,omitempty"`
	OrderBy     string          `json:"ob,omitempty"`
}

// MachineSetCursor is the decoded keyset position for MachineSet list pagination.
type MachineSetCursor struct {
	MachineSetName string          `json:"ms"`
	ClusterUUID    string          `json:"cu"`
	SortValue      json.RawMessage `json:"sv,omitempty"`
	OrderBy        string          `json:"ob,omitempty"`
}

// SnapshotCursor is the decoded keyset position for snapshot list pagination.
type SnapshotCursor struct {
	ClusterUUID  string `json:"cu"`
	Namespace    string `json:"ns"`
	SnapshotName string `json:"sn"`
	GroupKey     string `json:"gk,omitempty"`
	// GroupLabel mirrors PVCCursor.GroupLabel: the grouped-by-cluster view
	// orders by the displayed alias, so pages are cut on it (#1090).
	GroupLabel string          `json:"gl,omitempty"`
	SortValue  json.RawMessage `json:"sv,omitempty"`
	OrderBy    string          `json:"ob,omitempty"`
}

// EncodeQuotaCursor returns an opaque base64url cursor for the next quota page.
func EncodeQuotaCursor(c QuotaCursor) string { return encodeCursor(c) }

// DecodeQuotaCursor decodes an opaque quota list cursor.
func DecodeQuotaCursor(s string) (QuotaCursor, error) { return decodeCursor[QuotaCursor](s) }

// EncodeClusterQuotaCursor returns an opaque base64url cursor for the next cluster-quota page.
func EncodeClusterQuotaCursor(c ClusterQuotaCursor) string { return encodeCursor(c) }

// DecodeClusterQuotaCursor decodes an opaque cluster-quota list cursor.
func DecodeClusterQuotaCursor(s string) (ClusterQuotaCursor, error) {
	return decodeCursor[ClusterQuotaCursor](s)
}

// EncodeVMCursor returns an opaque base64url cursor for the next VM page.
func EncodeVMCursor(c VMCursor) string { return encodeCursor(c) }

// DecodeVMCursor decodes an opaque VM list cursor.
func DecodeVMCursor(s string) (VMCursor, error) { return decodeCursor[VMCursor](s) }

// EncodeMachineSetCursor returns an opaque base64url cursor for the next MachineSet page.
func EncodeMachineSetCursor(c MachineSetCursor) string { return encodeCursor(c) }

// DecodeMachineSetCursor decodes an opaque MachineSet list cursor.
func DecodeMachineSetCursor(s string) (MachineSetCursor, error) {
	return decodeCursor[MachineSetCursor](s)
}

// EncodeSnapshotCursor returns an opaque base64url cursor for the next snapshot page.
func EncodeSnapshotCursor(c SnapshotCursor) string { return encodeCursor(c) }

// DecodeSnapshotCursor decodes an opaque snapshot list cursor.
func DecodeSnapshotCursor(s string) (SnapshotCursor, error) { return decodeCursor[SnapshotCursor](s) }

// cursorSortMismatch returns true when a cursor was created for a different sort
// column than the current request. Using a stale cursor's SortValue against a
// column of a different type causes PostgreSQL type-cast errors (e.g. a timestamp
// string sent to a bigint column).
func cursorSortMismatch(cursorOrderBy, requestOrderBy string, sortValue json.RawMessage) bool {
	if len(sortValue) == 0 {
		return false
	}
	if cursorOrderBy == "" {
		return true // old cursor without OrderBy; can't validate sort value type
	}
	return cursorOrderBy != requestOrderBy
}
