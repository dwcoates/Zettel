// worker.mjs -- one vitest process of `testrun redundancy vitest`, which
// serves a package's modules rewritten (plugin.mjs) and runs its test
// files under the faults it is asked for (runner.mjs).
//
//   node worker.mjs <plan.json>
//
// The plan is {"package", "config", "environment", "files", "layout", "request",
// "requests", "answers"}: the npm package's directory, its vitest config
// relative to it, the environment its files run in ("" for the config's own),
// the sources that hold faults, where the layout of the faults is written, where
// a request is, and the two pipes. The layout is written before anything is
// asked for. Where it stands already, this process's own must be the same,
// whichever config it is started with.
import { existsSync, readFileSync, renameSync, writeFileSync } from "node:fs";
import { createRequire } from "node:module";
import path from "node:path";
import { fileURLToPath, pathToFileURL } from "node:url";
import { faultPlugin } from "./plugin.mjs";

const plan = JSON.parse(readFileSync(process.argv[2], "utf8"));
const here = path.dirname(fileURLToPath(import.meta.url));

/** The package's own copy of a module, by the entry its `import` condition names. */
async function own(name) {
  const [scope, ...rest] = name.split("/");
  const root = createRequire(path.join(plan.package, "package.json")).resolve(`${scope}/package.json`);
  const entry = JSON.parse(readFileSync(root, "utf8")).exports[rest.length === 0 ? "." : `./${rest.join("/")}`];
  const pick = (one) => (typeof one === "string" ? one : pick(one.import ?? one.default));
  return import(pathToFileURL(path.join(path.dirname(root), pick(entry))).href);
}

const { startVitest } = await own("vitest/node");
const { loadConfigFromFile, parseAst } = await own("vite");
const config = path.join(plan.package, plan.config);
// Bundling the config would write beside it, where a faulted process may not.
const configLoader = "runner";

let { environment } = plan;
if (environment === "") {
  const loaded = await loadConfigFromFile({ command: "serve", mode: "test" }, config, plan.package, undefined, undefined, configLoader);
  environment = loaded?.config.test?.environment ?? "node";
}

function laid(layout) {
  if (existsSync(plan.layout)) {
    const { hash } = JSON.parse(readFileSync(plan.layout, "utf8"));
    if (hash !== layout.hash) throw new Error(`worker: ${plan.config} lays the faults out otherwise than ${plan.layout}: a source changed since, or the configs strip it differently`);
    return;
  }
  // At once: a layout that is there is whole.
  writeFileSync(`${plan.layout}.new`, JSON.stringify(layout));
  renameSync(`${plan.layout}.new`, plan.layout);
}

process.env.ZETTEL_FAULTS = JSON.stringify({ environment, layout: plan.layout, request: plan.request, requests: plan.requests, answers: plan.answers });
const seed = path.join(here, "seed.mjs");
const vitest = await startVitest(
  "test",
  [],
  {
    root: plan.package,
    config,
    configLoader,
    environment: path.join(here, "environment.mjs"),
    watch: false,
    include: [seed],
    dir: here,
    runner: path.join(here, "runner.mjs"),
    execArgv: ["--import", pathToFileURL(path.join(here, "packages.mjs")).href],
    // One worker keeps its modules' code from visit to visit; the runner has
    // them evaluated anew.
    pool: "forks",
    isolate: false,
    maxWorkers: 1,
    fileParallelism: false,
    // A module kept from another process would hold that one's numbers.
    fsModuleCache: false,
    // How long each file took last time, which vitest keeps beneath the
    // package, where a faulted process may not write.
    cache: false,
    reporters: ["default"],
    coverage: { enabled: false },
    includeTaskLocation: true,
  },
  { plugins: [faultPlugin({ files: plan.files, parse: parseAst, laid })] },
);
await vitest.close();
