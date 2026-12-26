// room.mjs -- puts a worker back as it was before a visit's code ran, so the
// next visit finds nothing of it.
//
// AN EARLIER VISIT RAN UNDER OTHER FAULTS, and what it left could fail a later
// test for no fault's sake, or hide a fault from one. The runner has every
// module and every package evaluated anew; this is for what lies outside them:
// the page, the globals, the language's own objects and node's modules, the
// timers, the process's listeners, environment, directory and exit code, and
// vitest's own stubs and mocks. What still holds the process open after that (a
// server, a socket, a watcher, a child) cannot be taken back, and the
// measurement ends such a worker.
//
// What is not cleared: files a visit wrote, what a native addon holds, and what
// a source leaves in a package vitest or the page is itself made of. That is why
// a fault nothing caught is asked once more of a process that ran no test before
// it (measure.Lasting).
import childProcess from "node:child_process";
import { readFileSync, statSync } from "node:fs";
import { createRequire, syncBuiltinESMExports } from "node:module";
import path from "node:path";
import process from "node:process";
import vm from "node:vm";
import { vi } from "vitest";
import { PAGE } from "./names.mjs";

const require = createRequire(import.meta.url);
const timers = require("node:timers");
// Taken before any test replaces them.
const { clearTimeout } = timers;
const immediate = timers.setImmediate;

/** How many turns of the event loop what was closed gets to be gone. */
const TURNS = 20;

/** The modules of node a test may assign to. */
const BUILTINS = ["child_process", "crypto", "dns", "fs", "fs/promises", "http", "http2", "https", "net", "os", "path", "perf_hooks", "readline", "timers", "timers/promises", "tls", "url", "util", "worker_threads"].map((name) => require(`node:${name}`));

/** What node gives by a global name through a setter, which an assignment does not show as a change. */
const { Buffer } = globalThis;

/** One turn of the event loop. */
export const turn = () => new Promise((resolve) => immediate(resolve));

export class Room {
  constructor() {
    this.page = globalThis[PAGE];
    this.started = new Set();
    this.node = false;
    this.watchTimers();
    this.watchPrograms();
  }

  /** Keep every timer the visited code starts. vitest took its own before. */
  watchTimers() {
    const { started } = this;
    for (const name of ["setTimeout", "setInterval"]) {
      const original = timers[name];
      const kept = function (...args) {
        const timer = original.apply(this, args);
        started.add(timer);
        return timer;
      };
      Object.defineProperties(kept, Object.getOwnPropertyDescriptors(original));
      timers[name] = kept;
      globalThis[name] = kept;
    }
    syncBuiltinESMExports();
  }

  /** Note a node started: the modules it runs hold no fault. */
  watchPrograms() {
    const note = (cwd, ...told) => {
      this.node ||= told.flat().some((one) => startsNode(String(one), cwd ?? process.cwd()));
    };
    const { prototype } = childProcess.ChildProcess;
    const { spawn } = prototype;
    prototype.spawn = function (options) {
      note(options?.cwd, options?.file, options?.args ?? []);
      return spawn.call(this, options);
    };
    for (const name of ["spawnSync", "execFileSync", "execSync"]) {
      const original = childProcess[name];
      childProcess[name] = (...args) => {
        note(args.find((one) => one?.cwd)?.cwd, args[0], Array.isArray(args[1]) ? args[1] : []);
        return original(...args);
      };
    }
    syncBuiltinESMExports();
    process.on("worker", () => {
      this.node = true;
    });
  }

  /** Remember the worker as it is now, before the first visit. */
  async open() {
    await this.page.leave();
    this.globals = own(globalThis);
    this.shared = new Map([...language(this.globals), ...BUILTINS, process].map((one) => [one, own(one)]));
    this.listeners = new Map(process.eventNames().map((event) => [event, process.rawListeners(event)]));
    this.env = { ...process.env };
    this.cwd = process.cwd();
    await this.page.enter();
    this.resources = counted();
  }

  /** Say whether a node was started since the last asking. */
  startedNode() {
    const { node } = this;
    this.node = false;
    return node;
  }

  /** Put all of it back, and answer what could not be: what still holds the process open. */
  async clear() {
    try {
      return await this.empty();
    } catch (error) {
      return [`clearing failed: ${error?.message ?? error}`];
    }
  }

