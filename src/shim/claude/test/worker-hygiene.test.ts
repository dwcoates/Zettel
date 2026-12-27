/**
 * test/worker-hygiene.test.ts: a unit test file finds the worker as the worker
 * started, whatever the files before it did (worker-hygiene.ts).
 *
 * Every case runs on a worker record of its own, stubbed over this worker's,
 * so none of them touches what this worker's later files read.
 */
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { ShimLogConfiguration } from "../src/log.js";
import { configureWorkerLog, restoreWorker, workerLogSink } from "./worker-hygiene.js";

const LATER = "ZETTEL_TEST_WORKER_HYGIENE_LATER";
const EARLIER = "ZETTEL_TEST_WORKER_HYGIENE_EARLIER";

beforeEach(() => {
  vi.stubGlobal(Symbol.for("zettel.shim.test.worker"), undefined);
});

afterEach(() => {
  vi.useRealTimers();
  vi.unstubAllGlobals();
  Reflect.deleteProperty(process.env, LATER);
  Reflect.deleteProperty(process.env, EARLIER);
});

describe("restoreWorker", () => {
  it("removes a variable a file added", () => {
    workerLogSink();
    process.env[LATER] = "added";

    restoreWorker();

    expect(process.env[LATER]).toBeUndefined();
  });

  it("gives a changed variable its first value back", () => {
    process.env[EARLIER] = "as the worker started";
    workerLogSink();
    process.env[EARLIER] = "changed";

    restoreWorker();

    expect(process.env[EARLIER]).toBe("as the worker started");
  });

  it("puts back a variable a file deleted", () => {
    process.env[EARLIER] = "as the worker started";
    workerLogSink();
    Reflect.deleteProperty(process.env, EARLIER);

    restoreWorker();

    expect(process.env[EARLIER]).toBe("as the worker started");
  });

  it("removes a variable a file stubbed", () => {
    workerLogSink();
    vi.stubEnv(LATER, "stubbed");

    restoreWorker();

    expect(process.env[LATER]).toBeUndefined();
  });

  it("puts the real clock back", () => {
    vi.useFakeTimers();

    restoreWorker();

    expect(vi.isFakeTimers()).toBe(false);
  });

  it("removes a stubbed global", () => {
    vi.stubGlobal("zettelWorkerHygiene", "stubbed");

    restoreWorker();

    expect("zettelWorkerHygiene" in globalThis).toBe(false);
  });
});

describe("workerLogSink", () => {
  it("is one sink for every module graph of the worker", async () => {
    const otherGraph: string = "./worker-hygiene.js?again";
    const again = (await import(otherGraph)) as typeof import("./worker-hygiene.js");

    expect(again.workerLogSink).not.toBe(workerLogSink);
    expect(again.workerLogSink()).toBe(workerLogSink());
  });

  it("answers a whole write", () => {
    expect(workerLogSink()(3, Buffer.from("record"), 0, 6)).toBe(6);
  });
});

describe("configureWorkerLog", () => {
  it("configures the worker's first logger without dropping the graph", async () => {
    const reset = vi.spyOn(vi, "resetModules").mockReturnValue(vi);
    const configureLog = vi.fn();

    await configureWorkerLog(() => Promise.resolve({ configureLog }));

    expect(configureLog).toHaveBeenCalledTimes(1);
    expect(reset).not.toHaveBeenCalled();
  });

  it("leaves a logger it already configured as it is", async () => {
    const configureLog = vi.fn();
    const load = () => Promise.resolve({ configureLog });
    await configureWorkerLog(load);

    await configureWorkerLog(load);

    expect(configureLog).toHaveBeenCalledTimes(1);
  });

  it("gives the logger a clock that stands still, so its debug window never ends", async () => {
    vi.useFakeTimers();
    const configureLog = vi.fn<(config: ShimLogConfiguration) => void>();
    await configureWorkerLog(() => Promise.resolve({ configureLog }));
    const now = configureLog.mock.calls[0]?.[0].now;
    const before = now?.();

    vi.advanceTimersByTime(3_600_000);

    expect(before).toBeTypeOf("number");
    expect(now?.()).toBe(before);
  });

  it("drops a graph an earlier file left behind and configures the fresh one", async () => {
    const left = vi.fn();
    const fresh = vi.fn();
    let graph = left;
    vi.spyOn(vi, "resetModules").mockImplementation(() => {
      graph = fresh;
      return vi;
    });
    await configureWorkerLog(() => Promise.resolve({ configureLog: vi.fn() }));

    await configureWorkerLog(() => Promise.resolve({ configureLog: graph }));

    expect(left).not.toHaveBeenCalled();
    expect(fresh).toHaveBeenCalledTimes(1);
  });

  it("remembers the logger it configured after dropping a graph", async () => {
    const fresh = vi.fn();
    vi.spyOn(vi, "resetModules").mockReturnValue(vi);
    await configureWorkerLog(() => Promise.resolve({ configureLog: vi.fn() }));
    await configureWorkerLog(() => Promise.resolve({ configureLog: fresh }));

    await configureWorkerLog(() => Promise.resolve({ configureLog: fresh }));

    expect(fresh).toHaveBeenCalledTimes(1);
  });

  it("empties the sink and takes back the implementation a file gave it", async () => {
    const configureLog = vi.fn();
    workerLogSink()(3, Buffer.from("earlier"), 0, 7);
    workerLogSink().mockImplementation(() => {
      throw new Error("a file's own sink");
    });

    await configureWorkerLog(() => Promise.resolve({ configureLog }));

    expect(workerLogSink().mock.calls).toEqual([]);
    expect(workerLogSink()(3, Buffer.from("later"), 0, 5)).toBe(5);
  });
});
