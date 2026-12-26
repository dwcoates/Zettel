// oracle-runner.mjs -- vitest's own runner, in a process whose one fault is
// active before anything loads (oracle.mjs).
import { TestRunner } from "vitest";
import path from "node:path";
import { choose } from "../js/names.mjs";
import { Faults } from "../js/runtime.mjs";

/** How long a file may take to load, transforming its modules included, in milliseconds. */
const LOADING = 60_000;

export default class OracleRunner extends TestRunner {
  constructor(config) {
    super(config);
    const { count, fault, bound, root, only } = JSON.parse(process.env.ZETTEL_ORACLE);
    this.active = fault === 0 ? [] : [fault];
    this.bound = bound;
    this.root = root;
    this.only = only;
    this.faults = new Faults(count).install();
    this.faults.activate(this.active, LOADING);
  }

  // An endless loop ends when the test's own time would, so each suite and test
  // that begins has the whole of it.
  onCollected(files) {
    for (const file of files) {
      const within = `${path.relative(this.root, file.filepath)} > `;
      if (this.only !== null) choose(file, new Set(this.only.filter((name) => name.startsWith(within)).map((name) => name.slice(within.length))));
    }
    this.faults.activate(this.active, this.bound);
    return super.onCollected?.(files);
  }

  async onBeforeRunSuite(suite) {
    await super.onBeforeRunSuite(suite);
    this.faults.next();
  }

  async onBeforeRunTask(task) {
    await super.onBeforeRunTask(task);
    this.faults.next();
  }
}
