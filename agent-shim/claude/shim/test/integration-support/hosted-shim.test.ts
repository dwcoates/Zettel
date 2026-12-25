/**
 * What hosted-shim.ts stands in for, met by small programs of the test's own:
 * the shim itself is hosted in test/integration/hosted-shim.test.ts.
 */
import type { ChildProcess } from "node:child_process";
import { once } from "node:events";
import { closeSync, existsSync, fstatSync, openSync, readdirSync, readFileSync, realpathSync, writeFileSync, type FSWatcher } from "node:fs";
import { connect, type Server } from "node:net";
import path from "node:path";
import { afterEach, beforeEach, describe, expect, it, onTestFinished, vi } from "vitest";
import { testTempDir } from "../temp-dir.js";
import { startHostedShim, type HostedShim } from "./hosted-shim.js";

let dir = "";
/** What a program hands the test: hosted programs run over the test's own globals. */
let told: unknown[] = [];

beforeEach(() => {
  dir = testTempDir("hosted-");
  told = [];
  vi.stubGlobal("tell", (thing: unknown) => {
    told.push(thing);
    return thing;
  });
});

/** Host PROGRAM in the test's directory, told that directory as DIR. */
function host(program: string, env: Record<string, string> = {}, descriptors: Record<number, number> = {}): HostedShim & { said: () => string } {
  let said = "";
  const hosted = startHostedShim({
    argv: [],
    env: { DIR: dir, PATH: process.env.PATH ?? "", ...env },
    cwd: dir,
    descriptors,
    output: (_stream, text) => {
      said += text;
    },
    program: `const DIR = process.env.DIR; const fs = require("node:fs");\n${program}`,
  });
  return { ...hosted, said: () => said };
}

describe("a hosted program's timers", () => {
  afterEach(() => {
    vi.useRealTimers();
  });

  describe.each(["setTimeout", "setInterval", "setImmediate"])("%s", (set) => {
    const program = `${set}(() => tell("fired"), 1);`;

    it.each([
      ["fires while the program runs", program, ["fired"]],
      ["set before the exit never fires", `${program} process.exit(0);`, []],
      ["set after the exit never fires", `process.exit(0); ${program}`, []],
    ])("%s", (_what, source, fired) => {
      vi.useFakeTimers();

      host(source);
      vi.advanceTimersByTime(1);

      expect(told).toEqual(fired);
    });
  });
});

describe("a hosted program after its exit", () => {
  it.each([
    ["writes no file", `fs.writeFileSync(DIR + "/late", "x")`],
    ["makes no directory", `fs.mkdirSync(DIR + "/late")`],
    ["makes no temp directory", `fs.mkdtempSync(DIR + "/late-")`],
    ["creates nothing by opening it", `fs.closeSync(fs.openSync(DIR + "/late", "a+"))`],
  ])("%s", async (_what, act) => {
    // Arrange, Act: the same act before the exit is what shows the act does something.
    const before = host(`${act}; process.exit(0);`);
    await before.exited;
    const did = readdirSync(dir).length;
    dir = testTempDir("hosted-");
    await host(`process.exit(0); ${act};`).exited;

    // Assert.
    expect(did).toBe(1);
    expect(readdirSync(dir)).toEqual([]);
  });

  it("binds no socket", async () => {
    await host(`process.exit(0); tell(require("node:net").createServer().listen(DIR + "/late"));`).exited;

    expect((told as [Server])[0].listening).toBe(false);
    expect(readdirSync(dir)).toEqual([]);
  });

  it("says nothing, and changes no file it had open", async () => {
    // Arrange.
    writeFileSync(path.join(dir, "log"), "before");

    // Act.
    const hosted = host(`
      const fd = fs.openSync(DIR + "/log", "a");
      process.exit(0);
      fs.writeSync(fd, Buffer.from("after"));
      process.stderr.write("after");
      console.error("after");
      fs.closeSync(fd);`);
    await hosted.exited;

    // Assert.
    expect(readFileSync(path.join(dir, "log"), "utf8")).toBe("before");
    expect(hosted.said()).toBe("");
  });

  it("signals nobody", async () => {
    const kill = vi.spyOn(process, "kill").mockReturnValue(true);
    onTestFinished(() => {
      kill.mockRestore();
    });

    await host(`process.kill(1, 0); process.exit(0); process.kill(2, 0);`).exited;

    expect(kill.mock.calls).toEqual([[1, 0]]);
  });
});

describe("what a hosted program has open when it exits", () => {
  const CHILD = `tell(require("node:child_process").spawn("cat", [], { stdio: ["pipe", "ignore", "ignore"] }));`;
  const WATCHER = `tell(fs.watch(DIR));`;

  it.each([
    ["had started before", `${CHILD} process.exit(0);`],
    ["starts after", `process.exit(0); ${CHILD}`],
  ])("a child it %s reads the end of its stdin", async (_when, program) => {
    host(program);
    const [child] = told as [ChildProcess];

    const [code] = (await once(child, "exit")) as [number];

    expect(code).toBe(0);
  });

  it.each([
    ["had opened before", `${WATCHER} process.exit(0);`],
    ["opens after", `process.exit(0); ${WATCHER}`],
  ])("a watcher it %s is closed", async (_when, program) => {
    host(program);
    const [watcher] = told as [FSWatcher];

    await expect(once(watcher, "close")).resolves.toEqual([]);
  });

  // The program opens a file and tells the handle's descriptor, which reads -1
  // as soon as its close has begun: the exit begins it before it returns, and a
  // handle opened after the exit is handed over with it begun.
  const HANDLE = (then: string): string =>
    `require("node:fs/promises").open(DIR + "/read", "r").then((h) => { ${then} tell(h.fd); });`;

  it.each([
    ["had opened before", HANDLE("process.exit(0);")],
    ["opens after", `process.exit(0); ${HANDLE("")}`],
  ])("a file it %s is closed", async (_when, program) => {
    // Arrange
    writeFileSync(path.join(dir, "read"), "x");
    const opened = new Promise<unknown>((resolve) => {
      vi.stubGlobal("tell", resolve);
    });

    // Act
    host(program);

    // Assert
    await expect(opened).resolves.toBe(-1);
  });

  it("a server and its connections are closed before its exit is told", async () => {
    const at = path.join(dir, "s.sock");
    const hosted = host(`tell(require("node:net").createServer().listen(DIR + "/s.sock"));`);
    const [server] = told as [Server];
    await once(server, "listening");
    expect(existsSync(at)).toBe(true);
    const client = connect(at);
    await once(server, "connection");
    let closed = false;
    server.once("close", () => (closed = true));
    const hungUp = once(client, "close");

    hosted.process.kill("SIGKILL");

    expect(await hosted.exited).toEqual({ code: null, signal: "SIGKILL" });
    expect(closed).toBe(true);
    await hungUp;
  });
});

