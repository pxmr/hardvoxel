import { docsV010 } from "./v0.1.0";
import type { DocsVersion } from "./types";

export type { DocsVersion } from "./types";

/** Released documentation snapshots, newest first. */
export const docsVersions: readonly DocsVersion[] = [docsV010];

export const latestDocsVersion = docsVersions[0];

export function docsVersionSlug(version: string): string {
  return version.startsWith("v") ? version : `v${version}`;
}

export function docsVersionLabel(version: string): string {
  return docsVersionSlug(version);
}

export function findDocsVersion(value: string): DocsVersion | undefined {
  const normalized = value.startsWith("v") ? value.slice(1) : value;
  return docsVersions.find((version) => version.version === normalized);
}

export function docsVersionMarkdown(version: DocsVersion): string {
  return `# ${version.title}\n\n${version.intro}\n\n${version.preview}\n\n${version.body}`;
}
