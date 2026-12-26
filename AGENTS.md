# AGENTS.md

Instructions for AI agents and humans working in this repository.

## Read first

- `README.md`
- `ARCHITECTURE.md`
- `CORE.md`
- `VERSIONING.md`
- `ROADMAP.md`
- `DESIGN.md`
- `CONTRIBUTING.md`
- `SECURITY.md`

## Commands

```bash
bun install
go test ./...
bun test web/tests
bun run check
bun run lint
bun run build
bun run format:check
make e2e
```

## Layout

- `cmd/hardvoxel/`, `cmd/hardvoxel-daemon/` — Go CLI and daemon entry points.
- `internal/` — Go system packages: config, state, auth, secrets, runtime, ingress,
  deployer, API, daemon, and CLI.
- `web/` — TanStack Start site. Routes in `web/src/routes`, copy and data in `web/src/content`.
- `test/e2e.sh` — real Podman/Docker + Caddy smoke test.
- `test/sandbox/` — offline Pebble + Caddy ACME sandbox.
- `test/registry.sh` — private registry auth + deploy test.
- `test/ssh-admin.sh` — SSH admin integration test.
- `web/tests/` — web tests.

## Rules

- The system is Go. Keep it dependency-light and buildable with the standard toolchain.
- The web app is TypeScript/React. Do not move system code into the web app.
- The config schema lives in `internal/config/config.go`. Update the docs when it changes.
- Docs are the `/docs` route in `web/src/routes/docs.tsx` and the Markdown mirrors in
  `web/src/content/markdown/pages.ts`. Keep them in sync with the system.
- Do not add pricing, plans, company details, personal addresses, or a hosted-service CTA.
- Do not add analytics, trackers, or email capture without an explicit decision.
- Do not commit secrets. Use `.env.example` for names only.
- Never edit generated output: `web/src/routeTree.gen.ts`, `web/dist/`, `web/public/sitemap.xml`
  unless the change is intended and the tests are updated.

## Definition of done

- `go test ./...` passes.
- `bun test web/tests` passes.
- `bun run check` passes.
- `bun run lint` passes.
- `bun run build` passes.
- Docs updated for any CLI or config change.
- No generated files edited by hand.
