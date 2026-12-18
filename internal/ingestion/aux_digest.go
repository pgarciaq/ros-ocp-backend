package ingestion

import (
	"fmt"
	"strings"
)

// AuxFailure is one auxiliary digest domain that failed after the container
// digests were committed.
type AuxFailure struct {
	// Domain names the plugin-style domain: gpu, gpu_business_hours, node,
	// node_business_hours, node_hourly. It is the metric label, so it stays
	// a bounded set — never tenant data.
	Domain string
	Err    error
}

// AuxiliaryError reports auxiliary digest flush failures that happened after
// the container digests committed (#1009, ADR-0102).
//
// The container ingest itself succeeded: container recommendations are the
// primary product, so callers apply the hook-failure semantics — log, count,
// flag the cluster — instead of failing a file whose primary data already
// landed and would only be replayed. It is an error value, not a log line, so
// the dispatcher decides that policy instead of the flush site swallowing it.
type AuxiliaryError struct {
	Failures []AuxFailure

	// Fatal is the cause that must still fail the file, carried ALONGSIDE
	// the auxiliary failures so one Flush can report both (#1171). A
	// non-nil Fatal never becomes an auxiliary domain: it keeps the
	// caller's transient/permanent classification, so a retryable cleanup
	// failure is not reclassified as a recorded degradation. Callers apply
	// Failures first, then decide on Fatal.
	Fatal error
}

func (e *AuxiliaryError) Error() string {
	parts := make([]string, 0, len(e.Failures))
	for _, f := range e.Failures {
		parts = append(parts, fmt.Sprintf("%s: %v", f.Domain, f.Err))
	}
	msg := "auxiliary digest flush failed after container digests committed: " + strings.Join(parts, "; ")
	if e.Fatal != nil {
		msg += "; fatal: " + e.Fatal.Error()
	}
	return msg
}

// Unwrap exposes each failure — and the fatal cause, when set — to
// errors.Is / errors.As.
func (e *AuxiliaryError) Unwrap() []error {
	errs := make([]error, 0, len(e.Failures)+1)
	for _, f := range e.Failures {
		errs = append(errs, f.Err)
	}
	if e.Fatal != nil {
		errs = append(errs, e.Fatal)
	}
	return errs
}
