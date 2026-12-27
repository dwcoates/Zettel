// faulted.mjs -- runs a snippet of TypeScript as `testrun redundancy vitest`
// serves it: its types stripped by vite, its faults laid out behind switches.
import { parseAst, transformWithEsbuild } from "vite";
import { Faults } from "../../../../../tools/test/runner/internal/redundancy/vitestmeasure/js/runtime.mjs";
import { layOut } from "../../../../../tools/test/runner/internal/redundancy/vitestmeasure/js/schema.mjs";

/** Long enough for any snippet here, which takes microseconds. */
const BOUND = 50;

/**
 * SOURCE laid out. `under(op, use)` is what USE answers, given the module's
 * exports, evaluated and run with every fault called OP active; `{threw}` where
 * it throws. `traced(use)` is the operators whose faults would change something.
 */
export async function faulted(source) {
  const { code: text } = await transformWithEsbuild(source, "snippet.ts", { target: "esnext" });
  const { code, faults } = layOut(text, parseAst(text), 1);
  const { code: body } = await transformWithEsbuild(code, "snippet.js", { format: "cjs", target: "esnext" });
  const runtime = new Faults(faults.length).install();
  const evaluate = () => {
    const module = { exports: {} };
    new Function("module", "exports", "require", "log", body)(module, module.exports, undefined, { error: () => "error", warn: () => "warn", info: () => "info", debug: () => "debug" });
    return module.exports;
  };
  const run = async (use) => {
    try {
      return await use(evaluate());
    } catch (error) {
      return { threw: error.name === "Hang" ? "Hang" : error.message };
    } finally {
      runtime.clear();
    }
  };
  const ids = (op) => faults.flatMap((fault, i) => (fault.op === op ? [i + 1] : []));
  return {
    text,
    code,
    faults,
    under(op, use) {
      const active = ids(op);
      if (active.length === 0) throw new Error(`no fault "${op}" among ${faults.map((fault) => fault.op).join(", ")}`);
      runtime.activate(active, BOUND);
      return run(use);
    },
    clean(use) {
      runtime.clear();
      return run(use);
    },
    async traced(use) {
      const { reached, changed } = runtime.record();
      await run(use);
      const named = (flags) => [...new Set(faults.filter((_, i) => flags[i + 1] === 1).map((fault) => fault.op))].sort();
      return { reached: named(reached), changed: named(changed) };
    },
  };
}
