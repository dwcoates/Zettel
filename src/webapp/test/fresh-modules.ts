/**
 * A FRESH COPY OF THE APP'S MODULES, KEEPING THE GENERATED PROTOBUF ONES.
 *
 * A suite whose subject runs at import time (`src/main.ts` boots itself), or
 * that substitutes a module other files already loaded, evaluates the app
 * afresh. `vi.resetModules()` alone also drops every module of
 * `src/proto/gen/ts/`, and the next import decodes each generated descriptor
 * again: 1.6 of the 4.0 CPU-seconds of test/main.test.ts (profiled
 * 2026-12-23), and once more in every later file of the un-isolated process.
 *
 * Those modules hold nothing a test could need fresh: each is descriptors
 * built from constants, importing only the protobuf runtime and one another,
 * neither of which imports the app.
 */
import { vi } from "vitest";

/** Where the generated protobuf modules live, in a module's path. */
const GENERATED = "/proto/gen/ts/";

/** What vitest's module registry keeps of one module, as far as a reset clears it. */
interface EvaluatedModule {
  promise?: Promise<unknown>;
  exports?: unknown;
  evaluated: boolean;
}

/** The registry of the worker this file runs in. */
function evaluatedModules(): Map<string, EvaluatedModule> {
  const worker = Reflect.get(globalThis, "__vitest_worker__") as
    | { evaluatedModules?: { idToModuleMap?: Map<string, EvaluatedModule> } }
    | undefined;
  const modules = worker?.evaluatedModules?.idToModuleMap;
  if (modules === undefined) throw new Error("vitest: the worker states no module registry to reset");
  return modules;
}

/** Drop every module loaded so far but the generated protobuf ones, so the next import evaluates the app afresh. */
export function resetAppModules(): void {
  const kept = [...evaluatedModules()]
    .filter(([path, node]) => path.includes(GENERATED) && node.evaluated)
    .map(([, node]) => ({ node, promise: node.promise, exports: node.exports }));
  vi.resetModules();
  for (const { node, promise, exports } of kept) Object.assign(node, { promise, exports, evaluated: true });
}
