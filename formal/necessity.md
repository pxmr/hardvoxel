# Hardvoxel feature-necessity audit

This audit asks a different question from the safety model in
`formal/Hardvoxel.tla`:

> Given the product requirements and the current failure model, is each
> mechanism necessary?

Necessity is relative to requirements and assumptions. A mechanism can be
required under the current environment model, optional under stronger
assumptions, or a product decision rather than a correctness requirement.

## Requirements baseline

The requirements are taken from `README.md`, `ARCHITECTURE.md`, `DESIGN.md`, and
the existing tests.

| ID | Requirement |
| --- | --- |
| R1 | A deploy starts the new version unrouted, health-checks it, then switches routes; failures keep the old version serving. |
| R2 | Rollback creates a new current deployment from an older snapshot. |
| R3 | Boot and crash recovery converge containers, state, and routes; interrupted deployments are cleaned up. |
| R4 | Domains are unique across active projects; overlapping claims are rejected or fail safely. |
| R5 | Stop stops containers and removes routes while keeping state; down removes containers and networks. |
| R6 | Secrets never appear in the spec, SQLite, routes, or logs; mounted copies are restricted. |
| R7 | HTTPS tokens carry `deploy`/`read` scopes; admin operations stay on the local socket; auth failures are rate-limited and audited. |
| R8 | Deployments are immutable records; pruning never removes the current deployment. |
| R9 | `--local` remains a direct-to-Docker development path. |
| R10 | Existing alpha configurations and alpha containers can migrate. |
| R11 | Upgrades replace only the daemon; failed upgrades roll back. |
| R12 | Docker and Podman remain supported through the runtime adapter. |

## Formal necessity experiments

Each experiment disables one mechanism in a copy of the TLA+ model and checks
the existing invariants with TLC.

| Experiment | Result | Interpretation |
| --- | --- | --- |
| Disable periodic `ReconcileRoutes` | All current invariants hold (`rolling`: 14,926 states generated, 5,681 distinct) | Not necessary for the modeled invariants when every action reconciles synchronously and Caddy is not externally drifted. |
| Disable fail-path route reconciliation in `FailDeploy` | `SettledRouteMatches` violated | Necessary: applying to a stopped/failed project can otherwise leave a running old container with no route. |
| Disable route clearing in `Stop` | `StoppedNotRouted` violated | Necessary. |
| Disable restarting the current container in `Recover` | `RecoveredProjectServes` violated | Necessary for crash recovery under recreate/stopped states. |
| Disable route repair in `Recover` | `SettledRouteMatches` violated | Necessary after crashes between route switch and commit. |

Previously documented counterexamples:

- Retiring old containers before `SucceedDeployment`: loses the recoverable old
  container if the commit fails or the process crashes.
- Route rebuild without holding the route lock across switch and commit: another
  project can drop the in-flight route.
- Rollback without clearing `stopped_at`: routes are skipped for the rolled-back
  project.

## Mechanism classification

### Necessary under the current failure model

- Commit before retiring old containers.
- Route lock held across route switch and `SucceedDeployment`.
- `Stop`/`Down` holding the route lock across container/state/route updates.
- Rollback clearing `stopped_at`.
- Synchronous route reconciliation on failure.
- Startup interruption marking, `Recover`, and route reconciliation.
- Per-project serialization (`ensureNoActiveDeployment` and project locks).
- Deployment snapshots/history for rollback and retention protection for the
  current deployment.

### Defense-in-depth or assumption-dependent

- **Periodic route reconciliation:** unnecessary if every control-plane action
  is the only writer to Caddy and failure reconciliation never fails. It is
  still useful for external Caddy drift, missed failure reconciliation, and
  operational repair. Keep it, but treat it as a recovery backstop rather than
  a deployment-safety mechanism. `TestReconcileRestoresDriftedRoutes` covers
  the deployer-level repair; the e2e suite still runs with
  `--reconcile-interval 0`.
- **Domain-conflict checks in both the API and `ComputeRoutes`:** the API check
  provides the documented `409` and is serialized with project/rollback
  creation via `Handler.domainMu`; the route-builder check remains a safety
  backstop. `Domain.tla` confirms both are necessary: disabling route checks
  lets consecutive pending/current claims violate unique Caddy hosts, while
  disabling API checks violates the first-claim contract even though route
  checks still protect Caddy.
- **Container labels and state reconstruction hints:** useful after state loss
  or partial crashes; `TestDeployReapplyAfterStateLossRemovesOrphanContainer`
  verifies that reapplying a spec adopts/removes orphaned containers and
  replaces stale Caddy routes.

### Product-contract features, not removable for safety reasons

