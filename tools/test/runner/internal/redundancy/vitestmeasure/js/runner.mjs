// runner.mjs -- the vitest runner that runs test files under faults, one
// request after another, in one worker.
//
// EACH REQUEST IS A VISIT to one test file: every module is evaluated anew, and
// every package's (packages.mjs), with the faults already active, then the named tests run, then the file's own
// teardown, and what the visit left outside the modules is cleared (room.mjs).
// So a fault that acts while a module loads is seen, and no test finds what an
// earlier visit left. Where some of it cannot be cleared, the answer says so,
// and the measurement ends the worker.
//
// The worker's list of files grows as requests come: vitest walks the array
// itself, so a file added while the last one ends is the next it runs. The
// first is seed.mjs, which only opens the list.
//
// A request is one file, written whole before a line through a named pipe says
// it is there, so asking never waits on a worker that died. What the worker
// says goes line by line through another pipe. The measurement holds the far
// end of both open:
//
//   {"visit": 7, "file": "<path>", "tests": ["a > b"], "faults": [12],
//    "trace": false, "bound": 850}
//   {"visit": 7, "began": "a > b"}
//   {"visit": 7, "tests": [{"name", "line", "state", "ms", "hung", "error"}],
//    "errors": [{"message", "hung"}], "refused", "node", "held": ["<kind>"],
//    "full", "cpuMs", "wallMs", "usedMs", "reached", "changed", "loaded"}
//
// `{"end": true}` ends the worker. `tests` of a request may be empty, and the
// file is then only loaded, or null, for all of them. An error outside every
// test (a module that does not load, a suite's hook, a rejection nobody
// handled) is in `errors`. A test is hung whose loop a fault made endless,
// whatever became of the error that ended it. `refused` says something was not
// permitted, `node` that a node was started, whose modules hold no fault, and
// `held` what could not be cleared. `full` says the worker has grown past what
// one may: node lets go of no module it evaluated. `cpuMs` and `wallMs` are the visit's own,
// `usedMs` all the CPU since the last answer. A trace answers three sets of
// faults: those reached, those that changed something, and those that had when
// the file was loaded and no test had begun.
import fs from "node:fs";
import { TestRunner, vi } from "vitest";
import { Faults } from "./runtime.mjs";
import { choose, fullName, PACKAGES } from "./names.mjs";
import { Room, turn } from "./room.mjs";

// Taken before any test replaces them.
const { openSync, read, readFileSync, writeSync } = fs;
const { cpuUsage } = process;
const { rss } = process.memoryUsage;
const now = process.hrtime.bigint.bind(process.hrtime);

/**
 * What a worker may hold, in bytes. It starts at a few hundred megabytes, and a
 * visit leaves the packages it had evaluated: 12 MB for all the webapp uses
 * (2026-12-24, node alone), so a worker has room for some sixty.
 */
const FULL = 2 ** 30;

const LATE = "a loop outlived its bound outside every test";

/** The two pipes, line by line. */
class Channel {
  constructor({ request, requests, answers }) {
    this.request = request;
    this.in = openSync(requests, "r");
    this.out = openSync(answers, "w");
    this.buffer = Buffer.alloc(1 << 16);
    this.text = "";
  }

  async next() {
    for (;;) {
      const end = this.text.indexOf("\n");
      if (end >= 0) {
        this.text = this.text.slice(end + 1);
        return JSON.parse(readFileSync(this.request, "utf8"));
      }
      const got = await new Promise((resolve, reject) => {
        read(this.in, this.buffer, 0, this.buffer.length, null, (error, n) => (error ? reject(error) : resolve(n)));
      });
      // The measurement is gone, and nobody is left to answer.
      if (got === 0) return { end: true };
      this.text += this.buffer.toString("utf8", 0, got);
    }
  }

  send(answer) {
    const bytes = Buffer.from(`${JSON.stringify(answer)}\n`);
    for (let at = 0; at < bytes.length; ) at += writeSync(this.out, bytes, at);
  }
}

export default class FaultRunner extends TestRunner {
  constructor(config) {
    super(config);
    const { layout, environment, ...pipes } = JSON.parse(process.env.ZETTEL_FAULTS);
    this.environment = environment;
    this.faults = new Faults(JSON.parse(readFileSync(layout, "utf8")).faults.length).install();
    this.channel = new Channel(pipes);
    this.request = undefined;
    this.stray = [];
    for (const event of ["uncaughtException", "unhandledRejection"]) process.on(event, (error) => this.stray.push(error));
    this.room = new Room();
    // What is loaded by now is vitest's own and the page's, and stays.
    globalThis[PACKAGES]();
    this.used = undefined;
  }

