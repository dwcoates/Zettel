import { existsSync, readdirSync, rmSync, statSync, writeFileSync } from "node:fs";
import path from "node:path";
import { describe, expect, it } from "vitest";
import { mkdirBelow } from "../src/mkdir-below.js";
import { logRecordsSince, logSinkMark } from "./log-records.js";
import { testTempDir } from "./temp-dir.js";

describe("mkdirBelow", () => {
  it("makes every missing directory between the root and the one asked for, under the asked mode", () => {
    const root = testTempDir("mkdir-below-");

    mkdirBelow(root, path.join(root, "a", "b"), { mode: 0o700 });

    expect([path.join(root, "a"), path.join(root, "a", "b")].map((dir) => statSync(dir).mode & 0o777)).toEqual([0o700, 0o700]);
  });

  it("leaves a directory that is already there as it is", () => {
    const root = testTempDir("mkdir-below-");
    const dir = path.join(root, "a");
    mkdirBelow(root, dir);
    writeFileSync(path.join(dir, "f"), "kept");

    mkdirBelow(root, dir);

    expect(readdirSync(dir)).toEqual(["f"]);
  });

  it("throws under a removed root, records it once at error, and leaves the root absent", () => {
    const root = testTempDir("mkdir-below-");
    rmSync(root, { recursive: true });
    const mark = logSinkMark();

    expect(() => mkdirBelow(root, path.join(root, "a", "b"))).toThrow(/ENOENT/);

    expect(existsSync(root)).toBe(false);
    expect(logRecordsSince(mark)).toMatchObject([{ level: "error", context: { state_root: root, directory: path.join(root, "a", "b") } }]);
  });

  it("throws when a file stands where a directory belongs, and does not call the root gone", () => {
    const root = testTempDir("mkdir-below-");
    writeFileSync(path.join(root, "a"), "");
    const mark = logSinkMark();

    expect(() => mkdirBelow(root, path.join(root, "a", "b"))).toThrow(/EEXIST/);

    expect(logRecordsSince(mark)).toEqual([]);
  });

  it.each([
    { name: "the root itself", dir: "/state" },
    { name: "a directory above it", dir: "/" },
    { name: "a sibling whose name begins with its own", dir: "/state-other/a" },
  ])("refuses $name", ({ dir }) => {
    expect(() => mkdirBelow("/state", dir)).toThrow(/is not below/);
  });

  it("makes a directory whose name begins with two dots", () => {
    const root = testTempDir("mkdir-below-");

    mkdirBelow(root, path.join(root, "..a"));

    expect(readdirSync(root)).toEqual(["..a"]);
  });
});
