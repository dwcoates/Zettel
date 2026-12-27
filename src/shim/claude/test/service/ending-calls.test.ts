/**
 * Which calls the exit waits on: an ended session's until its connection
 * closes, a refused one's never.
 */
import { create } from "@bufbuild/protobuf";
import { createClient, createRouterTransport, type Client, type Interceptor } from "@connectrpc/connect";
import { EventEmitter } from "node:events";
import type { Socket } from "node:net";
import { describe, expect, it, vi } from "vitest";
import { NotImplementedEngine, type Engine } from "../../src/engine/engine.js";
import { shimv1 } from "../../src/proto.js";
import { EndingCalls, TRACK_ENDING_CALL, endingRpc, type EndingRpc } from "../../src/service/ending-calls.js";
import {
  detachSessionDetached,
  detachSessionRefused,
  killSessionRefused,
  startSessionRefused,
} from "../../src/service/failures.js";
import { shimRoutes } from "../../src/service/routes.js";
import * as requests from "./requests.js";

/** A connection that closes when told to. */
function connection(destroyed = false): Socket {
  return Object.assign(new EventEmitter(), { destroyed }) as unknown as Socket;
}

/** Whether PROMISE has settled once the pending microtasks have run. */
async function settledNow(promise: Promise<void>): Promise<boolean> {
  let settled = false;
  void promise.then(() => {
    settled = true;
  });
  await new Promise<void>((resolve) => setImmediate(resolve));
  return settled;
}

describe("endingRpc", () => {
  it.each(["KillSession", "DetachSession", "StartSession"])("names the %s rpc", (rpc) => {
    // Arrange, Act, Assert.
    expect(endingRpc(`/shim.v1.Shim/${rpc}`)).toBe(rpc);
  });

  it("does not name another rpc", () => {
    // Arrange, Act, Assert.
    expect(endingRpc("/shim.v1.Shim/KillTurn")).toBeUndefined();
  });
});

describe("EndingCalls", () => {
  it("holds the exit until the call's connection closes", async () => {
    // Arrange.
    const calls = new EndingCalls();
    const socket = connection();
    calls.track("KillSession", socket);
    const settled = calls.settled("KillSession");
    const before = await settledNow(settled);

    // Act.
    socket.emit("close");

    // Assert.
    expect(before).toBe(false);
    await expect(settled).resolves.toBeUndefined();
  });

  it("does not hold the exit for a connection already closed", async () => {
    // Arrange.
    const calls = new EndingCalls();

    // Act.
    calls.track("KillSession", connection(true));

    // Assert.
    await expect(calls.settled("KillSession")).resolves.toBeUndefined();
    expect(calls.count("KillSession")).toBe(1);
  });

  it("lets go of a call answered with the shim serving on, during the wait too", async () => {
    // Arrange.
    const calls = new EndingCalls();
    const socket = connection();
    const call = calls.track("KillSession", socket);
    const settled = calls.settled("KillSession");

    // Act.
    call.servesOn();

    // Assert.
    await expect(settled).resolves.toBeUndefined();
    expect(calls.count("KillSession")).toBe(0);
    expect(socket.listenerCount("close")).toBe(0);
  });

  it("keeps each rpc's calls apart", () => {
    // Arrange.
    const calls = new EndingCalls();

    // Act.
    calls.track("KillSession", connection());

    // Assert.
    expect(calls.count("DetachSession")).toBe(0);
  });

  it("REJECTS an rpc the process never ends after", async () => {
    // Arrange, Act, Assert.
    await expect(new EndingCalls().settled("KillTurn" as EndingRpc)).rejects.toThrow(/KillTurn is not an rpc/);
  });
});

describe("the routes' word on whether a call ended the shim", () => {
  const killed = create(shimv1.KillSessionResponseSchema, {
    result: { case: "success", value: create(shimv1.KillSessionSuccessSchema, {}) },
  });
  const started = create(shimv1.StartSessionResponseSchema, {
    result: { case: "success", value: create(shimv1.StartSessionSuccessSchema, {}) },
  });

  /** Drive one call against an engine answering through ANSWER, and say whether it was let go. */
  async function letGo(
    answers: Partial<Engine>,
    call: (shim: Client<typeof shimv1.Shim>) => Promise<unknown>,
  ): Promise<boolean> {
    const servesOn = vi.fn();
    const routes = shimRoutes(Object.assign(new NotImplementedEngine(), answers));
    const stated: Interceptor = (next) => (request) => {
      request.contextValues.set(TRACK_ENDING_CALL, () => ({ servesOn }));
      return next(request);
    };
    const shim = createClient(shimv1.Shim, createRouterTransport(routes, { router: { interceptors: [stated] } }));
    await call(shim).catch(() => undefined);
    return servesOn.mock.calls.length === 1;
  }

  it.each([
    { name: "keeps a kill that ended the session", answer: killed, released: false },
    { name: "lets go of a refused kill", answer: killSessionRefused({ kind: "noSession" }, "none"), released: true },
  ])("$name", async ({ answer, released }) => {
    // Arrange, Act.
    const got = await letGo({ killSession: async () => answer }, (shim) => shim.killSession(requests.killSessionRequest()));

    // Assert.
    expect(got).toBe(released);
  });

  it.each([
    { name: "keeps a detach that let the session go", answer: detachSessionDetached("/tmp/carry"), released: false },
    { name: "lets go of a refused detach", answer: detachSessionRefused({ kind: "busy" }, "busy"), released: true },
  ])("$name", async ({ answer, released }) => {
    // Arrange, Act.
    const got = await letGo({ detachSession: async () => answer }, (shim) => shim.detachSession(requests.detachSessionRequest()));

    // Assert.
    expect(got).toBe(released);
  });

  it.each([
    { name: "keeps a start whose attach failed", answer: startSessionRefused({ kind: "attachFailed" }, "gone"), released: false },
    { name: "lets go of a start refused for another cause", answer: startSessionRefused({ kind: "alreadyStarted" }, "started"), released: true },
    { name: "lets go of a start that serves", answer: started, released: true },
  ])("$name", async ({ answer, released }) => {
    // Arrange, Act.
    const got = await letGo({ startSession: async () => answer }, (shim) => shim.startSession(requests.startSessionRequest()));

    // Assert.
    expect(got).toBe(released);
  });

  it("lets go of a kill whose engine threw", async () => {
    // Arrange, Act.
    const got = await letGo({ killSession: async () => Promise.reject(new Error("boom")) }, (shim) =>
      shim.killSession(requests.killSessionRequest()),
    );

    // Assert.
    expect(got).toBe(true);
  });

  it("lets go of a start the validation refused", async () => {
    // Arrange, Act.
    const got = await letGo({ startSession: async () => started }, (shim) =>
      shim.startSession(create(shimv1.StartSessionRequestSchema, {})),
    );

    // Assert.
    expect(got).toBe(true);
  });
});
