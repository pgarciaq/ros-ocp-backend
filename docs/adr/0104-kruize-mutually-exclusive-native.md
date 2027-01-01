# ADR-0104: Make Kruize mutually exclusive with native plugins

## Status

Retired by #65

## Context

Dual-engine runs would duplicate recommendations and savings.

## Decision

While the Kruize plugin existed, `ROS_ENABLED_PLUGINS=kruize` disabled all native plugins and vice versa. The Kruize plugin and the registry exclusivity machinery were removed in #65; `kruize` is now an unknown plugin name and there is no dual-engine mode.

## Alternatives Considered

### Dual-write transition period (Kruize + native in parallel)
Running both engines during migration would enable A/B comparison, but doubles Kafka consumer CPU, produces conflicting recommendation rows for the same container, and inflates savings calculations when both engines write to `recommendation_sets`.

### Per-plugin feature flags (mix Kruize and native plugins)
Granular toggles (e.g., native containers + Kruize VMs) would have exploded combinatorial test matrices and left ambiguous ownership when notification codes differed between engines; startup validation in `registry.go` rejected mixed configurations.

### Gradual migration with shadow-mode native engine
Computing native recommendations without serving them would validate parity safely, but maintaining divergent shadow state doubles ingest work indefinitely and delays the JSONB-to-relational cutover that motivated ADR-0001.

## Consequences

Historical consequences: a clean migration path, no accidental dual-write, and startup validation. Those Kruize-specific checks no longer exist.

## References

- [internal/plugin/registry.go](internal/plugin/registry.go)
- [ADR-0362](0362-parallel-run-cutover-fresh-database.md): native cutover context; it does not replace the retired registry-exclusivity mechanics.
