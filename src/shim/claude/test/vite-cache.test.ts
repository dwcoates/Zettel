import path from "node:path";
import { fileURLToPath } from "node:url";
import { describe, expect, it } from "vitest";
import { viteCacheDir, vitestModuleCacheDir } from "../vite-cache.js";
import unitConfig from "../vitest.config.js";
import integrationConfig from "../vitest.integration.config.js";

/**
 * THE CACHE MUST NOT LIVE IN `node_modules`, a link into the shared store. A
 * config that took vitest's default would put it back there without a word
 * (see ../vite-cache.ts).
 */

const shimDir = path.dirname(fileURLToPath(new URL("../vite-cache.ts", import.meta.url)));

describe("the vite cache", () => {
  it.each([
    { name: "vite's cache directory", dir: viteCacheDir, want: ".vite-cache" },
    { name: "vitest's module cache", dir: vitestModuleCacheDir, want: path.join(".vite-cache", "vitest-modules") },
  ])("keeps $name in the shim package, outside node_modules", ({ dir, want }) => {
    expect(path.relative(shimDir, dir)).toBe(want);
  });
});

describe.each([
  { name: "vitest.config.ts", config: unitConfig },
  { name: "vitest.integration.config.ts", config: integrationConfig },
])("$name", ({ config }) => {
  it("sets its cacheDir to the shim's own", () => {
    expect(config.cacheDir).toBe(viteCacheDir);
  });

  it("keeps vitest's transformed modules in the shim's own module cache", () => {
    expect(config.test?.fsModuleCachePath).toBe(vitestModuleCacheDir);
  });
});
