package api

import (
	"strings"

	"github.com/redhatinsights/ros-ocp-backend/internal/engine"
)

// effectiveTermDurationHours maps a family's effective term config onto the
// vocabulary the detail response keys its terms by (short_term / medium_term /
// long_term), in hours (#1155).
//
// The detail builders used to read a fixed 24/168/360 map, so an org or
// ROS_TERMS_* override of a window changed the p95 but not the duration the
// response reported. The caller resolves the config once through
// engine.LoadTermConfigCached (the same 60-second cache the hourly routes use)
// and hands the map to the builder; this function only translates names —
// container-family configs say "short", VM's say "short_term".
func effectiveTermDurationHours(terms []engine.TermConfig) map[string]float64 {
	out := make(map[string]float64, len(terms))
	for _, t := range terms {
		key := t.Name
		if !strings.HasSuffix(key, "_term") {
			key += "_term"
		}
		out[key] = float64(t.WindowDays) * 24
	}
	return out
}
