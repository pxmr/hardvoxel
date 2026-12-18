# TODO

## Done

- [x] Config schema v1: domains, container ports, secrets, healthchecks, resources, strategies.
- [x] Daemon skeleton: loopback API, admin socket, SQLite state, systemd unit.
- [x] Bearer token creation, listing, revocation, hashing, scopes, expiry, and auth.
- [x] `GET /v1/health`, `POST apply`, project and deployment read endpoints.
- [x] Runtime adapter: `docker`/`podman` via `execFile`, JSON outputs, error mapping.
- [x] Deploy pipeline: pull, network, create, start, health gate, route set, remove old.
- [x] Rolling and recreate strategies.
- [x] Caddy ingress adapter: app route set by `@id`.
- [x] Caddy control-plane bootstrap, Linux service, and Unix-socket admin.
- [x] Boot-time route reconciliation from running containers.
- [x] Periodic route reconciliation for out-of-band restarts.
- [x] Secret file mounts, env secrets, and missing-secret validation.
- [x] HTTPS CLI: login, up, status, deployments, logs, server list, and local admin tokens.
- [x] Log streaming through the daemon.
- [x] Installer: pinned Hardvoxel/Caddy releases, checksums, users/dirs, systemd units, Caddy bootstrap, health checks.
- [x] Caddy end-to-end routing test: control plane and app host on local high ports.
- [x] Down, stop, and rollback: container/network removal, stopped state, snapshot rollback, and 404 fallback.
- [x] Request draining: old containers are stopped with a 10-second timeout before removal.
- [x] Failed-auth rate limiting and audit log, with `hardvoxel admin audit`.
- [x] Secrets CLI: set/list/rm over the local admin socket or `--ssh`, 0600 files, and audit events.
- [x] SELinux-safe secret mounts with private `:Z` relabeling.
- [x] Podman and CLI integration smoke tests.
- [x] Go system: `hardvoxel` and `hardvoxel-daemon` binaries, Go tests, release archives, and
      installer support for pinned Go releases.
- [x] Go CLI parity: login, up, status, deployments, logs, down, stop, rollback, server, secrets,
      admin tokens/audit/volumes, and the local Docker path.
- [x] Pure decision layer for container specs, routes, domain conflicts, and retention.
- [x] Caddy bootstrap profiles: production, Pebble, and internal CA.
- [x] Offline Pebble + Caddy ACME sandbox (`test/sandbox/run.sh`).

## v1 platform

- [x] Installer verification in a Debian 13 VM (`test/vm/`): fresh install, token creation,
      successful upgrade with Caddy kept running, failed-upgrade rollback with state restore, and
      uninstall/purge.
- [x] Fresh-server installer verification with real DNS and TLS.
- [x] Verify the route after activation.
- [x] Verify TLS issuance for the control plane and app hosts on a real domain.
- [x] Port-conflict detection for 80/443/8787 before install.
- [x] Published ports default to `127.0.0.1`; an explicit host address is kept.
- [x] Token rotation (`admin token rotate`) and expiry warnings.
- [x] Graceful shutdown drains in-flight deployments before closing state.
- [x] Global Caddy route assembly keeps other projects online during a deploy.
- [x] In-place upgrades: versioned releases, SQLite backup, `current` symlink, daemon-only restart,
      and automatic rollback.
- [x] Admin volume deletion, limited to volumes referenced by the project.
- [x] Crash recovery removes failed containers and restarts the last successful deployment.
- [x] Installer warns if full-disk encryption is not detected.
- [x] Remote `hardvoxel admin` over SSH verification against a real local sshd.
- [x] Deployment snapshots and rollback: a new current deployment from an older snapshot with
      recorded image digests.
- [x] Deployment retention and pruning: 10 deployments / 30 days.
- [x] Fresh-server installer verification.
- [x] Verify an upgrade from the previous release with live application traffic.
- [x] Tests: Go system tests, web tests, auth scopes, expiry, revocation, secret permissions, missing
      secrets, env fallback, rotation, rollback, installer checks, and a real Podman + Caddy
      integration script (`test/e2e.sh`).
- [x] Local integration coverage for Docker, private registry auth (`test/registry.sh`), SSH
      admin (`test/ssh-admin.sh`), and real Debian 13 VM install/upgrade (`test/vm/`).
- [x] CI runs Docker e2e, shellcheck, staticcheck, and govulncheck.
- [x] Single-source the docs page and its Markdown mirror.
- [x] Update the site and docs to describe the daemon, HTTPS control plane, and embedded ingress.

## v1.x

- [ ] Optional browser UI.
- [ ] Container isolation hardening for deploy tokens.
- [ ] Secret versioning for exact rollback.
- [ ] Encrypted backup archive for secrets.
- [ ] `secret rotate --restart`.
- [ ] `hardvoxel init`.
- [ ] Machine-readable JSON output for `status`.
- [ ] Environment management.
- [ ] Named-volume backup and restore.
- [ ] Access logs and metrics in the CLI.
- [ ] Preview deployments.
- [ ] Versioned docs.
- [ ] Dependency updates and release automation.

## Scalability

- [ ] Multi-server capacity pooling: agent, scheduler, state, networking, volumes.
- [ ] Global ingress and per-node routing.
- [ ] Failure handling and rescheduling.

## SEO launch (after v1)

- [ ] Remove the temporary `X-Robots-Tag: noindex` from `edge/sites/hardvoxel.caddyfile`; redeploy edge.
- [ ] Keep `noindex` on the 404 and error pages; verify they still emit it.
- [ ] Submit `sitemap.xml` to Google Search Console and Bing.
- [ ] Request indexing for `/` and `/docs`.
- [ ] Add inbound links and launch posts.

## Skip unless triggered

- [ ] Newsletter or email list. Use GitHub Releases/RSS.
- [ ] Discord or Matrix. GitHub Discussions is enough.
- [ ] Ads, affiliate links, or paid plans.
- [ ] i18n until there is demand.
- [ ] Hosted `*.hardvoxel.app` DNS/TLS service. Separate project; not a v1 dependency.
