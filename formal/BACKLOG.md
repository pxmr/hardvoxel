# Formal model backlog

The current TLA+ suite checks focused models for deploy/rollback, domains, secrets,
environments, container isolation, and installer transactions. This backlog records
useful future extensions and areas intentionally left to Go, e2e, and operational tests.

## High value

- **Secrets inside the core deploy/failure model.** Cover crashes, failed commits, rollback
  cancellation, concurrent rotation/removal, and cleanup interactions.
- **API lock interactions.** Model `domainMu`, per-project locks, secret/admin operations,
  route locks, rollback, and reconciliation racing together.
- **Crash/restart in feature models.** Add crash and recovery to `Secrets.tla`, `Isolation.tla`, and
  `Environments.tla`.
- **v2 capacity pool design.** Model agents, scheduling, rescheduling, partial failure,
  network partitions, split brain, and global/per-node ingress convergence before implementation.

## Medium value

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
