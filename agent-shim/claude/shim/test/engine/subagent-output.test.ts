/**
 * What subagents' calls wrote (src/engine/subagent-output.ts): read off the
 * vendor's transcript of each subagent, each line once, whichever message
 * prompts the read and however the file grew between two of them.
 */
import { appendFileSync, mkdirSync, mkdtempSync, readdirSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import os from "node:os";
import path from "node:path";
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import { conversationv1 } from "../../src/proto.js";
import { SubagentOutput, subagentTranscriptPath } from "../../src/engine/subagent-output.js";
import { MAIN_AGENT, VendorSpendLedger, type Agent } from "../../src/engine/vendor-spend.js";
import { logRecordsSince, logSinkMark } from "../log-records.js";

const TASK = "a1";
const SUBAGENT: Agent = { chain: "call-1", agent: conversationv1.VendorCallAgent.SUBAGENT, subagentType: "Explore" };
const CAUSE = conversationv1.VendorCallCause.USER_PROMPT;

let dir: string;
let transcript: string;
let file: string;
let ledger: VendorSpendLedger;
let output: SubagentOutput;

beforeEach(() => {
  dir = mkdtempSync(path.join(os.tmpdir(), "subagent-output-"));
  transcript = path.join(dir, "session.jsonl");
  file = subagentTranscriptPath(transcript, TASK);
  mkdirSync(path.dirname(file), { recursive: true });
  ledger = new VendorSpendLedger();
  output = new SubagentOutput(ledger);
});

afterEach(() => rmSync(dir, { recursive: true, force: true }));

/** Count call ID as its forwarded message states it: with the output its response opened with. */
function count(id: string): void {
  const usage = { input_tokens: 3, output_tokens: 1, cache_read_input_tokens: 100, cache_creation_input_tokens: 0 };
  ledger.countMessage({ message: { id, model: "m", usage } }, SUBAGENT, CAUSE, 1);
}

/** The transcript's line of call ID, whose response ended with STOP having written TOKENS. */
function line(id: string, tokens: unknown, stop: string | null = "tool_use"): string {
  return `${JSON.stringify({ type: "assistant", message: { id, stop_reason: stop, usage: { output_tokens: tokens } } })}\n`;
}

/** Hand the reader one of the task's messages. */
function task(subtype: string, taskType?: string): void {
  output.note({ type: "system", subtype, task_id: TASK, ...(taskType === undefined ? {} : { task_type: taskType }) }, () => transcript);
}

function result(): void {
  output.note({ type: "result" }, () => transcript);
}

/** The output the ledger holds over all its calls. */
function written(): number {
  return ledger.snapshot().reduce((sum, entry) => sum + Number(entry.tokens?.output), 0);
}

/** The vendor's messages recorded in the capture STREAM. */
function readCapture(stream: string): Record<string, unknown>[] {
  return readFileSync(stream, "utf8")
    .split("\n")
    .filter((text) => text !== "")
    .map((text) => JSON.parse(text) as { dir: string; msg: Record<string, unknown> })
    .filter((record) => record.dir === "sdk")
    .map((record) => record.msg);
}

/** Where the capture's FILES hold the file called NAME. */
function findTranscript(files: string, name: string): string {
  const found = readdirSync(files, { recursive: true, encoding: "utf8" }).find((each) => path.basename(each) === name);
  if (found === undefined) throw new Error(`the capture holds no ${name}`);
  return path.join(files, found);
}

describe("reading what a subagent's calls wrote", () => {
  it.each(["task_progress", "task_updated", "task_notification"])("takes each counted call's final output at a %s", async (subtype) => {
    // Arrange
    task("task_started", "local_agent");
    count("m1");
    count("m2");
    writeFileSync(file, line("m1", 500) + line("m1", 500) + line("m2", 70, "end_turn"));
    // Act
    task(subtype);
    await output.settled();
    // Assert
    expect(written()).toBe(570);
  });

  it("takes at the turn's result a line the vendor wrote after the task's end was read", async () => {
    // Arrange
    task("task_started", "local_agent");
    count("m1");
    writeFileSync(file, "");
    task("task_notification");
    await output.settled();
    appendFileSync(file, line("m1", 500));
    // Act
    result();
    await output.settled();
    // Assert
    expect(written()).toBe(500);
  });

  it("reads an agent no more once a result followed the last its task said", async () => {
    // Arrange
    task("task_started", "local_agent");
    count("m1");
    writeFileSync(file, "");
    result();
    await output.settled();
    appendFileSync(file, line("m1", 500));
    // Act
    result();
    await output.settled();
    // Assert
    expect(written()).toBe(1);
  });

  it("takes a line cut short at one read whole at the next", async () => {
    // Arrange
    task("task_started", "local_agent");
    count("m1");
    const whole = line("m1", 500);
    writeFileSync(file, whole.slice(0, 40));
    task("task_progress");
    await output.settled();
    expect(written()).toBe(1);
    appendFileSync(file, whole.slice(40));
    // Act
    task("task_progress");
    await output.settled();
    // Assert
    expect(written()).toBe(500);
  });

  it("takes the call after a line longer than one read holds", async () => {
    // Arrange
    task("task_started", "local_agent");
    count("m1");
    writeFileSync(file, `${JSON.stringify({ type: "user", text: "é".repeat(300_000) })}\n${line("m1", 500)}`);
    // Act
    task("task_progress");
    await output.settled();
    // Assert
    expect(written()).toBe(500);
  });

  it("takes a resumed subagent's new calls and passes over those of its earlier run", async () => {
    // Arrange
    writeFileSync(file, line("m-earlier", 9000));
    task("task_started", "local_agent");
    count("m1");
    task("task_notification");
    await output.settled();
    task("task_started", "local_agent");
    appendFileSync(file, line("m1", 500));
    // Act
    task("task_progress");
    await output.settled();
    // Assert
    expect(written()).toBe(500);
  });

  it.each([
    ["a response that never ended", line("m1", 1, null)],
    ["an output that is no token count", line("m1", "many")],
    ["a record that is no assistant message", `${JSON.stringify({ type: "user", note: { "output_tokens": 4 } })}\n`],
  ])("leaves the call as it was for %s", async (_name, text) => {
    // Arrange
    task("task_started", "local_agent");
    count("m1");
    writeFileSync(file, text);
    // Act
    task("task_progress");
    await output.settled();
    // Assert
    expect(written()).toBe(1);
  });

  it("gives a call its final output when the transcript was read before its message came", async () => {
    // Arrange
    task("task_started", "local_agent");
    writeFileSync(file, line("m1", 500));
    task("task_progress");
    await output.settled();
    // Act
    count("m1");
    // Assert
    expect(written()).toBe(500);
  });

  it("records the calls a transcript states no end of", async () => {
    // Arrange
    task("task_started", "local_agent");
    writeFileSync(file, line("m1", 1, null) + line("m1", 500) + line("m2", 1, null));
    const mark = logSinkMark();
    // Act
    task("task_progress");
    await output.settled();
    // Assert
    expect(logRecordsSince(mark).filter((record) => record.level === "info")).toMatchObject([{ context: { transcript: file, calls: 1 } }]);
  });

  it("takes in the next shim what a read running at the cut had not", async () => {
    // Arrange: the result asked for the read, and the cut comes before it ran.
    task("task_started", "local_agent");
    count("m1");
    writeFileSync(file, line("m1", 500));
    result();
    const cut = structuredClone(output.carry());
    const later = new VendorSpendLedger();
    later.countMessage({ message: { id: "m1", model: "m", usage: { input_tokens: 3, output_tokens: 1, cache_read_input_tokens: 100, cache_creation_input_tokens: 0 } } }, SUBAGENT, CAUSE, 1);
    const next = new SubagentOutput(later);
    // Act
    next.adopt(cut);
    await Promise.all([output.settled(), next.settled()]);
    // Assert
    expect(later.snapshot()[0]?.tokens?.output).toBe(500n);
  });

  it("follows no task but a subagent's", async () => {
    // Arrange
    task("task_started", "local_bash");
    count("m1");
    writeFileSync(file, line("m1", 500));
    // Act
    task("task_notification");
    result();
    await output.settled();
    // Assert
    expect(written()).toBe(1);
  });

  it("goes on in the next shim from where the last one stopped", async () => {
    // Arrange
    task("task_started", "local_agent");
    count("m1");
    count("m2");
    writeFileSync(file, line("m1", 500));
    task("task_progress");
    await output.settled();
    const next = new SubagentOutput(ledger);
    // Act
    next.adopt(structuredClone(output.carry()));
    appendFileSync(file, line("m2", 70));
    next.note({ type: "result" }, () => transcript);
    await next.settled();
    // Assert
    expect(written()).toBe(570);
    expect(next.carry().followed.get(TASK)?.offset).toBe(readFileSync(file).length);
  });

  it("counts a recorded session's subagent and main loop at exactly what the vendor totals", async () => {
    // Arrange: the capture's transcript of its one subagent, where the vendor files it.
    const capture = path.resolve(import.meta.dirname, "../../testdata/captures/subagent-sync-nested-activity");
    const meta = readCapture(path.join(capture, "stream.jsonl"));
    const taskId = meta.find((m) => m["subtype"] === "task_started" && m["task_type"] === "local_agent")?.["task_id"] as string;
    writeFileSync(subagentTranscriptPath(transcript, taskId), readFileSync(findTranscript(path.join(capture, "files"), `agent-${taskId}.jsonl`)));
    // Act
    for (const message of meta) {
      ledger.noteStreamEvent(message, MAIN_AGENT);
      output.note(message, () => transcript);
      if (message["type"] === "assistant") ledger.countMessage(message, message["parent_tool_use_id"] === null ? MAIN_AGENT : SUBAGENT, CAUSE, 1);
      // THE WHOLE TRANSCRIPT STANDS FROM THE START, so each read is ahead of
      // the messages, as it is after a handover.
      await output.settled();
    }
    // Assert
    const totals = Object.values(meta.find((m) => m["type"] === "result")?.["modelUsage"] as Record<string, { outputTokens: number }>);
    expect(written()).toBe(totals.reduce((sum, model) => sum + model.outputTokens, 0));
  });
});

describe("a subagent's transcript that cannot be read", () => {
  it("is waited for when the vendor has not written it yet", async () => {
    // Arrange
    task("task_started", "local_agent");
    count("m1");
    const mark = logSinkMark();
    task("task_progress");
    await output.settled();
    // Act
    writeFileSync(file, line("m1", 500));
    result();
    await output.settled();
    // Assert
    expect(written()).toBe(500);
    expect(logRecordsSince(mark).filter((record) => record.level === "error")).toEqual([]);
  });

  it("is recorded at ERROR for any other failure, and is read again later", async () => {
    // Arrange: a directory where the file belongs.
    task("task_started", "local_agent");
    count("m1");
    mkdirSync(file);
    const mark = logSinkMark();
    // Act
    task("task_progress");
    await output.settled();
    // Assert
    expect(logRecordsSince(mark).filter((record) => record.level === "error")).toMatchObject([{ context: { task_id: TASK, transcript: file, offset: 0 } }]);
    rmSync(file, { recursive: true });
    writeFileSync(file, line("m1", 500));
    result();
    await output.settled();
    expect(written()).toBe(500);
  });

  it("records a whole line that is not JSON at ERROR and takes the calls after it", async () => {
    // Arrange
    task("task_started", "local_agent");
    count("m1");
    writeFileSync(file, `{"output_tokens" broken\n${line("m1", 500)}`);
    const mark = logSinkMark();
    // Act
    task("task_progress");
    await output.settled();
    // Assert
    expect(written()).toBe(500);
    expect(logRecordsSince(mark).filter((record) => record.level === "error")).toMatchObject([{ context: { transcript: file } }]);
  });
});
