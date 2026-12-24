/**
 * Reading a transcript's lines by their bytes.
 *
 * WHAT THIS GUARDS: that a line which matters is never missed, however JSON
 * lets it be written and wherever it falls across the reads, and that a line
 * which does not matter is never handed out. A missed line is a poisoned
 * transcript resumed as it is.
 */
import { closeSync, mkdirSync, openSync, writeFileSync } from "node:fs";
import path from "node:path";
import { describe, expect, it } from "vitest";
import {
  memberValueByte,
  readCompleteLines,
  readLinesFromEnd,
  readLinesFromStart,
  scanMarkedLines,
  warnUnparsableLines,
  type LineMark,
  type MarkedLine,
} from "../../src/engine/transcript-lines.js";
import { bindLog } from "../../src/log.js";
import { logRecordsSince, logSinkMark } from "../log-records.js";
import { testTempDir } from "../temp-dir.js";

function file(text: string): string {
  const made = path.join(testTempDir("shim-lines-"), "s.jsonl");
  writeFileSync(made, text);
  return made;
}

/** Marks a line stating a `wanted` member true. */
const WANTED: LineMark = {
  needle: Buffer.from("wanted"),
  marks: (bytes, at) => memberValueByte(bytes, at + "wanted".length) === "t".charCodeAt(0),
};

function scanned(text: string): { lines: MarkedLine[]; extent: { bytes: number; completeBytes: number } } {
  const lines: MarkedLine[] = [];
  const extent = scanMarkedLines(file(text), [WANTED], (line) => void lines.push(line));
  return { lines, extent };
}

const texts = (text: string): string[] => scanned(text).lines.map((line) => line.text);

/** Longer than one read of either reading. */
const LONG = "x".repeat(3 * (1 << 20));

describe("scanMarkedLines", () => {
  it.each([
    ["as JSON.stringify writes it", '{"wanted":true}'],
    ["with blanks around the colon", '{"wanted" \t: \r true}'],
    ["with a letter of its name escaped", '{"w\\u0061nted":true}'],
    ["with an upper-case hex escape", '{"\\u006Fther":1,"w\\u0061nted":true}'],
    ["with an underscore escaped", '{"a\\u005Fb":true}'],
    ["with a hyphen escaped", '{"type":"ai\\u002dtitle"}'],
    ["after the name was quoted in a string", '{"text":"\\"wanted\\":true","wanted":true}'],
    ["longer than a read", `{"pad":"${LONG}","wanted":true}`],
  ])("hands out a line that matters, %s", (_name, line) => {
    expect(texts(`{"a":1}\n${line}\n{"b":2}\n`)).toEqual([line]);
  });

  it.each([
    ["the member false", '{"wanted":false}'],
    ["the name only inside a string", '{"text":"{\\"wanted\\":true}"}'],
    ["the name as a value", '{"text":"wanted"}'],
    ["a longer name", '{"wantedly":true}'],
    ["an escaped control character", '{"text":"\\u001b[0m"}'],
    ["an escaped digit or bracket", '{"text":"\\u0031\\u003c"}'],
  ])("does not hand out a line with %s", (_name, line) => {
    expect(texts(`${line}\n`)).toEqual([]);
  });

  it("states each line's place in the file, across reads and multi-byte text", () => {
    // Arrange.
    const text = `{"é":1}\n{"wanted":true}\n{"pad":"${LONG}"}\n{"wanted":true,"n":"ü"}\n`;
    const bytes = Buffer.from(text);

    // Act.
    const { lines } = scanned(text);

    // Assert.
    expect(lines.map((line) => [line.text, bytes.toString("utf8", line.start, line.end)])).toEqual([
      ['{"wanted":true}', '{"wanted":true}'],
      ['{"wanted":true,"n":"ü"}', '{"wanted":true,"n":"ü"}'],
    ]);
  });

  it("hands out a line once however often it is marked, in file order", () => {
    const twice = '{"\\u0061":1,"wanted":true,"in":{"wanted":true}}';
    expect(texts(`{"wanted":true}\n${twice}\n`)).toEqual(['{"wanted":true}', twice]);
  });

  it("hands out the unterminated last line, and counts it out of the complete bytes", () => {
    const { lines, extent } = scanned('{"a":1}\n{"wanted":true}');

    expect([lines.map((line) => line.text), extent]).toEqual([['{"wanted":true}'], { bytes: 23, completeBytes: 8 }]);
  });

  it("covers an empty file", () => {
    expect(scanned("")).toEqual({ lines: [], extent: { bytes: 0, completeBytes: 0 } });
  });

  it("throws when the file cannot be read", () => {
    const directory = path.join(testTempDir("shim-lines-"), "d.jsonl");
    mkdirSync(directory);
    expect(() => scanMarkedLines(directory, [], () => undefined)).toThrow(/EISDIR/);
  });
});