- Secret files/mounts and token scopes/admin socket separation.
- Audit log and retention (`10,000` rows or `90` days).
- Rate limiting for invalid tokens.
- Health checks and health-check timeouts.
- Per-project networks, aliases, and loopback-published ports.
- `recreate` strategy for services with volumes/conflicting ports; `rolling`
  relies on stopping old containers only after the route switch.
- Upgrader and installer rollback behavior.
- Runtime adapter parity for Docker and Podman.
- `stop` versus `down` semantics.

## Product decisions and operational settings

1. **Alpha migration path**
   - Code: legacy container detection in `internal/deployer/deployer.go`
     (`hardvoxel.deployment` label absence) and alpha config compatibility.
   - Tests: `TestDeployStopsLegacyAlphaContainerBeforeCreate`,
     `TestParseAlphaConfig`; the e2e `alpha.json` fixture uses the current
     schema, not the alpha schema.
   - If backward compatibility with alpha installs is still promised, keep it.
     If not, this can be removed together with the migration docs and tests.

2. **`--local` direct Docker path**
   - Code: `internal/cli/local.go` and local-mode config validation.
   - It is documented for local development and now has CLI execution tests with
     a fake runner.
   - Keep if local development is part of the product; otherwise it remains a
     self-contained removal candidate.

3. **Deployment retention settings**
   - Defaults are 10 deployments / 30 days, now exposed as
     `--retention-keep` and `--retention-days`. Keep; this is operational
     tuning rather than a removal candidate.

4. **Recreate vs rolling strategies**
   - Recreate is required for volume and port constraints; removing it would
     reject or break supported specs. Keep unless those specs are dropped.

## Recommendations

- Do not remove any mechanism listed as necessary under the current failure
  model.
- Keep periodic route reconciliation as a backstop; add daemon-level drift/fault
  injection only if the background ticker is meant to be relied on.
- Start with the product decisions on the alpha migration path and `--local`
  before deleting them; see the coverage/dead-code pass below for code-level
  findings.

## Follow-up evidence added

- `TestConcurrentApplyDomainConflict` verifies that two concurrent applies for
  the same domain produce one `202` and one `409`; `Handler.domainMu` serializes
  the conflict check with project/rollback creation.
- `TestDeployReapplyAfterStateLossRemovesOrphanContainer` verifies reapply with
  pre-existing labeled containers and stale routes.
- `TestReconcileRestoresDriftedRoutes` verifies route repair when Caddy has
  out-of-band stale routes.
- Extended the TLA+ model to multi-service projects with atomic all-service
  route switching and added fairness-checked liveness properties
  (`DeployFinishes`, `CleanupFinishes`, `RecoveryConverges`).
- Added daemon-level periodic reconcile tests, including retry after a Caddy
  failure, plus deploy route-failure and startup-recovery sequence tests.
- Extended the TLA+ model to pruning with current-deployment protection, and
  added `TestPrunePreservesCurrentDeployment`.
- Added `Domain.tla` with necessity toggles, proving that route duplicate
  checks are needed for unique Caddy hosts and API checks are needed for the
  first-claim conflict contract.
- Added `--local` CLI execution tests and an e2e check that a pre-existing
  alpha-labeled container is removed by a daemon deploy.
- Exposed `--retention-keep` and `--retention-days` on the daemon with flag
  validation tests and daemon `New`/`Close` lifecycle coverage.
- Added CLI remote command tests (`up`, `status`, `deployments`, `logs`, `down`,
  `stop`, `rollback`, local admin/secret commands) and daemon `Start`/`Close`
  lifecycle coverage.
- Added security tests for secret copy cleanup on failed deploy/down/recovery,
  admin socket `0660` permissions, and token plaintext/revocation/expiry behavior.
- Added recreate and two-project/two-service liveness model configurations.

## Coverage and dead-code pass

- `deadcode ./...` reported two unreachable exported helpers:
  - `Daemon.String`
  - `decision.StripContainerName`
  Both were removed; the tool now reports no unreachable functions.
- Added `TestRollbackAndDomainConflict`, covering API rollback creation and
  rollback domain-conflict rejection; API coverage increased from 43.5% to 49.5%.
- Package statement coverage after the pass:
  - `decision`: 89.7%
  - `auth`: 81.8%
  - `ingress`: 73.8%
  - `config`: 71.2%
  - `state`: 67.3%
  - `secrets`: 64.6%
  - `runtime`: 52.9%
  - `deployer`: 51.5%
  - `api`: 49.5%
  - `cli`: 58.3%, `daemon`: 71.2%
  - `cmd/hardvoxel-daemon`: 54.3%
  - `cmd/hardvoxel`: 0% unit coverage, covered by e2e/installer tests
- Remaining unit-coverage gaps are mostly real runtime CLI parsing, interactive
  prompt input, and the `cmd/hardvoxel` entry point; no additional dead
  production code was found.
