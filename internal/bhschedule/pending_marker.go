package bhschedule

// Pending marker rows track masu reship state at cluster scope without representing
// a customer schedule override. They are excluded from LoadSchedules inheritance.

const (
	PendingMarkerTimezone = "UTC"
	PendingMarkerStart    = "00:00"
	PendingMarkerEnd      = "23:59"
)

// PendingMarkerDays is the placeholder days array for reship-pending marker rows.
var PendingMarkerDays = []string{"monday"}

// IsPendingMarkerStub reports whether a cluster-level row is a reship-pending
// marker rather than an explicit business-hours override.
//
// reshipPending is the row's reship_pending_since IS NOT NULL flag. The shape
// check alone could not tell a marker from real input: a cluster override of
// exactly UTC / 00:00-23:59 / [monday] / weight 0 with enabled:false is valid,
// and discarding it made the cluster inherit an org schedule the cluster admin
// had explicitly disabled (#1068). Only a row that carries the pending
// timestamp is a marker; MarkReshipPending sets it on the row it inserts and on
// the real override it re-arms, so a real row keeps its shape and survives.
func IsPendingMarkerStub(sched Schedule, reshipPending bool) bool {
	if !reshipPending {
		return false
	}
	if sched.Namespace != "" || sched.Enabled {
		return false
	}
	if sched.Timezone != PendingMarkerTimezone || sched.StartTime != PendingMarkerStart || sched.EndTime != PendingMarkerEnd {
		return false
	}
	if sched.OffHoursWeight != 0 {
		return false
	}
	if len(sched.Days) != len(PendingMarkerDays) {
		return false
	}
	for i, d := range PendingMarkerDays {
		if sched.Days[i] != d {
			return false
		}
	}
	return true
}
