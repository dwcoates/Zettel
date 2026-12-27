/**
 * One worker of `testrun redundancy vitest` (tools/test/runner/internal/redundancy/vitestmeasure/js),
 * a real vitest over the package in test/redundancy/fixture: what it lays out,
 * and what it answers of each visit. The measurement's own half of the pipes is
 * Go's (vitestmeasure/worker.go), which this plays.
 *
 * It is tested here because it runs the shim's own vitest and vite, whose
 * internals the runner and the plugin stand on.
 */
import { execFileSync, spawn, type ChildProcess } from "node:child_process";
import { once } from "node:events";
import { closeSync, constants, mkdtempSync, openSync, readFileSync, rmSync, writeFileSync, writeSync } from "node:fs";
import { connect, Socket } from "node:net";
import { tmpdir } from "node:os";
import path from "node:path";
import { createInterface } from "node:readline";
import { fileURLToPath } from "node:url";
import { afterAll, beforeAll, describe, expect, it } from "vitest";

const at = (name: string): string => fileURLToPath(new URL(name, import.meta.url));
const WORKER = at("../../../../../tools/test/runner/internal/redundancy/vitestmeasure/js/worker.mjs");
const PACKAGE = at("../redundancy/fixture");
const SOURCE = path.join(PACKAGE, "src/rate.ts");
const CASES = path.join(PACKAGE, "cases/rate.case.ts");
const LEFT = path.join(PACKAGE, "cases/left.case.ts");
const IDLE = path.join(PACKAGE, "cases/idle.case.ts");
const PASSES = path.join(PACKAGE, "cases/passes.case.ts");

/** How long one test may take under a fault, in milliseconds: each takes under one. */
const BOUND = 200;

interface Fault {
  id: number;
  file: string;
  line: number;
  op: string;
  kind: string;
}

interface Test {
  name: string;
  line: number;
  state: string;
  hung: boolean;
  error: string;
}

interface Answer {
  visit: number;
  began?: string;
  environment: string;
  tests: Test[];
  errors: { message: string; hung: boolean }[];
  refused: boolean;
  node: boolean;
  held: string[];
  full: boolean;
  cpuMs: number;
  wallMs: number;
  usedMs: number;
  reached?: string;
  changed?: string;
  loaded?: string;
}

interface Visit {
  file?: string;
  tests?: string[] | null;
  faults?: number[];
  trace?: boolean;
}

/** The measurement's half: it asks by a file and a line, and reads the answers. */
class Worker {
  private readonly child: ChildProcess;
  private readonly exited: Promise<unknown[]>;
  /** Once all it and its own child printed is here, which may be after it is gone. */
  private readonly silent: Promise<unknown[]>;
  private readonly requests: number;
  private readonly answers: number;
  private readonly heard: Socket;
  private readonly lines: AsyncIterator<string>;
  private readonly request: string;
  private readonly layout: string;
  private output = "";
  private visits = 0;

  constructor(private readonly dir: string) {
    const [requests, answers] = [path.join(dir, "requests"), path.join(dir, "answers")];
    execFileSync("mkfifo", [requests, answers]);
    // Both ends open here, so neither side waits for the other to open one.
    this.requests = openSync(requests, constants.O_RDWR);
    this.answers = openSync(answers, constants.O_RDWR | constants.O_NONBLOCK);
    this.request = path.join(dir, "request.json");
    this.layout = path.join(dir, "layout.json");
    const plan = path.join(dir, "plan.json");
    writeFileSync(plan, JSON.stringify({ package: PACKAGE, config: "vitest.config.mjs", environment: "", files: [SOURCE], layout: this.layout, request: this.request, requests, answers }));
    // Read as a socket is: a file's read waits in a thread for the next line,
    // and closing the pipe then waits for that read, stopping this process for good.
    this.heard = new Socket({ fd: this.answers, readable: true, writable: false });
    this.lines = createInterface({ input: this.heard })[Symbol.asyncIterator]();
    // None of this run's own vitest variables.
    const env = { PATH: process.env.PATH, HOME: process.env.HOME, TMPDIR: process.env.TMPDIR };
    this.child = spawn(process.execPath, [WORKER, plan], { cwd: PACKAGE, env, stdio: ["ignore", "pipe", "pipe"] });
    for (const stream of [this.child.stdout, this.child.stderr]) stream?.on("data", (text: Buffer) => (this.output += text.toString()));
    this.exited = once(this.child, "exit");
    this.silent = once(this.child, "close");
    // The last line there is, which also ends the reading of the pipe.
    void this.exited.then(() => writeSync(this.answers, '\n{"gone":true}\n'));
  }

