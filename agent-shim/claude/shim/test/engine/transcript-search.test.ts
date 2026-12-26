import { closeSync, mkdtempSync, openSync, writeFileSync } from "node:fs";
import os from "node:os";
import path from "node:path";
import { describe, expect, it } from "vitest";
import { anyLineStates } from "../../src/engine/transcript-search.js";

const UUID = "7c1e4b2a-9d3f-5a60-8b7e-0123456789ab";
/** More than one window of the search (1 MiB). */
const OVER_A_WINDOW = (1 << 20) + 17;

/** Whether LINE is a record of its own under UUID. */
const states = (line: string): boolean => (JSON.parse(line) as { uuid?: unknown }).uuid === UUID;
const record = (extra: Record<string, unknown> = {}): string => JSON.stringify({ uuid: UUID, ...extra });
const other = (extra: Record<string, unknown> = {}): string => JSON.stringify({ uuid: "other", ...extra });

/** Search a file holding TEXT from the byte FROM, handing each judged line to JUDGE. */
function search(text: string, from = 0, judge: (line: string) => boolean = states): boolean {
  const file = path.join(mkdtempSync(path.join(os.tmpdir(), "shim-search-")), "t.jsonl");
  writeFileSync(file, text);
  const fd = openSync(file, "r");
  try {
    return anyLineStates(fd, from, UUID, judge);
  } finally {
    closeSync(fd);
  }
}

describe("anyLineStates", () => {
  it.each([
    { name: "an empty file", text: "", want: false },
    { name: "a file that never names it", text: `${other()}\n${other()}\n`, want: false },
    { name: "its record", text: `${other()}\n${record()}\n${other()}\n`, want: true },
    { name: "its record on the first line", text: `${record()}\n${other()}\n`, want: true },
    { name: "its record on an unterminated last line", text: `${other()}\n${record()}`, want: true },
    { name: "a line that names it only as its parent", text: `${other({ parentUuid: UUID })}\n`, want: false },
    { name: "a line that names it only in text", text: `${other({ text: `see ${UUID}` })}\n`, want: false },
    { name: "a line that names it twice and is not it", text: `${other({ parentUuid: UUID, text: UUID })}\n`, want: false },
    { name: "its record after lines that only name it", text: `${other({ parentUuid: UUID })}\n${other({ text: UUID })}\n${record()}\n`, want: true },
    { name: "its record past the first window", text: `${other({ pad: "x".repeat(OVER_A_WINDOW) })}\n${record()}\n`, want: true },
    { name: "its record longer than a window", text: `${record({ pad: "x".repeat(2 * OVER_A_WINDOW) })}\n`, want: true },
    { name: "its record longer than a window, unterminated", text: `${other()}\n${record({ pad: "x".repeat(OVER_A_WINDOW) })}`, want: true },
  ])("answers $want for $name", ({ text, want }) => {
    // Act.
    const found = search(text);

    // Assert.
    expect(found).toBe(want);
  });

  it.each([-40, -1, 0, 1, 20, 36])("finds a record whose uuid meets a window's end %i bytes in", (shift) => {
    // Arrange: a first line that ends so that the window ends inside the next line.
    const start = (1 << 20) - '{"uuid":"'.length - 36 + shift;
    const first = other({ pad: "" });
    const text = `${other({ pad: "x".repeat(start - first.length - 1) })}\n${record()}\n`;

    // Act.
    const found = search(text);

    // Assert.
    expect(found).toBe(true);
  });

  it("does not look before the offset it is given", () => {
    // Arrange.
    const before = `${record()}\n`;

    // Act.
    const found = search(`${before}${other()}\n`, before.length);

    // Assert.
    expect(found).toBe(false);
  });

  it("judges only the lines that name the uuid, each once and whole", () => {
    // Arrange.
    const naming = other({ parentUuid: UUID, text: UUID });
    const judged: string[] = [];

    // Act.
    search(`${other()}\n${naming}\n${other()}\n`, 0, (line) => {
      judged.push(line);
      return false;
    });

    // Assert.
    expect(judged).toEqual([naming]);
  });

  it("refuses an empty uuid, which every line would name", () => {
    // Act and assert.
    expect(() => anyLineStates(0, 0, "", () => true)).toThrow(/empty uuid/);
  });

  it("throws what the file system refuses", () => {
    // Arrange: a directory opens and cannot be read.
    const fd = openSync(mkdtempSync(path.join(os.tmpdir(), "shim-search-")), "r");

    // Act and assert.
    try {
      expect(() => anyLineStates(fd, 0, UUID, states)).toThrow(/EISDIR/);
    } finally {
      closeSync(fd);
    }
  });
});