  async onBeforeCollect() {
    const { request, faults, config } = this;
    if (request === undefined) return;
    if (request.visit === 1) await this.room.open();
    this.stray = [];
    this.late = false;
    this.hung = new Set();
    this.room.startedNode();
    this.began = { cpu: cpuUsage(), wall: now() };
    vi.resetModules();
    globalThis[PACKAGES]();
    config.testTimeout = request.bound;
    config.hookTimeout = request.bound;
    if (request.trace) this.traced = faults.record();
    else faults.activate(request.faults, request.bound);
  }

  onCollected(files) {
    if (this.request === undefined) return;
    this.late = this.faults.next();
    if (this.request.trace) this.loaded = Uint8Array.from(this.traced.changed);
    const { tests } = this.request;
    const wanted = tests === null ? { has: () => true } : new Set(tests);
    for (const file of files) choose(file, wanted);
  }

  async onBeforeRunTask(task) {
    await super.onBeforeRunTask(task);
    if (this.request === undefined || task.type !== "test" || task.mode !== "run") return;
    // A bound is one test's, so each starts it again.
    this.late = this.faults.next() || this.late;
    this.channel.send({ visit: this.request.visit, began: fullName(task) });
  }

  onAfterRunTask(task) {
    super.onAfterRunTask(task);
    if (this.faults.next()) this.hung.add(task);
  }

  async onAfterRunFiles(files) {
    super.onAfterRunFiles(files);
    if (this.request !== undefined) await this.answer(files[0]);
    const request = await this.channel.next();
    if (request.end) return;
    this.request = request;
    const list = this.workerState.ctx.files;
    const { filepath } = files[0];
    if (list.at(-1).filepath !== filepath) throw new Error(`runner: vitest walks another list than the one that ends in ${filepath}`);
    list.push({ ...list.at(-1), filepath: request.file });
  }

  async answer(file) {
    const { request, faults } = this;
    // A rejection nobody handles is told once the queue it was made in is done.
    for (let i = 0; i < 2; i += 1) await turn();
    const late = faults.next() || this.late;
    faults.clear();
    const tests = [];
    const all = [...this.stray];
    const errors = this.stray.map(told);
    if (late) errors.push({ message: LATE, hung: true });
    const walk = (task) => {
      if (task.type === "test") {
        if (request.tests !== null && !request.tests.includes(fullName(task))) return;
        all.push(...(task.result?.errors ?? []));
        const found = (task.result?.errors ?? []).map(told);
        tests.push({
          name: fullName(task),
          line: task.location?.line ?? 0,
          state: task.result?.state ?? task.mode,
          ms: task.result?.duration ?? 0,
          hung: this.hung.has(task) || (found.length > 0 && found.every((one) => one.hung)),
          error: found[0]?.message ?? "",
        });
        return;
      }
      all.push(...(task.result?.errors ?? []));
      errors.push(...(task.result?.errors ?? []).map(told));
      task.tasks.forEach(walk);
    };
    walk(file);
    const answer = { visit: request.visit, environment: this.environment, tests, errors, refused: all.some((one) => refusal(one)), node: this.room.startedNode() };
    answer.cpuMs = spent(cpuUsage(this.began.cpu));
    answer.wallMs = Number(now() - this.began.wall) / 1e6;
    if (request.trace) Object.assign(answer, { reached: packed(this.traced.reached), changed: packed(this.traced.changed), loaded: packed(this.loaded ?? this.traced.changed) });
    this.loaded = undefined;
    answer.held = await this.room.clear();
    answer.full = rss() > FULL;
    answer.usedMs = spent(cpuUsage(this.used));
    this.used = cpuUsage();
    this.channel.send(answer);
  }
}

function spent({ user, system }) {
  return (user + system) / 1000;
}

/** Whether ERROR, or one it was made of, says the kernel refused something. */
function refusal(error, seen = new Set()) {
  if (error === null || error === undefined || seen.has(error)) return false;
  if (typeof error !== "object") return /operation not permitted|\bEPERM\b/i.test(String(error));
  seen.add(error);
  return refusal(error.message, seen) || refusal(error.code, seen) || refusal(error.cause, seen) || (Array.isArray(error.errors) && error.errors.some((one) => refusal(one, seen)));
}

/** An error as the measurement reads it. One that only ran out of time says nothing of what was wrong. */
function told(error) {
  const name = error?.name ?? "";
  return { message: String(error?.message ?? error).split("\n")[0], hung: /^(TestTimeoutError|HookTimeoutError|Hang)$/.test(name) || /^(Test|Hook) timed out in /.test(error?.message ?? "") };
}

/** Flags, one a byte from 1 on, as bits in base64: fault 1 is the lowest bit of the first byte. */
function packed(flags) {
  const bits = Buffer.alloc(Math.ceil((flags.length - 1) / 8));
  for (let id = 1; id < flags.length; id += 1) if (flags[id] !== 0) bits[(id - 1) >> 3] |= 1 << ((id - 1) & 7);
  return bits.toString("base64");
}
