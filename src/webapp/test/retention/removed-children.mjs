#!/usr/bin/env node
// removed-children.mjs -- say whether the installed WebKit still keeps the
// children a node is emptied of, and whether src/removed-children.ts frees them.
//
//   node test/retention/removed-children.mjs [--count N]
//
// The web views' window is not the active one, which is when WebKit keeps them
// (up to 100,000 nodes a document); in the active window it frees them itself.
// So --count stays below 100,000.
//
// It drives the system's own WebKit, the one Emacs's web views run: the
// WebKit the webkit suite drives (Playwright's 18.0) never had the leak. Run it
// from webapp/ after a macOS update. Once no way keeps anything as the engine
// does it, src/removed-children.ts can go. Exits 1 when a way with the module
// installed keeps more than one child in a hundred. Half the children are
// dropped by an element in the document and half by one outside it, so half
// kept is a leak of one of the two.
//
// Output, 2026-12-24, WebKit 21623.1.14 (macOS 26.2), of 2,000 dropped: as the
// engine does it 2,000 kept by each way but `remove`; with the module, none.
import { spawnSync } from "node:child_process";
import { mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { parseArgs } from "node:util";
import { build } from "vite";

const here = fileURLToPath(new URL(".", import.meta.url));
const { values: args } = parseArgs({ options: { count: { type: "string", default: "2000" } } });
const count = Number(args.count);
const WAYS = ["remove", "replaceChildren", "textContent", "innerHTML", "innerText"];
// Bounds the web views' whole run. MEASURED 2026-12-24 at 2,000 children on a
// loaded machine (load average about 40): 8.1s. Three times that.
const RUN_BOUND_MS = 24_000;

const scratch = mkdtempSync(join(tmpdir(), "zettel-removed-children-"));
try {
  const out = await build({
    configFile: false,
    logLevel: "warn",
    build: { write: false, lib: { entry: join(here, "removed-children-page.ts"), formats: ["iife"], name: "removedChildren" } },
  });
  const page = join(scratch, "page.js");
  writeFileSync(page, [out].flat()[0].output[0].code);
  const binary = join(scratch, "RemovedChildren");
  const compiled = spawnSync("swiftc", ["-O", "-o", binary, join(here, "RemovedChildren.swift")], { stdio: "inherit" });
  if (compiled.status !== 0) throw new Error(`removed-children: swiftc exited ${compiled.status}`);
  const started = performance.now();
  const ran = spawnSync(binary, [page, String(count), ...WAYS], { encoding: "utf8", stdio: ["ignore", "pipe", "inherit"], timeout: RUN_BOUND_MS });
  if (ran.status !== 0) throw new Error(`removed-children: the web views' program ended with ${ran.signal ?? ran.status}`);
  console.error(`the web views ran for ${((performance.now() - started) / 1000).toFixed(1)}s`);
  const runs = ran.stdout.trim().split("\n").map((line) => JSON.parse(line));
  const kept = (way, released) => runs.find((r) => r.way === way && r.released === released).kept;
  console.log(`children kept of ${count} dropped, after three full collections`);
  console.table(Object.fromEntries(WAYS.map((way) => [way, { "as WebKit does it": kept(way, false), "with the module": kept(way, true) }])));
  if (WAYS.some((way) => kept(way, true) > count / 100)) process.exitCode = 1;
} finally {
  rmSync(scratch, { recursive: true, force: true });
}
