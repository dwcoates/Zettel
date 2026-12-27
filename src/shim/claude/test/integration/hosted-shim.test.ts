/**
 * test/integration/hosted-shim.test.ts: a shim hosted in the test process
 * (integration-support/hosted-shim.ts) starts, stays apart from its siblings
 * and ends as one in a process of its own does.
 */
import { existsSync, realpathSync } from "node:fs";
import { connect } from "node:net";
import { afterEach, describe, expect, test } from "vitest";
import { cleanupShims, spawnShim, type ShimHandle } from "../integration-support/harness.js";
import { connectCode, freshSession } from "../integration-support/client.js";
import { sessionStarted } from "../integration-support/expect.js";
import { projectDir } from "../../src/engine/vendor-paths.js";

afterEach(cleanupShims);

/** What dialing SHIM's socket answers: the connection, or the error's code. */
function dialed(shim: ShimHandle): Promise<string> {
  return new Promise((resolve) => {
    const socket = connect({ path: shim.dirs.listen });
    socket.once("connect", () => {
      socket.destroy();
      resolve("connected");
    });
    socket.once("error", (err: NodeJS.ErrnoException) => {
      resolve(err.code ?? err.message);
    });
  });
}

describe("two hosted shims at once", () => {
  test("each writes only its own records, under its own pid", async () => {
    const [first, second] = await Promise.all([spawnShim(), spawnShim()]);

    const pids = (shim: ShimHandle): number[] => [...new Set(shim.log.records().map((record) => record.pid))];

    expect(first.child.pid).not.toBe(second.child.pid);
    expect(pids(first)).toEqual([first.child.pid]);
    expect(pids(second)).toEqual([second.child.pid]);
  });

  test("each holds a session of its own", async () => {
    const [first, second] = await Promise.all([spawnShim(), spawnShim()]);

    const [one, other] = await Promise.all(
      [first, second].map(async (shim) => sessionStarted(await shim.clients.h1.startSession(freshSession()))),
    );

    expect(one?.vendorSessionId).not.toBe(other?.vendorSessionId);
  });

  test("the end of one leaves the other serving", async () => {
    const [first, second] = await Promise.all([spawnShim(), spawnShim()]);

    await first.standDown();

    expect(await connectCode(second.clients.h1.startSession(freshSession()))).toBe("resolved");
  });
});

describe("a hosted shim's working directory", () => {
  test("is its real path, as a process's is, so its state is keyed as the daemon keys it", async () => {
    const shim = await spawnShim();
    await shim.clients.h1.startSession(freshSession());

    const real = realpathSync(shim.dirs.workspace);

    // The run's temp root lies under /tmp, which macOS links to /private/tmp.
    if (process.platform === "darwin") expect(real).not.toBe(shim.dirs.workspace);
    expect(existsSync(projectDir(shim.dirs.configDir, real))).toBe(true);
  });
});

describe("a hosted shim's end", () => {
  test("SIGTERM runs its handler: exit 0 and no socket left", async () => {
    const shim = await spawnShim();

    const exit = await shim.standDown();

    expect(exit).toEqual({ code: 0, signal: null });
    expect(shim.child.exitCode).toBe(0);
    expect(existsSync(shim.dirs.listen)).toBe(false);
  });

  test("SIGKILL runs nothing: the socket file is left with nobody behind it", async () => {
    const shim = await spawnShim();

    shim.signal("SIGKILL");
    const exit = await shim.exited;

    expect(exit).toEqual({ code: null, signal: "SIGKILL" });
    expect(shim.child.signalCode).toBe("SIGKILL");
    expect(await dialed(shim)).toBe("ECONNREFUSED");
  });

  test("a call it had not answered fails, as on a dead process's connection", async () => {
    const shim = await spawnShim();
    await shim.clients.h1.startSession(freshSession());
    const standing = connectCode(
      (async () => {
        for await (const frame of shim.clients.h2.watchSession({})) {
          if (frame.frame.case !== undefined) shim.signal("SIGKILL");
        }
      })(),
    );

    await shim.exited;

    expect(await standing).not.toBe("resolved");
  });
});
