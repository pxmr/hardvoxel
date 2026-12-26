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

- [ ] Rootless Docker/Podman runtime support.
- [ ] Scheduled encrypted backups for state, secrets, and named volumes.
- [ ] Backup retention and restore-verification workflow.
- [ ] Resource governance defaults and limits for CPU, memory, and PIDs.
- [ ] Metrics and alerting export for external monitoring systems.
- [ ] Stable v1 config schema and API contract with migration guarantees.
- [ ] Release and versioning policy suitable for production upgrades.
- [ ] Graceful or zero-downtime Caddy binary upgrade path.
- [ ] Further deploy-token restrictions if the threat model requires them.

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
