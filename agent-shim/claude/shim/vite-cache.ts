import { fileURLToPath } from "node:url";

/**
 * WHERE VITE AND VITEST KEEP THEIR WRITABLE CACHE, imported by both of this
 * package's vitest configs. Their defaults lie in `node_modules`, a link into
 * the shared store, whose trees are read-only: webapp/vite-cache.ts has the
 * whole account. test/vite-cache.test.ts holds both configs to it.
 */
export const viteCacheDir = fileURLToPath(new URL(".vite-cache", import.meta.url));

/** WHERE VITEST KEEPS ITS TRANSFORMED MODULES (`test.fsModuleCachePath`). */
export const vitestModuleCacheDir = fileURLToPath(new URL(".vite-cache/vitest-modules", import.meta.url));
