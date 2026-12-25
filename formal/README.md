# Hardvoxel formal model

An abstract TLA+ model of Hardvoxel's deploy, rollback, routing, and crash
recovery protocol. It models the ordering and failure boundaries between
SQLite state, the container runtime, and Caddy; it does not verify Docker,
Podman, Caddy, SQLite, the kernel, or the Go compiler/runtime.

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

The TLA+ module for each configuration is `Hardvoxel.tla` except `MCDomain.cfg`,
which uses `Domain.tla`.

## What the model covers

Each project has the same finite set of services, each with its own route.
Deployment IDs are drawn from a finite set. The model separates every external
side effect into its own step so crashes and partial failures can happen
between any two steps. Safety configs use TLC symmetry reduction over
deployment IDs; each completes in a few seconds. The liveness config avoids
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

The model abstracts away image pulls/digests, secrets, health-check probe
timing, optional per-service domains/ports, per-project differences in service
sets, all named volumes, retention counts/age thresholds (pruning is modeled as
a nondeterministic terminal transition that protects `current`), and
domain-conflict races. Those need separate models or tests.

## Invariants checked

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

## Liveness properties checked

Under `LiveSpec` fairness (progress/cleanup actions weak-fair, recovery
strong-fair), checked on rolling, recreate, and two-project/two-service
configurations without symmetry reduction:

- `DeployFinishes`: every pending/running deployment eventually succeeds or fails
- `CleanupFinishes`: post-commit cleanup eventually completes
- `RecoveryConverges`: a restarted daemon eventually completes recovery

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

## Notes and assumptions

- A feature-necessity audit is in `formal/necessity.md`.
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
