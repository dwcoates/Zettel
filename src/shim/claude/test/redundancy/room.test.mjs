// What a fault worker takes for the start of a node, whose modules hold no fault.
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import path from "node:path";
import { afterAll, afterEach, beforeAll, expect, it, vi } from "vitest";
import { startsNode } from "../../../../../tools/test/runner/internal/redundancy/vitestmeasure/js/room.mjs";

let dir;
beforeAll(() => {
  dir = mkdtempSync(path.join(tmpdir(), "room-"));
  writeFileSync(path.join(dir, "starts.sh"), "#!/bin/sh\nexec node server.js\n");
  writeFileSync(path.join(dir, "tool"), "#!/usr/bin/env node\nrun();\n");
  writeFileSync(path.join(dir, "tells.sh"), "#!/bin/sh\n# no node is started here\necho done\n");
  writeFileSync(path.join(dir, "notes.txt"), "start node by hand\n");
  mkdirSync(path.join(dir, "bin"));
  writeFileSync(path.join(dir, "bin", "installed"), "#!/usr/bin/env node\nrun();\n");
});
afterAll(() => rmSync(dir, { recursive: true }));
afterEach(() => vi.unstubAllEnvs());

it.each([
  ["node", true],
  ["/opt/bin/node", true],
  ['"/opt/bin/node" server.js', true],
  ["cd app && npm run build", true],
  ["starts.sh", true],
  ["sh starts.sh", true],
  ["tool", true],
  ["tells.sh", false],
  ["notes.txt", false],
  ["node_modules/thing", false],
  [".", false],
  ["", false],
])("%j starts one: %s", (one, starts) => {
  expect(startsNode(one, dir)).toBe(starts);
});

it("knows this node by its own path", () => {
  expect(startsNode(process.execPath, dir)).toBe(true);
});

it("knows a script by its name alone when it is on PATH, and only then", () => {
  const without = startsNode("installed --now", dir);
  vi.stubEnv("PATH", ["/nowhere", path.join(dir, "bin")].join(path.delimiter));

  expect([without, startsNode("installed --now", dir)]).toEqual([false, true]);
});
