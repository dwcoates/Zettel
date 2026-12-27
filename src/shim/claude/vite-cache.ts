import path from "node:path";

/**
 * WHERE VITE AND VITEST KEEP THEIR WRITABLE CACHE, imported by both of this
 * package's vitest configs. Their defaults lie in `node_modules`, a link into
 * the shared store, whose trees are read-only: src/webapp/vite-cache.ts has the
 * whole account. test/vite-cache.test.ts holds both configs to it.
 */
export const viteCacheDir = path.join(import.meta.dirname, ".vite-cache");

/** WHERE VITEST KEEPS ITS TRANSFORMED MODULES (`test.fsModuleCachePath`). */
export const vitestModuleCacheDir = path.join(viteCacheDir, "vitest-modules");
