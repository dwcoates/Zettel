// names.mjs -- what the measurement's halves in one worker call things.

/** Where environment.mjs leaves the page the worker is in, for room.mjs. */
export const PAGE = Symbol.for("zettel.redundancy.page");

/** A test's "<describe> > ... > <test>" name. */
export function fullName(task) {
  const names = [];
  for (let t = task; t && t.type !== "file" && t.name; t = t.suite) names.unshift(t.name);
  return names.join(" > ");
}

/** Where packages.mjs leaves the function that has every package evaluated anew. */
export const PACKAGES = Symbol.for("zettel.redundancy.packages");

/** Skip every test under TASK whose name is not WANTED, and every suite left with none. */
export function choose(task, wanted) {
  // One test runs at a time, once: a fault must be one test's to catch.
  task.concurrent = false;
  if (task.type === "test") {
    task.retry = 0;
    task.repeats = 0;
    if (!wanted.has(fullName(task))) task.mode = "skip";
    return task.mode === "run" || task.mode === "queued";
  }
  const some = task.tasks.map((one) => choose(one, wanted)).some(Boolean);
  if (!some) task.mode = "skip";
  return some;
}