  /** The tests that began, and how the visit ended. */
  async visit({ file = CASES, tests = null, faults = [], trace = false }: Visit): Promise<Answer & { order: string[] }> {
    this.visits += 1;
    this.ask({ visit: this.visits, file, tests, faults, trace, bound: BOUND });
    const order: string[] = [];
    for (;;) {
      const { value } = (await this.lines.next()) as { value: string };
      if (value === "") continue;
      const answer = JSON.parse(value) as Answer & { gone?: boolean };
      if (answer.gone === true) {
        await this.silent;
        throw new Error(`the worker ended:\n${this.output}`);
      }
      if (answer.visit !== this.visits) throw new Error(`visit ${String(this.visits)} was answered as ${value}`);
      if (answer.began === undefined) return { ...answer, order };
      order.push(answer.began);
    }
  }

  /** The faults laid out, once a visit was answered. */
  laid(): Fault[] {
    return (JSON.parse(readFileSync(this.layout, "utf8")) as { faults: Fault[] }).faults;
  }

  /** The code it exits with, told to end. */
  async end(): Promise<unknown> {
    this.ask({ end: true });
    const [code] = await this.exited;
    return code;
  }

  async release(): Promise<void> {
    this.child.kill("SIGKILL");
    await this.exited;
    await this.lines.return?.();
    this.heard.destroy();
    await once(this.heard, "close");
    closeSync(this.requests);
    rmSync(this.dir, { recursive: true });
  }

  private ask(request: object): void {
    writeFileSync(this.request, JSON.stringify(request));
    writeSync(this.requests, "\n");
  }
}

let worker: Worker;
let laid: Fault[];

beforeAll(async () => {
  worker = new Worker(mkdtempSync(path.join(tmpdir(), "redundancy-")));
  await worker.visit({ file: IDLE });
  laid = worker.laid();
});

afterAll(() => worker.release());

const SOURCE_LINES = readFileSync(SOURCE, "utf8").split("\n");

/** The one fault that does OP on the line of the source that holds TEXT. */
function fault(op: string, text: string): number {
  const line = SOURCE_LINES.findIndex((one) => one.includes(text)) + 1;
  const found = laid.filter((one) => one.op === op && one.line === line);
  if (found.length !== 1) throw new Error(`${String(found.length)} faults do ${op} on line ${String(line)}`);
  return found[0].id;
}

/** Whether the set BITS holds ID: the lowest bit of its first byte is fault 1. */
function holds(bits: string | undefined, id: number): boolean {
  return (Buffer.from(bits ?? "", "base64")[(id - 1) >> 3] & (1 << ((id - 1) & 7))) !== 0;
}

const ended = (answer: Answer): Record<string, string> => Object.fromEntries(answer.tests.map((test) => [test.name, test.hung ? "hung" : test.state]));
const PASSING = { "rate > prices": "pass", "rate > starts from a fresh module": "pass", "rate > is told": "pass", "rate > counts": "pass", "rate > is not run": "skip" };

