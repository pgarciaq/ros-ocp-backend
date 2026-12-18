package config

import (
	"fmt"
	"log"
	"os"
	"strings"

	"github.com/go-viper/mapstructure/v2"
	"github.com/spf13/viper"
)

// envAliasNames records every env name bound through bindEnvAlias, so a docs
// guard can answer "does the config layer read this spelling?" (#1049, #1050).
// Populated during initViper; read via BoundEnvNames.
var envAliasNames []string

// envDefaultNames records every key registered by setDefault. Viper's
// AutomaticEnv (enabled in initViper, with no env prefix or key replacer) reads
// an env variable named exactly like the key, so a key with a default is a
// spelling the config layer honors even when no struct field or BindEnv alias
// mentions it. Recording them is how the docs guards see KRUIZE_HOST/PORT and
// the rest of the default-only keys (#1057).
var envDefaultNames []string

// envDefaultValues holds the registered default for each key. A docs guard
// compares the published default against this map rather than viper.Get, which
// would answer with the developer's environment when a ROS_* variable happens
// to be exported (#1057).
var envDefaultValues = map[string]any{}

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

// setDefault registers a Viper default and records the key. Use it instead of
// viper.SetDefault so every defaulted key is visible to BoundEnvNames (#1057).
func setDefault(key string, value any) {
	envDefaultNames = append(envDefaultNames, key)
	envDefaultValues[key] = value
	viper.SetDefault(key, value)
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
// reads: the struct's mapstructure keys, the BindEnv aliases, and every
// defaulted key (AutomaticEnv reads those from the identically named env
// variable). A name that is absent here is a name viper will silently ignore —
// the failure mode behind #1049 (ROS_DB_*), #1050
// (DISABLE_NAMESPACE_RECOMMENDATION) and #1057 (the dead knobs).
func BoundEnvNames() map[string]bool {
	out := StructEnvKeys()
	for _, name := range envAliasNames {
		out[name] = true
	}
	for _, name := range envDefaultNames {
		out[name] = true
	}
	return out
}

// EnvString returns a trimmed environment variable value via viper (AutomaticEnv + BindEnv).
// Call GetConfig() first in tests so viper is initialized.
func EnvString(key string) string {
	return strings.TrimSpace(viper.GetString(key))
}

// EnvPinned reports whether an environment variable actually pins a setting: it
// must be present and hold a non-empty value.
//
// Empty is unset everywhere else in the config layer: Viper's own rule for
// AutomaticEnv is `ok && (allowEmptyEnv || val != "")` (AllowEmptyEnv is off
// here, so an exported empty string resolves the registered default), EnvString
// trims and compares to "", and the startup validators skip empty input.
// Presence alone is therefore not evidence that an operator chose a value — a
// stray `ROS_QUOTA_HEADROOM_PERCENT=` in a deployment file leaves the default in
// force, yet the settings lock layer used to report the field as admin-locked
// and refuse the tenant's write, so the tenant could not change a value nobody
// pinned (#1173, V21-LEG5-SVC-B-06).
//
// The comparison is exact, not trimmed: a whitespace-only value is not empty to
// Viper either, and for the numeric and boolean knobs this guards it fails the
// config decode at startup, so it cannot reach a settings layer.
//
// "0" is pinned: zero is a real value for the percentages and counts this
// guards, so it must not be conflated with unset.
func EnvPinned(key string) bool {
	value, ok := os.LookupEnv(key)
	return ok && value != ""
}
