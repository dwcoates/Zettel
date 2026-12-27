// How a run is held to the tests it was asked for, in the measurement's workers
// and in the oracle its verdicts are held to.
import { expect, it } from "vitest";
import { choose, fullName } from "../../../../../tools/test/runner/internal/redundancy/vitestmeasure/js/names.mjs";

/** A task as vitest collects one: a test's `tasks` are undefined. */
function task(type, name, tasks, mode = "run") {
  const made = { type, name, mode, concurrent: true, retry: 2, repeats: 2, tasks };
  for (const one of tasks ?? []) one.suite = made;
  return made;
}

const collected = () => {
  const [one, two, off] = [task("test", "one"), task("test", "two"), task("test", "off", undefined, "skip")];
  const [first, second] = [task("suite", "first", [one, off]), task("suite", "second", [two])];
  return { one, two, off, first, second, file: task("file", "a.ts", [first, second]) };
};

it("names a test by its suites, and not by its file", () => {
  const { one } = collected();

  expect(fullName(one)).toBe("first > one");
});

it("skips every other test, and each suite left with none", () => {
  const { one, two, first, second, file } = collected();

  choose(file, new Set(["first > one"]));

  expect([file, first, one, second, two].map((each) => each.mode)).toEqual(["run", "run", "run", "skip", "skip"]);
});

it("runs no test its file skips, though asked for it", () => {
  const { off, file } = collected();

  choose(file, new Set(["first > off"]));

  expect([off.mode, file.mode]).toEqual(["skip", "skip"]);
});

it("runs one test at a time, once", () => {
  const { one, file } = collected();

  choose(file, new Set(["first > one"]));

  expect([one.concurrent, one.retry, one.repeats]).toEqual([false, 0, 0]);
});
