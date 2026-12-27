import { docsMarkdown } from "../docs";
import { docsVersionMarkdown, docsVersionSlug, docsVersions } from "../docsets";

const versionedDocsMarkdown = Object.fromEntries(
  docsVersions.flatMap((version) => {
    const markdown = docsVersionMarkdown(version);
    return [
      [`/docs/${docsVersionSlug(version.version)}`, markdown],
      [`/docs/${version.version}`, markdown],
    ];
  }),
);

export const pageMarkdown: Record<string, string> = {
  "/": `# Hardvoxel

Hardvoxel is an open-source appliance for running prebuilt OCI images on a Linux server you control. One config, one command, HTTPS, and automatic TLS.

## What it does

- Installs a Go daemon and CLI, and embedded Caddy on one server.
- Reads hardvoxel.json and deploys prebuilt images with domains, secrets, health checks, and volumes.
- Pulls the image, starts it without a route, waits for health, switches the Caddy route, and drains the old container.
- Keeps deployment snapshots and rolls back by creating a new current deployment.
- Upgrades in place: a new versioned release, a SQLite backup, and a daemon-only restart.

## What it is not

- Not a hosted service, paid plan, or support contract.
- Not a build pipeline. You build and push the image.
- Not Kubernetes or a multi-server scheduler. V1 targets one server.
- Not a bring-your-own-proxy product. Caddy is the ingress.

## Links

- Docs: https://hardvoxel.com/docs
- Features: https://hardvoxel.com/features
`,

  "/docs": docsMarkdown,
  ...versionedDocsMarkdown,

  "/features": `# Features

Hardvoxel is small on purpose.

- Open source: read it, run it, change it.
- Prebuilt images: pull from Docker Hub, GHCR, or any OCI registry.
- One config: images, domains, secrets, health checks, and volumes in hardvoxel.json.
- HTTPS control plane: a local daemon deploys over a bearer-token API.
- Embedded ingress: Caddy owns 80/443 and obtains TLS certificates.
- Safe replacement: health gate, route switch, drain, rollback, and in-place upgrades.
- No cluster: one server, no scheduler to operate.

It does not build images, manage a cluster, or host your workload.

## Links

- Docs: https://hardvoxel.com/docs
- About: https://hardvoxel.com/about
`,

  "/about": `# About Hardvoxel

Hardvoxel is a personal, non-commercial open-source project for running prebuilt OCI images on a Linux server you control.

## What it does

It installs a local daemon and embedded Caddy. The daemon pulls images, deploys containers, checks health, switches routes, and keeps deployment snapshots. The CLI talks to the daemon over HTTPS.

## Project

- Status: v0.1.0 preview, open source
- Email: hello@hardvoxel.com
- Hosting provider: OVH SAS, Roubaix, France

The publisher's identification details are on file with the host under Article 1-1 II of the LCEN.

## Roadmap

- Now: single-server appliance with HTTPS, TLS, secrets, rollback, and upgrades.
- Next: v1.x production hardening and environment management.
- Later: multi-server capacity pooling across machines.

## Links

- Docs: https://hardvoxel.com/docs
- Security: https://hardvoxel.com/security
`,

  "/security": `# Security

Hardvoxel is a single-server appliance. A local daemon owns the container runtime, embedded Caddy owns ports 80 and 443, and the CLI talks to the daemon over HTTPS with a bearer token.

## What runs on the server

- hardvoxel-daemon runs as root because it talks to Docker or Podman.
- hardvoxel-caddy runs as an unprivileged user with only low-port binding.
- SQLite stores deployment state, token hashes, and audit events.
- App ingress and health checks use loopback-only ports by default; public ports are explicit.

## Tokens and audit

Tokens have the form hv_<id>_<secret>, are hashed at rest, scoped, expiring, revocable, and shown once. Failed authentication is rate-limited. Authentication failures, token changes, deployments, and volume deletion are audited. Token and secret management stay on the local admin socket, optionally reached over SSH.

## Secrets

Secret values are 0600 files under /var/lib/hardvoxel/secrets. Containers receive read-only 0400 copies at /run/secrets/<name>. Values are not stored in SQLite, deployment snapshots, or logs. Secrets are content-addressed, and deployments record the versions they used so rollback can restore exact secret values. Use full-disk encryption and keep backups encrypted.

## What you control

- Images and registries.
- Domains, DNS, firewall rules, and certificates.
- The container runtime, host, and network.
- Secrets, backups, upgrades, and the rollback window.

## Container isolation

Every container drops all Linux capabilities except a minimal compatibility baseline (CHOWN, DAC_OVERRIDE, FOWNER, FSETID, KILL, NET_BIND_SERVICE, SETGID, SETUID), runs with no-new-privileges and the runtime default seccomp profile, and has a process limit (512 by default, up to 4096). Server configs reject bind mounts, privileged mode, host namespaces, devices, extra capabilities, and unknown runtime fields. Image trust, kernel security, and host hardening remain operating-system concerns; the daemon has the effective privileges of the Docker socket.

## Report a vulnerability

Do not open a public issue. Email hello@hardvoxel.com with a description, the affected commit, and a reproduction if possible.

## Links

- Docs: https://hardvoxel.com/docs
- Legal: https://hardvoxel.com/legal
`,

  "/legal": `# Legal

Hardvoxel is a personal, non-commercial open-source project.

## Publisher

Under Article 1-1 II of the LCEN, the publisher's identification details have been communicated to the host and are not published on the site. The host may disclose them to a judicial authority.

## Host

OVH SAS, 2 rue Kellermann, 59100 Roubaix, France. +33 9 72 10 10 07.

## Contact

hello@hardvoxel.com

## Links

- Privacy: https://hardvoxel.com/privacy
- Terms: https://hardvoxel.com/terms
`,

  "/privacy": `# Privacy

This site is documentation for an open-source project. It does not have accounts, a newsletter, advertising, or tracking cookies.

## Controller

The publisher is the data controller. Contact hello@hardvoxel.com.

## Server logs

The host may process the IP address, request headers, timestamp, and requested URL for security and availability. Legal basis: legitimate interest. Retention: up to 30 days.

## Analytics

The site uses a self-hosted Umami instance at https://stats.unrom.com to measure aggregate audience size and see which pages are read. It records the page URL, referrer, page title, screen size, language, browser, operating system, device type, and country. Umami is cookieless and stores nothing on your device; it derives an identity server-side from a salted hash of your IP address and user agent. The IP address is used to derive the country and is not stored in the analytics database. Query strings are excluded and the Do Not Track browser signal is honored. Legal basis: legitimate interest. Retention: up to 12 months.

## Your rights

You can request access, correction, erasure, restriction, or objection, and request portability where it applies. Email hello@hardvoxel.com. You can also complain to the CNIL.

## Links

- Legal: https://hardvoxel.com/legal
- Terms: https://hardvoxel.com/terms
`,

  "/terms": `# Terms

This site documents an open-source project. It does not sell a product or provide a hosted service.

## Licence

The software is open source. Your use of the software is governed by its licence, not by this page.

## No warranty

The documentation and software are provided as is, without warranty of any kind. See the repository licence for the full disclaimer.

## Links

- Legal: https://hardvoxel.com/legal
- Privacy: https://hardvoxel.com/privacy
`,
};
