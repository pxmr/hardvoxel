# Hardvoxel core contract and design principles

Hardvoxel is a compact single-server appliance for running prebuilt OCI images.
It is not a framework, control plane suite, or hosting platform. The core is
intentionally small: it should do a precise set of things correctly and expose
clean primitives that other tools can build on.

**Core owns mechanisms that must be correct. External tools own policies and
workflows built on those mechanisms.**

## Design principles

- One dedicated Linux server, one operator, rootful Docker/Podman.
- Prebuilt OCI images only; no build pipeline.
- Application traffic does not depend on the daemon once routes are installed.
- Health-gated deploys: prepare unrouted, check health, switch route atomically.
- Rollback is a new deployment from an immutable snapshot.
- SQLite is the only database; secrets are root-owned files outside SQLite.
- Persistent state machines have explicit failure and crash recovery.
- Public primitives are small and composable: files, tar streams, CLI JSON,
  local admin socket, and HTTPS API.
- Core scope is decided by the inclusion gate below, not by convenience,
  completeness, or what an implementation makes easy.
- No schedulers, dashboards, hosted storage, accounts, plugin runtime, or UI
  inside the core.

## Supported application shape

Hardvoxel is deliberately not Docker Compose or a general reverse proxy. The
supported shape is narrow so the core stays predictable:

- Long-running services from prebuilt OCI images. No builds, one-shot jobs,
  schedulers, or Compose `command`/`init`/`depends_on`/`env_file` semantics.
- One hostname per service, routed to one container port. No path rules,
  redirects, custom headers, `forward_auth` gates, static-file hosting, custom
  Caddy config, or wildcard/on-demand TLS.
- HTTP healthchecks plus image `HEALTHCHECK`; no arbitrary command
  healthchecks.
- Secrets are root-owned files mounted read-only at `/run/secrets/<name>`, or
  explicitly exposed with `env_from_secrets` (visible in `docker inspect`).
  There is no environment interpolation or custom secret mount target.
- Server targets reject bind mounts. Named volumes use explicit
  `name:/path` entries; names are runtime-global but may be claimed by only one
  project at a time.
- One private network per project with stable aliases
  `hv-<project>-<service>`. No cross-project service DNS.
- `uid`/`gid` set secret-copy ownership, not a container user override.
- Container names are deployment-specific; use Hardvoxel labels, the CLI, or
  the HTTPS API instead of fixed names.
- External CI, schedulers, backups, monitoring, log collection, and restore
  drills compose over the public primitives.

## Core inclusion gate

A feature belongs in the core only when it protects the core contract itself.
The exact moment of inclusion is when an invariant cannot be maintained through
existing public primitives without weakening correctness or reaching into
private core state. The response is then the smallest primitive needed to close
that gap, never the whole surrounding workflow.

The gate and its design constraints are mechanically modeled in
[`formal/Core.tla`](formal/Core.tla) with baseline and expected-violation
configurations run by `make formal`.

Before anything is added to the core, it must pass **every** one of these checks:

1. **It protects a core invariant.** It is directly required for safe deploy,
   atomic route switching, rollback, secret confidentiality/version pinning,
   durable state consistency, crash recovery, or host install/upgrade safety.
   If the system remains correct without it, it is outside the core.
2. **It cannot be safely composed from existing public primitives.** If it can
   be built using the HTTPS API, CLI JSON, admin socket, files, tar streams,
   container logs, or native Caddy/runtime APIs without private access or
   bypassing invariants, it stays outside.
3. **It requires atomic coupling with core state.** If it only works correctly
   when sharing a transaction, lock, or state-machine transition with
   deployments, routes, secrets, installer recovery, or SQLite state, it may
   belong in the core. If it can observe or call the core asynchronously, it
   belongs outside.
4. **Its lifecycle is bounded and recoverable.** Any new durable state,
   background loop, timer, namespace, or cleanup process must have explicit
   crash/restart behavior and be small enough to specify and test. A second
   long-running lifecycle or policy engine belongs outside unless a narrowly
   defined primitive is unavoidable.
5. **It preserves the trust boundary rather than widening it.** Changes to
   authentication, host privileges, secret exposure, or runtime isolation are
   core work only when they cannot be done externally. Workflows over
   already-authorized primitives are composition.

Any one failure means the feature is outside the core. Common out-of-scope
triggers:

- A workflow over existing primitives.
- Scheduling, retention, notification, offsite storage, or reporting policy.
- A new namespace, lifecycle, or background controller not required for
  deploy, rollback, security, recovery, or host safety.
- Dashboards, log shipping, metrics export, or alerting.
- Alternative runtimes, tenancy models, release policies, or UI surfaces.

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

Release compatibility, artifact, and upgrade/downgrade guarantees are defined in
[VERSIONING.md](VERSIONING.md). The core contract is:

- `hardvoxel.json` schema version 1 and documented validation behavior.
- Deployment snapshots, statuses, rollback, and secret-version pinning.
- Secret file layout, permissions, version layout, and redaction rules.
- State schema migration order and forward-only guarantees.
- Admin socket operations and HTTPS API routes/scopes/error statuses.
- Engine API / CLI runtime boundary and runtime-agnostic container behavior.
- Installer layout, release switching, state backup, transaction journal, and
  boot recovery behavior.
- TLA+ model configurations under `formal/`.

## Review rule

Every proposed core addition should be checked against the inclusion gate and
the stable contract above. If it belongs outside the core, define or reuse the
smallest public primitive that lets external tooling compose it instead.
