import { chmodSync, mkdirSync, readFileSync, statSync, writeFileSync } from "node:fs";
import path from "node:path";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { DENIED_WITHOUT_REASON } from "../../src/engine/deny-result.js";
import { lastAiTitle } from "../../src/convert/session-title.js";
import { fillEmptyErrorResults, repairEmptyErrorResults, scanTranscript } from "../../src/engine/transcript-repair.js";
import { rewriteTranscript } from "../../src/engine/transcript-rewrite.js";
import { logRecordsSince, logSinkMark } from "../log-records.js";
import { testTempDir } from "../temp-dir.js";

// The real rewrite, watched: a clean transcript must never reach it, since it decodes the whole file.
vi.mock("../../src/engine/transcript-rewrite.js", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../src/engine/transcript-rewrite.js")>();
  return { ...actual, rewriteTranscript: vi.fn(actual.rewriteTranscript) };
});

beforeEach(() => void vi.mocked(rewriteTranscript).mockClear());

/** A `user` record answering one call, as the vendor files it. */
function resultLine(content: unknown, isError = true, toolUseId = "toolu_1"): string {
  return JSON.stringify({
    type: "user",
    uuid: `u-${toolUseId}`,
    message: { role: "user", content: [{ type: "tool_result", tool_use_id: toolUseId, is_error: isError, content }] },
    toolDenialKind: "permission-rule",
  });
}

/** The api-request-blob copy of a poisoned block: no uuid, spaced oddly on purpose. */
const BLOB =
  '{"type":"api-request-blob", "hash":"h","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_1","is_error":true,"content":""}]}}';

function transcript(lines: string[]): string {
  const made = path.join(testTempDir("shim-repair-"), "s.jsonl");
  writeFileSync(made, `${lines.join("\n")}\n`);
  return made;
}

function repairRecords(mark: number): ReturnType<typeof logRecordsSince> {
  return logRecordsSince(mark).filter((record) => record.operation === "shim.engine.repair_transcript");
}

describe("fillEmptyErrorResults", () => {
  it.each([
    ["an empty string", ""],
    ["a blank string", "  "],
    ["an empty block list", []],
    ["a blank text block", [{ type: "text", text: "" }]],
    ["no content at all", undefined],
  ])("fills an errored result holding %s", (_name, content) => {
    const filled = fillEmptyErrorResults(resultLine(content));

    expect([filled.text, filled.changes]).toEqual([resultLine(DENIED_WITHOUT_REASON), [{ line: 1, toolUseId: "toolu_1" }]]);
  });

  it.each([
    ["an errored result with words", resultLine("boom")],
    ["an errored result with an image", resultLine([{ type: "image" }])],
    ["a successful result with no output", resultLine("", false)],
    ["a half-written line", '{"type":"user","mess'],
    ["an api-request-blob copy", BLOB],
  ])("leaves %s byte-identical", (_name, line) => {
    expect(fillEmptyErrorResults(line)).toEqual({ text: line, changes: [] });
  });
});

