# Hardvoxel formal model

Abstract TLA+ models of Hardvoxel's deploy, rollback, routing, crash recovery,
domain ownership, versioned secrets, previews/TTL cleanup, environment
resolution, and container hardening baseline. They model ordering and failure
boundaries between SQLite state, the container runtime, and Caddy; they do not
verify Docker, Podman, Caddy, SQLite, the kernel, or the Go compiler/runtime.

## Run

Requirements: Java 17 or newer, `curl`, and `sha256sum`.

```bash
make formal
# or
./formal/check.sh
```

`formal/run-tlc.sh` downloads the official TLA+ 1.8.0 `tla2tools.jar`,
verifies its SHA-256 checksum, and caches it at
`$XDG_CACHE_HOME/hardvoxel/tlaplus/` (default `~/.cache/hardvoxel/tlaplus/`).
The cached jar is checksum-verified on every run. No IDE or TLA+ Toolbox
installation is needed.

`formal/check.sh` runs TLC against these configurations:

- `MC.cfg`: two projects, one service, `Strategy = "rolling"`
- `MCRecreate.cfg`: two projects, one service, `Strategy = "recreate"`
- `MCMultiService.cfg`: two projects, two services, rolling
- `MCMultiServiceRecreate.cfg`: two projects, two services, recreate
- `MCLiveness.cfg`: rolling liveness, one project/two services
- `MCLivenessRecreate.cfg`: recreate liveness, one project/two services
- `MCLivenessMulti.cfg`: rolling liveness, two projects/two services
- `MCDomain.cfg`: structural domain ownership and Caddy route installation
- `MCSecrets.cfg`: versioned secrets, exact rollback, and removal
- `MCIsolation.cfg`: container hardening validation and rollback preservation
- `MCEnvironments.cfg`: environment resolution and project-scoped actions
- `MCPreviews.cfg`: preview lifecycle, secret copies, and source isolation
- `MCPreviewsLive.cfg`: preview TTL cleanup liveness
- `MCUpgrade.cfg`: installer transaction safety across crashes
- `MCUpgradeLive.cfg`: interrupted-upgrade recovery liveness

The core configurations use `Hardvoxel.tla`; the focused models use
`Domain.tla`, `Secrets.tla`, `Isolation.tla`, `Environments.tla`,
`Previews.tla`, and `Upgrade.tla`.

## What the model covers

The core model gives each project the same finite set of services, each with
its own route; deployment IDs are drawn from a finite set. It separates every
external side effect into its own step so crashes and partial failures can
happen between any two steps. Safety configs use TLC symmetry reduction over
deployment IDs; each completes in a few seconds. The liveness configs avoid
symmetry because TLC symmetry reduction is unsound for liveness checking.

| Model concept | Code it represents |
| --- | --- |
| `Apply`, `Rollback` | `state.ApplyProject`, `state.CreateDeployment`, API conflict/serialization checks |
| `StartDeploy` | `UpdateDeployment(pending -> running)` |
| `StopOldForRecreate`, `Prepare` | pull, create, start, health check per service; all services must prepare before routing |
| `FailDeploy` | best-effort cleanup and restore in `Deploy`'s `fail` callback |
| `SwitchRoute`, `ReconcileRoutes` | `ingress.SetRoutes`, `collectRoutes`, `ComputeRoutes`; routes switch all services together |
| `Commit`, `CommitFail` | `SucceedDeployment` transaction and failure path |
| `RetireOld` | stopping/removing old containers after the new deployment commits |
| `Prune` | pruning terminal non-current deployments after retention |
| `Stop`, `Down` | stopping/removing containers, marking stopped, route reconcile |
| `Crash`, `Restart`, `Recover` | `MarkInterruptedDeployments`, `Recover`, startup `Reconcile` |
| `Secrets.SetSecret`, `RemoveSecret` | content-addressed secret versions and project-local removal |
| `Secrets.Apply`, `CreateRollback`, `Complete*`, `FailDeploy` | deployment secret-version snapshots and rollback fail-closed behavior |
| `Isolation.Deploy`, `Rollback` | config validation, default process limit, baseline profile, and snapshot-preserving rollback |
| `Environments.Resolve`, `Apply`, `Stop` | overlay resolution into a concrete project/host and project-scoped operations |
| `Previews.CreatePreview`, `PreviewDeploy` | preview project creation, hostname derivation, and source-snapshot deployment |
| `Upgrade.BeginUpgrade`, `StageRelease`, `BackupState`, `SwitchRelease` | installer transaction journal, release staging, state backup, and switch |
| `Upgrade.Crash`, `RecoverRollback`, `RecoverCommitted` | interrupted-upgrade recovery and committed cleanup |
| `Previews.ExpirePreview`, `CleanupPreview`, `DeletePreview` | TTL expiry, explicit removal, and preview-only cleanup |

