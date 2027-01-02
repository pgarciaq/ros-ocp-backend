package plugin

import (
	"fmt"
	"sort"
	"strings"
	"sync"

	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	"github.com/redhatinsights/ros-ocp-backend/internal/logging"
)

const (
	envEnabledPlugins  = "ROS_ENABLED_PLUGINS"
	envDisabledPlugins = "ROS_DISABLED_PLUGINS"

	// retiredSLOPlugin is the pre-fusion plugin name. It is rejected exactly:
	// the payload type "slo" remains, but no plugin answers to the name.
	retiredSLOPlugin = "slo"
)

var (
	regMu    sync.RWMutex
	registry []Plugin
	bootOnce sync.Once

	// Parsed once in Boot(); read-only thereafter (write-once, read-many).
	parsedAllowSet map[string]bool
	parsedDenySet  map[string]bool
)

// Register appends a plugin to the process-wide registry. Call from plugin init().
//
// Registration order across packages is non-deterministic (Go spec does not
// guarantee init() ordering). This is intentional: plugins are independent,
// route matching is path-based, and CSV claim sets don't overlap between plugins.
//
// Convention: always register pointer receivers so traits are detected correctly,
// e.g. plugin.Register(&MyPlugin{}).
//
// Register panics if p is nil or if another registered plugin already uses the
// same Name(). Names are the only handle the enable/disable sets have
// (ROS_ENABLED_PLUGINS / ROS_DISABLED_PLUGINS), so a duplicate would make both
// plugins inseparable: both would run every trait dispatch (hooks, retention
// sweeps, routes) and no operator setting could turn one of them off. Loud
// failure at init() is the only safe response (#1078).
func Register(p Plugin) {
	if p == nil {
		panic("plugin.Register: cannot register nil plugin")
	}
	regMu.Lock()
	defer regMu.Unlock()
	for _, existing := range registry {
		if existing.Name() == p.Name() {
			panic(fmt.Sprintf(
				"plugin.Register: duplicate plugin name %q (%T already registered as %T); plugin names must be unique because ROS_ENABLED_PLUGINS/ROS_DISABLED_PLUGINS select by name",
				p.Name(), existing, p,
			))
		}
	}
	registry = append(registry, p)
}

// Unregister removes p (by identity) from the process-wide registry. It is the
// seam test helpers use to undo a registration; production plugins live for the
// process lifetime, so nothing in cmd/ calls it. Unknown values are a no-op.
func Unregister(p Plugin) {
	regMu.Lock()
	defer regMu.Unlock()
	for i, existing := range registry {
		if existing == p {
			registry = append(registry[:i], registry[i+1:]...)
			return
		}
	}
}

// All returns every registered plugin (enabled or not).
func All() []Plugin {
	regMu.RLock()
	defer regMu.RUnlock()
	out := make([]Plugin, len(registry))
	copy(out, registry)
	return out
}

// pluginRegistered reports whether name is in the live registry without
// copying it. The registry is bounded by the compiled plugin set, so this
// scan is bounded and allocation-free; hot paths must use it instead of
// All(), which allocates a copy per call (#1239).
func pluginRegistered(name string) bool {
	regMu.RLock()
	defer regMu.RUnlock()
	for _, p := range registry {
		if p.Name() == name {
			return true
		}
	}
	return false
}

// CompiledIn reports whether a per-file fallback writer for name may run.
//
// In an aggregator-linked production process, a catalog name absent from the
// live registry was compiled out and returns false, regardless of the
// environment: an env-disabled plugin in a full build is still compiled in and
// its legacy fallback must stay byte-identical. Non-aggregator processes
// (stub registries, leaf-direct tests) and non-catalog names return true so
// their legacy behavior is unchanged; those paths are governed by EnabledFor
// and the unknown-name warning respectively.
func CompiledIn(name string) bool {
	if !aggregatorLinked() || !knownPlugin(name) {
		return true
	}
	return pluginRegistered(name)
}

// Enabled returns plugins that are active after env filtering, sorted by
// phase ascending, then priority ascending, then name ascending (see sortPluginsByPhase).
func Enabled() []Plugin {
	regMu.RLock()
	regCopy := make([]Plugin, len(registry))
	copy(regCopy, registry)
	regMu.RUnlock()

	var candidates []Plugin
	for _, p := range regCopy {
		if p.Enabled() {
			candidates = append(candidates, p)
		}
	}

	return sortPluginsByPhase(candidates)
}

// ByTrait returns enabled plugins that implement trait T (an interface type),
// in phase order (see [Enabled]).
func ByTrait[T any]() []T {
	var out []T
	for _, p := range Enabled() {
		if t, ok := any(p).(T); ok {
			out = append(out, t)
		}
	}
	return out
}

