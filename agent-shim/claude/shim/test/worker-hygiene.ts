/**
 * test/worker-hygiene.ts — what one unit test file must not leave to the next.
 *
 * The unit suite runs `isolate: false` (vitest.config.ts): a worker's files
 * share one process and one module graph, so a module is evaluated once per
 * worker rather than once per file. Everything process-wide a file changes
 * would then be read by the files after it. Before each file, the setup files
 * put back through this module what tests commonly change:
 *
 * - the environment, whole ({@link restoreWorker});
 * - the real clock, and every stubbed global ({@link restoreWorker});
 * - the log's mocked sink, emptied, and the logger configured on it
 *   ({@link workerLogSink}, {@link configureWorkerLog}).
 *
 * Anything else a file changes, such as a process listener or a module's own
 * state, is the file's to undo.
 *
 * What the worker keeps between files hangs off `globalThis`, because a file
 * that calls `vi.resetModules()` evicts this module too.
 */
import { vi } from "vitest";
import type { ShimLogConfiguration } from "../src/log.js";

/** The mocked durable sink: `fs.writeSync` answering a whole write. */
type LogSink = ReturnType<typeof makeLogSink>;

/** What the worker keeps between files. */
interface Worker {
  /** The environment as the worker started. */
  readonly env: Readonly<NodeJS.ProcessEnv>;
  /** The one sink every graph's logger writes to. */
  readonly sink: LogSink;
  /** `configureLog` of the logger this worker configured last, or null before the first. */
  configured: ConfigureLog | null;
}

type ConfigureLog = (config: ShimLogConfiguration) => void;

const WORKER = Symbol.for("zettel.shim.test.worker");

function makeLogSink() {
  return vi.fn((_fd: number, _bytes: Buffer, _offset: number, length: number) => length);
}

function worker(): Worker {
  const holder = globalThis as { [WORKER]?: Worker };
  holder[WORKER] ??= { env: { ...process.env }, sink: makeLogSink(), configured: null };
  return holder[WORKER];
}

/** The worker's one mocked durable sink. */
export function workerLogSink(): LogSink {
  return worker().sink;
}

/** Put the clock, the globals and the environment back as the worker started. */
export function restoreWorker(): void {
  const { env } = worker();
  vi.useRealTimers();
  vi.unstubAllGlobals();
  vi.unstubAllEnvs();
  for (const key of Object.keys(process.env)) {
    if (!(key in env)) delete process.env[key];
  }
  Object.assign(process.env, env);
}

/**
 * Configure the graph's logger as every unit test finds it, and empty its sink.
 *
 * A logger refuses a second configuration, so one this worker already
 * configured is left as it is. Any OTHER logger in the graph is what a file
 * that called `vi.resetModules()` left: its own configuration, or modules
 * evaluated over its mocks. That graph is dropped whole and evaluated afresh.
 *
 * THE LOGGER'S CLOCK STANDS STILL. It decides only when the debug window the
 * setup opened ends, and one logger serves every file of the worker: on a
 * running clock, a worker older than the window would stop writing the debug
 * records its later files assert.
 */
export async function configureWorkerLog(load: () => Promise<{ configureLog: ConfigureLog }>): Promise<void> {
  const state = worker();
  state.sink.mockReset();
  let log = await load();
  if (log.configureLog === state.configured) return;
  if (state.configured !== null) {
    vi.resetModules();
    log = await load();
  }
  const at = Date.now();
  log.configureLog({
    fd: 3,
    warningsFd: 6,
    cwd: "/test/workspace",
    workspaceId: "00000000000000aa",
    zettelSessionId: "test-agent-session",
    now: () => at,
  });
  state.configured = log.configureLog;
}
