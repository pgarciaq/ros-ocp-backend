package plugins

import (
	"github.com/redhatinsights/ros-ocp-backend/internal/plugin"
	_ "github.com/redhatinsights/ros-ocp-backend/internal/plugins/namespace"
)

func init() {
	plugin.MarkAggregatorLinked()
}
