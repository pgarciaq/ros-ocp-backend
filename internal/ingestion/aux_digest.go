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
}

func (e *AuxiliaryError) Error() string {
	parts := make([]string, 0, len(e.Failures))
	for _, f := range e.Failures {
		parts = append(parts, fmt.Sprintf("%s: %v", f.Domain, f.Err))
	}
	return "auxiliary digest flush failed after container digests committed: " + strings.Join(parts, "; ")
}

// Unwrap exposes each failure to errors.Is / errors.As.
func (e *AuxiliaryError) Unwrap() []error {
	errs := make([]error, 0, len(e.Failures))
	for _, f := range e.Failures {
		errs = append(errs, f.Err)
	}
	return errs
}