describe("a hosted program's place", () => {
  it("is its real directory, for itself and for a child it starts, with its own environment", async () => {
    host(
      `tell(process.cwd()); tell(require("node:child_process").spawn("/bin/sh", ["-c", "pwd -P; echo $MARK"], { stdio: ["ignore", "pipe", "ignore"] }));`,
      { MARK: "its-own" },
    );
    const [cwd, child] = told as [string, ChildProcess];
    let said = "";
    child.stdout?.on("data", (chunk: Buffer) => (said += chunk.toString("utf8")));

    await once(child, "close");

    expect(cwd).toBe(realpathSync(dir));
    expect(said).toBe(`${realpathSync(dir)}\nits-own\n`);
  });
});

describe("a hosted program's output", () => {
  it("holds what it prints", () => {
    expect(host(`console.error("on", "stderr"); console.log("on stdout");`).said()).toBe("on stderr\non stdout\n");
  });
});

describe("a hosted program's environment", () => {
  it("reaches a child as it stands when the child starts", async () => {
    host(
      `delete process.env.DROPPED; tell(require("node:child_process").spawn("/bin/sh", ["-c", "echo [$DROPPED]"], { stdio: ["ignore", "pipe", "ignore"] }));`,
      { DROPPED: "still here" },
    );
    const [child] = told as [ChildProcess];
    let said = "";
    child.stdout?.on("data", (chunk: Buffer) => (said += chunk.toString("utf8")));

    await once(child, "close");

    expect(said).toBe("[]\n");
  });
});

describe("a hosted program's descriptors", () => {
  /** A descriptor of the test's own, for a file that holds "held". */
  function held(): number {
    const file = path.join(dir, "held");
    writeFileSync(file, "held");
    const fd = openSync(file, "r+");
    onTestFinished(() => {
      closeSync(fd);
    });
    return fd;
  }

  it("are the ones it opens, until it closes them", () => {
    host(`
      const made = fs.openSync(DIR + "/own", "w");
      fs.appendFileSync(made, "own");
      fs.closeSync(made);
      const fd = fs.openSync(DIR + "/own", "r");
      const into = Buffer.alloc(3);
      fs.readSync(fd, into, 0, 3, 0);
      tell(into.toString()); tell(fs.fstatSync(fd).size);
      fs.closeSync(fd);
      try { fs.closeSync(fd); } catch (error) { tell(error.code); }`);

    expect(told).toEqual(["own", 3, "EBADF"]);
  });

  it("are the ones it was started with, whose closing leaves the test's own open", () => {
    const fd = held();

    host(`fs.writeSync(4, Buffer.from("HELD")); fs.closeSync(4); try { fs.fstatSync(4); } catch (error) { tell(error.code); }`, {}, { 4: fd });

    expect(readFileSync(path.join(dir, "held"), "utf8")).toBe("HELD");
    expect(told).toEqual(["EBADF"]);
    expect(fstatSync(fd).size).toBe(4);
  });

  it.each([
    ["writeSync", "fs.writeSync(FD, Buffer.from('x'))"],
    ["readSync", "fs.readSync(FD, Buffer.alloc(1), 0, 1, 0)"],
    ["fstatSync", "fs.fstatSync(FD)"],
    ["closeSync", "fs.closeSync(FD)"],
    ["readFileSync", "fs.readFileSync(FD)"],
    ["writeFileSync", "fs.writeFileSync(FD, 'other')"],
    ["appendFileSync", "fs.appendFileSync(FD, 'more')"],
  ])("%s refuses one the test process holds", (_call, act) => {
    const fd = held();

    host(`const FD = ${fd}; try { ${act}; } catch (error) { tell(error.code); }`);

    expect(told).toEqual(["EBADF"]);
    expect(fstatSync(fd).size).toBe(4);
  });
});

describe("what has no stand-in", () => {
  it.each([
    ["a builtin", `require("node:dgram")`, "node:dgram has no stand-in"],
    ["a member of node:fs", `fs.truncateSync(DIR)`, "node:fs.truncateSync has no stand-in"],
    ["a member of node:child_process", `require("node:child_process").fork(DIR)`, "node:child_process.fork has no stand-in"],
    ["a member of node:fs/promises", `require("node:fs/promises").writeFile(DIR)`, "node:fs/promises.writeFile has no stand-in"],
    ["a member of process", `process.umask()`, "process.umask has no stand-in"],
  ])("%s is refused by name", (_what, program, says) => {
    expect(() => host(program)).toThrow(says);
  });
});
