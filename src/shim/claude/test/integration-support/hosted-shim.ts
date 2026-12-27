/**
 * test/integration-support/hosted-shim.ts — one whole shim, run inside the test
 * process instead of a node process of its own.
 *
 * # Why
 *
 * Starting a node process and evaluating the shim's bundle in it cost several
 * times what the case itself does (AGENTS.md, "Performance lessons"). A hosted
 * shim is the same program, `src/main.ts` run as the program from its own argv,
 * with every module of the shim's evaluated for it alone. It serves a real
 * socket, dials the real store socket, writes the real files, and takes its
 * locks from a real lock holder. What it does not have is a process.
 *
 * # What stands in for the process
 *
 * - `process` is the shim's own object: its argv, environment, working
 *   directory, pid, signals, output and exit. A member the shim does not use
 *   yet throws by name, so a new use is stood in for on purpose. `console`
 *   writes to its output.
 * - A descriptor is one the shim opened, or one it was started with. Any other
 *   number is refused, so the shim never touches one of the test process's.
 * - What dies with a process is recorded as the shim opens it (timers,
 *   listeners, connections, watchers, children's pipes) and closed when the
 *   shim exits.
 * - A process runs nothing after its exit. Code of a hosted shim that still
 *   runs then writes nothing, none of its timers fires, and whatever it opens
 *   is closed at once.
 * - A builtin, or a member of `process`, `node:fs` or `node:child_process`, that
 *   has no stand-in here throws by name.
 *
 * # What still needs a process
 *
 * The bundle as the daemon spawns it, inherited descriptors, the kernel's
 * signals and what a SIGKILL leaves behind: those cases ask for a real one
 * (harness.ts, `realProcess`).
 */
import type { ChildProcess, SpawnOptions } from "node:child_process";
import childProcess from "node:child_process";
import { Console } from "node:console";
import { EventEmitter } from "node:events";
import fs from "node:fs";
import fsPromises from "node:fs/promises";
import http from "node:http";
import http2 from "node:http2";
import https from "node:https";
import { createRequire, isBuiltin } from "node:module";
import net from "node:net";
import os from "node:os";
import path from "node:path";
import { Writable } from "node:stream";
import { fileURLToPath, pathToFileURL } from "node:url";
import vm from "node:vm";

const PACKAGE_ROOT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..", "..");
/** The program a hosted shim stands for, and is told it was started as. */
const PROGRAM = path.join(PACKAGE_ROOT, "dist", "main.js");
/** What build-hosted-shim.mjs builds. */
const HOSTED = path.join(PACKAGE_ROOT, "dist", "hosted");

const nodeRequire = createRequire(import.meta.url);

/** How a shim ended, as a parent process learns it. */
export interface ShimExit {
  readonly code: number | null;
  readonly signal: NodeJS.Signals | null;
}

/** What a test may do to a shim's process: a node child's own shape. */
export interface ShimProcess {
  readonly pid?: number | undefined;
  readonly exitCode: number | null;
  readonly signalCode: NodeJS.Signals | null;
  kill(signal?: NodeJS.Signals): boolean;
}

/** What a hosted shim is started with. */
export interface HostedShimOptions {
  /** The flags after the program's own name. */
  readonly argv: readonly string[];
  readonly env: Readonly<Record<string, string>>;
  readonly cwd: string;
  /**
   * What the shim's inherited descriptors are in this process, by the number
   * its argv names them. A process of its own would have them under those
   * numbers; here node itself holds them.
   */
  readonly descriptors: Readonly<Record<number, number>>;
  /** Everything the shim writes to stdout and stderr, as it writes it. */
  readonly output: (stream: "stdout" | "stderr", text: string) => void;
  /** Another program to host than the shim, as CommonJS source: for the tests of the host itself. */
  readonly program?: string;
}

/** A running hosted shim. */
export interface HostedShim {
  readonly process: ShimProcess;
  /** Resolves once the shim has exited, what it had open was told to close, and its listeners have. */
  readonly exited: Promise<ShimExit>;
}

type Module = Readonly<Record<string, unknown>>;
type Evaluate = (...bindings: unknown[]) => void;

/** The names the bundle reads from its host instead of from the globals. */
const BINDINGS = [
  "require", "module", "exports", "__shimModuleUrl", "process", "console",
  "setTimeout", "clearTimeout", "setInterval", "clearInterval", "setImmediate", "clearImmediate",
] as const;

let shared: Module | undefined;
let program: Evaluate | undefined;

/** The modules every hosted shim shares, evaluated on first use. */
function sharedModules(): Module {
  shared ??= (nodeRequire(path.join(HOSTED, "shared.cjs")) as { modules: Module }).modules;
  return shared;
}

