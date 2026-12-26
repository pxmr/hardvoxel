# Hardvoxel

Hardvoxel is an open-source, single-server appliance for running prebuilt OCI images.

It is **not** a hosted service. There is no pricing, paid plan, or support commitment.

The core design principles, inclusion gate, and scope boundary are in [CORE.md](CORE.md).
Release compatibility and upgrade guarantees are in [VERSIONING.md](VERSIONING.md).

Status: **v0.1.0 preview**. The Go daemon, HTTPS control plane, embedded Caddy ingress, secrets,
rollback, and in-place upgrades are implemented. Fresh-server TLS is verified. Multi-server capacity
pooling is later.

## What it does

- Installs a Go daemon, the `hardvoxel` CLI, and embedded Caddy on one Linux server.
- Reads `hardvoxel.json` and deploys prebuilt images with domains, secrets, health checks, and volumes.
- Pulls, starts unrouted, health-checks, switches the Caddy route, and drains the old container.
- Keeps deployment snapshots, rolls back to a new current deployment, and upgrades with a daemon-only restart.
- Does not build images, manage a cluster, provision servers, or offer a hosted service.

## Requirements

- A dedicated Linux server with rootful Docker Engine or Podman for the daemon.
- Go 1.26 or newer to build from source.
- Bun for the website workspace scripts.

Podman works for local development: `HARDVOXEL_DOCKER=podman ./dist/hardvoxel up`.

The daemon and embedded local node use the Docker/Podman Engine API when a runtime socket is
reachable and fall back to the runtime CLI otherwise. Set `HARDVOXEL_ENGINE_URL` (for example
`unix:///var/run/docker.sock` or `tcp://127.0.0.1:2375`) for an explicit endpoint,
`HARDVOXEL_RUNTIME=cli` to force the CLI adapter, or `HARDVOXEL_DOCKER=podman` to select Podman.
The daemon also accepts `--engine-url`.

## Build

```bash
git clone https://github.com/pxmr/hardvoxel.git
cd hardvoxel
make build
```

This produces `dist/hardvoxel` and `dist/hardvoxel-daemon`.

## Quickstart (local Docker)

Create a `hardvoxel.json` (or run `hardvoxel init my-app` to generate a starter config):

```json
{
  "project": "my-app",
  "services": {
    "web": {
      "image": "nginx:1.27-alpine",
      "ports": ["8080:80"],
      "restart": "unless-stopped"
    }
  }
}
```

Then use the embedded local target (the default when no server is configured):

```bash
./dist/hardvoxel up
```

Open <http://localhost:8080>.

The local target runs the same deploy engine, SQLite state, health gate, history, secrets, and admin
commands as the daemon, with state under `.hardvoxel/`, direct Docker/Podman access, and no
Caddy/TLS. Local configs may use explicit `ports` and bind mounts; daemon configs require `domain` +
`port` for HTTP services and named volumes. `hardvoxel login` switches to a server; `hardvoxel server
use local` switches back. Delete `.hardvoxel/` to reset local deployments.

Every container runs with `no-new-privileges`, a dropped capability set with only the minimal
compatibility baseline re-added, and a process limit (512 by default). Server configs reject bind
mounts and cannot request privileged mode, host namespaces, devices, or extra capabilities. Set
`"read_only": true` with named volumes for an immutable root filesystem, and use `resources.pids`
to adjust the process limit (up to 4096).

### Environments

`hardvoxel.json` can define named overlays under `environments`. Overlays deep-merge into the base
config (arrays replace), and `--env <name>` selects one before validation:

```json
{
  "project": "my-app",
  "services": {"web": {"image": "nginx", "domain": "app.example.com", "port": 80}},
  "environments": {
    "staging": {
      "project": "my-app-staging",
      "services": {"web": {"domain": "staging.example.com"}}
    }
  }
}
```

```bash
hardvoxel up --env staging
```

Commands that resolve the project from config (`up`, `status`, `logs`, `down`, `stop`, `rollback`)
accept `--env`. An overlay can change the project name to deploy parallel environments
on one server.

## Server install (v0.1.0)

On a fresh Linux server with rootful Docker or Podman:

```bash
curl -fsSL https://raw.githubusercontent.com/pxmr/hardvoxel/main/install.sh |
  sudo env HARDVOXEL_VERSION=0.1.0 bash -s -- --control-host deploy.example.com
```

The bootstrap script downloads and verifies the pinned Hardvoxel release archive, extracts it, and
executes the Go installer (`hardvoxel system`). The Go installer downloads and verifies Caddy,
installs the daemon, CLI, systemd units, and the Caddy bootstrap, then starts both services.

