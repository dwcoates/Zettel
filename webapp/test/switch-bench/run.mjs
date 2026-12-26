#!/usr/bin/env node
// run.mjs -- measure a switch between workspace pages, first and repeated,
// phase by phase, without the owner's editor.
//
//   node test/switch-bench/run.mjs [--bundle NAME=DIR]... [--repeats N]
//        [--pages N] [--rows N] [--kinds a,b,c] [--feed FILE]...
//        [--rounds N] [--dwell S] [--open-delay MS]
//        [--sample-first FILE] [--sample-repeats FILE] [--out FILE]
//
// It serves a production bundle with the scripted daemon
// (test/retention/serve.ts), compiles SwitchBench.swift, which shows and hides
// the pages as Emacs does, and prints each phase of its switches (phases.ts).
// Run it from webapp/. Its window stands in front while it runs and never
// takes the keyboard.
//
// COMPARE TWO BUILDS IN ONE RUN: name each with --bundle, and --repeats of them
// alternate, so the host's load falls on both alike. With no --bundle it
// builds the tree it stands in.
//
// A --feed is a served feed page (a zettel.v1.GetFeedPageResponse in protojson)
// shown in place of built rows, one page a file. A page read from a live daemon
// holds a conversation, so such a file never enters the repository.
//
// --sample-first and --sample-repeats write the first page's process through
// `sample`: from its first load, or across the repeated switches. An
// --open-delay holds the feed's answer back so the sampler attaches first.
import { spawn, spawnSync } from "node:child_process";
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { parseArgs } from "node:util";
import { build, createServer } from "vite";

const here = fileURLToPath(new URL(".", import.meta.url));
const webapp = fileURLToPath(new URL("../..", import.meta.url));

const { values: args } = parseArgs({
  options: {
    bundle: { type: "string", multiple: true, default: [] },
    repeats: { type: "string", default: "1" },
    pages: { type: "string", default: "4" },
    rows: { type: "string", default: "50" },
    kinds: { type: "string", default: "" },
    feed: { type: "string", multiple: true, default: [] },
    rounds: { type: "string", default: "3" },
    dwell: { type: "string", default: "1.2" },
    "open-delay": { type: "string", default: "0" },
    "sample-first": { type: "string", default: "" },
    "sample-repeats": { type: "string", default: "" },
    // Bounds one page's load to its drawn message, beyond --open-delay.
    // MEASURED 2026-12-23 in this program at a load average of 40 to 80: 0.94s
    // at worst over 21 pages of real rows. Two and a half times that.
    "drawn-bound": { type: "string", default: "2.4" },
    out: { type: "string", default: "" },
  },
});

const scratch = mkdtempSync(join(tmpdir(), "zettel-switch-bench-"));
const vite = await createServer({ root: webapp, configFile: join(webapp, "vite.config.ts"), server: { middlewareMode: true }, logLevel: "warn" });
try {
  const serve = await vite.ssrLoadModule(join(here, "../retention/serve.ts"));
  const phases = await vite.ssrLoadModule(join(here, "phases.ts"));

  const bundles = args.bundle.map((named) => {
    const at = named.indexOf("=");
    if (at < 1) throw new Error(`switch bench: --bundle takes NAME=DIR, not "${named}"`);
    return { name: named.slice(0, at), dir: named.slice(at + 1) };
  });
  if (bundles.length === 0) {
    const dir = join(scratch, "bundle");
    await build({ root: webapp, configFile: join(webapp, "vite.config.ts"), logLevel: "warn", build: { outDir: dir, emptyOutDir: true } });
    bundles.push({ name: "this tree", dir });
  }

  const binary = join(scratch, "SwitchBench");
  const compiled = spawnSync("swiftc", ["-O", "-o", binary, join(here, "SwitchBench.swift")], { stdio: "inherit" });
  if (compiled.status !== 0) throw new Error(`switch bench: swiftc exited ${compiled.status}`);

  const feeds = args.feed.map((file) => JSON.parse(readFileSync(file, "utf8")));
  const pageCount = feeds.length > 0 ? feeds.length : Number(args.pages);
  const workspaces = Array.from({ length: pageCount }, (_, i) => `sb${i}`);
  const kinds = args.kinds === "" ? [...serve.RETENTION_ROW_KINDS] : serve.parseRowKinds(args.kinds);

  /** Run the bench once over DIR's bundle: the switches it made and what the pages recorded. */
  const measure = async (dir) => {
    const server = await serve.startRetentionServer({
      bundle: dir,
      webappBuild: serve.bundleBuildOf(readFileSync(join(dir, "index.html"), "utf8")),
      workspaces,
      kinds,
      rows: Number(args.rows),
      servedPages: Object.fromEntries(feeds.map((feed, i) => [workspaces[i], feed])),
      openDelayMs: Number(args["open-delay"]),
    });
    const planFile = join(scratch, "plan.json");
    writeFileSync(
      planFile,
      JSON.stringify({
        pages: server.pages,
        rounds: Number(args.rounds),
        dwellSeconds: Number(args.dwell),
        drawnBoundSeconds: Number(args["drawn-bound"]) + Number(args["open-delay"]) / 1000,
        sampleFirst: args["sample-first"],
        sampleRepeats: args["sample-repeats"],
      }),
    );
    const child = spawn(binary, [planFile], { stdio: ["ignore", "pipe", "inherit"] });
    let printed = "";
    child.stdout.on("data", (chunk) => {
      printed += chunk.toString();
    });
    const code = await new Promise((resolve) => child.on("exit", resolve));
    const records = server.records();
    for (const line of server.problems()) console.error(`switch bench: logged ${line}`);
    await server.stop();
    if (code !== 0) throw new Error(`switch bench: SwitchBench exited ${code}`);
    const marks = printed.split("\n").filter((line) => line !== "").map((line) => JSON.parse(line));
    return { marks, records };
  };

  const runs = [];
  for (let repeat = 1; repeat <= Number(args.repeats); repeat++) {
    for (const { name, dir } of bundles) {
      console.error(`switch bench: run ${repeat} of ${args.repeats}, ${name}`);
      runs.push({ name, ...(await measure(dir)) });
    }
  }
  if (args.out !== "") writeFileSync(args.out, runs.map((run) => JSON.stringify(run) + "\n").join(""));

  console.log(
    phases.formatPhases(
      bundles.map(({ name }) => {
        const times = new Map();
        for (const run of runs.filter((r) => r.name === name)) {
          for (const [kind, wanted] of [["first", phases.FIRST_PHASES], ["repeat", phases.REPEAT_PHASES]]) {
            for (const [phase, values] of phases.phaseTimes(kind, wanted, run.marks, run.records)) {
              times.set(phase, [...(times.get(phase) ?? []), ...values]);
            }
          }
        }
        return { name, times };
      }),
    ),
  );
} finally {
  await vite.close();
  rmSync(scratch, { recursive: true, force: true });
}
