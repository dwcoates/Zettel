// named-files.mjs -- `vitest run` of exactly the test files its command line
// names, listing no directory to find them.
//
//   node named-files.mjs run <vitest options> <test file>...
//
// It is run in the package's directory, with the package's own vitest and the
// command line that vitest would take.
//
// VITEST WALKS THE PACKAGE TO FIND ITS FILES, even to run one it was named: it
// lists every directory its include globs can match and then drops what no name
// matches. A test unit is confined to what its reuse key holds
// (tools/test/runner/internal/reuse), so every key had to hold those listings, and a file
// added or removed anywhere in the package reran every test file of it. The
// runner knows the files, so vitest is given its list instead of making it.
//
// `testFilesList` is vitest's own memory of that walk, which it reads before
// walking and does not publish. A vitest that renamed it would walk again: the
// profile refuses the listing, vitest finds no test file, and the unit fails.
//
// THE CONFIG IS LOADED BY VITE'S MODULE RUNNER for the same reason. Vite's
// default bundles it with esbuild, which finds an import by listing its
// directory, and the configs import from the checkout's bin/.
import { createRequire } from "node:module";
import path from "node:path";
import { pathToFileURL } from "node:url";

const vitestOf = createRequire(path.resolve("package.json")).resolve("vitest/node");
const { createCLI, parseCLI, startVitest } = await import(pathToFileURL(vitestOf).href);

const argv = process.argv.slice(2);
// `vitest run` checks its options as it runs the command, which parseCLI leaves
// out: one a new vitest has renamed would be ignored.
const cli = createCLI();
cli.parse(["node", "vitest", ...argv], { run: false });
cli.matchedCommand.checkUnknownOptions();
cli.matchedCommand.checkOptionValue();

const { filter, options } = parseCLI(["vitest", ...argv]);
if (filter.length === 0) throw new Error("named-files.mjs: no test file is named");
const files = filter.map((file) => path.resolve(file));

const givenFiles = {
  name: "zettel-named-files",
  configureVitest({ project }) {
    project.testFilesList = [...files];
  },
};

const vitest = await startVitest(filter, { ...options, configLoader: "runner" }, { plugins: [givenFiles] });
await vitest.exit();