/** Files whose lines fall every way across a reading's steps. */
const SHAPES: [string, string][] = [
  ["a terminated file", "a\nb\nc\n"],
  ["an unterminated last line", "a\nb\nc"],
  ["one line", "a"],
  ["blank lines", "\n\na\n\n"],
  ["lines longer than a read", `a\n${LONG}é\nb\n${LONG}\n`],
  ["a line longer than the longest step", `a\n${LONG.repeat(6)}\nb\n`],
];

describe("readLinesFromStart", () => {
  function fromStart(text: string): string[] {
    const lines: string[] = [];
    readLinesFromStart(file(text), (line) => void lines.push(line));
    return lines;
  }

  it.each(SHAPES)("hands out every line oldest first: %s", (_name, text) => {
    // The empty text after the last newline is a line only to `split`.
    const whole = text.split("\n");
    if (whole.at(-1) === "") whole.pop();
    expect(fromStart(text)).toEqual(whole);
  });

  it("hands out nothing of an empty file", () => {
    expect(fromStart("")).toEqual([]);
  });

  it("throws when there is no file", () => {
    expect(() => readLinesFromStart(path.join(testTempDir("shim-lines-"), "none"), () => undefined)).toThrow(/ENOENT/);
  });
});

describe("readCompleteLines", () => {
  it("reads on from an offset, and answers where the next line starts and the text after the last newline", () => {
    // Arrange.
    const lines: string[] = [];
    const fd = openSync(file("é\nb\nc\ntorn"), "r");

    // Act.
    const read = readCompleteLines(fd, Buffer.byteLength("é\n"), (line) => void lines.push(line));
    closeSync(fd);

    // Assert.
    expect({ lines, read }).toEqual({ lines: ["b", "c"], read: { end: 7, tail: "torn", readTo: 11 } });
  });

  it.each([
    ["stops at the limit, once a line has been handed out", "aa\nbb\ncc\n", 4, ["aa"], { end: 3, tail: "b", readTo: 4 }],
    ["reads a line longer than the limit to its end", "aaaaaaaa\nbbbbbb\n", 4, ["aaaaaaaa"], { end: 9, tail: "bbb", readTo: 12 }],
    ["reads a whole file shorter than the limit", "aa\n", 100, ["aa"], { end: 3, tail: "", readTo: 3 }],
  ] as const)("with a limit, %s", (_name, text, limit, expected, stopped) => {
    // Arrange.
    const lines: string[] = [];
    const fd = openSync(file(text), "r");

    // Act.
    const read = readCompleteLines(fd, 0, (line) => void lines.push(line), limit);
    closeSync(fd);

    // Assert.
    expect({ lines, read }).toEqual({ lines: expected, read: stopped });
  });
});

describe("readLinesFromEnd", () => {
  function fromEnd(text: string, until: (line: string) => boolean = () => false): string[] {
    const lines: string[] = [];
    readLinesFromEnd(file(text), (line) => {
      lines.push(line);
      return until(line);
    });
    return lines;
  }

  it.each(SHAPES)("hands out every line newest first: %s", (_name, text) => {
    // The empty text before the first newline is a line only to `split`.
    const whole = text.split("\n").reverse();
    if (whole.at(-1) === "") whole.pop();
    expect(fromEnd(text)).toEqual(whole);
  });

  it("stops when told to", () => {
    expect(fromEnd("a\nb\nc\n", (line) => line === "b")).toEqual(["", "c", "b"]);
  });

  it("hands out nothing of an empty file", () => {
    expect(fromEnd("")).toEqual([]);
  });

  it("throws when there is no file", () => {
    expect(() => readLinesFromEnd(path.join(testTempDir("shim-lines-"), "none"), () => true)).toThrow(/ENOENT/);
  });
});

describe("warnUnparsableLines", () => {
  const LOGGER = bindLog("shim.test.reader", { component: "shim-test-reader", operation: "shim.test.reader" });

  it("warns once, under the reader's own operation, of the lines it left out", () => {
    const mark = logSinkMark();

    warnUnparsableLines(LOGGER, "/t/s.jsonl", 3, "reading the facts");

    expect(logRecordsSince(mark).map((record) => [record.level, record.operation, record.message, record.context["file"], record.context["skipped_lines"]])).toEqual([
      ["warn", "shim.test.reader", "skipped unparsable transcript lines while reading the facts", "/t/s.jsonl", 3],
    ]);
  });

  it("says nothing when every line parsed", () => {
    const mark = logSinkMark();

    warnUnparsableLines(LOGGER, "/t/s.jsonl", 0, "reading the facts");

    expect(logRecordsSince(mark)).toEqual([]);
  });
});
