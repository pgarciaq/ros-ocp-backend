package cmd

import (
	"encoding/json"
	"sort"

	"github.com/spf13/cobra"

	"github.com/redhatinsights/ros-ocp-backend/internal/plugin"
)

// pluginsOutput is the DB-less build-inspection contract. Both fields are
// always arrays: an empty unavailable set must marshal as [], never null.
type pluginsOutput struct {
	CompiledIn  []string `json:"compiled_in"`
	Unavailable []string `json:"unavailable"`
}

// compiledInPluginNames returns the registered names sorted. Registration is
// init-time, so this is also exactly the compiled-in set.
func compiledInPluginNames() []string {
	registered := plugin.All()
	names := make([]string, 0, len(registered))
	for _, p := range registered {
		names = append(names, p.Name())
	}
	sort.Strings(names)
	return names
}

var pluginsCmd = &cobra.Command{
	Use:   "plugins",
	Short: "List plugins compiled into this binary and catalog plugins unavailable in it",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		// Deliberately no plugin.Init()/Boot(): registration happened in the
		// aggregator's init(). This command must stay usable under the exact
		// ROS_ENABLED_PLUGINS value whose known-but-omitted fatal points here.
		compiledIn := compiledInPluginNames()
		registeredNames := make(map[string]struct{}, len(compiledIn))
		for _, name := range compiledIn {
			registeredNames[name] = struct{}{}
		}

		unavailable := make([]string, 0, len(plugin.KnownPlugins))
		for _, name := range plugin.KnownPlugins {
			if _, ok := registeredNames[name]; !ok {
				unavailable = append(unavailable, name)
			}
		}
		sort.Strings(unavailable)

		return json.NewEncoder(cmd.OutOrStdout()).Encode(pluginsOutput{
			CompiledIn:  compiledIn,
			Unavailable: unavailable,
		})
	},
}

func init() {
	rootCmd.AddCommand(pluginsCmd)
}
