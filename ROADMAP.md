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

- [x] Go daemon and CLI, replacing the Node system.
- [x] Offline Pebble + Caddy ACME sandbox for certificate-flow testing.
- [x] Local Docker, private-registry auth, and SSH admin integration tests.
- [x] CI Docker e2e, shellcheck, staticcheck, and govulncheck.
- [x] Single-source the docs page and Markdown mirror.
- [x] Daemon behind Caddy with an HTTPS API, a local admin socket, and SQLite state.
- [x] Bearer-token creation, hashing, `deploy`/`read` scopes, expiry, revocation, and auth.
- [x] Rate limiting and audit log.
- [x] Token rotation and expiry warnings.
- [x] Token management over the local admin socket.
- [x] Caddy ingress adapter for app routes.
- [x] Caddy supervisor, bootstrap config, Unix-socket admin, and static control-plane route.
- [x] Boot-time route reconciliation from running containers.
- [x] Periodic route reconciliation for out-of-band restarts.
- [x] Verify TLS issuance for the control plane and app hosts on a real domain.
- [x] Verify the route after activation.
- [x] Request draining before old container removal.
- [x] Runtime adapter for Docker and Podman.
- [x] Project-scoped secret files with values kept out of the spec and SQLite.
- [x] Read-only secret mounts with per-container UID/GID; explicit environment fallback.
- [x] `hardvoxel secret set/list/rm` over SSH admin.
- [x] Secret validation before deploy.
- [x] Published ports default to `127.0.0.1`.
- [x] Health-gated rolling and recreate deploys.
- [x] CLI over HTTPS: `login`, `up`, `status`, `deployments`, `logs`, `down`, `rollback`, `server`,
      and local admin tokens.
- [x] Remote admin over SSH on a real VPS.
- [x] Deployment snapshots and rollback.
- [x] Deployment retention and pruning.
- [x] Admin volume deletion for referenced volumes.
- [x] Crash recovery for interrupted deployments.
- [x] Installer script: pinned Hardvoxel/Caddy releases, systemd units, Caddy bootstrap, and service checks.
- [x] In-place upgrades: versioned releases, state backup, daemon-only restart, and rollback.
- [x] Installer verified in a Debian 13 VM, including rollback (`test/vm/`).
- [x] Fresh-server installer verification with real DNS and TLS.
- [x] In-place upgrade verified from the previous release with live application traffic.
- [ ] Migration from the alpha `hardvoxel.json` workflow.
- [x] Docs and site content for the v1 preview.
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
