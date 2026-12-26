# Formal model backlog

The current TLA+ suite checks focused models for deploy/rollback, domains, secrets,
previews, environments, and container isolation. This backlog records useful future
extensions and areas intentionally left to Go, e2e, and operational tests.

## High value

- **Previews inside the core deploy/crash model.** Combine preview creation, deploys, route
  locking, rollback, cleanup, and daemon crashes; current `Previews.tla` abstracts the real
  deploy lifecycle.
- **Secrets inside the core deploy/failure model.** Cover crashes, failed commits, rollback
  cancellation, concurrent rotation/removal, and cleanup interactions.
- **Preview cleanup failures and retries.** Model partial failures in `Deployer.Down`, state
  and secret deletion, stale records, and cleanup racing with new preview creation.
- **Preview creation atomicity.** Verify secret copy, deployment creation, preview record
  creation, and failures between those steps.
- **API lock interactions.** Model `domainMu`, per-project locks, secret/admin operations,
  previews, route locks, rollback, and reconciliation racing together.
- **Upgrade transaction.** Model release install/switch, state backup/restore, daemon health
  rollback, Caddy config migration, and partial failures. Real-server testing found an upgrade
  logging gap not covered by the model.
- **Crash/restart in feature models.** Add crash and recovery to `Secrets.tla`, `Previews.tla`,
  `Isolation.tla`, and `Environments.tla`.
- **v2 capacity pool design.** Model agents, scheduling, rescheduling, partial failure,
  network partitions, split brain, and global/per-node ingress convergence before implementation.

## Medium value

- Extend domain claims to preview and environment-specific hostnames.
- Model retention pruning against previews, active rollback, and cleanup races.
- Model backup/restore atomicity and partial-restore failures.
- Model environment target changes while projects remain active.
- Add data-flow labels for secret plaintext leakage paths.
- Add necessity experiments for newer mechanisms where a clear counterexample exists.

## Intentionally left to tests and operations

- Config deep-merge, validation, and environment resolution are deterministic pure functions;
  use Go table/property/fuzz tests.
- Engine API request formatting, log demultiplexing, stats parsing, registry auth, and fallback
  are tested with HTTP fakes, real Docker/Podman, and registry e2e.
- SQLite migrations, file locking, tar path traversal, encryption/tamper detection, and runtime
  flag behavior are better covered by Go tests, e2e, and security review.
- Kernel isolation, cgroup/capability enforcement, TLS/ACME, DNS, and host maintenance are
  external-system responsibilities, not TLA+ targets.
