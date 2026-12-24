/**
 * engine/transcript-repair.ts — give an errored tool result with no content the
 * words the API requires, before the vendor reads the transcript.
 *
 * THE API REFUSES AN ERRORED `tool_result` WITH EMPTY CONTENT, and the block is
 * in the history, so every later turn of that conversation fails with it. A
 * denial with no typed reason wrote exactly such a block (2026-12-22), and a
 * conversation holding one stays broken until the block is filled in here.
 *
 * A CLEAN TRANSCRIPT IS NEVER DECODED OR PARSED WHOLE. One pass over its bytes
 * (engine/transcript-lines.ts) hands out the lines that state `is_error: true`,
 * and only a transcript in which one of them is poisoned is read again and
 * rewritten. A start needs one more thing any line may state, the vendor's last
 * title, so the same pass finds it and the answer carries it.
 *
 * ONLY THE POISONED LINES ARE REWRITTEN; every other line keeps its bytes. The
 * `api-request-blob` records hold copies of the same block and are left as they
 * are: they carry no uuid, so a resume's chain never includes them (measured
 * 2026-12-22 against the shipped CLI, resuming a transcript that held one).
 */
import { existsSync, readdirSync } from "node:fs";
import path from "node:path";
import { bindLog } from "../log.js";

import { titleStatedBy } from "../convert/session-title.js";
import { DENIED_WITHOUT_REASON } from "./deny-result.js";
import type { TitleSeed } from "./title.js";
import { memberValueByte, scanMarkedLines, type LineMark, type ScannedExtent } from "./transcript-lines.js";
import { backupDiverged, rewriteTranscript, sessionDirOf } from "./transcript-rewrite.js";

const LOGGER = bindLog("shim.engine.transcript-repair", { component: "shim-engine-transcript-repair", operation: "shim.engine.repair_transcript" });

/** One block given its text: the line it sits on (1-based) and the call it answers. */
export interface FilledResult {
  readonly line: number;
  readonly toolUseId: string;
}

/** Content the API reads as empty: none, blank text, or only blank text blocks. */
function isEmptyContent(content: unknown): boolean {
  if (content === undefined || content === null) return true;
  if (typeof content === "string") return content.trim() === "";
  if (!Array.isArray(content)) return false;
  return content.every((block: unknown) => {
    const { type, text } = (block ?? {}) as { type?: unknown; text?: unknown };
    return type === "text" && typeof text === "string" && text.trim() === "";
  });
}

/** One transcript record, in the slice the repair reads. */
interface ResultRecord {
  readonly type?: unknown;
  readonly message?: { readonly content?: unknown };
}

/** The errored tool results of one user record, whatever they hold. */
function erroredResultsOf(record: ResultRecord): Array<Record<string, unknown>> {
  const content = record.message?.content;
  if (record.type !== "user" || !Array.isArray(content)) return [];
  return (content as Array<Record<string, unknown>>).filter((block) => block["type"] === "tool_result" && block["is_error"] === true);
}

/** The transcript text with every empty errored tool result given its words. */
export function fillEmptyErrorResults(text: string): { text: string; changes: FilledResult[] } {
  const changes: FilledResult[] = [];
  const lines = text.split("\n").map((line, at) => {
    if (line.trim() === "") return line;
    let record: ResultRecord;
    try {
      record = JSON.parse(line) as ResultRecord;
    } catch {
      // A half-written line is what a killed CLI leaves; the vendor's own
      // reader skips it, so it holds nothing the API will be sent.
      return line;
    }
    const empty = erroredResultsOf(record).filter((block) => isEmptyContent(block["content"]));
    for (const block of empty) {
      block["content"] = DENIED_WITHOUT_REASON;
      changes.push({ line: at + 1, toolUseId: String(block["tool_use_id"]) });
    }
    return empty.length > 0 ? JSON.stringify(record) : line;
  });
  return { text: lines.join("\n"), changes };
}

/** `is_error` stated true: the needle is its end, which opens with a byte rare in text. */
const ERRORED: LineMark = {
  needle: Buffer.from("_error"),
  marks: (bytes, at) => memberValueByte(bytes, at + "_error".length) === "t".charCodeAt(0),
};

/** An `aiTitle` member, the one a title line states (convert/session-title.ts). */
const TITLED: LineMark = {
  needle: Buffer.from("Title"),
  marks: (bytes, at) => bytes[at - 1] === "i".charCodeAt(0) && memberValueByte(bytes, at + "Title".length) !== undefined,
};

/** What one pass over a transcript's bytes found. */
export interface TranscriptScan extends ScannedExtent {
  /** Whether an errored tool result in it is empty, so it must be rewritten. */
  readonly poisoned: boolean;
  /** Whether a line can be an earlier repair's: it holds the repair's words, or cannot be parsed to say it does not. */
  readonly mayBeRepaired: boolean;
  /** How many marked lines state no record. */
  readonly unparsable: number;
  /** The last title its complete lines state, when they state one. */
  readonly title?: string;
}

