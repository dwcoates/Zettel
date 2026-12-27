/** test/settled.ts is how every unit test waits for the work under way, and asks whether a promise settled. */
import { describe, expect, it } from "vitest";
import { readFileSync } from "node:fs";
import path from "node:path";
import { codeUnder, testDir } from "./files-under.js";

describe("settledByNextTask", () => {
  it("is how every never-settles test asks, so no suite hand-rolls the check", () => {
    // Arrange
    const users = ["page-teardown.test.ts", "rpc/unary.test.ts", "rpc/client-log-sink.test.ts"];

    // Act
    const handRolled = users.filter((file) => readFileSync(path.join(testDir, file), "utf8").includes("let settled"));

    // Assert
    expect(handRolled).toEqual([]);
  });
});

describe("settle", () => {
  /** A promise one turn of the event loop resolves, made by hand. */
  const TURN =
    /new Promise(?:<[^>]*>)?\(\s*(?:setImmediate\b|\((\w+)\) =>\s*\{?\s*(?:(?:globalThis|window)\.)?(?:setTimeout|setImmediate)\(\s*(?:\1|\(\) => \1\(\))\s*(?:,\s*[01]\s*)?\))/;
  /** One wait that only lets a turn or a microtask pass. */
  const EMPTY_TURN = String.raw`await (?:settle\(\)|Promise\.resolve\(\)|vi\.advanceTimersByTimeAsync\(0\));`;
  /** One wait that says nothing of what it waits for. */
  const EMPTY_WAIT = String.raw`(?:${EMPTY_TURN}|await new Promise[^;]*;)`;
  /** A guessed number of turns: a counted loop whose whole body is an empty wait, or empty turns in a row. */
  const GUESSED_TURNS = new RegExp(
    String.raw`for \(let \w+ = 0; \w+ < [\w.]+; [^)]*\)\s*(?:${EMPTY_WAIT}|\{\s*${EMPTY_WAIT}\s*\})|${EMPTY_TURN}\s*${EMPTY_TURN}`,
  );

  it.each([
    { wait: "await new Promise((resolve) => setTimeout(resolve, 0));", refused: true },
    { wait: "await new Promise<void>((r) => globalThis.setTimeout(r, 0));", refused: true },
    { wait: "await new Promise((resolve) => setImmediate(resolve));", refused: true },
    { wait: "for (let i = 0; i < 20; i += 1) await vi.advanceTimersByTimeAsync(0);", refused: true },
    { wait: "for (let i = 0; i < 5; i++) await Promise.resolve();", refused: true },
    { wait: "for (let i = 0; i < 3; i += 1) {\n  await settle();\n}", refused: true },
    { wait: "await new Promise((r) => setTimeout(r));", refused: true },
    { wait: "await new Promise((r) => window.setTimeout(r, 1));", refused: true },
    { wait: "await new Promise<void>((r) => { setTimeout(() => r(), 0); });", refused: true },
    { wait: "await new Promise(setImmediate);", refused: true },
    { wait: "for (let i = 0; i < TURNS; i += 1) await Promise.resolve();", refused: true },
    { wait: "await Promise.resolve();\n  await Promise.resolve();", refused: true },
    { wait: "await settle();\nawait settle();", refused: true },
    { wait: "await settle();", refused: false },
    { wait: "await settle();\nbutton.click();\nawait settle();", refused: false },
    { wait: "await new Promise((resolve) => setTimeout(resolve, 200));", refused: false },
    { wait: "await new Promise((resolve) => setTimeout(resolve, 200));\nawait settle();", refused: false },
    { wait: "for (let i = 0; i < 3; i += 1) {\n  await settle();\n  button.click();\n}", refused: false },
    { wait: "for (let i = 0; i < clicks; i += 1) await click(heading(host));", refused: false },
  ])("tells a hand-made wait from the shared one: $wait", ({ wait, refused }) => {
    // Act
    const caught = TURN.test(wait) || GUESSED_TURNS.test(wait);

    // Assert
    expect(caught).toBe(refused);
  });

  it("is the unit tests' one wait for the work under way, so none guesses how many turns it takes", () => {
    // Arrange: the browser tiers wait on real time and real frames, and the
    // integration harness settles a page over a real socket.
    const elsewhere = ["webkit/", "webapp-layer/", "integration/", "settled."];
    const suites = [...codeUnder(testDir)].filter(([file]) => !elsewhere.some((prefix) => file.startsWith(prefix)));

    // Act
    const offenders = suites.filter(([, code]) => TURN.test(code) || GUESSED_TURNS.test(code)).map(([file]) => file);

    // Assert
    expect(offenders).toEqual([]);
  });
});
