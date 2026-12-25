import { describe, expect, test } from "bun:test";
import { readFileSync, readdirSync } from "node:fs";
import { join, relative, sep } from "node:path";

const routesDir = join(import.meta.dir, "../src/routes");
const excluded = new Set(["__root.tsx", "$.tsx", "deploy.tsx", "error.tsx"]);

function collectRouteFiles(dir = routesDir): string[] {
  const files: string[] = [];
  for (const entry of readdirSync(dir, { withFileTypes: true })) {
    const path = join(dir, entry.name);
    if (entry.isDirectory()) {
      files.push(...collectRouteFiles(path));
    } else if (entry.name.endsWith(".tsx")) {
      files.push(relative(routesDir, path).split(sep).join("/"));
    }
  }
  return files;
}

const routeFiles = collectRouteFiles()
  .filter((file) => !excluded.has(file))
  .sort();

describe("route metadata", () => {
  for (const file of routeFiles) {
    test(`${file} uses the shared page metadata`, () => {
      const source = readFileSync(join(routesDir, file), "utf8");
      expect(source).toContain("pageHead");
    });
  }
});
