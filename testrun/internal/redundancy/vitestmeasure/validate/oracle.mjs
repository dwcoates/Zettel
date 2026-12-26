// oracle.mjs -- what vitest itself says of one fault: the test files run as
// their package runs them, each in a process of its own, with the fault active
// from the start. Nothing of the measurement's workers, visits or runner is in
// it, so their verdicts can be held to this one's (validate.go).
//
//   node oracle.mjs <plan.json>
//
// The plan is {"package", "config", "sources", "tests", "only", "fault", "bound",
// "out"}, the sources absolute, the test files relative to the package, and fault
// 0 for none. "only" names the tests to run, "<file> > <test>", null for all.
import { readFileSync, writeFileSync } from "node:fs";
import { createRequire } from "node:module";
import path from "node:path";
import { fileURLToPath, pathToFileURL } from "node:url";
import { faultPlugin } from "../js/plugin.mjs";

const plan = JSON.parse(readFileSync(process.argv[2], "utf8"));

async function own(name) {
  const [scope, ...rest] = name.split("/");
  const root = createRequire(path.join(plan.package, "package.json")).resolve(`${scope}/package.json`);
  const entry = JSON.parse(readFileSync(root, "utf8")).exports[rest.length === 0 ? "." : `./${rest.join("/")}`];
  const pick = (one) => (typeof one === "string" ? one : pick(one.import ?? one.default));
  return import(pathToFileURL(path.join(path.dirname(root), pick(entry))).href);
}
const { startVitest } = await own("vitest/node");
const { parseAst } = await own("vite");

let count;
const tests = [];
const errors = [];
const reporter = {
  onTestRunEnd(modules, unhandled) {
    for (const module of modules) {
      const file = path.relative(plan.package, module.moduleId);
      for (const test of module.children.allTests()) {
        const { state, errors: found } = test.result();
        tests.push({ name: `${file} > ${test.fullName}`, state, error: found?.[0]?.message?.split("\n")[0] ?? "" });
      }
      for (const error of module.errors()) errors.push({ file, message: String(error.message).split("\n")[0] });
      // A suite whose hook fails has its tests skipped, and says why itself.
      for (const suite of module.children.allSuites()) {
        const within = Array.from(suite.children.allTests(), (test) => `${file} > ${test.fullName}`);
        for (const error of suite.errors()) errors.push({ file, tests: within, message: String(error.message).split("\n")[0] });
      }
    }
    // vitest puts the file it was running on an error nothing handled, but for a
    // thrown value that is no object.
    for (const error of unhandled) errors.push({ file: error.VITEST_TEST_PATH ? path.relative(plan.package, error.VITEST_TEST_PATH) : "", message: String(error.message).split("\n")[0] });
  },
};
const vitest = await startVitest(
  "test",
  plan.tests,
  {
    root: plan.package,
    config: path.join(plan.package, plan.config),
    configLoader: "runner",
    watch: false,
    runner: path.join(path.dirname(fileURLToPath(import.meta.url)), "oracle-runner.mjs"),
    pool: "forks",
    isolate: true,
    maxWorkers: 1,
    fileParallelism: false,
    fsModuleCache: false,
    cache: false,
    testTimeout: plan.bound,
    hookTimeout: plan.bound,
    retry: 0,
    reporters: [reporter],
    coverage: { enabled: false },
  },
  {
    plugins: [
      faultPlugin({
        files: plan.sources,
        parse: parseAst,
        laid: ({ faults }) => {
          count = faults.length;
          process.env.ZETTEL_ORACLE = JSON.stringify({ count, fault: plan.fault, bound: plan.bound, root: plan.package, only: plan.only });
        },
      }),
    ],
  },
);
await vitest.close();
writeFileSync(plan.out, JSON.stringify({ count, tests, errors }));
process.exit(0);
