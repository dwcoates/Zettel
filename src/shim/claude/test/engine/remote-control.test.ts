/**
 * The session's Remote Control bridge, held.
 *
 * WHAT THIS GUARDS: that every bridge is asked for so the same claude.ai
 * session survives its vendor process (keep-on-exit, and a re-bind of the
 * latest bridge session id), that only what the vendor accepted is held, and
 * that calls reach the vendor in the order they were made.
 */
import { describe, expect, it, vi } from "vitest";
import { bridgeSessionIdOf, REMOTE_CONTROL_BOUND_MS, RemoteControl } from "../../src/engine/remote-control.js";
import { ScriptedQuery } from "./fakes.js";

const ON = { enabled: true, name: "parser-fix" } as const;
const OFF = { enabled: false, name: "" } as const;

describe("bridgeSessionIdOf", () => {
  it("reads the bridge session id the answer states", () => {
    // Arrange, Act, Assert
    expect(bridgeSessionIdOf({ bridge_session_id: "session_1" })).toBe("session_1");
  });

  it.each([
    { name: "no answer", answer: undefined },
    { name: "an answer stating none", answer: {} },
    { name: "an empty id", answer: { bridge_session_id: "" } },
    { name: "an id that is not a string", answer: { bridge_session_id: 7 } },
  ])("reads none from $name", ({ answer }) => {
    // Arrange, Act, Assert
    expect(bridgeSessionIdOf(answer)).toBeUndefined();
  });
});

describe("RemoteControl.set", () => {
  it("turns the bridge on under the session's name, kept on the vendor's exit", async () => {
    // Arrange
    const query = new ScriptedQuery();

    // Act
    await new RemoteControl().set(query, ON);

    // Assert
    expect(query.remoteControlCalls).toEqual([{ enabled: true, name: "parser-fix", options: { keepSessionOnExit: true } }]);
  });

  it("answers the bridge session id the vendor answered", async () => {
    // Arrange, Act
    const outcome = await new RemoteControl().set(new ScriptedQuery(), ON);

    // Assert
    expect(outcome).toEqual({ kind: "on", bridgeSessionId: "bridge-1" });
  });

  it("holds the bridge once the vendor accepted it", async () => {
    // Arrange
    const control = new RemoteControl();

    // Act
    await control.set(new ScriptedQuery(), ON);

    // Assert
    expect([control.enabled, control.bridgeSessionId]).toEqual([true, "bridge-1"]);
  });

  it("re-binds the bridge session the request names", async () => {
    // Arrange
    const query = new ScriptedQuery();

    // Act
    await new RemoteControl().set(query, { ...ON, reattachBridgeSessionId: "session_prev" });

    // Assert
    expect(query.remoteControlCalls[0]?.options?.reattachSessionId).toBe("session_prev");
  });

  it("re-binds the bridge session it already holds when the request names none", async () => {
    // Arrange
    const query = new ScriptedQuery();
    const control = new RemoteControl();
    await control.set(query, ON);

    // Act
    await control.set(query, ON);

    // Assert
    expect(query.remoteControlCalls[1]?.options?.reattachSessionId).toBe("bridge-1");
  });

  it("answers vendor refused, with the vendor's words, when the vendor refuses", async () => {
    // Arrange
    const query = new ScriptedQuery();
    query.enableRemoteControlRejects = new Error("Remote Control is disabled by policy");

    // Act
    const outcome = await new RemoteControl().set(query, ON);

    // Assert
    expect(outcome).toEqual({ kind: "refused", detail: "Remote Control is disabled by policy" });
  });

  it("holds nothing the vendor refused", async () => {
    // Arrange
    const query = new ScriptedQuery();
    query.enableRemoteControlRejects = new Error("not eligible");
    const control = new RemoteControl();

    // Act
    await control.set(query, ON);

    // Assert
    expect(control.enabled).toBe(false);
  });

  it("refuses an ON the vendor answered with no bridge session id, holding nothing", async () => {
    // Arrange
    const query = new ScriptedQuery();
    query.remoteControlAnswer = () => ({});
    const control = new RemoteControl();

    // Act
    const outcome = await control.set(query, ON);

    // Assert
    expect([outcome.kind, control.enabled]).toEqual(["refused", false]);
  });

  it("turns the bridge off through the vendor", async () => {
    // Arrange
    const query = new ScriptedQuery();
    const control = new RemoteControl();
    await control.set(query, ON);

    // Act
    const outcome = await control.set(query, OFF);

    // Assert
    expect([outcome, query.remoteControlCalls.at(-1), control.enabled]).toEqual([{ kind: "off" }, { enabled: false }, false]);
  });

  it("asks the vendor to turn the bridge off even when it never held one", async () => {
    // Arrange
    const query = new ScriptedQuery();

    // Act
    await new RemoteControl().set(query, OFF);

    // Assert
    expect(query.remoteControlCalls).toEqual([{ enabled: false }]);
  });

  it("keeps the bridge stated as on when the vendor refuses to turn it off", async () => {
    // Arrange
    const query = new ScriptedQuery();
    const control = new RemoteControl();
    await control.set(query, ON);
    query.enableRemoteControlRejects = new Error("the bridge would not close");

    // Act
    const outcome = await control.set(query, OFF);

    // Assert
    expect([outcome.kind, control.enabled]).toEqual(["refused", true]);
  });

  it("reaches the vendor in the order its calls were made", async () => {
    // Arrange
    const query = new ScriptedQuery();
    const control = new RemoteControl();

    // Act
    await Promise.all([control.set(query, ON), control.set(query, OFF), control.set(query, ON)]);

    // Assert
    expect(query.remoteControlCalls.map((call) => call.enabled)).toEqual([true, false, true]);
  });

  it("lets a call after a refused one through", async () => {
    // Arrange
    const query = new ScriptedQuery();
    const control = new RemoteControl();
    query.enableRemoteControlRejects = new Error("once");
    const refused = control.set(query, ON);
    await refused;
    query.enableRemoteControlRejects = undefined;

    // Act
    const outcome = await control.set(query, ON);

    // Assert
    expect(outcome.kind).toBe("on");
  });
});

