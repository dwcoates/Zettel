// @vitest-environment node
/**
 * THE LINT'S REACH: what the webapp's eslint config leaves out. The lint itself
 * is the `webapp-rules:lint` unit (`npm run lint`, bin/lint.mjs), which the merge
 * gate runs first, with the rules.
 */
import { ESLint } from "eslint";
import { beforeAll, describe, expect, it } from "vitest";
import { webappRoot } from "./files-under.js";

/** Loading eslint and the webapp's config, 0.93s (measured 2026-12-23, load 32). */
const CONFIG_LOAD_TIMEOUT_MS = 2_500;

describe("the webapp's eslint ignores", () => {
  const eslint = new ESLint({ cwd: webappRoot });

  // The first question asked loads the config, which is no case's cost.
  beforeAll(async () => {
    await eslint.isPathIgnored("src/main.ts");
  }, CONFIG_LOAD_TIMEOUT_MS);

  // A run confined to its declared inputs may not list these directories, so
  // an eslint walk that enters one fails the whole lint.
  it.each(["dist", "coverage", "node_modules", ".typecheck-cache", ".lint-cache", ".vite-cache", ".node_modules.lock"])("leave out %s/", async (dir) => {
    // Act / Assert
    expect(await eslint.isPathIgnored(`${dir}/file.js`)).toBe(true);
  });

  it("keep the sources", async () => {
    // Act / Assert
    expect(await eslint.isPathIgnored("src/main.ts")).toBe(false);
  });
});