describe("repairEmptyErrorResults", () => {
  it("rewrites only the poisoned record of a poisoned transcript", () => {
    // Arrange: lines no re-serialization would reproduce, around the poison.
    const before = '{"type":"assistant", "uuid":"a-1"}';
    const file = transcript([before, resultLine(""), BLOB]);

    // Act.
    repairEmptyErrorResults(file, `${file}.backup`);

    // Assert.
    expect(readFileSync(file, "utf8")).toBe(`${[before, resultLine(DENIED_WITHOUT_REASON), BLOB].join("\n")}\n`);
  });

  it("logs what it repaired", () => {
    const file = transcript([resultLine("")]);
    const mark = logSinkMark();

    repairEmptyErrorResults(file, `${file}.backup`);

    expect(repairRecords(mark).map((record) => [record.level, record.context["lines"], record.context["tool_use_ids"]])).toEqual([
      ["info", [1], ["toolu_1"]],
    ]);
  });

  it("carries the conversation's backup with the repair", () => {
    // Arrange.
    const file = transcript([resultLine("")]);
    writeFileSync(`${file}.backup`, readFileSync(file));

    // Act.
    repairEmptyErrorResults(file, `${file}.backup`);

    // Assert.
    expect(readFileSync(`${file}.backup`, "utf8")).toBe(readFileSync(file, "utf8"));
  });

  it("repairs a subagent's transcript beside the conversation's", () => {
    // Arrange.
    const file = transcript([resultLine("done", false)]);
    const sub = path.join(file.slice(0, -".jsonl".length), "subagents", "agent-a.jsonl");
    mkdirSync(path.dirname(sub), { recursive: true });
    writeFileSync(sub, resultLine(""));

    // Act.
    repairEmptyErrorResults(file, `${file}.backup`);

    // Assert.
    expect(readFileSync(sub, "utf8")).toBe(resultLine(DENIED_WITHOUT_REASON));
  });

  it("does not write or log for a clean transcript", () => {
    // Arrange.
    const file = transcript([resultLine("boom"), BLOB]);
    const text = readFileSync(file, "utf8");
    const inode = statSync(file).ino;
    const mark = logSinkMark();

    // Act.
    repairEmptyErrorResults(file, `${file}.backup`);

    // Assert.
    expect([readFileSync(file, "utf8"), statSync(file).ino, repairRecords(mark)]).toEqual([text, inode, []]);
  });

  it("leaves an absent transcript to the resume that refuses it", () => {
    expect(() => repairEmptyErrorResults(path.join(testTempDir("shim-repair-"), "none.jsonl"), "none.backup")).not.toThrow();
  });

  it("fails hard and logs when the repair cannot be written, leaving the transcript as it was", () => {
    // Arrange: a directory no staged file can be created in.
    const file = transcript([resultLine("")]);
    const text = readFileSync(file, "utf8");
    chmodSync(path.dirname(file), 0o500);
    const mark = logSinkMark();

    try {
      // Act, assert.
      expect(() => repairEmptyErrorResults(file, `${file}.backup`)).toThrow(/EACCES/);
      expect([readFileSync(file, "utf8"), repairRecords(mark).map((record) => [record.level, record.context["transcript"]])]).toEqual([
        text,
        [["error", file]],
      ]);
    } finally {
      chmodSync(path.dirname(file), 0o700);
    }
  });
});

/**
 * One fixture per kind of line the scan judges. Each is scanned alone and with
 * every other, and answers as decoding, splitting and parsing the whole text
 * does: that was the reading before 2026-12-23.
 */
const FIXTURES: Record<string, string> = {
  prompt: JSON.stringify({ type: "user", uuid: "u", message: { role: "user", content: "say is_error true and aiTitle" } }),
  "answer quoting a poisoned block": JSON.stringify({ type: "assistant", message: { content: [{ type: "text", text: resultLine("") }] } }),
  "tool result": resultLine("done", false),
  "errored result": resultLine("boom"),
  "errored result with an image": resultLine([{ type: "image" }]),
  "poisoned result": resultLine(""),
  "poisoned result with no content": resultLine(undefined),
  "poisoned result with blanks around its colons": resultLine("").replaceAll('":', '" :\t'),
  "poisoned result with escaped names": resultLine("").replace("is_error", "is\\u005ferror").replace("content", "c\\u006fntent"),
  "poisoned second result": JSON.stringify({
    type: "user",
    message: { content: [{ type: "tool_result", is_error: true, content: "x" }, { type: "tool_result", is_error: true, content: " " }] },
  }),
  "repaired result": resultLine(DENIED_WITHOUT_REASON),
  "request blob": BLOB,
  "compaction boundary": JSON.stringify({ type: "system", subtype: "compact_boundary", compactMetadata: { postTokens: 1 } }),
  title: JSON.stringify({ type: "ai-title", aiTitle: "first" }),
  "title with blanks": '{ "type" : "ai-title", "aiTitle" : "spaced" }',
  "title with escaped names": '{"type":"ai\\u002dtitle","\\u0061iT\\u0069tle":"escaped"}',
  "blank title": JSON.stringify({ type: "ai-title", aiTitle: "  " }),
  "title of another type": JSON.stringify({ type: "custom-title", aiTitle: "not this", customTitle: "nor this" }),
  "half-written line": '{"type":"user","message":{"content":[{"type":"tool_result","is_error":true,"content":""',
  "half-written title": '{"type":"ai-title","aiTitle":"torn',
  "title after a byte-order mark": `\uFEFF${JSON.stringify({ type: "ai-title", aiTitle: "marked" })}`,
  blank: "",
};