/** Scan FILE once. The unterminated last line is judged for the repair, and never for the title, which it may still be stating. */
export function scanTranscript(file: string): TranscriptScan {
  let poisoned = false;
  let repaired = false;
  let unparsable = 0;
  let latest: { readonly title: string; readonly end: number } | undefined;
  let earlier: string | undefined;
  const extent = scanMarkedLines(file, [ERRORED, TITLED], ({ end, text }) => {
    let record: ResultRecord & { readonly aiTitle?: unknown };
    try {
      record = JSON.parse(text.trim()) as typeof record;
    } catch {
      unparsable++;
      return;
    }
    const errored = erroredResultsOf(record).map((block) => block["content"]);
    if (errored.some(isEmptyContent)) poisoned = true;
    if (errored.includes(DENIED_WITHOUT_REASON)) repaired = true;
    const title = titleStatedBy(record);
    if (title === undefined) return;
    earlier = latest?.title;
    latest = { title, end };
  });
  const title = latest !== undefined && latest.end >= extent.completeBytes ? earlier : latest?.title;
  return { ...extent, poisoned, mayBeRepaired: repaired || unparsable > 0, unparsable, ...(title === undefined ? {} : { title }) };
}

/** Repair one transcript if its scan says so, answering what was filled and the scan of the file as it now stands. */
function repairOne(file: string, backup: string | null): { readonly filled: FilledResult[]; readonly scan: TranscriptScan } {
  const scan = scanTranscript(file);
  // A CLEAN TRANSCRIPT'S BACKUP IS LOOKED AT only when an earlier repair may
  // have left it behind (engine/transcript-rewrite.ts).
  const backupLeftBehind = backup !== null && scan.mayBeRepaired && backupDiverged(file, backup);
  if (!scan.poisoned && !backupLeftBehind) return { filled: [], scan };
  const filled = rewriteTranscript(file, backup, fillEmptyErrorResults);
  return { filled, scan: filled.length === 0 ? scan : scanTranscript(file) };
}

/** What a conversation's repair learned on the way. */
export interface RepairedConversation {
  /** The conversation's transcript as it now stands, in bytes. */
  readonly bytes: number;
  /** Its subagents' transcripts, which are scanned too. */
  readonly subagents: number;
  readonly subagentBytes: number;
  /** Where the title's tail goes on from (engine/title.ts). */
  readonly title: TitleSeed;
}

/**
 * Repair a conversation's transcript and its subagents' (a resume reads theirs
 * too). The caller guarantees no vendor process holds them. `backup` is the
 * conversation's transcript backup, carried with it (subagents' transcripts are
 * never backed up). A transcript that
 * is not there is left to the resume that will refuse it. A file that cannot be
 * rewritten throws: resuming it would only fail every turn. Answers what the
 * scan learned, or absence when there is no transcript.
 */
export function repairEmptyErrorResults(transcript: string, backup: string): RepairedConversation | undefined {
  if (!existsSync(transcript)) return undefined;
  const sessionDir = sessionDirOf(transcript);
  const beside = existsSync(sessionDir) ? readdirSync(sessionDir, { recursive: true, encoding: "utf8" }) : [];
  const subagents = beside.filter((name) => name.endsWith(".jsonl")).map((name) => path.join(sessionDir, name));
  let conversation: TranscriptScan | undefined;
  let subagentBytes = 0;
  for (const file of [transcript, ...subagents]) {
    let filled: FilledResult[];
    try {
      const repaired = repairOne(file, file === transcript ? backup : null);
      filled = repaired.filled;
      if (file === transcript) conversation = repaired.scan;
      else subagentBytes += repaired.scan.bytes;
    } catch (err) {
      LOGGER.error(
        { transcript: file, backup: file === transcript ? backup : "", cause: err instanceof Error ? err.message : String(err) },
        "the transcript could not be checked and repaired before its resume",
      );
      throw err;
    }
    if (filled.length === 0) continue;
    LOGGER.info(
      {
        transcript: file,
        repaired: filled.length,
        lines: filled.map((each) => each.line),
        tool_use_ids: filled.map((each) => each.toolUseId),
      },
      "gave errored tool results with empty content the text the API requires",
    );
  }
  if (conversation === undefined) throw new Error(`transcript repair: ${transcript} was never scanned`);
  const { bytes, completeBytes: cursor, title, unparsable } = conversation;
  if (unparsable > 0) {
    // Only the rows the scan parses are counted: an unmarked one is never looked at.
    // warn: a defect because the conversation holds malformed rows.
    LOGGER.warn({ transcript, unparsable_lines: unparsable }, "the transcript holds marked lines that do not parse; the repair skipped them");
  }
  return { bytes, subagents: subagents.length, subagentBytes, title: { cursor, ...(title === undefined ? {} : { title }) } };
}
