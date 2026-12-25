import { createFileRoute } from "@tanstack/react-router";

import { PageShell } from "@/components/landing/PageShell";
import { project } from "@/content/project";
import { pageHead } from "@/lib/seo";

export const Route = createFileRoute("/security")({
  head: () =>
    pageHead({
      title: "Security | Hardvoxel",
      description:
        "How Hardvoxel's local daemon, HTTPS control plane, Caddy ingress, and file-based secrets work, and how to report a vulnerability.",
      path: "/security",
    }),
  component: SecurityPage,
});

function SecurityPage() {
  return (
    <PageShell>
      <section className="border-b border-border">
        <div className="mx-auto max-w-3xl px-6 py-24 md:py-32">
          <h1 className="display text-5xl md:text-7xl">Security.</h1>
          <p className="mt-6 max-w-xl text-muted-foreground">
            Hardvoxel is a single-server appliance. A local daemon owns the container runtime,
            embedded Caddy owns ports 80 and 443, and the CLI talks to the daemon over HTTPS with a
            bearer token.
          </p>
        </div>
      </section>

      <section>
        <div className="mx-auto max-w-3xl px-6 py-16 md:py-24">
          <h2 className="display text-3xl">What runs on the server</h2>
          <div className="mt-6 space-y-5 text-sm text-muted-foreground">
            <p>
              <code className="font-mono text-foreground">hardvoxel-daemon</code> runs as root
              because it talks to the Docker or Podman socket. It stores deployment state, token
              hashes, and audit events in SQLite.
            </p>
            <p>
              <code className="font-mono text-foreground">hardvoxel-caddy</code> runs as the
              unprivileged <code className="font-mono text-foreground">hardvoxel</code> user with
              only the capability to bind low ports. It terminates TLS, serves app hostnames, and
              proxies the control plane to the daemon on loopback.
            </p>
            <p>
              The CLI runs on your machine. It reads{" "}
              <code className="font-mono text-foreground">hardvoxel.json</code> and sends the spec
              to the daemon over HTTPS.
            </p>
          </div>

          <h2 className="display mt-16 text-3xl">Public surface</h2>
          <ul className="mt-6 space-y-2 text-sm text-muted-foreground">
            <li>Ports 80 and 443 are served by Caddy. HTTP redirects to HTTPS.</li>
            <li>The control-plane hostname exposes only the versioned HTTPS API.</li>
            <li>SSH is reserved for system administration, install, upgrade, and recovery.</li>
            <li>
              App ingress and health checks use loopback-only ports by default; public ports are
              explicit.
            </li>
            <li>
              Token management, audit, secrets, and volume deletion stay on the local admin socket,
              optionally reached over SSH.
            </li>
          </ul>

          <h2 className="display mt-16 text-3xl">Tokens and audit</h2>
          <div className="mt-6 space-y-5 text-sm text-muted-foreground">
            <p>
              Tokens use the form{" "}
              <code className="font-mono text-foreground">hv_&lt;id&gt;_&lt;secret&gt;</code>. Only
              a SHA-256 hash is stored. Tokens are scoped, expire after 90 days by default, can be
              revoked or rotated, and are shown once.
            </p>
            <p>
              Failed authentication is rate-limited. Authentication failures, token changes,
              deployments, and volume deletion are written to a local audit log. A deploy token is
              high-trust: it can deploy prebuilt images, but cannot request privileged mode, host
              namespaces, devices, bind mounts, or extra capabilities.
            </p>
          </div>

          <h2 className="display mt-16 text-3xl">Secrets</h2>
          <p className="mt-6 text-sm text-muted-foreground">
            Secret values are files under{" "}
            <code className="font-mono text-foreground">
              /var/lib/hardvoxel/secrets/&lt;project&gt;/&lt;name&gt;
            </code>{" "}
            with mode 0600. The daemon makes a read-only per-container copy with mode 0400 and
            mounts it at{" "}
            <code className="font-mono text-foreground">/run/secrets/&lt;name&gt;</code>. Values are
            not stored in SQLite, deployment snapshots, or logs. Environment fallback is explicit
            and visible in <code className="font-mono text-foreground">docker inspect</code>.
          </p>
          <p className="mt-4 text-sm text-muted-foreground">
            Use full-disk encryption on the host. The installer warns when it cannot detect LUKS.
            Back up state and secrets separately, and keep the backup encrypted.
          </p>

          <h2 className="display mt-16 text-3xl">What you control</h2>
          <ul className="mt-6 space-y-2 text-sm text-muted-foreground">
            <li>Which images run and where they come from.</li>
            <li>Domains, DNS, firewall rules, and certificate issuance.</li>
            <li>The Docker daemon, the host, and the network.</li>
            <li>Secrets, backups, upgrades, and the rollback window.</li>
          </ul>

          <h2 className="display mt-16 text-3xl">Container isolation</h2>
          <div className="mt-6 space-y-5 text-sm text-muted-foreground">
            <p>
              Every container drops all Linux capabilities except a minimal compatibility baseline,
              runs with no-new-privileges and the runtime default seccomp profile, and has a process
              limit (512 by default, up to 4096). Server configs reject bind mounts, privileged
              mode, host namespaces, devices, extra capabilities, and unknown runtime fields.
            </p>
            <p>
              The root filesystem is writable by default; set{" "}
              <code className="font-mono text-foreground">read_only</code> and use named volumes for
              writable paths. Image trust, kernel security, and host hardening remain
              operating-system concerns. The daemon has the effective privileges of the Docker
              socket, so run it only on a dedicated server you control.
            </p>
          </div>

          <h2 className="display mt-16 text-3xl">Report a vulnerability</h2>
          <p className="mt-6 text-sm text-muted-foreground">
            Do not open a public issue. Email{" "}
            <a
              href={`mailto:${project.email}`}
              className="font-medium text-foreground hover:opacity-60"
            >
              {project.email}
            </a>{" "}
            with a description, the affected commit, and a minimal reproduction if possible.
          </p>

          <h2 className="display mt-16 text-3xl">No warranty</h2>
          <p className="mt-6 text-sm text-muted-foreground">
            The software is provided as is, without warranty. See the repository licence for the
            full disclaimer.
          </p>
        </div>
      </section>
    </PageShell>
  );
}