describe("RemoteControl.reapply", () => {
  it("asks nothing of a new vendor process while the bridge is off", async () => {
    // Arrange
    const query = new ScriptedQuery();

    // Act
    const outcome = await new RemoteControl().reapply(query, "test", () => true);

    // Assert
    expect([outcome, query.remoteControlCalls]).toEqual([undefined, []]);
  });

  it("puts the held bridge back on a new vendor process, re-binding its session, kept on exit", async () => {
    // Arrange
    const control = new RemoteControl();
    await control.set(new ScriptedQuery(), { ...ON, reattachBridgeSessionId: "session_prev" });
    const next = new ScriptedQuery();

    // Act
    await control.reapply(next, "test", () => true);

    // Assert
    expect(next.remoteControlCalls).toEqual([
      { enabled: true, name: "parser-fix", options: { keepSessionOnExit: true, reattachSessionId: "session_prev" } },
    ]);
  });

  it("re-binds the LATEST bridge session the vendor answered", async () => {
    // Arrange
    const control = new RemoteControl();
    const first = new ScriptedQuery();
    first.remoteControlAnswer = () => ({ bridge_session_id: "session_new" });
    await control.set(first, { ...ON, reattachBridgeSessionId: "session_prev" });
    const next = new ScriptedQuery();

    // Act
    await control.reapply(next, "test", () => true);

    // Assert
    expect(next.remoteControlCalls[0]?.options?.reattachSessionId).toBe("session_new");
  });

  it("asks nothing of a query let go before its turn came", async () => {
    // Arrange
    const control = new RemoteControl();
    await control.set(new ScriptedQuery(), ON);
    const released = new ScriptedQuery();

    // Act
    const outcome = await control.reapply(released, "test", () => false);

    // Assert
    expect([outcome, released.remoteControlCalls]).toEqual([undefined, []]);
  });

  it("answers the vendor's refusal on the new process, still holding the bridge for the next one", async () => {
    // Arrange
    const control = new RemoteControl();
    await control.set(new ScriptedQuery(), ON);
    const next = new ScriptedQuery();
    next.enableRemoteControlRejects = new Error("the bridge failed to connect");

    // Act
    const outcome = await control.reapply(next, "test", () => true);

    // Assert
    expect([outcome?.kind, control.enabled]).toEqual(["refused", true]);
  });

  it("reads the state the call ahead of it left", async () => {
    // Arrange
    const control = new RemoteControl();
    const query = new ScriptedQuery();
    await control.set(query, ON);
    const next = new ScriptedQuery();

    // Act: an OFF made before the reapply runs ahead of it.
    const off = control.set(query, OFF);
    const reapplied = control.reapply(next, "test", () => true);
    await off;

    // Assert
    expect([await reapplied, next.remoteControlCalls]).toEqual([undefined, []]);
  });
});

