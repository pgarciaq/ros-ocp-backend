package bhschedule

// Pending marker rows track masu reship state at cluster scope without
// representing a customer schedule override. MarkReshipPending inserts them
// with reship_marker = true, every reader skips rows carrying that bit, and
// ClearReshipPending deletes them when the reship completes (#1161).
//
// The constants below are only the placeholder payload of such a row. They are
// deliberately not used to recognise one: the same values are valid tenant
// input, and shape-based recognition dropped a real disabled override in #1068.

const (
	PendingMarkerTimezone = "UTC"
	PendingMarkerStart    = "00:00"
	PendingMarkerEnd      = "23:59"
)

// PendingMarkerDays is the placeholder days array for reship-pending marker rows.
var PendingMarkerDays = []string{"monday"}