// APIProviders returns plugins implementing APIProvider from the full registry
// where each plugin's Enabled() is true. Ingestion traits still use [Enabled];
// HTTP routes use the plugin's own enabled state.
func APIProviders() []APIProvider {
	regMu.RLock()
	regCopy := make([]Plugin, len(registry))
	copy(regCopy, registry)
	regMu.RUnlock()

	var out []APIProvider
	for _, p := range regCopy {
		if !p.Enabled() {
			continue
		}
		if ap, ok := p.(APIProvider); ok {
			out = append(out, ap)
		}
	}
	return out
}

// EnabledFor reports whether a plugin name is enabled from ROS_ENABLED_PLUGINS /
// ROS_DISABLED_PLUGINS.
//
// Semantics:
//   - In an aggregator-linked process (a production build), a name in the
//     KnownPlugins catalog that is absent from the registry was compiled out
//     and is false regardless of the environment (#1239). Non-catalog names
//     keep env semantics; the allowlist startup gate handles known-omitted
//     names. Stub/leaf-direct test binaries never link the aggregator and
//     never see this arm.
//   - If ROS_ENABLED_PLUGINS is non-empty: only listed names are enabled (allowlist).
//   - Otherwise: all plugins are enabled by default, then ROS_DISABLED_PLUGINS
//     is applied as a blocklist.
func EnabledFor(name string) bool {
	if aggregatorLinked() && knownPlugin(name) && !pluginRegistered(name) {
		return false
	}

	allow := parsedAllowSet
	deny := parsedDenySet
	if allow == nil && deny == nil {
		cfg := config.GetConfig()
		allow = parsePluginSet(cfg.EnabledPlugins)
		deny = parsePluginSet(cfg.DisabledPlugins)
	}

	if len(allow) > 0 {
		return allow[name]
	}
	if deny[name] {
		return false
	}
	return true
}

func parsePluginSet(raw string) map[string]bool {
	out := make(map[string]bool)
	for _, part := range strings.Split(raw, ",") {
		name := strings.TrimSpace(part)
		if name != "" {
			out[name] = true
		}
	}
	return out
}

// fatalOnRetiredPluginNames rejects exact retired plugin names in either
// environment variable. The retired name must not fall through to the generic
// unknown-name warning: an operator who still lists it would silently lose the
// fused plugin's CSV claims and history retention. Matching is exact, so
// slox/slo2 keep the benign warning path.
func fatalOnRetiredPluginNames(allow, deny map[string]bool) {
	for _, set := range []struct {
		env   string
		names map[string]bool
	}{
		{env: envEnabledPlugins, names: allow},
		{env: envDisabledPlugins, names: deny},
	} {
		if set.names[retiredSLOPlugin] {
			logging.GetLogger().Fatalf(
				"plugin registry: %s lists %q, a retired plugin name (fused into %q); remove it",
				set.env, retiredSLOPlugin, "hcp",
			)
		}
	}
}

// fatalOnOmittedPlugins rejects allowlisted names that exist in the compile-time
// catalog but are absent from this process's registry. It is the build-set
// counterpart of the unknown-name warning: "known but not compiled in" is a
// deployment/build mismatch, while an unknown name is a typo. The gate is
// allowlist-only (a denylist entry for a compiled-out plugin is harmless) and
// inert unless the production aggregator linked this process.
func fatalOnOmittedPlugins(allow map[string]bool) {
	if !aggregatorLinked() {
		return
	}

	registered := make(map[string]struct{}, len(KnownPlugins))
	for _, p := range All() {
		registered[p.Name()] = struct{}{}
	}
	var omitted []string
	for _, name := range KnownPlugins {
		if !allow[name] {
			continue
		}
		if _, ok := registered[name]; !ok {
			omitted = append(omitted, name)
		}
	}
	if len(omitted) == 0 {
		return
	}

	logging.GetLogger().Fatalf(
		"plugin registry: %s lists %s, which are not compiled into this build; "+
			"run `rosocp plugins` to list compiled_in and unavailable plugins, "+
			"then remove the omitted names or rebuild with them compiled in",
		envEnabledPlugins, strings.Join(omitted, ", "),
	)
}

