# Architecture

Status: **v0.1.0 preview.** The Go daemon and CLI, HTTPS control plane, embedded Caddy, secrets,
rollback, in-place upgrades, and installer are implemented. Fresh-server install/TLS verification is
complete. The first tagged release is v0.1.0.

## Product contract

Hardvoxel turns a dedicated Linux server into a single-host container platform.

It owns:

- ports 80 and 443;
- the container runtime integration (Docker Engine or Podman);
- domains, routes, and TLS;
- the HTTPS control plane and its authentication;
- deployment state and health;
- the deploy lifecycle: pull, start unrouted, health-check, route, drain, stop.

It expects a dedicated server. In v1 it does not share ports 80/443 with an existing proxy.

Normal operations use HTTPS with a bearer token. SSH is reserved for system administration and
recovery. A dedicated control-plane hostname is required.

Hardvoxel is the ingress. A CDN or load balancer may sit in front of it, but Hardvoxel does not run
alongside or configure another reverse proxy. There is no supported bring-your-own-proxy mode.

Hardvoxel is not a hosted service. There is no pricing, paid plan, or support commitment.

## Object model

- **Server** — one Linux host running the daemon and Caddy.
- **Project** — one app, defined by one `hardvoxel.json`. The unit of apply, rollback, and destroy.
- **Service** — one container in v1. A project has one or more.
- **Deployment** — one applied version of a project: an immutable record of the spec, image
  digests, and result.
- **Token** — a scoped bearer credential for the HTTPS API (`deploy` or `read`). Admin operations
  use the local socket.
- **Secret** — a named, project-scoped value stored outside the spec. Containers reference names,
  never values.

A project is not a user account, repository, or organisation. One server can host multiple
projects, routed by domain.

## Planes

```text
operator CLI ── HTTPS + token ──> Caddy ──> daemon API (loopback)
operator SSH ──> hardvoxel admin ──> daemon admin socket
app users    ── HTTPS ─────────> Caddy ──> app containers

daemon
  ├── state (SQLite)
  ├── reconciler
  ├── runtime adapter  → Docker / Podman
  └── ingress adapter  → Caddy (managed, 80/443)
```

### CLI

- Thin Go client. It ships as `hardvoxel`; the daemon ships as `hardvoxel-daemon`.
- Uses HTTPS with a bearer token for normal operations.
- Reads `hardvoxel.json`, sends the spec to the daemon, and renders deployment progress.
- Supports `--json` for scripts. The API is the stable interface, not CLI output.
- `hardvoxel admin ...` and `hardvoxel secret ...` can run over SSH against the local admin socket.
- Keeps `up`, `down`, `status`, `logs`, `access-logs`, and `metrics`, and adds `rollback`.
- The local development path is an embedded node with development capabilities, selected when no
  server is configured or with `hardvoxel server use local`.
- The HTTPS CLI implements `login`, `up`, `status`, `deployments`, `logs`, `down`, `rollback`,
  `secret`, `server`, and local admin commands.

### Daemon

- One process, started by systemd.
- Owns the Docker/Podman socket.
- Stores the last applied spec, deployment history, token hashes, and audit records in SQLite.
- Listens on `127.0.0.1:8787` for the Caddy-proxied HTTPS API.
- Listens on `/run/hardvoxel/admin.sock` for local admin commands, authenticated by peer
  credentials.
- Exposes a high-level, spec-oriented API for the CLI, scripts, and a future UI.
- Reconciles on boot and after crashes: containers, routes, and certificates converge to the
  stored state.

### State and source of truth

- SQLite at `/var/lib/hardvoxel/state.db` is the **runtime** source of truth: last applied spec,
  deployment history, health, certificate records, token hashes, and audit records.
- `hardvoxel.json` is the **authoring** source of truth. It lives in the project repository.
  Named `environments` overlays deep-merge into the base document and are selected with `--env`;
  overlays may change the project name to deploy parallel environments on one server.
- The rule: the file says what you want; the daemon says what is running. `apply` makes them match.
- V1 has no user accounts. Tokens are the only control-plane credentials; plaintext tokens are
  never stored.
- `apply` is a full reconcile. Services removed from the file are stopped and removed; named
  volumes are preserved. Volume deletion is a separate local admin action.
