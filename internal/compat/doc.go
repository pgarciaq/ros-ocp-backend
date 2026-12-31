// Package compat is the Kruize-shape translator: it synthesizes the legacy
// Kruize recommendation JSON over rows the native engine produced, and
// transforms those blobs for serving.
//
// Official consumers still read Kruize-shaped responses (ADR-0337: the compat
// bridge until consumers migrate, epic #611). This package is that bridge as a
// single translator: it is served by the native engine and depends on nothing
// from the deprecated Kruize plugin. It outlives internal/plugins/kruize —
// which exists only for registry enable/disable semantics and is removed by
// #65 — and it is itself removed with #604 once consumers have migrated.
package compat