The models abstract away image pulls/digests, health-check probe timing,
optional per-service domains/ports, per-project differences in service sets,
named volumes, retention counts/age thresholds (pruning is modeled as a
nondeterministic terminal transition that protects `current`), actual secret
bytes/hash algorithms, environment deep-merge implementation, wall-clock TTL
arithmetic, and runtime CLI flag syntax. Those are covered by Go and e2e tests.
Domain conflicts are modeled in `Domain.tla` rather than `Hardvoxel.tla`.

## Invariants checked

### Core deploy model

- `TypeOK`
- `PreparedStages`: prepared-service sets match the deploy stage
- `PreparedRunning`: every prepared service has a running container
- `PrunedHasNoContainers`: pruned history has no container or in-flight state
- `OnlyOneActivePerProject`: at most one pending/running deployment per project
- `CurrentIsSucceeded`: the current deployment pointer names a succeeded deployment
- `CurrentOwnedByProject`: the current deployment belongs to the project
- `UnusedHasNoOwner`: unused deployment slots have no owner, stage, container, or prepared service
- `StoppedNotRouted`: a stopped project has no routes
- `RecoveredProjectServes`: after recovery, a project that was serving has a running
  container for every service of its current deployment
- `SettledRouteMatches`: a non-stopped project with no active deployment or cleanup
  is routed to its current running deployment for every service
- `AtomicServiceRoutes`: all routed services of a project point at the same deployment
- `QuiescentRoutesMatch`: with no active deployment, every non-stopped serving
  project's routes match its current running containers

### Secrets model (`Secrets.tla`)

- `TypeOK`
- `OnlyOneActivePerProject`
- `CurrentIsSucceeded`, `CurrentOwnedByProject`
- `SecretPointerAvailable`: current secret pointers name an available version
- `RemovedSecretHasNoVersions`: removing a secret removes every version
- `VersionsRecordedInRegistry`: available versions belong to the immutable registry
- `SnapshotsComplete`: every deployment has a full secret-version snapshot
- `SnapshotVersionsKnown`: every pinned version was created and never reused
- `RollbackPinsSourceSnapshot`: rollback snapshots equal their source snapshot

Temporal properties:

- `SnapshotsImmutable`: a deployment snapshot is written once and never rewritten
- `RollbackKeepsCurrentSecrets`: rollback completion/failure never changes current secret pointers

### Isolation model (`Isolation.tla`)

- `TypeOK`
- `CurrentOwnedByProject`, `CurrentSucceeded`
- `SnapshotBounds`: every snapshot's process limit is within `1..MaxPIDs`
- `AllContainersHardened`: every built container profile has `no-new-privileges`, drops all capabilities, adds only the baseline set, has no privileged/host mounts, and stays within the process limit
- `CurrentContainerHardened`: the current deployment is always hardened
- `DangerousCapabilitiesDropped`: dangerous capabilities such as `NET_RAW`, `NET_ADMIN`, and `SYS_ADMIN` are never added
- `NoNewPrivilegesAlways`: every built container has `no-new-privileges`
- `RollbackPreservesIsolation`: rollback rebuilds from the pinned snapshot's process limit and read-only choice

Temporal property:

- `UnsafeRequestsRejected`: only valid requests can create deployments

### Environments model (`Environments.tla`)

- `TypeOK`
- `RoutePointsToCurrent`: installed routes point at non-stopped current hosts
- `DistinctProjectHosts`: parallel projects cannot own the same current host
- `CurrentHostsRouted`: every non-stopped current project is routed at its host