- `rollback` creates a new deployment from an older snapshot and makes it current. The next `apply`
  creates a new deployment from the file and moves forward. There is no separate pin or override.
- If daemon state is lost, the file re-applies the spec; secret values come from backup; container
  labels and Caddy config aid reconstruction.
- Secret values live in project-scoped `0600` files, not in the spec or SQLite. See
  [Secrets](#secrets).
- No PostgreSQL. A single-host platform does not need a database server.

### Runtime adapter

- Docker Engine or Podman through the Engine API over a Unix socket or HTTP endpoint by default
  when a runtime socket is reachable. `HARDVOXEL_DOCKER` selects `docker` or `podman`.
- `HARDVOXEL_ENGINE_URL` or `--engine-url` selects an explicit `unix://`, `tcp://`, `http://`, or
  `https://` endpoint. `HARDVOXEL_RUNTIME=cli` forces the CLI adapter, and
  `HARDVOXEL_RUNTIME=engine` requires an Engine endpoint.
- The CLI adapter remains the compatibility fallback when a socket is not available. Both adapters
  support private registry credentials: the Engine adapter reads Docker/Podman auth files and
  credential helpers, while the CLI adapter delegates to the host CLI. Human-readable output is
  never parsed.
- Both adapters stay runtime-agnostic:

```text
pull(image)
create(spec)
start(id)
stop(id)
remove(id)
inspect(id)
list(project)
logs(id, follow)
containerStats(project)
backupVolume(name) / restoreVolume(name)
ensureNetwork(project)
imageDigest(image)
```

- The Engine adapter streams logs as multiplexed stdout/stderr frames, samples container stats via
  the stats API, and includes volume backup/restore through the engine volume mountpoint when the
  daemon shares the host filesystem. HTTP/TCP engine endpoints are the basis for remote engines;
  remote volume transfer still requires a shared filesystem or a future archive-transfer path.
- One Docker network per project for service-to-service traffic. Caddy does not join project
  networks; it reaches services through their loopback-published ports.
- Containers get stable aliases such as `hv-<project>-<service>`.
- HTTP services do not publish public host ports. They publish a random `127.0.0.1` port for
  ingress and health checks. It is loopback-only and is the only host-port exception for HTTP
  services.
- Non-HTTP services may publish ports explicitly; the target default bind is `127.0.0.1`.
- Health probes use the loopback port, so the project network does not need to be reachable from
  the host. The image's Docker `HEALTHCHECK` is used as a fallback when no spec healthcheck exists.

### Ingress adapter

The ingress boundary stays small:

```text
apply(routes)        replace the route set atomically
add(route)           activate one host/path
remove(route)        stop routing, then drain
health()             proxy and upstream status
certificates()       certificate state for a host
```

The implementation is Caddy. The interface is an internal seam: it keeps Caddy's config format out
of the domain model and allows the data plane to be replaced without rewriting the deploy engine.
It is not a public plugin API, and there is no supported external-ingress mode.

## Daemon API

The public API is high-level and spec-oriented. It represents user outcomes, not implementation
steps. Clients do not create containers, networks, or routes directly.

| Method | Path | Scope | Purpose |
| --- | --- | --- | --- |
| `POST` | `/v1/projects/{project}/apply` | `deploy` | Apply a spec; returns a deployment id (`202`). |
| `GET` | `/v1/projects` | `read` | List projects. |
| `GET` | `/v1/projects/{project}` | `read` | Desired vs running state, health, and routes. |
| `GET` | `/v1/projects/{project}/deployments` | `read` | Deployment history. |
| `GET` | `/v1/deployments/{id}` | `read` | Deployment progress and result. |
| `POST` | `/v1/projects/{project}/rollback` | `deploy` | Create a new current deployment from an older snapshot. |
| `POST` | `/v1/projects/{project}/previews` | `deploy` | Create a temporary preview project from a succeeded deployment snapshot. |
| `GET` | `/v1/projects/{project}/previews` | `read` | List previews for a project. |
| `DELETE` | `/v1/projects/{project}/previews/{name}` | `deploy` | Remove a preview and its containers, state, and secret copies. |
| `POST` | `/v1/projects/{project}/stop` | `deploy` | Stop containers, keep state. |
| `DELETE` | `/v1/projects/{project}` | `deploy` | Destroy containers and networks; volumes require local admin. |
| `GET` | `/v1/projects/{project}/logs` | `read` | Container logs. |
| `GET` | `/v1/projects/{project}/access-logs` | `read` | Filtered Caddy JSON access logs for the project's hosts. |
| `GET` | `/v1/projects/{project}/metrics` | `read` | Project deployment summary and container resource metrics. |
| `GET` | `/v1/health` | public | Minimal status. |

- All endpoints except `/v1/health` require `Authorization: Bearer hv_...`.
- Token management and audit are not on HTTPS. They run over SSH against the local admin socket.
- The control plane is root-equivalent. Treat every token as a high-trust credential.
- The local admin socket is protected by filesystem permissions (`0660`, root and the
  `hardvoxel` group) and is not exposed over HTTPS.
- `apply` is idempotent and serialized per project. It returns `202`; validation errors return
  `400`; runtime failures are recorded on the deployment while the old version keeps serving.
- There are no CRUD endpoints for domains, environment variables, or individual services. Those
  are part of the spec.
- Domains are unique across active projects. An `apply` or `rollback` that would claim another
  project's domain returns `409`.
- Scripts and CI are clients of this API. They run on the client, not inside the daemon.
- The CLI is the reference client and may compose read-modify-write operations for UX.
- Low-level admin or debug endpoints, if any, are separate and unsupported.

## Authentication

The HTTPS API uses opaque bearer tokens. V1 has no user accounts or sessions.

### Scopes

- `deploy` — apply, rollback, stop, destroy containers and networks, logs, status.
- `read` — status, deployments, logs.

Admin operations are not on the HTTPS API. They run over SSH against the local admin socket:
token create/list/revoke/rotate, audit, volume deletion, backup, and restore.

There is no `admin` API scope. Following OWASP's management-endpoint guidance, the management
surface stays off the public internet.

`deploy` is still high-trust: it can run arbitrary prebuilt images. Containers receive the
hardening baseline described under Security. A deploy token cannot create tokens, read the audit
log, or delete volumes through the API.

### Token format

```text
hv_<id>_<secret>
```

- 256-bit random secret.
- SHA-256 hash at rest; constant-time comparison.
- Name, scopes, created, last used, expires, revoked.
- Shown once. Never logged, never accepted in a URL.

### Lifecycle

- Expire by default after 90 days.
- `--no-expiry` is explicit and warns.
- `hardvoxel admin token rotate` creates a replacement before revoking the old token.
- Revocation is immediate.
- `hardvoxel admin token list` shows names, scopes, last used, and expiry.

### Bootstrap and storage

- The installer ends with `hardvoxel admin token create --name laptop`.
- `hardvoxel login` prompts for the token with hidden input and stores it `0600`.
- `--token` on the command line is avoided; CI uses a secret or environment variable.
- The CLI stores the server URL and token in `~/.config/hardvoxel/config.json`.

### Abuse controls

- Failed authentication is rate-limited.
- Authentication failures, token changes, deployments, and volume deletion are audited.
- Audit and token metadata are readable only over the local admin socket.
- Audit events are pruned to 10,000 rows or 90 days, whichever keeps more.

## Secrets

Secret values are files, not database rows. The public API only sees names.

### Storage

- `/var/lib/hardvoxel/secrets/<project>/<name>`: mode `0600`, owner `root:hardvoxel`.
- SQLite does not store secret names or values. The secret directory is the source for names and
  modification times; usage is derived from the spec.
- Values never appear in the spec, state database, logs, `status` output, or deployment snapshots.
- Secrets are project-scoped. A service cannot reference another project's secret.

### Delivery

File mounts are the default:

```json
{
  "services": {
    "db": {
      "image": "postgres:17",
      "secrets": ["db_password"]
    }
  }
}
```

Inside the container, the file appears at `/run/secrets/db_password`. Images that support `_FILE`
variables, such as Postgres, can consume it directly.

At deploy time the daemon:

1. reads the master secret;
2. creates a per-container copy under `/var/lib/hardvoxel/run/secrets/<container>/<name>`;
3. sets mode `0400` and ownership to the service's `uid`/`gid` (default `0:0`);
4. mounts the copy read-only at `/run/secrets/<name>`;
5. removes the copy with the container.

This lets a non-root container read its own secret without exposing the master file.

`env_from_secrets` is an explicit compatibility mode. Environment secrets are visible in
`docker inspect` and must be requested deliberately.

### Management

- Local admin socket, optionally over SSH: `hardvoxel secret set|rotate|list|rm`.
- `set` and `rotate` prompt with hidden input; there is no `--value` flag. Automation uses stdin.
- `rotate --restart` replaces an existing secret and starts a new deployment from the current snapshot so containers pick up the new value.
- `list` shows names and modification times, never values.
- A missing secret fails the deploy before the old version is touched.
- Secret names may appear in audit logs; values never do.

### Rotation and rollback

- `secret set` replaces the value atomically; `secret rotate` requires an existing secret and updates it atomically.
- Secret values are content-addressed (`sha256`) under `<secrets>/<project>/.versions/<name>/<digest>`; current values stay at `<secrets>/<project>/<name>`.
- Successful deployments record the secret versions they used; rollback and rollback-style redeploys restore those exact versions when recorded, falling back to current values for older snapshots.
- Removing a secret removes its versions.
- Existing containers keep the old value until they are redeployed; `secret rotate --restart` starts a new deployment from the current snapshot with the new value.

### Encryption at rest

- The host should use full-disk encryption (LUKS). The installer makes a best-effort check and warns
  if it cannot detect it.
- Do not add app-level encryption with a key on the same disk. It is not a boundary against root.
- `hardvoxel backup --state <db> --to <file>` writes a plain SQLite backup.
- `hardvoxel backup --state <db> --to <file> --include-secrets --secrets <dir>` writes an
  authenticated encrypted archive (AES-256-GCM, PBKDF2-HMAC-SHA256, chunked) containing SQLite
  state, current secrets, immutable secret versions, and a manifest. It warns that secrets are
  included and never writes an unencrypted archive to `--to`.
- `hardvoxel restore --from <archive> --state <db> --secrets <dir> --yes` verifies and restores the
  archive; a passphrase file or hidden prompt supplies the key.

## Why Caddy

Caddy is the data plane, not the product. Hardvoxel owns the route model and the deploy
semantics; Caddy terminates HTTP and TLS.

- Its admin API is read-write. `POST /load` replaces the whole config atomically, blocks until the
  reload completes, and restores the previous config if the new one fails.
- It speaks JSON natively, so routes are generated from Hardvoxel's model instead of templated
  into a Caddyfile.
- Automatic HTTPS, HTTP-to-HTTPS redirects, HTTP/3, access logs, metrics, and upstream status are
  built in.
- It does not need the Docker socket. The daemon drives it over a permissioned Unix socket.
- It terminates TLS for the control-plane hostname and proxies it to the daemon on loopback.
- It is a single static binary, which keeps the appliance small.

Traefik was considered and rejected as the primary data plane. Its API is read-only, its dynamic
configuration is provider-driven, and container labels are immutable. That makes health-gated
activation and draining awkward. It is not a supported alternative.

We do not write our own proxy. HTTP parsing, TLS, HTTP/2, HTTP/3, and connection draining are
solved problems; the differentiator is the deploy lifecycle around them.

## Deploy lifecycle

```text
validate config
      │
      ▼
pull image
      │
      ▼
create container on the project network (not routed)
      │
      ▼
wait for health
      │
      ├── unhealthy → remove it, keep the old version serving, report failure
      ▼
apply the new route atomically through the Caddy admin API
      │
      ▼
verify the route
      │
      ▼
remove the old route
      │
      ▼
drain in-flight requests
      │
      ▼
stop and remove the old container
      │
      ▼
record the deployment
```

The old version serves until the new one is healthy and routed. A bad image never takes the
application down.

An apply records the desired spec with the deployment, but only publishes it as the project's
current spec after success. A failed apply leaves the previous spec and routes current. When the
desired spec matches the current spec and no newer attempt is pending or failed, `up` returns the
current deployment without redeploying; `--force` bypasses that check. Only one deployment per
project may be pending or running; a second apply returns 409 until it finishes.

`rollback` deploys an older snapshot as a new current deployment, using the same health-gated
sequence.

Previews create a temporary project from a succeeded deployment snapshot. Each routed service gets
a `preview-<token>.<domain>` hostname, production state is untouched, and preview secrets are
copied. Previews expire after a TTL (default 24 hours) and are cleaned up by daemon reconciliation
or the next local command; `hardvoxel preview rm` removes them explicitly. Preview services share
named volumes with the source project, so avoid destructive preview writes unless intended.

## Deployments and rollback

Every new apply creates an immutable deployment: the spec, image digests, secret versions, non-secret
environment, routes, resources, health checks, and result. An unchanged apply returns the current
deployment without creating a new one.

`rollback` creates a new deployment from an older snapshot and makes it current. The next changed
`apply` creates a new deployment from the file and moves forward. There is no separate pin or
override mode.

Snapshots do not include volumes, database contents, migrations, external services, or secret
values. Those remain the operator's responsibility. Named volumes can be backed up and restored
explicitly through the local admin surface (`hardvoxel admin volume backup|restore`).

Retention defaults to keeping the last 10 deployments or 30 days, whichever retains more; tune it
with `--retention-keep` and `--retention-days`. Rollback deploys the snapshot's recorded repository
digests when they are available, so a moved tag does not silently change the rollback image. If only
an image ID was recorded, rollback falls back to the tag.

Stateless services use rolling replacement: the new container must be healthy before the route
switches and the old container is removed. Services with volumes default to `recreate`: the old
container is stopped first and restarted if the new one fails.

V1 switches Caddy routes atomically, then stops the old container with a 10-second timeout and
removes it. Requests still running when the timeout expires may be interrupted.

## Process model

- `hardvoxel-daemon.service` runs the daemon.
- `hardvoxel-caddy.service` runs Caddy from `/etc/hardvoxel/caddy.json` with `--resume`. The first
  boot loads the static bootstrap; later restarts resume the last autosaved config.
- Caddy autosaves under `/var/lib/hardvoxel-caddy/caddy`; certificates and ACME state live there
  too. Caddy access logs are written as JSON lines to `/var/lib/hardvoxel-caddy/access.log`
  (configurable with `--access-log` on the daemon) for `hardvoxel access-logs`.
- Caddy runs one HTTP server with two route sets: a static control-plane route for the API hostname,
  and an app route set managed by the daemon.
- The daemon replaces only the app route set through Caddy's config API, targeted by `@id`; it never
  rewrites the control-plane route.
- The app route object carries a top-level host matcher for every app hostname. Caddy's automatic
  HTTPS only scans top-level routes; a nested subroute alone would not trigger certificate issuance.
- A static catch-all 404 route follows the app route.
- The control-plane route is in the bootstrap config, so a bad app deploy cannot lock the operator
  out.
- The daemon does not rewrite a Caddyfile and reload by signal.
- If the daemon crashes, Caddy keeps serving the last config and containers keep running.
- If Caddy crashes, systemd restarts it and it resumes the last autosaved config.
- On boot and periodically, the daemon reconciles app routes from the running containers (30s by
  default; configurable with `--reconcile-interval`).

Caddy is a separate process, not a library inside the daemon. Ingress should not depend on the
daemon's lifetime.

## Testing

The pure decision layer is tested without IO. The imperative shell is tested at three levels:

- Unit and adapter tests inject `runtime.Interface`, `ingress.Ingress`, `command.Runner`, and
  `command.SSHRunner`.
- `test/e2e.sh` runs real Podman or Docker with Caddy for deploy, routing, secrets, rollback,
  logs, metrics, and recovery; with Docker it forces the Engine API adapter, while Podman covers
  both engine and CLI fallback paths.
- `test/sandbox/` runs real Caddy and Pebble for ACME certificate issuance.
- `test/registry.sh` runs a real authenticated registry and verifies that a deploy without
  credentials fails and a deploy with credentials pulls and runs.
- `test/ssh-admin.sh` runs a real sshd and verifies token and audit commands over SSH.
- `test/vm/` boots a real Debian 13 VM with QEMU/KVM and systemd, runs the installer with the
  internal Caddy profile, deploys an app with a secret, upgrades, verifies failed-upgrade rollback,
  and uninstalls.
- `make formal` runs TLC over the deploy/rollback core, domain ownership, secret versioning,
  previews/TTL cleanup, environment resolution, and container isolation models in `formal/`.

These automated tests use fake DNS and a local CA, not public DNS or Let's Encrypt. Fresh-server
public-CA behavior was verified separately as part of the v0.1.0 release checks.

The SSH test keeps the daemon and admin socket inside the simulated remote host. It does not mount
the host admin socket into a container: SELinux correctly denies a container `connectto` an
unconfined host socket.

## Networking

```text
:80/:443
   │
   ▼
 Caddy
   │  127.0.0.1:<random>
   ▼
 app container :3000
```

- Caddy routes by host: the control-plane hostname goes to the daemon; app hostnames go to project
  containers.
- Caddy routes target the service's loopback-published port, not the container IP. The route is
  re-applied on every deploy and on daemon boot.
- Stable aliases such as `hv-<project>-<service>` are used for service-to-service DNS, not for
  ingress.
- The control-plane hostname must be separate from every app hostname.
- App containers cannot reach the admin socket.
- If the runtime changes a container's address outside a deploy, the next deploy or the periodic
  reconcile re-applies the route.

## TLS

Caddy obtains and renews public certificates. The bootstrap config comes from a profile:

- `production` — public ACME, the default.
- `pebble` — Pebble's ACME test server, for offline sandbox testing.
- `internal` — Caddy's internal CA, for local HTTPS.

The profile is selected at install time with `--caddy-profile`; upgrades keep the existing Caddy
configuration.

- Automatic HTTPS per host with HTTP-01 in v1.
- Caddy issues a certificate for the control-plane hostname the same way.
- The control-plane hostname must resolve to the server before HTTPS works.
- DNS-01 for wildcard certificates comes later and needs a Caddy build with the DNS provider
  module.
- On-demand TLS with an authorization endpoint in the daemon comes later, for customer domains.
- Certificates and ACME state live in `/var/lib/hardvoxel-caddy`.
- HTTP redirects to HTTPS by default.

## Updates

The installer is also the updater. There is no auto-update.

- `install.sh` is a thin bootstrap: it detects Linux architecture, downloads and verifies the
  release archive (using `HARDVOXEL_SHA256` when set or the release `.sha256` asset), extracts it, and executes
  the release's `hardvoxel system install|upgrade|uninstall` command.
- The installer is a root-only Go subcommand. It embeds the systemd units and Caddy profiles,
  serializes operations with a file lock, uses typed JSON for Caddy config migration, validates
  before switching, and owns the upgrade rollback transaction.
- Upgrades write a durable transaction journal. If the installer is interrupted, the next
  installer operation or the boot-time `hardvoxel-recover.service` rolls back an uncommitted
  upgrade or finishes cleanup for a committed one; `hardvoxel system recover` also exposes this
  recovery manually.
- The installer detects an existing install and runs an upgrade instead of a reinstall.
- Releases live in `/opt/hardvoxel/releases/<version>-<timestamp>`; `/opt/hardvoxel/current` is an
  atomic symlink. The CLI and daemon are symlinked through `current`.
- An upgrade stops only the daemon. Caddy, certificates, containers, networks, secrets, and volumes
  keep running.
- Before switching, the installer backs up SQLite with `VACUUM INTO` using the new release's
  state package.
- It switches `current`, restarts the daemon, and waits for `/v1/health`.
- On failure it switches back to the previous release, restores the database backup, and restarts
  the old daemon.
- Caddy stays at its pinned version unless `--upgrade-binaries` is explicit. That path restarts
  Caddy and briefly interrupts ingress. Hardvoxel itself is versioned by release.
- An upgrade refreshes the Caddy bootstrap config from the matching profile and applies access-log
  settings to the running Caddy through its admin API, preserving existing app routes without
  restarting Caddy.
- The installer keeps the last five releases. It never removes the current one.
- The state database schema is upgraded by the daemon on startup. The pre-upgrade backup is the
  rollback boundary.

Application traffic is served by Caddy and the running containers during an upgrade, so a normal
upgrade has no application downtime. The control-plane API is unavailable for the daemon restart.

## Security

- Public surface: SSH, 80, 443, and any app port explicitly published on a public address. Ingress
  and health ports are loopback by default; a random loopback port may be published for them.
- The control plane is public on 443 with bearer-token auth. It is root-equivalent; treat every
  token as a root credential.
- Tokens are high-entropy, hashed at rest, scoped, expiring, revocable, and shown once. Plaintext is
  never logged.
- The HTTPS API exposes only `deploy` and `read` scopes. Token management and audit are local-only.
- Every container runs with `no-new-privileges:true`, all Linux capabilities dropped, and only
  `CHOWN`, `DAC_OVERRIDE`, `FOWNER`, `FSETID`, `KILL`, `NET_BIND_SERVICE`, `SETGID`, and `SETUID`
  re-added. It also gets a process limit (512 by default, configurable up to 4096).
- Deploy configs reject privileged mode, host namespaces, devices, extra capabilities, bind mounts
  on server targets, and unknown runtime fields. Containers use the runtime's default seccomp
  profile. The root filesystem is writable by default; `read_only: true` makes it immutable.
- A `deploy` token remains high-trust: it can choose any prebuilt image, publish ports, request
  resources, and run code inside the sandbox. Isolation narrows the host attack surface; it does
  not make an untrusted image safe.
- API scopes do not change container isolation.
- V1 has no user accounts, passwords, or sessions.
- SSH is the break-glass path for install, upgrade, token recovery, and host-level work. It
  inherits the host's SSH authentication, including MFA if configured. Upgrades use
  `install.sh --upgrade`; there is no auto-update channel.
- A leaked `deploy` token cannot mint new tokens, read the audit log, or delete volumes through the
  API.
- The control-plane hostname is separate from every app hostname. The installer records it in
  `/etc/hardvoxel/control-host`, and the daemon rejects an app domain that matches it.
- Caddy's admin endpoint binds to `/run/hardvoxel-caddy/admin.sock`, owned by the `hardvoxel` user
  and group.
- The daemon admin socket uses filesystem permissions (`0660`, root and the `hardvoxel` group); only
  root and that group can use it.
- Caddy never receives the Docker socket. Only the daemon does.
- The CLI runs unprivileged and talks to the daemon over HTTPS or the admin socket.
- The daemon has the effective privileges of the Docker socket. This is documented, not hidden.
- The local Engine API socket is root-equivalent. A remote/TCP Engine endpoint has the same
  authority and must be protected with network isolation or TLS.
- Failed authentication is rate-limited and audited. Deployments and token changes are audited.
- Authentication headers are never logged.
- Port conflicts on 80/443 fail before any container is changed.
- State files and certificates are `0600`/`0700` where possible.
- Secret values live in `0600` files outside SQLite. Containers receive read-only per-container
  copies owned by their runtime UID/GID.
- `env_from_secrets` is an explicit compatibility mode; env secrets are visible in `docker inspect`.
- The installer warns when full-disk encryption is not detected. App-level encryption with a local
  key is not a v1 claim.
- Secret values are never returned by the CLI or API, and never logged.
- The installer pins the Caddy version and verifies its checksum.

### Container isolation

The config schema is an allowlist and rejects unknown fields. It cannot request privileged mode,
host PID/IPC/network namespaces, devices, extra capabilities, or bind mounts on server targets.

`decision.BuildContainer` applies the runtime baseline to every created container:

- `--security-opt no-new-privileges:true`;
- `--cap-drop ALL`, then `--cap-add` for the minimal compatibility set `CHOWN`, `DAC_OVERRIDE`,
  `FOWNER`, `FSETID`, `KILL`, `NET_BIND_SERVICE`, `SETGID`, `SETUID`;
- `--pids-limit 512` by default, overridable with `resources.pids` up to `4096`;
- the runtime default seccomp profile and per-project network;
- optional `--read-only`; writable paths use named volumes.

The daemon remains root-equivalent through the container runtime socket. This baseline reduces the
impact of a malicious image or leaked deploy token, but image trust, kernel security, and host
hardening remain operator responsibilities.

## Multi-server path

The v1 appliance is one server. The pool extends the same model:

- a control plane with the same desired-state API;
- an agent per server running the same runtime and ingress adapters;
- a scheduler that places containers by capacity;
- a global entry point in front of per-node Caddy instances.

Per-node ingress stays local. The global layer is a routing and health problem, not a reason to
replace the node proxy. Shared storage across machines is not promised.

## Non-goals for v1

- Building images or running a CI pipeline.
- Git integration.
- Kubernetes.
- Multi-server scheduling.
- Rolling back volumes, databases, migrations, or external services.
- A hosted service, paid support, or an SLA.
- A browser UI in v1.
- User accounts, passwords, or sessions in v1.
- A public signup or multi-tenant control plane.
- A hosted DNS or wildcard-certificate service.
- External ingress integration, or running alongside another reverse proxy. The ingress adapter is
  internal.
- A public CRUD API for individual resources. The API is spec-oriented.
- A sequence-of-calls configuration format. The file is declarative.
- Executing user scripts inside the daemon. Scripts are clients.
- A custom configuration language. JSON is for data; scripts are for logic.

## Decisions

| Decision | Choice | Rationale |
| --- | --- | --- |
| Ingress ownership | Embedded | Deploy semantics, TLS, and observability require control of the proxy. |
| Data plane | Caddy | Read-write atomic admin API; TLS and HTTP/3 built in; no Docker socket. |
| Own proxy | No | Undifferentiated and high-risk; the deploy lifecycle is the product. |
| Control model | CLI + daemon + HTTPS API | The CLI should not need root; normal operations use the API. |
| Control plane | HTTPS via Caddy | Normal operations over 443 with bearer-token auth. |
| Admin access | SSH + local socket | Break-glass only; no network listener. |
| Authentication | Bearer tokens, `deploy` / `read` | No UI; admin stays local. |
| Token management | Local admin socket only | OWASP management-endpoint guidance; smaller public surface. |
| Token format | `hv_<id>_<secret>`, SHA-256 | Opaque, revocable, scannable, shown once. |
| Token lifetime | 90 days by default | Expiry, rotation, and revocation are built in. |
| Secret storage | `0600` files outside SQLite | DB copies and backups do not leak values. |
| Secret delivery | Read-only file mounts by default | Avoids env leakage; env fallback is explicit. |
| Secret management | Local admin socket, optionally over SSH | Same management-surface rule as tokens. |
| Secret encryption | Host disk encryption | A key on the same disk is not a root boundary. |
| Browser UI | Deferred | CLI and HTTPS API remain the supported interface for now. |
| Control-plane hostname | Required | TLS and routing; separate from app hosts. |
| State | SQLite | Single host, embedded, no database server. |
| Runtime | Docker / Podman | Existing ecosystem and images; containerd alone is not a user-facing runtime. |
| Runtime transport | Engine API default, CLI fallback | Avoids CLI parsing, streams logs/stats, and keeps Podman compatibility; CLI remains available when no socket is reachable. |
| Target host | Dedicated server | Owning 80/443 is the contract; there is no shared-edge mode. |
| External ingress | Not supported | One stack and one support surface; the adapter is internal, not a plugin API. |
| Tenancy | Multiple projects per instance, single operator | Use the whole server without multi-user complexity. |
| Source of truth | File for authoring; SQLite for runtime | Git review and CI stay authoritative; the daemon can reconcile after reboot. |
| Rollback model | New deployment from a snapshot | Append-only history; no pin or override state. |
| API level | High-level, spec-oriented | Clients express outcomes; the daemon owns the deploy sequence. |
| Scripts | Client-side API clients | No scripting runtime or sandbox inside the daemon. |
| Object model | Server → projects → services → deployments | One app per project; one container per service in v1. |

## Open questions

- Whether v1 also ships distro packages (`.deb`/`.rpm`) in addition to the verified bootstrap
  plus Go installer.
- Whether the daemon API is a documented, stable contract in v1 or private to the CLI.
- How much of the existing `hardvoxel.json` schema survives the move to daemon-managed state.
- Rootless runtime support. Rootful Docker is the v1 assumption.
- Rate-limit and audit-retention policy.
