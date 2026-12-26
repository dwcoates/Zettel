/**
 * engine/transcript-lines.ts — reading a vendor transcript's LINES by their
 * bytes, without decoding or parsing the ones that cannot matter.
 *
 * WHY. A transcript reaches 200 MB, and a start used to decode, split and
 * JSON.parse all of it in four separate steps, over 2 s on the event loop
 * (measured 2026-12-23: reading 39 ms, decoding 290, splitting 167, parsing
 * 342, each time). Two readings replace them:
 *   - {@link readLinesFromEnd}, for a question the newest records answer;
 *   - {@link scanMarkedLines}, for a question any line may answer: one pass
 *     over the bytes that hands out only the lines a byte search marked.
 *
 * A MARK CAN NEVER MISS. JSON lets a writer put blanks around a colon and
 * spell any character of a name as `\u00xx`. A {@link LineMark} therefore
 * searches for part of a bare NAME and judges what follows it itself, and
 * EVERY line that spells a name's character as an escape is handed out too
 * ({@link spellsNameByEscape}), whatever the marks say. What is handed out is
 * a superset: the visitor parses the line and decides.
 *
 * WHY THERE IS NO INDEX KEPT BESIDE THE TRANSCRIPT, holding the offset scanned
 * so far and what was found. It would have to know that the bytes before its
 * offset are the bytes it scanned. The file's inode, size and change time say
 * so only while the file is untouched, and a resumed transcript has nearly
 * always grown since. Of a file that changed they cannot tell an append from a
 * rewrite that also appended, and the ways to tell (hashing the old bytes, or
 * comparing them with a copy) read every byte the index was to spare, at about
 * the cost of the scan itself.
 */
import { closeSync, fstatSync, openSync, readSync } from "node:fs";
import type { ShimLogger } from "../log.js";

/** How much of the file one step of either reading takes in. */
const WINDOW_BYTES = 1 << 20;
/** The first step from the end: the newest records are nearly always inside it. */
const TAIL_BYTES = 1 << 18;

const NEWLINE = 0x0a;
const QUOTE = 0x22;
const COLON = 0x3a;
/** The blanks JSON allows inside a line. */
const BLANKS: ReadonlySet<number | undefined> = new Set([0x20, 0x09, 0x0d]);

/** What a byte search looks for. */
export interface LineMark {
  /**
   * The bytes searched for. Keep them to SIX or fewer, opening with a byte
   * rare in text: Node then steps from one occurrence of that byte to the
   * next, several times faster than its search for a longer pattern.
   */
  readonly needle: Buffer;
  /** Whether the needle found at AT marks its line. Must hold for every line that matters. */
  readonly marks: (bytes: Buffer, at: number) => boolean;
}

/** One line handed out, its newline left off. */
export interface MarkedLine {
  /** The line's first byte, as an offset into the file. */
  readonly start: number;
  /** The offset just past its last byte. */
  readonly end: number;
  readonly text: string;
}

/** How much of the file a scan covered. */
export interface ScannedExtent {
  readonly bytes: number;
  /** The offset just past the last newline: a later line starts here. */
  readonly completeBytes: number;
}

/**
 * Warn on LOG, the reader's own, that LINES of FILE did not parse and were
 * left out while READING; nothing when every line parsed. A reading that looks
 * only at marked lines counts only those.
 */
export function warnUnparsableLines(log: ShimLogger, file: string, lines: number, reading: string): void {
  if (lines === 0) return;
  // warn: a defect because the transcript holds malformed rows, and what they state is missing from the reading.
  log.warn({ file, skipped_lines: lines }, "skipped unparsable transcript lines while {reading}", { reading });
}

/**
 * The first byte of the value of the member whose name ends at NAME_END, or
 * undefined when the name does not end there or no value follows. A name
 * quoted INSIDE a string is followed by a backslash, never by a bare quote.
 */
export function memberValueByte(bytes: Buffer, nameEnd: number): number | undefined {
  if (bytes[nameEnd] !== QUOTE) return undefined;
  let at = nameEnd + 1;
  while (BLANKS.has(bytes[at])) at++;
  if (bytes[at] !== COLON) return undefined;
  at++;
  while (BLANKS.has(bytes[at])) at++;
  return bytes[at];
}

/**
 * The mark of a line that spells a letter, `-` or `_` as a `\u00xx` escape, so
 * that a name or a type in it may be invisible to every other mark. No writer
 * seen does it; text that QUOTES such an escape is marked too, and costs a parse.
 */
const ESCAPED_NAME: LineMark = {
  needle: Buffer.from("\\u00"),
  marks: spellsNameByEscape,
};

/** By the escape's two digits alone: coloured output holds an `\u001b` every few bytes, so nothing is decoded. */
function spellsNameByEscape(bytes: Buffer, at: number): boolean {
  const code = hexDigit(bytes[at + 4]) * 16 + hexDigit(bytes[at + 5]);
  const lower = code | 0x20;
  return (lower >= 0x61 && lower <= 0x7a) || code === 0x5f || code === 0x2d;
}

