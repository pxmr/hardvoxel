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
a local daemon and an embedded Caddy ingress.

## v1: single-server platform

- [ ] Migration from the alpha `hardvoxel.json` workflow.
- [ ] First tagged release.

## v1.x

- [ ] Optional browser UI.
- [ ] Engine API runtime adapter if events, performance, or remote engines justify it.
- [ ] Container isolation hardening for deploy tokens.
- [ ] Secret versioning for exact rollback.
- [ ] Encrypted backup archive for secrets.
- [ ] `secret rotate --restart`.
- [ ] `hardvoxel init` to generate a starter config.
- [ ] Machine-readable JSON output for `status`.
- [ ] Environment management.
- [ ] Named-volume backup and restore.
- [ ] Access logs and metrics in the CLI.
- [ ] Preview deployments.
- [ ] Versioned docs.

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
