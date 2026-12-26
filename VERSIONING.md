# Hardvoxel versioning and release policy

Hardvoxel is a single-server appliance. Releases are explicit operator actions:
there is no auto-update channel, and the installer is the updater.

This policy defines what a release promises, how upgrades work, and when a
contract may change. The core scope itself is defined in [CORE.md](CORE.md).

## Version format

- Releases use semantic versions: `MAJOR.MINOR.PATCH`.
- Git tags are prefixed with `v`, for example `v1.2.3`.
- Binaries report the version without the tag prefix, for example `1.2.3`.
- Documentation snapshots are addressed by version, for example `/docs/v0.1.0`.
- `MAJOR = 0` marks preview releases. Before `1.0.0`, minor releases may change
  contracts when necessary; release notes must call out the change and the
  migration path. Patch releases fix defects and do not intentionally break
  documented contracts.
- From `1.0.0`, breaking a documented contract requires a new major version.

## Release artifacts

A release tag publishes Linux archives for `amd64` and `arm64`:

```text
hardvoxel_<version>_linux_<arch>.tar.gz
hardvoxel_<version>_linux_<arch>.tar.gz.sha256
```

Each archive contains `hardvoxel`, `hardvoxel-daemon`, and the matching `deploy/`
assets. The bootstrap script downloads the archive and verifies its SHA-256
using the release `.sha256` asset, or `HARDVOXEL_SHA256` when explicitly set.
The installer verifies the pinned Caddy release separately.

Release artifacts are built from a tagged commit with the release workflow. The
release checklist is:

- CI is green on the tagged commit.
- `make test`, `bun test web/tests`, `bun run check`, `bun run lint`, and
  `bun run format:check` pass.
- `make formal` passes when the formal models changed.
- `make e2e` passes when deploy, runtime, ingress, or installer behavior changed.
- Contract tests pass and `VERSIONING.md` / protocol docs match any intentional
  contract change.
- `make release VERSION=<version>` produces archives and checksums.
- Release notes list breaking changes, required actions, and pre-1.0 contract
  changes.

## Compatibility contract

### Config schema

`hardvoxel.json` has an explicit schema `version`. Version 1 accepts the
documented fields and rejects unknown fields. Within a major release:

- Existing valid v1 documents continue to validate and deploy with the same
  meaning.
- New optional fields may be added in minor releases; a config using a new field
  requires a release that knows it, and older releases reject it.
- Renames, removals, default changes, and validation changes that reject
  previously accepted documents require a schema version bump and release notes.

### HTTPS API and local admin surface

- Routes, methods, scopes, and error status semantics under `/v1/` are stable
  within a major release.
- Additive response fields and new optional request fields may appear in minor
  releases. Clients must ignore unknown response fields.
- Errors use the JSON envelope `{"error": "..."}`. Status codes keep their
  documented meanings.
- Breaking an existing endpoint requires a new API version and a major release.
- The local admin socket is a trusted local interface. Its operations are part
  of the contract, but it is not exposed over HTTPS and requires filesystem
  access or SSH.
- CLI human-readable text is not a stable machine interface. Scripts should use
  the HTTPS API or documented JSON output.

### State database

- The SQLite schema is internal and forward-only. The daemon migrates older
  schemas on startup.
- A newer schema is refused by an older binary. In-place downgrade after a
  schema migration is not supported; the pre-upgrade SQLite backup is the
  rollback boundary.
- Migrations preserve project, deployment, token, and audit history, and the
  state schema version advances intentionally with each migration.

### Installer layout

- Releases live under `/opt/hardvoxel/releases/<version>-<timestamp>` and
  `/opt/hardvoxel/current` is the atomic active symlink.
- State lives under `/var/lib/hardvoxel`, configuration under `/etc/hardvoxel`,
  and systemd units expose `hardvoxel-daemon.service`,
  `hardvoxel-caddy.service`, and `hardvoxel-recover.service`.
- The installer keeps the release and state backup needed for automatic
  rollback and boot recovery. Upgrade transactions are journaled and recovered
  on the next installer run or boot.

## Upgrades and downgrades

- Upgrading any earlier official release using the current installer layout to a newer release
  is supported through `install.sh --upgrade` with a pinned version.
- Before switching releases, the installer backs up SQLite. It then switches
  `current`, restarts only the daemon, and waits for `/v1/health`.
- If the new daemon fails to become healthy, the installer restores the previous
  release and the state backup. An interrupted upgrade is rolled back or
  finalized by the transaction journal on the next run or boot.
- Application containers, Caddy, certificates, secrets, and volumes are kept
  across a normal upgrade. Caddy binary replacement is explicit with
  `--upgrade-binaries` and briefly interrupts ingress.
- Downgrading in place after a state migration is unsupported. To return to an
  older release, restore its pre-upgrade SQLite backup with the previous
  release and treat the downgrade as a restore operation.

## Support

Hardvoxel is a one-person open-source project with no SLA. Security fixes and
upgrade guidance target the latest release line. Older releases are not
guaranteed to receive backports.

## Changing this contract

Contract changes start with an explicit decision against the core inclusion gate
in [CORE.md](CORE.md). Update the code, contract tests, architecture and protocol
docs, website docs snapshot, formal models when state machines change, and this
policy in the same change.
