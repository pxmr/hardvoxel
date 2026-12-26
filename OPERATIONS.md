# Operations checklist

Hardvoxel v0.1 is a single-server appliance. Use this checklist when running personal
or public projects on it; it separates operator responsibilities from software guarantees.

## Host

- [ ] Dedicated Linux server with rootful Docker Engine or rootful Podman.
- [ ] Full-disk encryption enabled for the host; the installer warns when it cannot detect LUKS.
- [ ] Only required ports exposed: SSH, 80, 443, and any intentionally public app ports.
- [ ] CPU, memory, PIDs, and named-volume usage planned for the server's capacity.
- [ ] Host, kernel, Docker/Podman, Caddy, and Hardvoxel upgrades on a defined maintenance cadence.

## Backups and recovery

- [ ] Encrypted offsite backups of SQLite state and secrets using `hardvoxel backup --include-secrets`.
- [ ] Backups of named volumes through `hardvoxel admin volume backup`.
- [ ] Named volumes are project-unique; do not point two projects at the same volume name.
- [ ] Backup retention and storage separate from the server.
- [ ] Periodic restore drills into a non-production host or temporary state directory.
- [ ] At least one pre-upgrade backup retained; Hardvoxel upgrades also snapshot state automatically.
- [ ] If a host outage interrupted an upgrade, boot recovery runs automatically; `sudo hardvoxel system recover` can complete recovery manually.

## Access and secrets

- [ ] Deploy and read tokens are scoped, stored safely, and rotated or revoked when no longer needed.
- [ ] Admin access uses local socket permissions or SSH; SSH keys are protected and rotated.
- [ ] Deploy tokens are treated as high-trust credentials because they can run prebuilt containers.
- [ ] Secrets are set over the local admin socket or SSH and never committed to project repositories.

## Deployment safety

- [ ] Services that need no downtime use health checks and `strategy: rolling`.
- [ ] Services with volumes or `strategy: recreate` accept the brief replacement gap.
- [ ] App domains and the control-plane hostname resolve to the server before relying on TLS.
- [ ] A failed deployment keeps the previous deployment serving; verify rollback behavior when changing stateful services.

## Monitoring

- [ ] External uptime checks for the control hostname and every public app hostname.
- [ ] Certificate expiry monitoring or ACME alerts.
- [ ] Disk, memory, CPU, and container health monitoring.
- [ ] Collection of daemon, Caddy, and container logs where needed.
- [ ] Regular review of `hardvoxel admin audit`, deployment status, and container logs.
- [ ] External backup scheduler calls the Hardvoxel backup primitives and stores artifacts offsite.

## Risk acceptance

- [ ] The single server is a single point of failure; host or disk loss requires rebuild and restore.
- [ ] Caddy binary upgrades briefly interrupt ingress; normal daemon upgrades do not restart apps.
- [ ] Rootful Docker/Podman means the daemon and runtime socket are root-equivalent.
- [ ] Container hardening reduces host exposure but does not make untrusted images or deploy tokens safe.