Temporal properties:

- `ResolveOnlyChangesResolution`: environment loading changes no project state
- `ApplyOnlyTargetsResolvedProject`: applying an environment changes only its resolved project and routes
- `StopOnlyTargetsResolvedProject`: stopping an environment changes only its resolved project

### Previews model (`Previews.tla`)

- `TypeOK`
- `UnusedPreviewSlotClean`: preview slots without an owner have no containers, routes, secrets, expiry, or deploy state
- `PreviewSecretIsDetached`: an active preview keeps its copied source secret version even after source rotation
- `PreviewDeployingNotLive`: a deploying preview is not routed
- `PreviewNeedsSource`: a preview belongs to a source project
- `PreviewVersionRegistered`: preview version files belong to the immutable registry

Temporal properties:

- `SourceRotationPreservesPreviews`: source secret rotation does not rewrite preview secret copies
- `SourceStopPreservesPreviews`: stopping/downing the source leaves active preview state and secrets alone
- `PreviewCleanupFinishes` (liveness under `ProgressFairness`): every expired preview is eventually cleaned up

### Upgrade transaction model (`Upgrade.tla`)

- `TypeOK`
- `StoppedOnlyDuringTransaction`: the daemon is stopped only while a transaction journal exists
- `CandidateExistsForNew`: a new current release has a staged release directory
- `CaddyBackupTracksChange`: a Caddy backup exists only for the candidate Caddy binary
- `NewStateRequiresBackup`: candidate state can exist only after a completed state backup
- `NewDaemonRequiresBackup`: candidate daemon runs only with a state backup available
- `CommittedJournal`: a committed journal always names a healthy new release and backup
- `SettledOld`: with no journal, an old current release has old Caddy, state, and daemon
- `SettledNew`: with no journal, a new current release has new state/daemon and cleaned backups

Temporal property:

- `TransactionRecoveryConverges`: an idle installer with a non-empty journal eventually clears it

## Liveness properties checked

Under `LiveSpec` fairness (progress/cleanup actions weak-fair, recovery
strong-fair), checked on rolling, recreate, and two-project/two-service
configurations without symmetry reduction:

- `DeployFinishes`: every pending/running deployment eventually succeeds or fails
- `CleanupFinishes`: post-commit cleanup eventually completes
- `RecoveryConverges`: a restarted daemon eventually completes recovery

Under `Previews.tla` fairness, checked on two projects and two preview slots:

- `PreviewCleanupFinishes`: every expired preview eventually returns to an unused slot

Under `Upgrade.tla` recovery fairness, checked on the installer transaction state machine:

- `TransactionRecoveryConverges`: every interrupted transaction eventually reaches a settled state

## Domain ownership model (`Domain.tla`)

`Domain.tla` models projects, host claims, rollback snapshots, route locking,
and Caddy route installation. Checked invariants:

- `UniqueCaddyHosts`: no host is installed with two project routes
- `CaddyRoutesAreCurrent`: installed routes point only at non-stopped current deployments
- `PendingWellFormed`: an active deployment always has a host target
- `FirstClaimUnique`: two first-time projects cannot simultaneously hold the
  same pending host

The `APICheck` and `RouteCheck` constants support necessity experiments:

- `RouteCheck="off"` (with API checks on) violates `UniqueCaddyHosts`: duplicate
  host checks in `ComputeRoutes` are necessary even when API claims are
  serialized, because a visible current spec can hide a pending host change.
- `APICheck="off"` (with route checks on) violates `FirstClaimUnique` while
  `UniqueCaddyHosts` still holds: the API check is necessary for the documented
  conflict contract, while the route check is the last line of defense for Caddy.

## Secrets model

`Secrets.tla` models current secret pointers, project-local version sets, and
deployment snapshots. Setting a secret creates a version ID; removing a secret
clears its pointers and versions; deploying captures all current versions;
rollback copies the source deployment's map and only commits while every
pinned version is still available. Missing versions fail the deployment and
leave the current deployment unchanged. The model checks that snapshots are
written once, stay complete, and never mutate current secret storage.

## Isolation model

