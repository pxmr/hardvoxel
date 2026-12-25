import { createFileRoute } from "@tanstack/react-router";

import { DocsPage } from "@/components/DocsPage";
import { latestDocsVersion } from "@/content/docsets";
import { pageHead } from "@/lib/seo";

export const Route = createFileRoute("/docs/")({
  head: () =>
    pageHead({
      title: "Docs | Hardvoxel",
      description:
        "Install Hardvoxel on a Linux server, deploy prebuilt OCI images over HTTPS, manage secrets, and upgrade in place.",
      path: "/docs",
    }),
  component: () => <DocsPage version={latestDocsVersion} latestPath />,
});
