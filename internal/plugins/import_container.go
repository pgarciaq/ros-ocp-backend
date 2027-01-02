package plugins

import (
	"github.com/redhatinsights/ros-ocp-backend/internal/plugin"
	_ "github.com/redhatinsights/ros-ocp-backend/internal/plugins/container"
)

// The container and namespace import files are unconditional: every production
// build links the aggregator and therefore marks it linked. The tagged import
// files rely on this pair rather than each repeating the call.
func init() {
	plugin.MarkAggregatorLinked()
}