/** The value of one hexadecimal digit, or NaN for any other byte. */
function hexDigit(byte: number | undefined): number {
  if (byte === undefined) return Number.NaN;
  if (byte >= 0x30 && byte <= 0x39) return byte - 0x30;
  const lower = byte | 0x20;
  return lower >= 0x61 && lower <= 0x66 ? lower - 0x57 : Number.NaN;
}

/**
 * Read FILE once from its start and hand VISIT every line a mark (or
 * {@link ESCAPED_NAME}) marked, in file order, the unterminated last line
 * included. Holds one window of the file at a time, and a window grows only
 * for a line longer than it. Throws on any filesystem failure.
 */
export function scanMarkedLines(file: string, marks: readonly LineMark[], visit: (line: MarkedLine) => void): ScannedExtent {
  const all = [...marks, ESCAPED_NAME];
  const fd = openSync(file, "r");
  try {
    let window = Buffer.allocUnsafe(WINDOW_BYTES);
    // WINDOW holds the file from BASE on: HELD bytes of a line not yet whole.
    let base = 0;
    let held = 0;
    for (;;) {
      if (held === window.length) {
        const grown = Buffer.allocUnsafe(window.length * 2);
        window.copy(grown);
        window = grown;
      }
      const got = readSync(fd, window, held, window.length - held, base + held);
      if (got === 0) break;
      const filled = held + got;
      const newline = window.subarray(held, filled).lastIndexOf(NEWLINE);
      if (newline < 0) {
        held = filled;
        continue;
      }
      const whole = held + newline + 1;
      visitMarked(window.subarray(0, whole), base, all, visit);
      window.copyWithin(0, whole, filled);
      base += whole;
      held = filled - whole;
    }
    if (held > 0) visitMarked(window.subarray(0, held), base, all, visit);
    return { bytes: base + held, completeBytes: base };
  } finally {
    closeSync(fd);
  }
}

/** Hand out the marked lines of BYTES, which holds whole lines from BASE on. */
function visitMarked(bytes: Buffer, base: number, marks: readonly LineMark[], visit: (line: MarkedLine) => void): void {
  const found = new Map<number, number>();
  for (const { needle, marks: matters } of marks) {
    let at = bytes.indexOf(needle);
    while (at >= 0) {
      if (!matters(bytes, at)) {
        at = bytes.indexOf(needle, at + 1);
        continue;
      }
      const start = bytes.lastIndexOf(NEWLINE, at) + 1;
      const newline = bytes.indexOf(NEWLINE, at);
      const end = newline < 0 ? bytes.length : newline;
      found.set(start, end);
      at = bytes.indexOf(needle, end);
    }
  }
  for (const [start, end] of [...found].sort(([a], [b]) => a - b)) {
    visit({ start: base + start, end: base + end, text: bytes.toString("utf8", start, end) });
  }
}

/**
 * Hand VISIT every line of FILE, NEWEST FIRST, until it answers true: the
 * unterminated last line, then each line before it. Reads only as far back as
 * VISIT asks. Throws on any filesystem failure.
 */
export function readLinesFromEnd(file: string, visit: (text: string) => boolean): void {
  const fd = openSync(file, "r");
  try {
    let at = fstatSync(fd).size;
    let step = TAIL_BYTES;
    // The start of the line that reaches back past AT.
    let held: Buffer = Buffer.alloc(0);
    while (at > 0) {
      const take = Math.min(step, at);
      const window = Buffer.allocUnsafe(take + held.length);
      readExactly(fd, window, take, at - take);
      held.copy(window, take);
      at -= take;
      step *= 2;
      let end = window.length;
      while (end > 0) {
        const newline = window.lastIndexOf(NEWLINE, end - 1);
        if (newline < 0) break;
        if (visit(window.toString("utf8", newline + 1, end))) return;
        end = newline;
      }
      held = window.subarray(0, end);
    }
    if (held.length > 0) visit(held.toString("utf8"));
  } finally {
    closeSync(fd);
  }
}

/** Fill INTO's first LENGTH bytes from POSITION; a file that ends sooner is an error. */
export function readExactly(fd: number, into: Buffer, length: number, position: number): void {
  let done = 0;
  while (done < length) {
    const got = readSync(fd, into, done, length - done, position + done);
    if (got === 0) {
      throw new Error(`transcript read: the file ended at ${String(position + done)}, expected ${String(position + length)} bytes`);
    }
    done += got;
  }
}

/** The first offset below LENGTH at which the files open at A and B differ, or -1. Holds one window of each. */
export function firstDifference(a: number, b: number, length: number): number {
  const ours = Buffer.allocUnsafe(Math.min(WINDOW_BYTES, length));
  const theirs = Buffer.allocUnsafe(ours.length);
  for (let at = 0; at < length; at += WINDOW_BYTES) {
    const step = Math.min(WINDOW_BYTES, length - at);
    readExactly(a, ours, step, at);
    readExactly(b, theirs, step, at);
    if (ours.subarray(0, step).equals(theirs.subarray(0, step))) continue;
    for (let i = 0; i < step; i++) if (ours[i] !== theirs[i]) return at + i;
  }
  return -1;
}
