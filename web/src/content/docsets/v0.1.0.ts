import type { DocsVersion } from "./types";

export const docsV010: DocsVersion = {
  version: "0.1.0",
  title: "Docs.",
  intro:
    "Hardvoxel is a single-server appliance for prebuilt OCI images. Install the daemon and embedded Caddy once, then deploy over HTTPS from your project repository.",
  preview: "V0.1.0 preview. The core deploy, rollback, secrets, and upgrade paths are tested.",
  body: `## Design principles

- One dedicated Linux server, one operator, rootful Docker/Podman.
- Prebuilt OCI images only; no build pipeline.
- Application traffic does not depend on the daemon once routes are installed.
- Health-gated deploys and rollback from immutable snapshots.
- SQLite is the only database; secrets are root-owned files outside SQLite.
- Core owns mechanisms that must be correct. External tools own policies and workflows built on public primitives.
- No schedulers, dashboards, hosted storage, accounts, plugin runtime, or UI inside the core.
- The inclusion gate and core design constraints are modeled in formal/Core.tla and checked with TLC.

## Application shape

Hardvoxel is intentionally not Docker Compose or a general reverse proxy. It supports long-running prebuilt services with one hostname per service, HTTP healthchecks (or image HEALTHCHECK), named volumes, secrets, and one private network per project.

Not supported by design:

- Server bind mounts, builds, one-shot jobs, schedulers, and Compose semantics such as command, init, depends_on, env_file, or custom capabilities.
- Path rules, redirects, custom headers, forward_auth gates, static-file hosting, custom Caddy config, and wildcard or on-demand TLS.
- Command healthchecks or container user overrides. uid/gid only control secret-copy ownership.
- Environment interpolation. Secrets mount at /run/secrets/<name>; env_from_secrets is explicit and visible in docker inspect.
- Cross-project service DNS. Project networks are isolated, with aliases hv-<project>-<service>.
- Shared named-volume names across projects. A volume name is owned by only one project; cross-project claims return 409.

Container names are deployment-specific. External schedulers, CI, backups, monitoring, and log collection compose over the HTTPS API, CLI, and admin primitives.

## Requirements

- A dedicated Linux server, amd64 or arm64.
- Rootful Docker Engine or rootful Podman.
- A control-plane DNS name, such as deploy.example.com.
- Ports 80 and 443 reachable from the internet.

The bootstrap script downloads and verifies the pinned Hardvoxel release, then hands off to the release's Go installer. The installer verifies Caddy, installs the daemon, CLI, systemd units, and Caddy bootstrap, and owns ports 80 and 443. Do not run another reverse proxy on the same host.

## Install

Point the control-plane hostname at the server, then run:

~~~sh
curl -fsSL https://raw.githubusercontent.com/pxmr/hardvoxel/main/install.sh |
  sudo env HARDVOXEL_VERSION=0.1.0 bash -s -- --control-host deploy.example.com
~~~

Create the first token on the server:

~~~sh
sudo hardvoxel admin token create --name laptop
~~~

The token is shown once. The installer records the control-plane hostname and starts the daemon and Caddy. App hostnames and the control-plane hostname must all resolve to this server before TLS can be issued.

## Deploy a project

Keep a hardvoxel.json in the project repository:

~~~json
{
  "version": 1,
  "project": "my-app",
  "services": {
    "web": {
      "image": "ghcr.io/example/my-app:1.4.0",
      "domain": "app.example.com",
      "port": 3000,
      "healthcheck": {
        "path": "/health",
        "interval": 5,
        "timeout": 3,
        "retries": 3
      }
    }
  }
}
~~~

From your laptop:

~~~sh
hardvoxel login https://deploy.example.com
hardvoxel up
hardvoxel status
~~~

Hardvoxel pulls the image, starts the container without a route, waits for the health check, switches the Caddy route, drains the previous container, and then removes it. A failed health check leaves the previous version serving.

If the spec is unchanged and the current deployment succeeded, up returns without redeploying. Use --force to pull and redeploy anyway, including when the config uses a moving tag such as latest.

## Local development

With no configured server (or after \`hardvoxel server use local\`), the CLI runs an embedded
local node. It uses the same deploy engine, SQLite state, history, secrets, and admin commands as
the daemon, stores state under \`.hardvoxel/\`, and drives Docker or Podman directly without Caddy,
TLS, or API auth. Local configs may use \`ports\` and bind mounts. Delete \`.hardvoxel/\` to reset
local state.

## Runtime selection

The daemon and embedded local node use the Docker or Podman Engine API when the runtime socket is reachable, and fall back to the runtime CLI otherwise. Set \`HARDVOXEL_DOCKER=podman\` to select Podman, \`HARDVOXEL_ENGINE_URL\` (for example \`unix:///var/run/docker.sock\` or \`tcp://127.0.0.1:2375\`) to choose an explicit Engine endpoint, and \`HARDVOXEL_RUNTIME=cli\` to force the CLI adapter. The daemon also accepts \`--engine-url\`.

## Environments

hardvoxel.json may define named overlays under \`environments\`. Overlays deep-merge into the base
config (arrays replace) and \`--env <name>\` selects one before validation. An environment can
override the project name to deploy parallel environments on one server.

~~~json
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
~~~

Run \`hardvoxel up --env staging\`. Commands that resolve the project from config accept \`--env\`.

## Commands

- \`init [project]\`: generate a starter \`hardvoxel.json\`.
- \`login <url>\`: store a server URL and token locally.
- up [--force]: apply hardvoxel.json; skip unchanged, or force a redeploy.
- status: show the project and latest deployment.
- deployments: list deployment snapshots.
- \`logs <service>\`: follow one service's logs.
- \`rollback <id>\`: deploy an older snapshot as the new current version.
- stop: stop the project's containers and keep its state.
- down: stop and remove the project's containers and network.
- secret set|rotate|list|rm: manage project secrets on the server, locally or with --ssh.
- backup: back up SQLite state; with --include-secrets write an encrypted state+secrets archive.
- restore: verify and restore an encrypted backup archive.
- admin token|audit|volume: manage tokens, audit events, and volume rm/backup/restore.

## Configuration

| Field | Required | Rules |
| --- | --- | --- |
| version | No | Schema version; currently 1. |
| project | Yes | Lowercase letters, digits, and dashes. |
| services | Yes | At least one service. |
| image | Yes | A prebuilt OCI image reference. |
| domain | No | App hostname served by Caddy with automatic TLS. |
| port | With domain | Container HTTP port for ingress. |
| ports | No | Host binds such as "8080:80"; loopback by default. |
| env | No | Object of string, number, or boolean values. |
| secrets | No | Project-scoped secret names mounted at /run/secrets. |
| volumes | No | Named volumes such as "data:/data". |
| healthcheck | No | HTTP path, port, interval, timeout, and retries. |
| resources | No | CPU, memory, and process limits. PIDs default to 512 and may be set up to 4096. |
| read_only | No | Read-only root filesystem; defaults to false. Use named volumes for writable paths. |
| strategy | No | rolling or recreate; defaults by volume use. |

## Secrets

Secrets are files on the server, not database rows. Set them on the server over its admin socket, or from your laptop with --ssh:

~~~sh
sudo hardvoxel secret set db_password --project my-app
hardvoxel secret set db_password --project my-app --ssh root@server
~~~

Reference a secret from the config. It is mounted read-only at /run/secrets/db_password:

~~~json
"secrets": ["db_password"]
"env_from_secrets": { "DB_PASSWORD": "db_password" }
~~~

Existing containers keep their copy until they are redeployed. Each deployment records the secret versions it used, and rollback restores those exact values. Removing a secret removes its stored versions.

## Container isolation

Every container runs with a hardened baseline:

- no-new-privileges, so setuid binaries cannot gain privileges;
- all Linux capabilities dropped, with only CHOWN, DAC_OVERRIDE, FOWNER, FSETID, KILL, NET_BIND_SERVICE, SETGID, and SETUID re-added for compatibility;
- a process limit of 512 by default; set resources.pids between 1 and 4096;
- the runtime default seccomp profile and no privileged mode, host namespaces, devices, or extra capabilities;
- a writable root filesystem by default. Set \`"read_only": true\` and use named volumes for paths that must be writable.

Server configs also reject bind mounts and unknown runtime fields such as privileged, cap_add, or network_mode.

## Documentation versions

\`/docs\` always shows the current documentation. Release snapshots are kept at \`/docs/v<version>\` (for example \`/docs/v0.1.0\`), and the version selector on this page links to each snapshot.

## Upgrades

Rerun the installer with a pinned ref. It installs a new versioned release, backs up SQLite, switches the current release, and restarts only the daemon. Caddy and the application containers keep serving traffic.

~~~sh
curl -fsSL https://raw.githubusercontent.com/pxmr/hardvoxel/main/install.sh |
  sudo env HARDVOXEL_VERSION=0.2.0 bash -s -- --upgrade
~~~

If the new daemon does not become healthy, the installer switches back to the previous release and restores the state backup. A durable transaction journal lets the next installer run or boot recovery complete or roll back an interrupted upgrade. Upgrades refresh the Caddy bootstrap config without restarting Caddy. Use --upgrade-binaries to update Caddy too; that restarts Caddy and briefly interrupts ingress.

Releases use MAJOR.MINOR.PATCH tags. Within a v1 release line, hardvoxel.json version 1 and the documented /v1 API routes and scopes keep their meaning; additive fields may appear in minor releases. The SQLite state schema is internal and forward-only. In-place downgrade after a migration is unsupported; the pre-upgrade SQLite backup is the rollback boundary. Before 1.0, minor releases may change contracts with release notes and a migration path. Human-readable CLI output is not a stable machine interface; scripts should use the HTTPS API or documented JSON output.

## What it does not do

- No builds. You build and push the image.
- No multi-server pooling yet. V1 targets one server.
- No hosted service, account, or paid plan.
- No Kubernetes or external ingress integration.
- No automatic updates. Upgrades are an explicit operator action.

## Links

- Features: https://hardvoxel.com/features
- About: https://hardvoxel.com/about
`,
};
