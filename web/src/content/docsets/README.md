# Versioned docs

`/docs` renders the newest entry in `docsVersions`. Each release keeps an immutable snapshot at
`/docs/v<version>` (for example `/docs/v0.1.0`).

To publish a new release:

1. Copy the previous snapshot module to `v<version>.ts` and update its content.
2. Add the new version at the front of `docsVersions` in `index.ts`.
3. Keep older snapshot modules unchanged so versioned URLs reproduce released docs.

Markdown negotiation is generated from the same registry in `web/src/content/markdown/pages.ts`.