Point `deploy.example.com` at the server and open ports 80 and 443 before relying on TLS. Then
create the first token:

```bash
sudo hardvoxel admin token create --name laptop
```

The bootstrap verifies the release archive SHA-256 automatically using the release `.sha256`
asset. Set `HARDVOXEL_SHA256` to override that checksum explicitly. In CI or from a checkout, set
`HARDVOXEL_BIN_DIR` to a directory containing `hardvoxel` and `hardvoxel-daemon` to skip the download.

`--caddy-profile` selects the Caddy bootstrap TLS profile: `production` (default, public ACME),
`pebble` (offline ACME test server), or `internal` (Caddy local CA). Profiles live in
`deploy/caddy/`.

To upgrade an existing install, rerun the installer with `--upgrade`:

```bash
curl -fsSL https://raw.githubusercontent.com/pxmr/hardvoxel/main/install.sh |
  sudo env HARDVOXEL_VERSION=0.2.0 bash -s -- --upgrade
```

An upgrade installs a new versioned release under `/opt/hardvoxel/releases`, backs up the SQLite
state, switches the `current` symlink, and restarts only the daemon. Caddy and the application
containers keep serving traffic. If the new daemon does not become healthy, the installer switches
back to the previous release and restores the state backup. A durable transaction journal lets the
next installer run or boot recovery service complete or roll back an interrupted upgrade. Use
`--upgrade-binaries` to also update Caddy; that restarts Caddy and briefly interrupts ingress.

## Daemon

The daemon stores applied specs, deploys containers with a health gate, and exposes the control API.
Caddy supervision, the HTTPS CLI, and in-place upgrades are in place. `--retention-keep` and
`--retention-days` tune deployment history retention; `--reconcile-interval` tunes periodic route
reconciliation (0 disables it).

```bash
./dist/hardvoxel-daemon \
  --state /tmp/hardvoxel/state.db \
  --api 127.0.0.1:8787 \
  --admin-socket /tmp/hardvoxel/admin.sock
```

Create the first token over the local admin socket:

```bash
curl --unix-socket /tmp/hardvoxel/admin.sock \
  -X POST http://localhost/v1/admin/tokens \
  -H 'content-type: application/json' \
  -d '{"name":"laptop","scopes":["deploy","read"]}'
```

Then, from the project directory:

```bash
hardvoxel login https://deploy.example.com
hardvoxel up
hardvoxel status
hardvoxel logs web
hardvoxel secret set db_password
hardvoxel secret list
hardvoxel rollback <deployment-id>
hardvoxel stop
hardvoxel down
```

`up` skips the deploy when the spec is unchanged and the current deployment succeeded. Use
`hardvoxel up --force` to pull and redeploy anyway, including when the config uses a moving tag
such as `latest`. Admin and secret commands can use `--ssh <target>` when the CLI is not on the
server.

For Caddy, systemd units, and the control-plane bootstrap, see
[`deploy/caddy/README.md`](deploy/caddy/README.md).

## Documentation

- Site: <https://hardvoxel.com>
- Docs: <https://hardvoxel.com/docs>
- Versioned docs: <https://hardvoxel.com/docs/v0.1.0>
- [Core contract](CORE.md)
- [Versioning and releases](VERSIONING.md)
- [Operations checklist](OPERATIONS.md)

## Development

```bash
bun install
bun run dev          # site
go test ./...        # Go system tests
bun test web/tests   # web tests
bun run check        # web typecheck, go vet, gofmt check
bun run lint
bun run build
bun run format:check
make e2e             # real Podman/Docker + Caddy smoke test
make sandbox         # offline Pebble + Caddy ACME sandbox
make registry        # private registry auth + deploy test
make ssh-admin       # SSH admin over a real sshd
make vm              # Debian 13 VM installer + upgrade test (QEMU/KVM)
```

## Layout

```text
cmd/                 # Go CLI and daemon entry points
internal/            # Go system packages
web/                 # TanStack Start site
test/e2e.sh          # real runtime smoke test
test/sandbox/        # offline Pebble/Caddy ACME sandbox
test/registry.sh     # private registry auth test
test/ssh-admin.sh    # SSH admin integration test
test/vm/             # Debian 13 VM installer + upgrade test
Makefile             # build and release artifacts
```

## Contributing

Read [CONTRIBUTING.md](CONTRIBUTING.md). By contributing, you agree to the Developer Certificate
of Origin in [DCO](DCO).

## Licence

Apache-2.0. See [LICENSE](LICENSE).