describe("a fault worker", () => {
  it("lays out the faults of the sources it is given, numbered from 1", () => {
    expect(laid.map((one) => one.id)).toEqual(laid.map((_, i) => i + 1));
    expect(new Set(laid.map((one) => one.file))).toEqual(new Set(["src/rate.ts"]));
    expect(laid.every((one) => one.kind !== "")).toBe(true);
  });

  it("runs every test of a file, and says where each stands", async () => {
    const answer = await worker.visit({});

    expect(answer.environment).toBe("node");
    expect(ended(answer)).toEqual(PASSING);
    expect(answer.order).toEqual(["rate > prices", "rate > starts from a fresh module", "rate > is told", "rate > counts"]);
    expect(answer.errors).toEqual([]);
    expect([answer.refused, answer.node, answer.held, answer.full]).toEqual([false, false, [], false]);
    expect(Math.min(answer.cpuMs, answer.wallMs)).toBeGreaterThan(0);
    expect(answer.usedMs).toBeGreaterThanOrEqual(answer.cpuMs);
    const lines = readFileSync(CASES, "utf8").split("\n");
    for (const { name, line } of answer.tests) expect(lines[line - 1]).toContain(`"${name.slice("rate > ".length)}"`);
  });

  it("evaluates the modules anew for each visit", async () => {
    const tests = ["rate > starts from a fresh module"];

    const twice = [await worker.visit({ tests }), await worker.visit({ tests })];

    expect(twice.map(ended)).toEqual([{ [tests[0]]: "pass" }, { [tests[0]]: "pass" }]);
  });

  it("evaluates a package anew for each visit, one whose entry passes another module on too", async () => {
    const visits = [await worker.visit({ file: PASSES }), await worker.visit({ file: PASSES }), await worker.visit({ file: PASSES })];

    expect(visits.map((one) => one.tests.map((test) => test.error || test.state))).toEqual([["pass"], ["pass"], ["pass"]]);
  });

  it("runs only the tests asked for", async () => {
    const answer = await worker.visit({ tests: ["rate > counts"] });

    expect([answer.order, ended(answer)]).toEqual([["rate > counts"], { "rate > counts": "pass" }]);
  });

  it("only loads a file no test is asked of", async () => {
    const answer = await worker.visit({ tests: [] });

    expect([answer.order, answer.tests, answer.errors]).toEqual([[], [], []]);
  });

  it("fails the test a fault breaks, and no other", async () => {
    const answer = await worker.visit({ faults: [fault("* -> /", "amount * rates[0]")] });

    expect(ended(answer)).toEqual({ ...PASSING, "rate > prices": "fail" });
    expect(answer.tests[0].error).toContain("expected 1.5 to be 6");
  });

  it("has a fault active while the modules load", async () => {
    const answer = await worker.visit({ tests: ["rate > prices"], faults: [fault("literal + 1", "const rates")] });

    expect(ended(answer)).toEqual({ "rate > prices": "fail" });
  });

  it("tells what broke outside every test", async () => {
    const answer = await worker.visit({ faults: [fault("negate ===", "rates.length === 0")] });

    expect(answer.tests).toEqual([]);
    expect(answer.errors).toEqual([{ message: "no rates", hung: false }]);
  });

  it("calls a test that runs out of time hung", async () => {
    const answer = await worker.visit({ tests: ["rate > is told", "rate > counts"], faults: [fault("remove call", "done();")] });

    expect(ended(answer)).toEqual({ "rate > is told": "hung", "rate > counts": "pass" });
  });

  it("ends a loop a fault made endless, and calls its test hung", async () => {
    const answer = await worker.visit({ tests: ["rate > prices", "rate > counts"], faults: [fault("remove +=", "i += 1")] });

    expect(ended(answer)).toEqual({ "rate > prices": "pass", "rate > counts": "hung" });
  });

  it("calls a test hung that hides its loop never ended", async () => {
    const answer = await worker.visit({ file: LEFT, tests: ["left > hides that its loop never ended"], faults: [fault("remove +=", "i += 1")] });

    expect(ended(answer)).toEqual({ "left > hides that its loop never ended": "hung" });
  });

  it("clears what a visit left outside its modules", async () => {
    const left = await worker.visit({ file: LEFT, tests: ["left > leaves a mess"] });
    const next = await worker.visit({ file: LEFT, tests: ["left > finds none"] });

    expect([ended(left), left.held]).toEqual([{ "left > leaves a mess": "pass" }, []]);
    expect(next.tests.map((test) => [test.state, test.error])).toEqual([["pass", ""]]);
  });

  it("says what it could not clear, for as long as it is there", async () => {
    const holding = await worker.visit({ file: LEFT, tests: ["left > listens until somebody calls"] });
    const caller = connect(path.join(process.env.TMPDIR ?? "", "left.sock"));
    await once(caller, "close");
    const after = await worker.visit({ file: IDLE });

    expect(holding.held).toHaveLength(1);
    expect(after.held).toEqual([]);
  });

  it("says a test started a node, or was refused something", async () => {
    const node = await worker.visit({ file: LEFT, tests: ["left > starts a node"] });
    const refused = await worker.visit({ file: LEFT, tests: ["left > is refused"] });

    expect([node.node, node.refused]).toEqual([true, false]);
    expect([refused.node, refused.refused]).toEqual([false, true]);
  });

  it("runs under no fault once a visit is over", async () => {
    expect(ended(await worker.visit({}))).toEqual(PASSING);
  });

  it("traces what a test reaches, what would change it, and what loading already did", async () => {
    const answer = await worker.visit({ tests: ["rate > prices"], trace: true });

    const told = (op: string, text: string): boolean[] => [answer.reached, answer.changed, answer.loaded].map((bits) => holds(bits, fault(op, text)));
    expect(ended(answer)).toEqual({ "rate > prices": "pass" });
    expect({
      "a constant read while loading": told("literal + 1", "const rates"),
      "what the test calls": told("* -> /", "amount * rates[0]"),
      "what only another test calls": told("remove call", "done();"),
      "what nothing calls": told('string -> ""', '"unused"'),
    }).toEqual({
      "a constant read while loading": [true, true, true],
      "what the test calls": [true, true, false],
      "what only another test calls": [false, false, false],
      "what nothing calls": [false, false, false],
    });
  });

  it("refuses to number the faults otherwise than another did", async () => {
    const dir = mkdtempSync(path.join(tmpdir(), "redundancy-"));
    writeFileSync(path.join(dir, "layout.json"), JSON.stringify({ hash: "another", faults: [] }));
    const other = new Worker(dir);
    try {
      await expect(other.visit({ file: IDLE })).rejects.toThrow(/vitest\.config\.mjs lays the faults out otherwise than/);
    } finally {
      await other.release();
    }
  });

  // LAST: it ends the worker the others share.
  it("ends when told to", async () => {
    expect(await worker.end()).toBe(0);
  });
});