/** SOURCE as a function of the names it reads from its host. */
function compile(source: string, filename: string): Evaluate {
  return vm.compileFunction(source, [...BINDINGS], {
    filename,
    importModuleDynamically: vm.constants.USE_MAIN_CONTEXT_DEFAULT_LOADER,
  }) as Evaluate;
}

/** The shim's own modules, compiled once and evaluated anew by every call. */
function shimProgram(): Evaluate {
  const filename = path.join(HOSTED, "shim.cjs");
  program ??= compile(fs.readFileSync(filename, "utf8"), filename);
  return program;
}

/** The builtins that open nothing and hold nothing of a process's, handed over as they are. */
const PLAIN_BUILTINS: ReadonlySet<string> = new Set([
  "crypto", "events", "inspector", "inspector/promises", "module", "path", "perf_hooks", "stream", "url", "util", "v8", "zlib",
]);

/** The `node:fs` members that change nothing by path. */
const READERS = [
  "accessSync", "constants", "existsSync", "readdirSync", "realpathSync", "statSync",
] as const;

/** The `node:fs` calls that change something by path. Once the shim is gone they change nothing. */
const WRITERS = [
  "writeFileSync", "appendFileSync", "mkdirSync", "rmSync", "rmdirSync", "unlinkSync",
  "renameSync", "linkSync", "chmodSync", "copyFileSync", "cpSync",
] as const;

/** Every member `target` holds, and a loud refusal of any other. */
function only<T extends object>(target: T, what: string): T {
  return new Proxy(target, {
    get(held, name, receiver): unknown {
      if (typeof name === "string" && !(name in held)) {
        throw new Error(`hosted shim: ${what}.${name} has no stand-in; add one to test/integration-support/hosted-shim.ts`);
      }
      return Reflect.get(held, name, receiver);
    },
  });
}

let started = 0;

