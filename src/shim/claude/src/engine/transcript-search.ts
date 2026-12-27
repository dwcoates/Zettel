/**
 * engine/transcript-search.ts — whether a vendor transcript states one record,
 * found by the record's uuid as BYTES, so only the lines that name it are ever
 * decoded and parsed.
 *
 * WHY. Every turn's start asks whether the vendor already recorded its prompt,
 * and the answer is nearly always no. Answering it by parsing the transcript
 * held a session's first prompt for the whole parse: 260 ms for a 29 MB file
 * against 9 ms for this search (made-up transcripts, the same loaded machine,
 * 2026-12-24).
 */
import { readSync } from "node:fs";

/** How much of the file one step takes in. It grows only for a longer line. */
const WINDOW_BYTES = 1 << 20;
const NEWLINE = 0x0a;

/**
 * Whether any line of the file open at FD, from the offset FROM (a line's
 * start) to its end, names UUID and is one STATES accepts. The unterminated
 * last line is a line like any other. Throws on any filesystem failure.
 *
 * A uuid is named in many lines that are not its record: a child's parent, a
 * conversation's text. So the bytes only pick the lines and STATES judges each.
 * They miss none: the vendor writes a line with JSON.stringify, which escapes
 * no hexadecimal digit and no hyphen.
 */
export function anyLineStates(fd: number, from: number, uuid: string, states: (line: string) => boolean): boolean {
  if (uuid === "") throw new Error("shim transcript search: an empty uuid names no record");
  const needle = Buffer.from(uuid);
  let window = Buffer.allocUnsafe(WINDOW_BYTES);
  // WINDOW holds the file from BASE on: HELD bytes of a line not yet whole.
  let base = from;
  let held = 0;
  for (;;) {
    if (held === window.length) {
      const grown = Buffer.allocUnsafe(window.length * 2);
      window.copy(grown);
      window = grown;
    }
    const got = readSync(fd, window, held, window.length - held, base + held);
    const filled = held + got;
    const ended = got === 0;
    // Whole lines only, and at the file's end whatever is left.
    const newline = window.subarray(held, filled).lastIndexOf(NEWLINE);
    const whole = ended ? filled : newline < 0 ? 0 : held + newline + 1;
    if (namedLineStates(window.subarray(0, whole), needle, states)) return true;
    if (ended) return false;
    window.copyWithin(0, whole, filled);
    base += whole;
    held = filled - whole;
  }
}

/** Whether a line of LINES that holds NEEDLE is one STATES accepts. */
function namedLineStates(lines: Buffer, needle: Buffer, states: (line: string) => boolean): boolean {
  let at = lines.indexOf(needle);
  while (at >= 0) {
    const start = lines.lastIndexOf(NEWLINE, at) + 1;
    const newline = lines.indexOf(NEWLINE, at);
    const end = newline < 0 ? lines.length : newline;
    if (states(lines.toString("utf8", start, end))) return true;
    at = lines.indexOf(needle, end);
  }
  return false;
}
