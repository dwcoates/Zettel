/**
 * ONLY THE DAEMON'S BOOT MAKES THE STATE ROOT, so no call in the shim that makes
 * missing parents may take a path under it (src/mkdir-below.ts). The daemon's own
 * list is src/daemon/reposcans/daemonrules/internal_stateroot_rules_test.go.
 */
import { readFileSync } from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";
import ts from "typescript";
import { describe, expect, it } from "vitest";
import { filesUnder } from "./files-under.js";

const SOURCE_ROOT = fileURLToPath(new URL("../src/", import.meta.url));

/** Every call left that makes missing parents, by file, each for the reason beside it. */
const PARENT_MAKERS: Readonly<Record<string, number>> = {
  "engine/fork-session.ts": 2, // an account's project directories
  "fake/index.ts": 2, // the mocked vendor's account directory
  "fake/vendor-files.ts": 1, // the mocked vendor's own files
  "locks.ts": 1, // the kernel-lock directory, not under the root
  "profiling.ts": 3, // the profiles root, not under the state root, and a test run's profiles
};

/** Whether OPTIONS, a mkdir's second argument, may ask for missing parents: anything but a literal that plainly does not. */
function mayMakeParents(options: ts.Expression | undefined): boolean {
  if (options === undefined || ts.isNumericLiteral(options)) return false;
  if (!ts.isObjectLiteralExpression(options)) return true;
  return options.properties.some((property) => {
    if (!ts.isPropertyAssignment(property)) return true;
    return property.name.getText() === "recursive" && property.initializer.kind !== ts.SyntaxKind.FalseKeyword;
  });
}

/** How many calls of TEXT may make missing parents. */
function parentMakingCalls(name: string, text: string): number {
  let count = 0;
  const visit = (node: ts.Node): void => {
    if (ts.isCallExpression(node)) {
      const called = ts.isPropertyAccessExpression(node.expression) ? node.expression.name.text : node.expression.getText();
      if (/^mkdir(Sync)?$/.test(called) && mayMakeParents(node.arguments[1])) count++;
    }
    ts.forEachChild(node, visit);
  };
  visit(ts.createSourceFile(name, text, ts.ScriptTarget.Latest, true));
  return count;
}

describe("the calls that make missing parents", () => {
  it("are the ones listed; a path under the state root is made with mkdirBelow", () => {
    const found = filesUnder(SOURCE_ROOT)
      .filter((file) => file.endsWith(".ts"))
      .map((file) => [path.relative(SOURCE_ROOT, file), parentMakingCalls(file, readFileSync(file, "utf8"))] as const)
      // mkdirBelow itself hands its caller's options on; its type holds no `recursive`.
      .filter(([file, count]) => count > 0 && file !== "mkdir-below.ts");

    expect(Object.fromEntries(found)).toEqual(PARENT_MAKERS);
  });

  it.each([
    { call: "mkdirSync(d, { recursive: true })", count: 1 },
    { call: "fs.mkdirSync(d, { mode: 0o700, recursive: true })", count: 1 },
    { call: "await fs.promises.mkdir(d, { recursive: true })", count: 1 },
    { call: "mkdirSync(d, options)", count: 1 },
    { call: "mkdirSync(d, { ...options })", count: 1 },
    { call: "mkdirSync(d)", count: 0 },
    { call: "mkdirSync(d, 0o700)", count: 0 },
    { call: "mkdirSync(d, { mode: 0o700 })", count: 0 },
    { call: "mkdirSync(d, { recursive: false })", count: 0 },
    { call: "mkdirBelow(root, d)", count: 0 },
  ])("count $call as $count", ({ call, count }) => {
    expect(parentMakingCalls("call.ts", call)).toBe(count);
  });
});