`Isolation.tla` models the config allowlist and runtime containment profile.
Representative requests include defaults, minimum/maximum values, out-of-range
limits, and unsafe runtime options; only valid requests reach deployment.
Every built profile is derived from the immutable deployment snapshot and
always includes `no-new-privileges`, `cap-drop ALL`, the minimal capability
baseline, no privileged/host mounts, and bounded process limits. Rollback
rebuilds from the source snapshot, preserving `read_only` and process-limit
choices. Actual Docker/Podman argument generation is checked by Go and e2e
tests.

## Environments model

Environment overlays are resolved client-side into a concrete project name and
host. `Environments.tla` models resolution as a valid choice of project/host,
applies and stops resolved targets, rejects host conflicts before mutation,
and uses transition properties to verify that operations touch only the
resolved project and its routes. Deep-merge semantics and CLI `--env` selection
are covered by Go tests.

## Previews model

Preview names occupy project slots separate from source projects. Creating a
preview requires a serving source, copies the source's current secret version
into an independent preview project, and starts a preview deployment. TTL
expiry is a nondeterministic transition; cleanup waits for in-flight deploys,
clears only the preview slot, and preserves preview secrets across source
rotations and source stop/down. Explicit removal cannot race an in-flight
preview deploy.

## Upgrade transaction model

`Upgrade.tla` models the durable installer journal and crash points around
release staging, optional Caddy replacement, daemon stop, state backup, release
switch, candidate start, health-gated commit, rollback, and post-commit
cleanup. Recovery from a committed journal finishes cleanup; recovery from any
uncommitted journal restores old Caddy/state/release and restarts the old
daemon. The model checks that no crash point leaves an unaudited mix of old
and new durable state.

## Findings

- The model found that retiring old containers before `SucceedDeployment`
  leaves no recoverable old container if the commit fails or the daemon crashes
  between those steps. `Deploy` now commits before retiring old containers, and
  `TestDeployCommitFailureKeepsOldContainer` covers the regression.
- The model found that another project's route rebuild could snapshot the
  pre-commit state during an active deployment and drop the in-flight route.
  Route switches and commits now hold the route lock together, and
  `Stop`/`Down` hold it while stopping containers and reconciling.
- The model found that rolling back a stopped project skipped its route because
  `CreateDeployment` did not clear `stopped_at`. `CreateDeployment` now clears
  it like `ApplyProject`, covered by `TestCreateDeploymentClearsStopped`.
- The feature-extension models checked secret versioning, previews/TTL cleanup,
  environments, and container isolation without finding new production
  counterexamples; they document and mechanically check the invariants added
  for those features.

## Notes and assumptions

- A feature-necessity audit is in `formal/necessity.md`.
- Planned model extensions and intentionally unmodeled areas are in `formal/BACKLOG.md`.
- `RouteLocked` in the model corresponds to holding `Deployer.routeMu` from
  route switch through `SucceedDeployment`; stop/down also hold it across their
  container and route updates.
- The model treats `fail`'s synchronous route reconcile as part of the failure
  action.
- Under `recreate`, the old container is stopped before the new one starts, so
  there is an intentional availability gap.
- The model treats route rebuilds as complete snapshots, matching
  `collectRoutes`/`ComputeRoutes`.
- Crashes may occur between any two actions; SQLite transactions are assumed
  atomic and durable, and adapter calls are assumed to either succeed or fail
  without corrupting unrelated state.
- Secret version IDs abstract immutable content-addressed files and their
  hashes; removing a secret deletes project-local version availability while
  deployment snapshots retain only the version IDs.
- Preview TTL expiration is nondeterministic rather than wall-clock arithmetic;
  preview cleanup mirrors `Deployer.Down`'s project lock by waiting for any
  in-flight preview deploy.
- The isolation model checks policy and snapshot preservation; it does not
  model kernel isolation or verify that Docker/Podman interpret every flag as
  intended.
- Environment overlay deep merge and validation remain pure Go functions; the
  model starts from a validated resolved project/host pair.
- The upgrade model abstracts atomic file writes, SQLite `VACUUM INTO`, and
  systemd command execution; crash recovery is represented by the next
  recovery action and the actual Go installer uses a persistent journal plus a
  boot recovery unit.
