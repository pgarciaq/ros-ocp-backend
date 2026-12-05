package config

import (
	"fmt"
	"log"
	"strings"

	"github.com/go-viper/mapstructure/v2"
	"github.com/spf13/viper"
)

// envAliasNames records every env name bound through bindEnvAlias, so a docs
// guard can answer "does the config layer read this spelling?" (#1049, #1050).
// Populated during initViper; read via BoundEnvNames.
var envAliasNames []string

// bindEnvAlias binds a Viper key to one or more environment variable names and
// records those names. Use it instead of calling viper.BindEnv with an env-name
// alias directly: an alias nothing records is an alias the docs guards cannot
// see, which is how the runbook kept publishing ROS_DB_HOST (#1049).
func bindEnvAlias(key string, aliases ...string) {
	envAliasNames = append(envAliasNames, aliases...)
	if err := viper.BindEnv(append([]string{key}, aliases...)...); err != nil {
		log.Printf("config: viper.BindEnv(%s, %v): %v", key, aliases, err)
	}
}

// TermEnvPrefix returns the env var prefix for admin term overrides on a recommendation type,
// e.g. "ROS_TERMS_CONTAINER_LONG_" for plugin container and term long.
func TermEnvPrefix(recommendationType, termName string) string {
	return fmt.Sprintf("ROS_TERMS_%s_%s_", strings.ToUpper(recommendationType), strings.ToUpper(termName))
}

// StructEnvKeys returns the env names Viper binds for the Config struct: its
// mapstructure tag keys. This is the same decode the initializer uses for its
// BindEnv loop, exposed so docs guards can enumerate the spellings the config
// layer honours without parsing config.go (#1049, #1050).
func StructEnvKeys() map[string]bool {
	envKeysMap := &map[string]interface{}{}
	var probeCfg Config
	if err := mapstructure.Decode(&probeCfg, envKeysMap); err != nil {
		log.Printf("config: mapstructure decode for env key probe: %v", err)
		return map[string]bool{}
	}
	out := make(map[string]bool, len(*envKeysMap))
	for k := range *envKeysMap {
		out[k] = true
	}
	return out
}

// BoundEnvNames returns every environment variable name the config layer
// reads: the struct's mapstructure keys plus the BindEnv aliases. A name that
// is absent here is a name viper will silently ignore — the failure mode behind
// #1049 (ROS_DB_*) and #1050 (DISABLE_NAMESPACE_RECOMMENDATION).
func BoundEnvNames() map[string]bool {
	out := StructEnvKeys()
	for _, name := range envAliasNames {
		out[name] = true
	}
	return out
}

// EnvString returns a trimmed environment variable value via viper (AutomaticEnv + BindEnv).
// Call GetConfig() first in tests so viper is initialized.
func EnvString(key string) string {
	return strings.TrimSpace(viper.GetString(key))
}
