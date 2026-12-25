import { readdirSync } from "node:fs";
import { join, relative, sep } from "node:path";

const routesDir = join(import.meta.dir, "../src/routes");

function routeFiles(dir = routesDir): string[] {
  const files: string[] = [];
  for (const entry of readdirSync(dir, { withFileTypes: true })) {
    const path = join(dir, entry.name);
    if (entry.isDirectory()) {
      files.push(...routeFiles(path));
    } else if (entry.name.endsWith(".tsx")) {
      files.push(relative(routesDir, path).split(sep).join("/"));
    }
  }
  return files;
}

/**
 * Indexable static routes derived from the file-based router. Excludes the root
 * layout, the catch-all, the dev-only error preview, the /deploy redirect, and
 * dynamic routes.
 */
export function staticRoutes(): string[] {
  return routeFiles()
    .map((file) => file.replace(/\.tsx$/, ""))
    .filter((name) => {
      const segments = name.split("/");
      if (segments.some((segment) => segment.startsWith("__") || segment.includes("$"))) {
        return false;
      }
      return name !== "deploy" && name !== "error";
    })
    .map((name) => {
      const segments = name.split("/");
      if (segments[segments.length - 1] === "index") segments.pop();
      return segments.length === 0 ? "/" : `/${segments.join("/")}`;
    });
}
