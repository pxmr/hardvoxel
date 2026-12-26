# Roadmap

Hardvoxel is an open-source project. This roadmap covers the software and community only.

No hosted service is offered by this project. There is no pricing, paid plan, or support
commitment.

Hardvoxel is currently a one-person project. Decisions are made in the open in GitHub issues
and discussions.

## Current state

The system is Go: one `hardvoxel` binary and one `hardvoxel-daemon` binary. The public site is a
separate React/TanStack Start app. The daemon adds SQLite state, the HTTPS control plane, embedded
Caddy, secrets, rollback, and in-place upgrades. Multi-server pooling is later.

The architecture is described in [ARCHITECTURE.md](ARCHITECTURE.md): a single-server appliance with
a local daemon and an embedded Caddy ingress. The first tagged release is `v0.1.0`.

## v1.x

The CLI and HTTPS API remain the supported interface. The optional browser UI is deferred and not planned for the current milestone.

### Production readiness

- [x] Versioning, release, and migration policy in VERSIONING.md with contract tests for the config schema, HTTPS API scopes and admin boundary, state schema, and core CLI.
- [ ] Final v1 contract freeze and migration guarantee sign-off after remaining v1.x hardening.
- [ ] Graceful or zero-downtime Caddy binary upgrade path.
- [ ] Further deploy-token restrictions if the threat model requires them.
- [ ] Explicit resource governance/bounds review for host safety.

### Deferred

- [ ] Browser UI.

## Outside core

These are built on Hardvoxel primitives or handled operationally, not inside the core:
backup schedules/retention/offsite storage, monitoring/alerting stacks, dashboards,
log shipping, rootless runtime support, multi-tenant isolation, and automatic upgrades.
See [CORE.md](CORE.md).

## v2: capacity pool

- [ ] An agent on each server.
- [ ] A control plane and scheduler across machines.
- [ ] One pool of memory, CPU, and storage.
- [ ] Global ingress in front of per-node proxies.
- [ ] Failure handling and rescheduling.

## Not in scope

- Building images or a build pipeline.
- Managing a Kubernetes cluster.
- A hosted service, paid support, or an SLA.
- Running alongside or configuring another reverse proxy. Hardvoxel is the ingress.
- A hosted DNS or wildcard-certificate service.
