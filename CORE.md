# Hardvoxel core contract

Hardvoxel is a compact single-server appliance for running prebuilt OCI images.
It is not a framework, control plane suite, or hosting platform. The core is
intentionally small: it should do a precise set of things correctly and expose
clean primitives that other tools can build on.

## Principles

- One dedicated Linux server, one operator, rootful Docker/Podman.
- Prebuilt OCI images only; no build pipeline.
- Application traffic does not depend on the daemon once routes are installed.
- Health-gated deploys: prepare unrouted, check health, switch route atomically.
- Rollback is a new deployment from an immutable snapshot.
- SQLite is the only database; secrets are root-owned files outside SQLite.
- Persistent state machines have explicit failure and crash recovery.
- Public primitives are small and composable: files, tar streams, CLI JSON,
  local admin socket, and HTTPS API.
- No schedulers, dashboards, hosted storage, accounts, plugin runtime, or UI
  inside the core.

## Core responsibilities

Hardvoxel owns:

- `hardvoxel.json` validation and environment overlay resolution.
- Container pull/create/start/stop/remove through the Engine API or CLI fallback.
- Per-project networks, loopback ingress ports, health gates, and rolling or
  recreate replacement.
- Caddy route management, domain uniqueness, TLS profiles, and route recovery.
- Immutable deployment history, pruning, rollback, and exact secret-version snapshots.
- Secret storage, versioning, rotation, read-only mounts, and file permissions.
- Scoped HTTPS tokens, local-only admin operations, audit log, and rate limiting.
- Container hardening defaults and dangerous-option rejection.
- SQLite migrations and crash-safe state recovery.
- The embedded local development node.
- Installer, upgrade transaction journal, rollback, and boot recovery.
- A thin bootstrap script plus the root-only `hardvoxel system` installer.

## Core primitives kept for composition

These are deliberately small primitives rather than end-user workflows:

- `hardvoxel backup` / `restore` for consistent SQLite state and encrypted
  state+secret archives.
- Named-volume tar backup/restore through the local admin surface.
- `hardvoxel logs <service>` for container log access.
- `hardvoxel admin audit` and token/volume administration.
- Metrics/status data via the standard runtime and Caddy facilities; external
  tools own scraping, dashboards, and alerting.
- Plain files and stable JSON/tar formats so external schedulers, backup tools,
  and monitoring can compose without embedding into Hardvoxel.

## Audit decisions

| Area | Decision | Boundary |
| --- | --- | --- |
| Config schema and environment overlays | Keep | Overlays resolve to a concrete project/spec before deployment; no runtime environment layer. |
| Deployer, health gates, routing, rollback | Keep | Core contract. |
| Secrets and version pinning | Keep | Core security and rollback contract. |
| SQLite state and migrations | Keep | Only database; durable contract. |
| Runtime adapter and container hardening | Keep | Engine API preferred, CLI fallback, rootful only. |
| Installer and upgrade transactions | Keep | Host safety and recovery contract. |
| Local development node | Keep | Thin embedded node using the same API/state/deployer. |
| State/secret backup archives and volume tar backup/restore | Keep as primitives | Manual CLI/admin primitives only; scheduling, retention, and offsite storage stay external. |
| Container `logs` and status commands | Keep | Direct diagnosis primitives. |
| Previews and TTL cleanup | Remove | Workflow-level feature with extra state, secret-copying, and lifecycle surface; can be composed externally. |
| Caddy access-log and runtime-metrics endpoints | Remove | Observability belongs to external log/metric pipelines; Caddy/runtime still emit them. |
| Browser UI | Defer | CLI and HTTPS API are the supported interface. |

## Removed from core

### Previews

Preview deployments were removed from the core.

Why: previews introduced a second dynamic project namespace, secret copying,
TTL state, cleanup scheduling, and a separate lifecycle not required for the
core deploy/rollback/security contract. A preview workflow can be built on top
using the HTTPS API and admin primitives if needed.

### Access logs and metrics endpoints

The `access-logs` and `metrics` CLI commands and API endpoints were removed.

Why: they are observability product surfaces over Caddy/runtime logs and stats,
not deploy/routing primitives. Operators can collect Caddy logs and runtime
metrics with external tools. Container `logs` remains because it is a direct
development and failure-diagnosis primitive.

The Caddy access-log writer configuration and daemon `--access-log` flag were
removed with this feature. Schema migration version 6 drops the preview table.

## Deferred or outside the core

- Browser UI.
- Scheduled backups, offsite storage, backup retention policy, and restore drills.
- Dashboards, alerting, metrics export, and log shipping.
- Rootless Docker/Podman support; the current contract is rootful runtime only.
- Multi-tenant/untrusted deployer isolation beyond the documented hardening baseline.
- Multi-server capacity pooling and global ingress (v2 architecture).
- Automatic upgrades.
- Builds, Kubernetes integration, hosted DNS, or hosted services.

## Stable contract to protect

The core contract is:

- `hardvoxel.json` schema version 1 and documented validation behavior.
- Deployment snapshots, statuses, rollback, and secret-version pinning.
- Secret file layout, permissions, version layout, and redaction rules.
- State schema migration order and forward-only guarantees.
- Admin socket operations and HTTPS API routes/scopes/error statuses.
- Engine API / CLI runtime boundary and runtime-agnostic container behavior.
- Installer layout, release switching, state backup, transaction journal, and
  boot recovery behavior.
- TLA+ model configurations under `formal/`.

## Change rule

Before adding anything to the core, answer:

1. Does it protect deploy, rollback, routing, secrets, state, recovery, or host safety?
2. Is it a primitive that external tools can compose, rather than a workflow?
3. Does it add durable state, a scheduler, a security boundary, or a migration
   burden? If yes, it belongs outside core unless explicitly justified.
4. Can it be specified and tested precisely enough to keep the core compact?
