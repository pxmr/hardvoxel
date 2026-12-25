import { describe, expect, test } from "bun:test";

import {
  docsBody,
  docsIntro,
  docsMarkdown,
  docsPreview,
  docsTitle,
  docsVersionLabel,
  docsVersionMarkdown,
  docsVersionSlug,
  docsVersions,
  findDocsVersion,
  latestDocsVersion,
} from "../src/content/docs";
import { markdownForPath } from "../src/lib/markdown";

describe("versioned docs", () => {
  test("registry has unique semantic versions", () => {
    expect(docsVersions.length).toBeGreaterThan(0);
    const seen = new Set<string>();
    for (const version of docsVersions) {
      expect(version.version).toMatch(/^\d+\.\d+\.\d+$/);
      expect(seen.has(version.version)).toBe(false);
      seen.add(version.version);
    }
  });

  test("latest exports match the newest snapshot", () => {
    expect(latestDocsVersion).toBe(docsVersions[0]);
    expect(docsTitle).toBe(latestDocsVersion.title);
    expect(docsIntro).toBe(latestDocsVersion.intro);
    expect(docsPreview).toBe(latestDocsVersion.preview);
    expect(docsBody).toBe(latestDocsVersion.body);
    expect(docsMarkdown).toBe(docsVersionMarkdown(latestDocsVersion));
  });

  test("resolves versions by label or bare version", () => {
    expect(docsVersionSlug("0.1.0")).toBe("v0.1.0");
    expect(docsVersionLabel("v0.1.0")).toBe("v0.1.0");
    expect(findDocsVersion("v0.1.0")).toBe(latestDocsVersion);
    expect(findDocsVersion("0.1.0")).toBe(latestDocsVersion);
    expect(findDocsVersion("v9.9.9")).toBeUndefined();
  });

  test("serves markdown mirrors for versioned documentation", () => {
    const markdown = docsVersionMarkdown(latestDocsVersion);
    const slug = docsVersionSlug(latestDocsVersion.version);
    expect(markdownForPath(`/docs/${slug}`)).toBe(markdown);
    expect(markdownForPath(`/docs/${slug}/`)).toBe(markdown);
    expect(markdownForPath(`/docs/${latestDocsVersion.version}`)).toBe(markdown);
    expect(markdownForPath("/docs/v9.9.9")).toBeNull();
  });
});