describe("a bridge stated before any vendor process", () => {
  const STATED = { ...ON, reattachBridgeSessionId: "session_prev" };

  it.each([
    { name: "an on", request: STATED, owed: true },
    { name: "an off", request: OFF, owed: false },
  ])("is owed to the next process for $name, and nothing is held", ({ request, owed }) => {
    // Arrange
    const control = new RemoteControl();

    // Act
    control.state(request);

    // Assert
    expect([control.owed, control.enabled]).toEqual([owed, false]);
  });

  it("is put up by the next reapply, re-binding the stated session", async () => {
    // Arrange
    const control = new RemoteControl();
    control.state(STATED);
    const query = new ScriptedQuery();

    // Act
    await control.reapply(query, "test", () => true);

    // Assert
    expect([query.remoteControlCalls[0]?.options?.reattachSessionId, control.enabled]).toEqual(["session_prev", true]);
  });

  it("stays owed after a refusal, until it is given up", async () => {
    // Arrange
    const control = new RemoteControl();
    control.state(STATED);
    const query = new ScriptedQuery();
    query.enableRemoteControlRejects = new Error("disabled by policy");
    await control.reapply(query, "test", () => true);
    const after = control.owed;

    // Act
    control.abandonStated();

    // Assert
    expect([after, control.owed]).toEqual([true, false]);
  });

  it("travels to the shim that takes over", () => {
    // Arrange
    const control = new RemoteControl();
    control.state(STATED);
    const next = new RemoteControl();

    // Act
    next.adopt(control.carry());

    // Assert
    expect(next.owed).toBe(true);
  });
});

describe("RemoteControl announcements", () => {
  /** A bridge state that records every announcement. */
  function announcing(): { control: RemoteControl; heard: (string | undefined)[] } {
    const heard: (string | undefined)[] = [];
    return { control: new RemoteControl((id) => heard.push(id)), heard };
  }

  it("announces a bridge the vendor accepted, and its end", async () => {
    // Arrange
    const { control, heard } = announcing();
    const query = new ScriptedQuery();

    // Act
    await control.set(query, ON);
    await control.set(query, OFF);

    // Assert
    expect(heard).toEqual(["bridge-1", undefined]);
  });

  it("announces nothing for a bridge the vendor refused", async () => {
    // Arrange
    const { control, heard } = announcing();
    const query = new ScriptedQuery();
    query.enableRemoteControlRejects = new Error("disabled by policy");

    // Act
    await control.set(query, ON);

    // Assert
    expect(heard).toEqual([]);
  });

  it("announces the bridge it takes over", async () => {
    // Arrange
    const first = new RemoteControl();
    await first.set(new ScriptedQuery(), ON);
    const { control, heard } = announcing();

    // Act
    control.adopt(first.carry());

    // Assert
    expect(heard).toEqual(["bridge-1"]);
  });
});

describe("a vendor bridge call past its bound", () => {
  /** A query whose next bridge call is answered only when `answer` is called. */
  function slowQuery(): { query: ScriptedQuery; answer: () => void } {
    const query = new ScriptedQuery();
    let answer: () => void = () => undefined;
    query.enableRemoteControl = () =>
      new Promise((resolve) => {
        answer = () => resolve({ bridge_session_id: "bridge-slow" });
      });
    return { query, answer: () => answer() };
  }

  it.each([
    { name: "an on", request: ON, kind: "on" },
    { name: "an off", request: OFF, kind: "off" },
  ])("records $name once at ERROR and still takes its late answer, in order", async ({ request, kind }) => {
    // Arrange
    vi.useFakeTimers();
    const written = vi.spyOn(process.stderr, "write").mockImplementation(() => true);
    try {
      const control = new RemoteControl();
      const slow = slowQuery();
      const next = new ScriptedQuery();
      const first = control.set(slow.query, request);
      const second = control.set(next, ON);
      await vi.advanceTimersByTimeAsync(REMOTE_CONTROL_BOUND_MS * 2);
      const overdue = written.mock.calls.filter(([chunk]) => String(chunk).includes("within its bound")).length;
      const askedWhileWaiting = next.remoteControlCalls.length;

      // Act
      slow.answer();

      // Assert
      expect({ overdue, askedWhileWaiting, first: (await first).kind, second: (await second).kind }).toEqual({
        overdue: 1,
        askedWhileWaiting: 0,
        first: kind,
        second: "on",
      });
    } finally {
      written.mockRestore();
      vi.useRealTimers();
    }
  });
});

describe("a put-back behind a change that reached the query first", () => {
  it("asks the query nothing again and answers the bridge in force", async () => {
    // Arrange
    const control = new RemoteControl();
    const query = new ScriptedQuery();
    control.state(ON);
    await control.set(query, ON);

    // Act
    const outcome = await control.reapply(query, "the session started", () => true);

    // Assert
    expect([query.remoteControlCalls.length, outcome]).toEqual([1, { kind: "on", bridgeSessionId: "bridge-1" }]);
  });
});