// Boot runs one-time plugin registry startup logic. Safe to call multiple times.
// It validates plugin configuration (dependency graph, CSV type claims).
func Boot() {
	bootOnce.Do(func() {
		cfg := config.GetConfig()
		parsedAllowSet = parsePluginSet(cfg.EnabledPlugins)
		parsedDenySet = parsePluginSet(cfg.DisabledPlugins)

		// Retired names are fatal before the generic unknown-name warnings:
		// "slo" is no longer registered, so it would otherwise look like a
		// benign typo while silently dropping the fused claims.
		fatalOnRetiredPluginNames(parsedAllowSet, parsedDenySet)

		// Known-but-omitted names follow the retired gate and precede the
		// generic unknown-name warnings. This must stay before the allowlist
		// non-empty check: a partial build may still have one valid allowlist
		// entry, but the omitted ones would silently lose their domains.
		fatalOnOmittedPlugins(parsedAllowSet)

		logging.GetLogger().WithField("registered_plugin_count", len(All())).Info("plugin registry bootstrapped")

		allowUnknown, denyUnknown := unknownPluginNames(parsedAllowSet, parsedDenySet, All())
		for _, name := range allowUnknown {
			logging.GetLogger().Warnf(
				"plugin registry: %s lists %q but no registered plugin has that name (registered: %s); "+
					"a typo here silently disables plugins (#1078)",
				envEnabledPlugins, name, strings.Join(registeredNames(All()), ", "),
			)
		}
		for _, name := range denyUnknown {
			logging.GetLogger().Warnf(
				"plugin registry: %s lists %q but no registered plugin has that name; "+
					"the entry has no effect (#1078)",
				envDisabledPlugins, name,
			)
		}
		if err := validateAllowlistNotEmpty(parsedAllowSet, All()); err != nil {
			logging.GetLogger().Fatalf("%v (ROS_ENABLED_PLUGINS=%q)", err, cfg.EnabledPlugins)
		}

		if err := validatePluginDAG(); err != nil {
			logging.GetLogger().Fatal(err.Error())
		}
		validateCSVTypeClaims()
	})
}

// unknownPluginNames returns the allowlist/denylist entries that match no
// registered plugin name, sorted for deterministic warnings. Matching is exact
// (the same comparison [EnabledFor] uses); whitespace is already trimmed by
// [parsePluginSet].
func unknownPluginNames(allow, deny map[string]bool, registered []Plugin) (allowUnknown, denyUnknown []string) {
	known := make(map[string]struct{}, len(registered))
	for _, p := range registered {
		known[p.Name()] = struct{}{}
	}
	for name := range allow {
		if _, ok := known[name]; !ok {
			allowUnknown = append(allowUnknown, name)
		}
	}
	for name := range deny {
		if _, ok := known[name]; !ok {
			denyUnknown = append(denyUnknown, name)
		}
	}
	sort.Strings(allowUnknown)
	sort.Strings(denyUnknown)
	return allowUnknown, denyUnknown
}

// registeredNames returns the distinct registered plugin names, sorted.
func registeredNames(plugins []Plugin) []string {
	seen := make(map[string]struct{}, len(plugins))
	names := make([]string, 0, len(plugins))
	for _, p := range plugins {
		name := p.Name()
		if _, ok := seen[name]; ok {
			continue
		}
		seen[name] = struct{}{}
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// validateAllowlistNotEmpty returns an error when a non-empty allowlist
// matches no registered plugin. Without this, a fully mistyped
// ROS_ENABLED_PLUGINS disables every plugin and the server boots with no
// plugin routes, serving only fallback container digestion (#1078). An empty
// allowlist means "all plugins" and is always valid.
func validateAllowlistNotEmpty(allow map[string]bool, registered []Plugin) error {
	if len(allow) == 0 {
		return nil
	}
	for _, p := range registered {
		if allow[p.Name()] {
			return nil
		}
	}
	return fmt.Errorf(
		"plugin registry: no plugin is enabled — the allowlist matches none of the registered plugins (%s); "+
			"refusing to start a server whose every plugin (routes, ingestion, sweeps) would be absent",
		strings.Join(registeredNames(registered), ", "),
	)
}

// validatePluginDAG returns an error when an enabled plugin's declared
// requirements are not enabled. ByTrait yields enabled plugins only, so
// unenabled declarers skip by construction. Requirements are never enabled
// implicitly.
func validatePluginDAG() error {
	var problems []string
	for _, p := range ByTrait[DependencyDeclarer]() {
		for _, dep := range p.Requires() {
			if !EnabledFor(dep) {
				problems = append(problems, fmt.Sprintf("plugin %q requires %q", p.Name(), dep))
			}
		}
	}
	if len(problems) == 0 {
		return nil
	}
	return fmt.Errorf(
		"FATAL: plugin dependencies not satisfied (%s). "+
			"Add the missing plugins to ROS_ENABLED_PLUGINS. Dependencies are never enabled implicitly (no auto-drag)",
		strings.Join(problems, "; "),
	)
}

// Init is an alias for [Boot].
func Init() {
	Boot()
}

// validateCSVTypeClaims fatals if two enabled CSVIngestors claim the same type.
func validateCSVTypeClaims() {
	log := logging.GetLogger()
	claims := make(map[string]string) // csvType → plugin name
	for _, ing := range ByTrait[CSVIngestor]() {
		for _, ct := range ing.SupportedCSVTypes() {
			if prev, exists := claims[ct]; exists {
				log.Fatalf(
					"plugin registry collision: CSV type %q claimed by both %q and %q",
					ct, prev, ing.Name(),
				)
			}
			claims[ct] = ing.Name()
		}
	}
}