describe("scanTranscript, against reading the whole text", () => {
  const names = Object.keys(FIXTURES);
  const cases = names.flatMap((first) => names.map((second) => [first, second] as const));

  it.each(cases)("%s, then %s", (first, second) => {
    for (const ending of ["\n", ""]) {
      // Arrange.
      const text = `${FIXTURES[first] ?? ""}\n${FIXTURES[second] ?? ""}${ending}`;
      const made = path.join(testTempDir("shim-repair-"), "s.jsonl");
      writeFileSync(made, text);

      // Act.
      const scan = scanTranscript(made);

      // Assert.
      const complete = text.slice(0, text.lastIndexOf("\n") + 1);
      expect([scan.poisoned, scan.title, scan.bytes, scan.completeBytes]).toEqual([
        fillEmptyErrorResults(text).changes.length > 0,
        lastAiTitle(complete),
        Buffer.byteLength(text),
        Buffer.byteLength(complete),
      ]);
    }
  });
});

describe("repairEmptyErrorResults, what it answers", () => {
  it("states the bytes scanned and where the title's tail goes on from", () => {
    // Arrange.
    const file = transcript([FIXTURES["title"] ?? "", resultLine("boom")]);
    const sub = path.join(file.slice(0, -".jsonl".length), "subagents", "agent-a.jsonl");
    mkdirSync(path.dirname(sub), { recursive: true });
    writeFileSync(sub, "{}\n");

    // Act.
    const repaired = repairEmptyErrorResults(file, `${file}.backup`);

    // Assert.
    const bytes = statSync(file).size;
    expect(repaired).toEqual({ bytes, subagents: 1, subagentBytes: 3, title: { cursor: bytes, title: "first" } });
  });

  it("states the transcript as it stands after a repair", () => {
    const file = transcript([resultLine("")]);

    const repaired = repairEmptyErrorResults(file, `${file}.backup`);

    expect([repaired?.bytes, repaired?.title.cursor]).toEqual([statSync(file).size, statSync(file).size]);
  });

  it("answers absence for an absent transcript", () => {
    expect(repairEmptyErrorResults(path.join(testTempDir("shim-repair-"), "none.jsonl"), "none.backup")).toBeUndefined();
  });

  it("gives a backup an earlier repair left behind that repair, though the transcript needs none", () => {
    // Arrange.
    const file = transcript([resultLine(DENIED_WITHOUT_REASON), resultLine("later", false)]);
    writeFileSync(`${file}.backup`, `${resultLine("")}\n`);

    // Act.
    repairEmptyErrorResults(file, `${file}.backup`);

    // Assert.
    expect(readFileSync(`${file}.backup`, "utf8")).toBe(`${resultLine(DENIED_WITHOUT_REASON)}\n`);
  });

  it.each([
    ["no backup's repair to make", [resultLine("boom")], "in step"],
    ["a repaired line its backup holds too", [resultLine(DENIED_WITHOUT_REASON)], "in step"],
    ["a damaged backup and no repaired line", [resultLine("boom")], "damaged"],
  ])("never decodes a clean transcript whole, with %s", (_name, lines, state) => {
    // Arrange.
    const file = transcript(lines);
    writeFileSync(`${file}.backup`, state === "in step" ? readFileSync(file) : "damaged\n");

    // Act.
    repairEmptyErrorResults(file, `${file}.backup`);

    // Assert.
    expect(vi.mocked(rewriteTranscript)).not.toHaveBeenCalled();
  });

  it("carries a left-behind backup whose invalid bytes the repair had replaced", () => {
    // Arrange: the repair re-encodes the text, so each invalid byte became three.
    const damaged = Buffer.concat([Buffer.alloc(400, 0xff), Buffer.from("\n")]);
    const file = transcript([]);
    writeFileSync(file, `${damaged.toString("utf8")}${resultLine(DENIED_WITHOUT_REASON)}\n`);
    writeFileSync(`${file}.backup`, Buffer.concat([damaged, Buffer.from(`${resultLine("")}\n`)]));

    // Act.
    repairEmptyErrorResults(file, `${file}.backup`);

    // Assert.
    expect(readFileSync(`${file}.backup`).equals(readFileSync(file))).toBe(true);
  });

  it("warns of the marked lines that do not parse", () => {
    const file = transcript([FIXTURES["half-written line"] ?? ""]);
    const mark = logSinkMark();

    repairEmptyErrorResults(file, `${file}.backup`);

    expect(repairRecords(mark).map((record) => [record.level, record.context["unparsable_lines"]])).toEqual([["warn", 1]]);
  });
});
