import { docsVersionMarkdown, latestDocsVersion } from "./docsets";

export * from "./docsets";

export const docsTitle = latestDocsVersion.title;
export const docsIntro = latestDocsVersion.intro;
export const docsPreview = latestDocsVersion.preview;
export const docsBody = latestDocsVersion.body;
export const docsMarkdown = docsVersionMarkdown(latestDocsVersion);