/** Start the shim in this process, as `node dist/main.js ARGV` starts it in one of its own. */
export function startHostedShim(options: HostedShimOptions): HostedShim {
  started += 1;
  // No kernel hands out a pid this high, so no record or file of a hosted shim
  // can be taken for a real process's.
  const pid = 100_000_000 + started;
  // The kernel names a working directory by its real path, whatever it was entered by.
  const cwd = fs.realpathSync(options.cwd);
  const signals = new EventEmitter();
  /** Closes what the shim has open, each entry removed once it closed itself. */
  const open = new Set<() => void>();
  /** The listeners closed at the exit, whose end it waits for. */
  const closing: Promise<void>[] = [];
  let exit: ShimExit | undefined;
  let resolveExited: (exit: ShimExit) => void = () => undefined;
  const exited = new Promise<ShimExit>((resolve) => {
    resolveExited = resolve;
  });

  const end = (how: ShimExit): void => {
    if (exit !== undefined) return;
    if (how.signal === null) signals.emit("exit", how.code);
    exit = how;
    for (const close of [...open]) close();
    open.clear();
    void Promise.all(closing).then(() => {
      resolveExited(how);
    });
  };

  /** Deliver SIGNAL as the kernel does: to the shim's handlers, or by ending it. */
  const deliver = (signal: NodeJS.Signals): void => {
    if (exit !== undefined) return;
    if (signal === "SIGKILL" || signals.listenerCount(signal) === 0) end({ code: null, signal });
    else signals.emit(signal, signal);
  };

  // ------------------------------------------------------------- the timers

  type Callback = (...args: unknown[]) => void;
  const timers = (
    set: (callback: Callback, ms?: number, ...args: unknown[]) => unknown,
    clear: (handle: never) => void,
    repeats: boolean,
  ) => {
    const closers = new Map<unknown, () => void>();
    const forget = (handle: unknown): void => {
      const close = closers.get(handle);
      if (close === undefined) return;
      closers.delete(handle);
      open.delete(close);
    };
    return {
      set: (callback: Callback, ms?: number, ...args: unknown[]): unknown => {
        const handle = set((...given: unknown[]) => {
          if (!repeats) forget(handle);
          callback(...given);
        }, ms, ...args);
        const close = (): void => {
          clear(handle as never);
        };
        closers.set(handle, close);
        if (exit === undefined) open.add(close);
        else close();
        return handle;
      },
      clear: (handle: unknown): void => {
        forget(handle);
        clear(handle as never);
      },
    };
  };
  const timeouts = timers(setTimeout, clearTimeout, false);
  const intervals = timers(setInterval, clearInterval, true);
  const immediates = timers((callback, _ms, ...args) => setImmediate(callback, ...args), clearImmediate, false);

  // ------------------------------------------------ what a process has open

  /** Run CLOSE when the shim exits, unless THING closed first, and at once for a thing opened after the exit. */
  const closedAtExit = <T extends { once(event: "close", then: () => void): unknown }>(thing: T, close: () => void): T => {
    if (exit !== undefined) {
      close();
      return thing;
    }
    open.add(close);
    thing.once("close", () => open.delete(close));
    return thing;
  };

  const destroyed = <T extends { destroy(): unknown; once(event: "close", then: () => void): unknown }>(thing: T): T =>
    closedAtExit(thing, () => {
      thing.destroy();
    });

  const listening = (server: net.Server): net.Server => {
    const listen = server.listen.bind(server) as (...args: unknown[]) => net.Server;
    server.listen = (...args: unknown[]) => (exit === undefined ? listen(...args) : server);
    server.on("connection", (socket: net.Socket) => destroyed(socket));
    return closedAtExit(server, () => {
      closing.push(new Promise((resolve) => {
        server.close(() => {
          resolve();
        });
      }));
    });
  };

  const watching = (watcher: fs.FSWatcher): fs.FSWatcher =>
    closedAtExit(watcher, () => {
      watcher.close();
    });

  /** A child outlives its parent; the pipes between them do not. */
  const parented = <C extends ChildProcess>(child: C): C =>
    closedAtExit(child, () => {
      for (const pipe of child.stdio) pipe?.destroy();
      child.unref();
    });

  /** Start a child as the shim's own: in its directory and with its environment, where the caller names none. */
  const spawn = (command: string, ...rest: unknown[]): ChildProcess => {
    const args = Array.isArray(rest[0]) ? (rest.shift() as string[]) : [];
    return parented(childProcess.spawn(command, args, { cwd, env: { ...shimProcess.env }, ...(rest[0] as SpawnOptions | undefined) }));
  };

  /** The descriptors the shim holds, by the number it knows each under: those it was started with, then those it opens. */
  const descriptors = new Map(Object.entries(options.descriptors).map(([fd, here]) => [Number(fd), here]));
  /** The descriptor FD names here, refused as the kernel refuses one the process does not hold. */
  const descriptor = (fd: number, call: string): number => {
    const here = descriptors.get(fd);
    if (here === undefined) throw Object.assign(new Error(`EBADF: bad file descriptor, ${call}`), { code: "EBADF" });
    return here;
  };
  /** FILE as a call takes it: a path as it is, a descriptor as the one it names here. */
  const place = (file: unknown, call: string): unknown => (typeof file === "number" ? descriptor(file, call) : file);
  /** A file opened for reading through node:fs/promises, closed at the exit like any descriptor. */
  const openHandle = async (file: string, flags: string) => {
    if (flags !== "r") {
      throw new Error(`hosted shim: node:fs/promises.open with flags ${flags} has no stand-in; add one to test/integration-support/hosted-shim.ts`);
    }
    const handle = await fsPromises.open(file, flags);
    // A FileHandle is an emitter that says "close", which its type does not tell.
    return closedAtExit(handle as typeof handle & EventEmitter, () => {
      void handle.close();
    });
  };
  const openSync = (file: string, flags: string): number => {
    const fd = exit === undefined || flags === "r" ? fs.openSync(file, flags) : fs.openSync(os.devNull, "r+");
    descriptors.set(fd, fd);
    return fd;
  };
  const closeSync = (fd: number): void => {
    const here = descriptor(fd, "close");
    descriptors.delete(fd);
    // One the shim was started with is the test's to close.
    if (options.descriptors[fd] !== here) fs.closeSync(here);
  };

  const connect = (...args: unknown[]): net.Socket =>
    destroyed((net.connect as (...given: unknown[]) => net.Socket)(...args));

  // Requests go through an agent of the shim's own, as each process has one, so
  // no shim is handed a connection another opened. Made as node makes its own.
  const requesting = (of: typeof http | typeof https) => {
    const agent = new of.Agent({ keepAlive: true, scheduling: "lifo", timeout: 5_000 });
    open.add(() => {
      agent.destroy();
    });
    const ask = of.request as (...given: unknown[]) => http.ClientRequest;
    return (first: string | URL | http.RequestOptions, ...rest: unknown[]): http.ClientRequest => {
      if (typeof first !== "string" && !(first instanceof URL)) return destroyed(ask({ agent, ...first }, ...rest));
      const [options, then] = typeof rest[0] === "function" ? [{}, rest[0]] : [rest[0] as http.RequestOptions, rest[1]];
      return destroyed(ask(first, { agent, ...options }, then));
    };
  };

  const writers = Object.fromEntries(
    WRITERS.map((name) => {
      const write = fs[name] as (...args: unknown[]) => unknown;
      return [name, (file: unknown, ...args: unknown[]) => (exit === undefined ? write(place(file, "write"), ...args) : undefined)];
    }),
  );

  const builtins: Module = {
    "node:fs": only({
      ...Object.fromEntries(READERS.map((name) => [name, fs[name]])),
      ...writers,
      // A shim that is gone makes no directory and no file: it is handed a name
      // nothing has, and a file that keeps nothing.
      mkdtempSync: (prefix: string) => (exit === undefined ? fs.mkdtempSync(prefix) : `${prefix}gone`),
      readFileSync: (file: unknown, ...how: unknown[]) =>
        (fs.readFileSync as (...args: unknown[]) => unknown)(place(file, "read"), ...how),
      openSync,
      closeSync,
      readSync: (fd: number, ...rest: [NodeJS.ArrayBufferView, number, number, number | null]) =>
        fs.readSync(descriptor(fd, "read"), ...rest),
      fstatSync: (fd: number) => fs.fstatSync(descriptor(fd, "fstat")),
      writeSync: (fd: number, bytes: NodeJS.ArrayBufferView, offset?: number, length?: number) =>
        exit === undefined ? fs.writeSync(descriptor(fd, "write"), bytes, offset, length) : (length ?? bytes.byteLength),
      watch: (...args: unknown[]) => watching((fs.watch as unknown as (...given: unknown[]) => fs.FSWatcher)(...args)),
    }, "node:fs"),
    "node:fs/promises": only({ open: openHandle }, "node:fs/promises"),
    "node:child_process": only({ spawn }, "node:child_process"),
    "node:net": {
      ...net,
      createServer: (...args: unknown[]) =>
        listening((net.createServer as (...given: unknown[]) => net.Server)(...args)),
      connect,
      createConnection: connect,
    },
    "node:http": { ...http, request: requesting(http) },
    "node:https": { ...https, request: requesting(https) },
    "node:http2": {
      ...http2,
      connect: (...args: unknown[]) =>
        destroyed((http2.connect as unknown as (...given: unknown[]) => http2.ClientHttp2Session)(...args)),
    },
    "node:os": { ...os, homedir: () => options.env.HOME ?? os.homedir() },
  };

  const shimRequire = (id: string): unknown => {
    const bare = id.replace(/^node:/, "");
    const standIn = builtins[`node:${bare}`];
    if (standIn !== undefined) return standIn;
    if (PLAIN_BUILTINS.has(bare)) return nodeRequire(id);
    if (isBuiltin(id)) throw new Error(`hosted shim: ${id} has no stand-in; add one to test/integration-support/hosted-shim.ts`);
    const module = sharedModules()[id];
    if (module === undefined) throw new Error(`hosted shim: ${id} is neither a node builtin nor in dist/hosted/shared.cjs`);
    return module;
  };

  // ------------------------------------------------------------ the process

  const writing = (stream: "stdout" | "stderr") => (bytes: string | Uint8Array): boolean => {
    if (exit === undefined) options.output(stream, typeof bytes === "string" ? bytes : Buffer.from(bytes).toString("utf8"));
    return true;
  };
  const printing = (stream: "stdout" | "stderr"): Writable =>
    new Writable({
      write: (chunk: Buffer, _encoding, done) => {
        writing(stream)(chunk);
        done();
      },
    });
  const shimProcess = only(
    {
      argv: [process.execPath, PROGRAM, ...options.argv],
      env: { ...options.env },
      pid,
      platform: process.platform,
      execPath: process.execPath,
      version: process.version,
      versions: process.versions,
      cwd: () => cwd,
      exit: (code = 0) => {
        end({ code, signal: null });
      },
      on: (event: string, handler: (...args: unknown[]) => void) => {
        signals.on(event, handler);
      },
      stdout: only({ write: writing("stdout") }, "process.stdout"),
      stderr: only({ write: writing("stderr"), on: () => undefined }, "process.stderr"),
      memoryUsage: () => process.memoryUsage(),
      getuid: () => process.getuid?.(),
      nextTick: (callback: Callback, ...args: unknown[]) => {
        process.nextTick(callback, ...args);
      },
      kill: (target: number, signal?: NodeJS.Signals | number) => exit !== undefined || process.kill(target, signal),
    },
    "process",
  );

  const module = { exports: {} };
  const run = options.program === undefined ? shimProgram() : compile(options.program, "hosted-program.cjs");
  run(
    shimRequire, module, module.exports, pathToFileURL(PROGRAM).href, shimProcess,
    new Console({ stdout: printing("stdout"), stderr: printing("stderr") }),
    timeouts.set, timeouts.clear, intervals.set, intervals.clear,
    (callback: Callback, ...args: unknown[]) => immediates.set(callback, undefined, ...args), immediates.clear,
  );

  return {
    process: {
      pid,
      get exitCode() {
        return exit?.code ?? null;
      },
      get signalCode() {
        return exit?.signal ?? null;
      },
      kill: (signal = "SIGTERM") => {
        if (exit !== undefined) return false;
        setImmediate(deliver, signal);
        return true;
      },
    },
    exited,
  };
}
