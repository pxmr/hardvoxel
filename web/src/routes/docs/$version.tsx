import { createFileRoute, notFound } from "@tanstack/react-router";

import { DocsPage } from "@/components/DocsPage";
import {
  docsVersionLabel,
  docsVersionSlug,
  findDocsVersion,
  latestDocsVersion,
} from "@/content/docsets";
import { pageHead } from "@/lib/seo";

export const Route = createFileRoute("/docs/$version")({
  loader: ({ params }) => {
    const version = findDocsVersion(params.version);
    if (!version) throw notFound();
    return { version };
  },
  head: ({ loaderData }) => {
    const version = loaderData?.version ?? latestDocsVersion;
    return pageHead({
      title: `Docs ${docsVersionLabel(version.version)} | Hardvoxel`,
      description: version.intro,
      path: `/docs/${docsVersionSlug(version.version)}`,
    });
  },
  component: DocsVersionPage,
});

function DocsVersionPage() {
  const { version } = Route.useLoaderData();
  return <DocsPage version={version} latestPath={false} />;
}
