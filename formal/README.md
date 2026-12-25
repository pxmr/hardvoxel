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

`formal/check.sh` runs TLC against both small configurations:

- `MC.cfg`: `Strategy = "rolling"`
- `MCRecreate.cfg`: `Strategy = "recreate"` (the default when a service has volumes)

## What the model covers

Each project has one service and one host. Deployment IDs are drawn from a
finite set. The model separates every external side effect into its own step so
crashes and partial failures can happen between any two steps. The checked
configurations use two projects, three deployment IDs, and TLC symmetry
reduction over deployment IDs; each check completes in a few seconds.

| Model concept | Code it represents |
| --- | --- |
| `Apply`, `Rollback` | `state.ApplyProject`, `state.CreateDeployment`, API conflict/serialization checks |
| `StartDeploy` | `UpdateDeployment(pending -> running)` |
| `StopOldForRecreate`, `Prepare` | pull, create, start, health check; recreate stops old first |
| `FailDeploy` | best-effort cleanup and restore in `Deploy`'s `fail` callback |
| `SwitchRoute`, `ReconcileRoutes` | `ingress.SetRoutes`, `collectRoutes`, `ComputeRoutes` |
| `Commit`, `CommitFail` | `SucceedDeployment` transaction and failure path |
| `RetireOld` | stopping/removing old containers after the new deployment commits |
| `Stop`, `Down` | stopping/removing containers, marking stopped, route reconcile |
| `Crash`, `Restart`, `Recover` | `MarkInterruptedDeployments`, `Recover`, startup `Reconcile` |

The model abstracts away image pulls/digests, secrets, health-check probe
timing, multi-service atomic overrides, all named volumes, pruning/retention,
and domain-conflict races. Those need separate models or tests.

## Invariants checked

- `TypeOK`
- `OnlyOneActivePerProject`: at most one pending/running deployment per project
- `CurrentIsSucceeded`: the current deployment pointer names a succeeded deployment
- `CurrentOwnedByProject`: the current deployment belongs to the project
- `UnusedHasNoOwner`: unused deployment slots have no owner, stage, or container
- `StoppedNotRouted`: a stopped project has no route
- `RecoveredProjectServes`: after recovery, a project that was serving has a running
  container for its current deployment
- `SettledRouteMatches`: a non-stopped project with no active deployment or cleanup
  is routed to its current running deployment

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
