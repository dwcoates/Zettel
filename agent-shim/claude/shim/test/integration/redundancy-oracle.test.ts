/**
 * What `testrun redundancy validate` holds the measurement's verdicts to
 * (tools/test/runner/internal/redundancy/vitestmeasure/validate/oracle.mjs): a real
 * vitest over the package in test/redundancy/fixture, asked as the validation
 * asks it.
 */
import { execFile } from "node:child_process";
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { promisify } from "node:util";
import { afterAll, beforeAll, expect, it } from "vitest";

const at = (name: string): string => fileURLToPath(new URL(name, import.meta.url));
const ORACLE = at("../../../../../tools/test/runner/internal/redundancy/vitestmeasure/validate/oracle.mjs");
const PACKAGE = at("../redundancy/fixture");
const WAITS = "cases/broken.case.ts > broken > readied > waits for it";
const STANDS = "cases/broken.case.ts > broken > stands alone";

interface Said {
  count: number;
  tests: { name: string; state: string; error: string }[];
  errors: { file: string; tests?: string[]; message: string }[];
}

let dir: string;
beforeAll(() => {
  dir = mkdtempSync(path.join(tmpdir(), "oracle-"));
});
afterAll(() => {
  rmSync(dir, { recursive: true });
});

async function ask(only: string[] | null): Promise<Said> {
  const [plan, out] = [path.join(dir, "plan.json"), path.join(dir, "out.json")];
  writeFileSync(plan, JSON.stringify({ package: PACKAGE, config: "vitest.config.mjs", sources: [path.join(PACKAGE, "src/rate.ts")], tests: ["cases/broken.case.ts"], only, fault: 0, bound: 1000, out }));
  // None of this run's own vitest variables.
  const env = { PATH: process.env.PATH, HOME: process.env.HOME, TMPDIR: process.env.TMPDIR };
  await promisify(execFile)(process.execPath, [ORACLE, plan], { cwd: PACKAGE, env });
  return JSON.parse(readFileSync(out, "utf8")) as Said;
}

const ended = (said: Said): Record<string, string> => Object.fromEntries(said.tests.map((test) => [test.name, test.state]));

it("tells what broke a suite, and which tests are its own", async () => {
  const said = await ask(null);

  expect(ended(said)).toEqual({ [WAITS]: "skipped", [STANDS]: "passed" });
  expect(said.errors).toEqual([{ file: "cases/broken.case.ts", tests: [WAITS], message: "not ready" }]);
});

it("runs the tests named and no other's hooks", async () => {
  const said = await ask([STANDS]);

  expect(ended(said)).toEqual({ [WAITS]: "pending", [STANDS]: "passed" });
  expect(said.errors).toEqual([]);
});
