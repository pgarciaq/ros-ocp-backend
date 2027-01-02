# Plugin Enablement Guide

> **Last verified:** 2027-01-02

One page consolidating how plugins are compiled, enabled, inspected, and
governed. The configuration pages carry the exhaustive reference tables; this
guide is the narrative. For per-plugin detail see the
[Overview](index.md); for the full environment variable reference see
[Configuration Reference](../configuration.md).

## The three sets

Every deployment has three plugin sets, and conflating them is the most
common mistake:

1. **The catalog** — every plugin this source tree *can* compile
   (`plugin.KnownPlugins` in `internal/plugin/catalog.go`). Static, shipped
   with the code.
2. **The compiled-in set** — what a given binary *actually contains*
   (`plugin.All()`, the registry). Determined at build time; printed by
   `rosocp plugins` and logged at startup.
3. **The enabled set** — what runs *now*, after `ROS_ENABLED_PLUGINS` /
   `ROS_DISABLED_PLUGINS` filter the compiled-in set.

You can enable anything in the compiled-in set at runtime. You cannot enable
what was not compiled in — attempting it refuses startup (below).

## Compiling: build-time plugin sets

A bare `go build` / `make build` / `make docker-build` always produces the
**full** set — restriction is always a deliberate act:

```bash
# Minimal engine (container + namespace only)
make build PLUGINS=

# Minimal + VM + GPU
make build PLUGINS=vm,gpu
```

- **Tag spelling:** build tags replace hyphens with underscores
  (`ros_plugin_cluster_quota`); the `PLUGINS=` variable takes the normal
  registry spelling (`cluster-quota`) and validates against the catalog —
  an unknown name fails the build naming it, never a silently smaller binary.
- **The footgun:** a per-plugin tag without the `ros_plugins_minimal` base is
  a no-op — everything builds. Additions only pair with the base.
- **Dockerfile:** `--build-arg PLUGIN_TAGS=ros_plugins_minimal,ros_plugin_vm`
  (empty/unset = full). This is the universal interface: the fork's quay
  publish workflow, Konflux/Buildah (SaaS), and local `make docker-build`
  all consume it.
- **SaaS:** the Konflux pipeline declares `build-args`; the checked-in
  PipelineRuns pass an empty default (today's behavior). Choosing a SaaS
  set is a release-engineering values change, and the image and its env set
  must ship together.
- **Missing plugins are physically absent:** an excluded plugin's code is not
  in the binary, its routes are not mounted, its OpenAPI operations are not
  served, and its CSV types are not claimed. (The HCP ingest fallback is the
  one deliberate exception — see [hcp](hcp.md).)

## Enabling: runtime configuration

Against the compiled-in set, the env variables keep their existing meaning:

- `ROS_ENABLED_PLUGINS` — allowlist. Empty = all compiled-in plugins run.
  Non-empty = **only** listed plugins run.
- `ROS_DISABLED_PLUGINS` — denylist, applied only when the allowlist is empty.

Two startup gates protect against configuration drift:

- **Known-but-omitted names are fatal.** An allowlist entry naming a plugin
  that exists in the catalog but is not compiled into this binary refuses
  startup, listing every offender and pointing at `rosocp plugins`. A typo
  (`slox`) still only warns — typos are mistakes, build/config mismatches are
  deployment errors.
- **Retired names are fatal in either variable.** `slo` (fused into `hcp`)
  refuses startup rather than silently dropping its claims.

## Inspecting a binary

```bash
$ rosocp plugins
{"compiled_in":["container","gpu",...],"unavailable":["cluster-quota",...]}
```

- Works DB-less and Kafka-less, exits 0, and works under the very env whose
  fatal message recommends it.
- Startup logs the compiled-in set (`compiled_in_plugins`) once per boot.
- `/settings/capabilities` reports the compiled-in plugins with their term
  support (the API-facing view).
- **robne, the offline CLI, is registry-independent by design** — its
  `robne version` envelope table is always full and unaffected by build
  tags. Use `rosocp plugins` for a server binary's sets — or, from any
  host with podman or docker, `robne plugins --image <ref>` (or
  `--binary <path>`), with `--expect container,namespace,vm` to assert
  the set in one command.

## The incremental-only policy

Build sets and env sets only ever **gain** plugins. Rollback and
disaster-recovery restore require a **compatible build AND env set** — either
can shrink effective membership. Data written before a shrink is not adopted
or migrated:

- Core-owned history tables keep aging unconditionally.
- An omitted plugin's digest tables freeze while any retention provider is
  enabled (`container` and `namespace` both declare one, so this is every
  default build); only a zero-provider allowlist falls back to the generic
  core sweep (whose fixed list includes node and GPU digests).
- Decremental support (orphan adoption/cleanup) is
  [#1260](https://github.com/pgarciaq/ros-ocp-backend/issues/1260), not the
  supported path.

## Common workflows

**Add a plugin to a restricted deployment** (the only supported direction):
1. Build the new image including the plugin (`PLUGINS=` gains the name).
2. Update the deployment env to enable it at runtime if you use allowlists.
3. Ship image and env **together** — the omitted-name fatal makes any
   mismatch loud at boot instead of silently degraded.
4. Verify after rollout: `rosocp plugins` inside the image, or the startup
   log line.

**Verify a lab image before deploying:** run `/rosocp plugins` inside the
image and compare against the expected set (the fork's publish workflow does
exactly this, per architecture, before assembling the multi-arch manifest).
With the robne CLI installed, it is one command:
`robne plugins --image quay.io/…:<tag> --expect container,namespace,vm`
(or `--expect-tags "ros_plugins_minimal,ros_plugin_vm"` for the build-tag
form — the inspected binary is the validity oracle).

**Debug "plugin X will not enable":** the startup fatal names the offending
entries; `rosocp plugins` shows compiled-in vs unavailable; if the plugin is
`unavailable`, the image was built without it — rebuild with `PLUGINS`
including it (check the footgun above).

## Where the detail lives

- Environment variable reference: [Configuration Reference](../configuration.md)
  and [Operations: Configuration](../operations/configuration.md)
- Per-plugin traits, routes, retention: [Overview](index.md)
- Adding a new plugin (scaffold, import files, catalog): [Local Development](../development.md)