  async empty() {
    vi.useRealTimers();
    vi.unstubAllGlobals();
    vi.unstubAllEnvs();
    vi.restoreAllMocks();
    for (const timer of this.started) clearTimeout(timer);
    this.started.clear();
    await this.page.leave();
    restore(globalThis, this.globals);
    Object.assign(globalThis, { Buffer, process });
    let changed = false;
    for (const [one, were] of this.shared) changed = restore(one, were) || changed;
    if (changed) syncBuiltinESMExports();
    this.restoreListeners();
    for (const name of Object.keys(process.env)) if (!(name in this.env)) delete process.env[name];
    Object.assign(process.env, this.env);
    process.chdir(this.cwd);
    process.exitCode = undefined;
    await this.page.enter();
    let held = this.held();
    for (let i = 0; i < TURNS && held.length > 0; i += 1) {
      await turn();
      held = this.held();
    }
    return held;
  }

  restoreListeners() {
    for (const event of new Set([...process.eventNames(), ...this.listeners.keys()])) {
      const were = this.listeners.get(event) ?? [];
      const are = process.rawListeners(event);
      for (const one of are) if (!were.includes(one)) process.removeListener(event, one);
      for (const one of were) if (!are.includes(one)) process.on(event, one);
    }
  }

  held() {
    return [...counted()].filter(([name, n]) => n > (this.resources.get(name) ?? 0)).map(([name]) => name);
  }
}

/** The own properties of OBJECT, as they are defined, but for where an emitter keeps its listeners. */
function own(object) {
  const keys = Reflect.ownKeys(object).filter((key) => key !== "_events" && key !== "_eventsCount");
  return new Map(keys.map((key) => [key, Object.getOwnPropertyDescriptor(object, key)]));
}

/** Give OBJECT the own properties WERE, and no other. Says whether it had others. */
function restore(object, were) {
  let changed = false;
  for (const [key, now] of own(object)) {
    const was = were.get(key);
    if (was === undefined) changed = Reflect.deleteProperty(object, key) || changed;
    else if (["value", "get", "set"].some((part) => !Object.is(now[part], was[part]))) changed = Reflect.defineProperty(object, key, was) || changed;
  }
  for (const [key, was] of were) if (!Object.hasOwn(object, key)) changed = Reflect.defineProperty(object, key, was) || changed;
  return changed;
}

const isObject = (value) => typeof value === "function" || (typeof value === "object" && value !== null);

/**
 * What the language and node give every module by a global name, each class with
 * its prototype. Never another's: vitest keeps its own state in globals too.
 */
function language(globals) {
  const names = [...vm.runInNewContext("Reflect.ownKeys(globalThis)"), "console", "Buffer", "URL", "URLSearchParams", "Event", "EventTarget", "AbortController", "AbortSignal", "TextEncoder", "TextDecoder"];
  const all = [...new Set(names)].filter((name) => globals.has(name)).map((name) => globalThis[name]).filter((value) => isObject(value) && value !== globalThis);
  return [...all, ...all.map((value) => (typeof value === "function" ? value.prototype : undefined)).filter(isObject)];
}

/** Longer than this, an argument is some text, and names no script. */
const NAME = 4096;

/** Whether ONE, a program, an argument or a whole command, starts a node, itself or as a script beneath CWD or on PATH. */
export function startsNode(one, cwd) {
  const named = /(^|[\s/"'])(node|npm|npx)(["'\s]|$)/;
  if (one === process.execPath || named.test(one)) return true;
  if (one.length > NAME) return false;
  const places = [cwd, ...(process.env.PATH ?? "").split(path.delimiter).filter(Boolean)];
  return one
    .split(/\s+/)
    .filter(Boolean)
    .some((word) => (word.includes("/") ? [cwd] : places).some((place) => named.test(script(path.resolve(place, word)))));
}

/** The lines of the script at AT that are no comment, and "" for what is no script. */
function script(at) {
  let text;
  try {
    // A pipe would be waited for, and no script is this long.
    const found = statSync(at, { throwIfNoEntry: false });
    if (found === undefined || !found.isFile() || found.size > 1 << 20) return "";
    text = readFileSync(at, "utf8");
  } catch {
    return ""; // nothing this may read
  }
  if (!text.startsWith("#!")) return "";
  return text
    .split("\n")
    .filter((line, i) => i === 0 || !/^\s*(#|\/\/)/.test(line))
    .join("\n");
}

/**
 * What holds the process open, by kind. Not the timers: those of the visited
 * code are cleared, and the rest are vitest's own, which come and go.
 */
function counted() {
  const counts = new Map();
  for (const name of process.getActiveResourcesInfo()) if (name !== "Timeout" && name !== "Immediate") counts.set(name, (counts.get(name) ?? 0) + 1);
  return counts;
}
