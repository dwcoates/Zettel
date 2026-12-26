/**
 * engine/backup.ts — the one-copy transcript backup.
 *
 * RESPONSIBILITY. Mirror the vendor transcript at every turn end and at every
 * vendor-uuid rotation into ONE backup file per conversation, beside the work,
 * restorable.
 *
 * WHY IT EXISTS. The transcript is THE ONE ARTIFACT NOBODY CAN REGENERATE. Code
 * can be rewritten and state can be rebuilt; a conversation cannot. The backup
 * is the rung below the fresh-start refusal: when the refusal fails to protect
 * the transcript, this is what still has a copy.
 *
 * ONE COPY, APPENDED, NEVER OVERWRITTEN. The vendor only ever appends to a
 * transcript, so the backup is kept a byte-for-byte PREFIX of it: each backup
 * appends the bytes written since the last one. A transcript that shrank or
 * whose existing bytes changed is the damage the backup exists for, so the
 * backup is left exactly as it was (the last good copy) and the refusal is
 * recorded at `warn`. One copy therefore protects what a rolling set of whole
 * copies did (damage noticed turns later still finds the pre-damage bytes),
 * at the cost of one transcript instead of many. The one change the shim itself
 * makes to existing bytes carries the backup with it (`transcript-rewrite.ts`).
 *
 * THE WHOLE COPY IS COMPARED ONCE A DAY, THEN ONLY ITS END. A conversation's
 * first backup compares every byte the copy already holds. While the transcript
 * stays the file it compared and nothing but the shim writes the copy,
 * a later backup compares the copy from {@link END_BYTES} before its end, or
 * from where the last backup began appending when that is earlier, so every
 * appended byte is compared once after it was written. A line removed, added or
 * cut anywhere before that place moves every byte after it, so the ends differ
 * and the whole is compared to name where. Two changes are seen only when the
 * whole is next compared (after {@link WHOLE_EVERY_MS}, or after a rotation, a
 * failure or a divergence): one that keeps every later byte in its place in the
 * transcript, and one that moves an end which repeats itself exactly at that
 * distance, which complete lines never do, since each carries its own uuid. The
 * copy keeps its good bytes through both. Comparing the whole at each of 1,788
 * turn ends read 46 GB in a day to append 1.2 (measured 2026-12-24).
 *
 * WHAT WAS COMPARED IS REMEMBERED ACROSS SHIMS. A shim that stands down takes
 * one last backup once its vendor process has exited, and records both files as
 * they then are ({@link comparedPath}): device, inode, size, and the times of
 * the last write and the last change of any kind, which every write, by any
 * process, moves and no caller can set back. The next shim reads the record
 * before its own vendor starts. Both files exactly as recorded means nobody
 * wrote either between the two shims, so its backups go on from the last one's.
 * Anything else, a missing or unreadable record included, means the whole is
 * compared. A shim that crashes records nothing. 443 backups in 6 hours were
 * taken by 267 shims, each comparing the whole once: up to 20 GB (2026-12-26).
 *
 * A FAILED BACKUP NEVER FAILS A TURN. It is recorded at `warn` and the turn
 * ends normally: refusing to conclude a turn because a copy could not be made
 * would trade the conversation for the copy of it.
 *
 * A TRANSCRIPT THAT WAS NEVER WRITTEN IS NOT A FAILED BACKUP. It is recorded,
 * at `info`, as the nothing-to-copy it is; only a copy that could have been
 * made and was not is a warning.
 */
import { appendFileSync, type BigIntStats, closeSync, fstatSync, openSync, readdirSync, readFileSync, rmSync, statSync } from "node:fs";
import path from "node:path";
import { bindLog } from "../log.js";
import { mkdirBelow } from "../mkdir-below.js";
import { replaceFile } from "../replace-file.js";
import { identityDir } from "./identity.js";
import { firstDifference, readExactly } from "./transcript-lines.js";

const LOGGER = bindLog("shim.engine.backup", { component: "shim-engine-backup", operation: "shim.engine.backup" });

/** How many bytes one append step reads at a time. */
const CHUNK_BYTES = 1 << 20;

/** The least of a copy already compared that each backup compares again, up to its end. */
const END_BYTES = 1 << 20;

/** How long comparing only a copy's end may go on before the whole is compared again, in one shim or across many. */
const WHOLE_EVERY_MS = 24 * 60 * 60 * 1000;

/** The directory this workspace's transcript backups live in. */
export function backupDir(stateDir: string, workspaceKey: string): string {
  return path.join(identityDir(stateDir, workspaceKey), "backups");
}

/** One conversation's backup: the only file it ever has. */
export function backupName(vendorSessionId: string): string {
  return `${vendorSessionId}.jsonl`;
}

/** Where one conversation's backup is filed. */
export function backupPath(stateDir: string, workspaceKey: string, vendorSessionId: string): string {
  return path.join(backupDir(stateDir, workspaceKey), backupName(vendorSessionId));
}

/**
 * What the last shim to stand down recorded of one conversation's backup. It
 * is kept out of {@link backupDir}, which holds backups alone.
 */
export function comparedPath(stateDir: string, workspaceKey: string, vendorSessionId: string): string {
  return path.join(identityDir(stateDir, workspaceKey), "backups-compared", `${vendorSessionId}.json`);
}

/** What one mirror step did to the backup. */
export type MirrorOutcome =
  /** The backup is a prefix of the transcript again; `appended` bytes were added. */
  | { readonly kind: "mirrored"; readonly appended: number; readonly bytes: number }
  /**
   * The transcript is no longer an extension of the backup, so the backup was
   * left untouched. `at` is the first offset the two disagree at (the
   * transcript's length when it shrank below the backup).
   */
  | { readonly kind: "diverged"; readonly at: number; readonly transcriptBytes: number; readonly backupBytes: number };

/**
 * One file as it stood at one moment. Equal stamps are the same file with
 * nothing written to it in between: every write moves `ctimeNs`. The times are
 * decimal strings, because JSON holds no integer that wide.
 */
interface FileStamp {
  readonly dev: string;
  readonly ino: string;
  readonly size: number;
  readonly mtimeNs: string;
  readonly ctimeNs: string;
}

/**
 * The two files as the last mirror step left them in step, where the bytes that
 * step appended begin, which nothing has compared yet, and when the whole was
 * last compared.
 */
export interface InStep {
  readonly transcript: FileStamp;
  readonly backup: FileStamp;
  readonly appendedFrom: number;
  readonly wholeAtMs: number;
}

/** What is remembered of the last mirror step, which {@link mirrorTranscript} keeps. */
export interface MirrorMemory {
  inStep?: InStep | undefined;
  /** How many bytes of the copy the last step compared with the transcript. */
  comparedBytes?: number;
}

/** What one backup is of, and where it goes. */
export interface TranscriptBackup {
  readonly transcript: string;
  readonly stateDir: string;
  readonly workspaceKey: string;
  readonly vendorSessionId: string;
}

/** A session's backups, which remember what the last one compared. Nothing here throws. */
export class TranscriptBackups {
  private readonly memory: MirrorMemory = {};

  constructor(private readonly nowMs: () => number) {}

  /** Bring the conversation's backup up to its transcript. */
  take(backup: TranscriptBackup): void {
    backupTranscript(backup, this.memory, this.nowMs());
  }

  /**
   * Go on from what the last shim recorded, when neither file was written since.
   * The caller runs this under its claim on the conversation, before any vendor
   * process of its own can write the transcript.
   */
  recall(backup: TranscriptBackup): void {
    const recalled = recallCompared(backup);
    if (recalled !== undefined) this.memory.inStep = recalled;
  }

  /**
   * The last backup of a shim that stands down, and the record of it for the
   * next. The caller runs this under its claim on the conversation, once its
   * vendor process has exited; a transcript written after this no longer matches
   * the record, so the next shim compares the whole. A shim that never found
   * the two files in step has nothing to go on from and leaves no record.
   */
  takeLast(backup: TranscriptBackup): void {
    if (this.memory.inStep === undefined) return;
    this.take(backup);
    if (this.memory.inStep !== undefined) recordCompared(backup, this.memory.inStep);
  }

  /** What the next shim of a session handed over goes on from; its vendor process runs through both. */
  carry(): { readonly inStep: InStep | undefined } {
    return { inStep: this.memory.inStep };
  }

  adopt(carried: ReturnType<TranscriptBackups["carry"]>): void {
    this.memory.inStep = carried.inStep;
  }
}

/** Record what a shim's last backup left, so the next shim need not compare it again. */
function recordCompared(backup: TranscriptBackup, inStep: InStep): void {
  const file = comparedPath(backup.stateDir, backup.workspaceKey, backup.vendorSessionId);
  try {
    mkdirBelow(backup.stateDir, path.dirname(file));
    replaceFile(file, `${JSON.stringify(inStep)}\n`);
  } catch (err) {
    // warn: a defect because the next shim has to compare the whole backup again.
    LOGGER.warn(
      { file, vendor_session_id: backup.vendorSessionId, cause: err instanceof Error ? err.message : String(err) },
      "could not record what the backup was compared up to; the next shim compares the whole",
    );
  }
}

/** What the last shim recorded, when both files are still exactly as it left them. */
function recallCompared(backup: TranscriptBackup): InStep | undefined {
  const file = comparedPath(backup.stateDir, backup.workspaceKey, backup.vendorSessionId);
  const context = { file, vendor_session_id: backup.vendorSessionId };
  let recorded: InStep;
  let transcript: FileStamp;
  let copy: FileStamp;
  try {
    recorded = parseInStep(readFileSync(file, "utf8"));
    transcript = stampOf(statSync(backup.transcript, { bigint: true }));
    copy = stampOf(statSync(backupPath(backup.stateDir, backup.workspaceKey, backup.vendorSessionId), { bigint: true }));
  } catch (err) {
    if (err instanceof Error && (err as NodeJS.ErrnoException).code === "ENOENT") {
      LOGGER.debug(
        { ...context, missing: (err as NodeJS.ErrnoException).path ?? "" },
        "no record, or no file, to go on from; the first backup compares the whole",
      );
      return undefined;
    }
    // warn: a defect because a record this shim's builds write could not be read back.
    LOGGER.warn(
      { ...context, cause: err instanceof Error ? err.message : String(err) },
      "could not read what the backup was compared up to; the first backup compares the whole",
    );
    return undefined;
  }
  const changed = [
    ...(unwritten(recorded.transcript, transcript) ? [] : ["transcript"]),
    ...(unwritten(recorded.backup, copy) ? [] : ["backup"]),
  ];
  if (changed.length > 0) {
    LOGGER.info({ ...context, changed }, "written since the last shim compared them; the first backup compares the whole");
    return undefined;
  }
  LOGGER.info({ ...context, backup_bytes: copy.size }, "the transcript and its backup are as the last shim left them; the backups go on from there");
  return recorded;
}

/** Read a record back, throwing on anything this module did not write. */
function parseInStep(text: string): InStep {
  const { transcript, backup, appendedFrom, wholeAtMs } = JSON.parse(text) as Partial<InStep>;
  if (!isStamp(transcript) || !isStamp(backup) || !isCount(appendedFrom) || !isCount(wholeAtMs) || appendedFrom > backup.size) {
    throw new Error("the record does not state two files, what was appended and when the whole was compared");
  }
  return { transcript, backup, appendedFrom, wholeAtMs };
}

function isStamp(value: unknown): value is FileStamp {
  if (typeof value !== "object" || value === null) return false;
  const { dev, ino, size, mtimeNs, ctimeNs } = value as Partial<FileStamp>;
  return isCount(size) && [dev, ino, mtimeNs, ctimeNs].every((field) => typeof field === "string" && field !== "");
}

function isCount(value: unknown): value is number {
  return typeof value === "number" && Number.isSafeInteger(value) && value >= 0;
}

/** Mirror the transcript and record the outcome; never throws. */
function backupTranscript(options: TranscriptBackup, memory: MirrorMemory, nowMs: number): void {
  const directory = backupDir(options.stateDir, options.workspaceKey);
  const target = backupPath(options.stateDir, options.workspaceKey, options.vendorSessionId);
  let outcome: MirrorOutcome;
  try {
    mkdirBelow(options.stateDir, directory);
    outcome = mirrorTranscript(options.transcript, target, memory, nowMs);
  } catch (err) {
    // THERE IS NOTHING TO COPY IS NOT A FAILED COPY. A vendor session id whose
    // transcript file was never written — the id a session ROTATES AWAY FROM at
    // its very start, before the vendor has taken a single turn under it — has
    // no bytes to lose, and every rotation announced one of these as a defect.
    // Matched on the SOURCE path specifically: the target's directory is
    // made one line above, so a `ENOENT` naming anything else is
    // still the unexplained failure this record exists for.
    if (missingSource(err, options.transcript)) {
      LOGGER.info(
        { transcript: options.transcript, vendor_session_id: options.vendorSessionId },
        "no transcript exists under this vendor session id, so there is nothing to back up",
      );
      return;
    }
    // warn: a defect because the transcript backup failed while the turn continued.
    LOGGER.warn(
      {
        transcript: options.transcript,
        backup: target,
        cause: err instanceof Error ? err.message : String(err),
      },
      "transcript backup FAILED; the turn proceeds — a copy is worth less than the conversation it copies",
    );
    return;
  }
  if (outcome.kind === "diverged") {
    // warn: a defect because the transcript lost or changed bytes the backup holds.
    LOGGER.warn(
      {
        transcript: options.transcript,
        backup: target,
        vendor_session_id: options.vendorSessionId,
        diverged_at: outcome.at,
        transcript_bytes: outcome.transcriptBytes,
        backup_bytes: outcome.backupBytes,
      },
      "the transcript no longer extends its backup, so the backup keeps the last good copy and takes nothing newer",
    );
    return;
  }
  LOGGER.info(
    {
      transcript: options.transcript,
      backup: target,
      vendor_session_id: options.vendorSessionId,
      appended_bytes: outcome.appended,
      backup_bytes: outcome.bytes,
      compared_bytes: memory.comparedBytes ?? 0,
    },
    "backed up the vendor transcript",
  );
  removeLegacyCopies(directory, options.vendorSessionId);
}

/**
 * Bring `target` up to `source` by appending what `source` grew by, when
 * `source` still begins with every byte `target` holds; leave `target` alone
 * otherwise. Throws on any filesystem failure, naming the path it failed on.
 *
 * An interrupted append leaves `target` a shorter prefix of `source`, which the
 * next call simply extends.
 *
 * `memory` is what the caller's last step found, by which this one compares
 * only the end of the copy: what the last step appended, and never less than
 * {@link END_BYTES}. It compares the whole when the transcript is another file,
 * when anything was written to the copy since, and when the whole was last
 * compared {@link WHOLE_EVERY_MS} ago or at a time still to come.
 */
export function mirrorTranscript(source: string, target: string, memory: MirrorMemory = {}, nowMs: number = Date.now()): MirrorOutcome {
  const last = memory.inStep;
  // Forgotten until this step ends in step, whichever way it ends otherwise.
  memory.inStep = undefined;
  memory.comparedBytes = 0;
  const from = openSync(source, "r");
  try {
    const to = openSync(target, "a+");
    try {
      const transcript = stampOf(fstatSync(from, { bigint: true }));
      const backup = stampOf(fstatSync(to, { bigint: true }));
      const transcriptBytes = transcript.size;
      const backupBytes = backup.size;
      if (transcriptBytes < backupBytes) {
        return { kind: "diverged", at: transcriptBytes, transcriptBytes, backupBytes };
      }
      /** Where the copy and the transcript first differ from FROM on, and below zero when they do not. */
      const compare = (start: number): number => {
        memory.comparedBytes = (memory.comparedBytes ?? 0) + backupBytes - start;
        return firstDifference(from, to, backupBytes, start);
      };
      const goesOn =
        last !== undefined &&
        sameFile(last.transcript, transcript) &&
        unwritten(last.backup, backup) &&
        nowMs >= last.wholeAtMs &&
        nowMs - last.wholeAtMs < WHOLE_EVERY_MS;
      const endInStep = goesOn && compare(Math.max(0, Math.min(last.appendedFrom, backupBytes - END_BYTES))) < 0;
      const at = endInStep ? -1 : compare(0);
      if (at >= 0) return { kind: "diverged", at, transcriptBytes, backupBytes };
      const theirs = Buffer.allocUnsafe(CHUNK_BYTES);
      for (let at = backupBytes; at < transcriptBytes; at += CHUNK_BYTES) {
        const length = Math.min(CHUNK_BYTES, transcriptBytes - at);
        readExactly(from, theirs, length, at);
        appendFileSync(to, theirs.subarray(0, length));
      }
      memory.inStep = {
        // AS IT WAS WHEN IT WAS OPENED: a write during this step moves the
        // transcript on from the stamp, so it is never taken for compared.
        transcript,
        backup: stampOf(fstatSync(to, { bigint: true })),
        appendedFrom: backupBytes,
        wholeAtMs: endInStep ? last.wholeAtMs : nowMs,
      };
      return { kind: "mirrored", appended: transcriptBytes - backupBytes, bytes: transcriptBytes };
    } finally {
      closeSync(to);
    }
  } finally {
    closeSync(from);
  }
}

function stampOf(stats: BigIntStats): FileStamp {
  return {
    dev: String(stats.dev),
    ino: String(stats.ino),
    size: Number(stats.size),
    mtimeNs: String(stats.mtimeNs),
    ctimeNs: String(stats.ctimeNs),
  };
}

function sameFile(a: FileStamp, b: FileStamp): boolean {
  return a.dev === b.dev && a.ino === b.ino;
}

/** Whether two stamps are of one file that nothing was written to between them. */
function unwritten(a: FileStamp, b: FileStamp): boolean {
  return sameFile(a, b) && a.size === b.size && a.mtimeNs === b.mtimeNs && a.ctimeNs === b.ctimeNs;
}

/** Whether a copy failed only because the transcript it names does not exist. */
function missingSource(err: unknown, transcript: string): boolean {
  if (!(err instanceof Error)) return false;
  const failure = err as NodeJS.ErrnoException;
  return failure.code === "ENOENT" && failure.path === transcript;
}

/**
 * Whether `name` is one of the timestamped whole copies (`<id>-<ms>.jsonl`)
 * the backup took before it kept one appended copy.
 */
export function isLegacyCopy(name: string, vendorSessionId: string): boolean {
  const prefix = `${vendorSessionId}-`;
  return name.startsWith(prefix) && /^\d+\.jsonl$/.test(name.slice(prefix.length));
}

/**
 * Delete this conversation's timestamped whole copies once its one appended
 * copy exists, so a workspace upgraded mid-conversation stops carrying them.
 */
export function removeLegacyCopies(directory: string, vendorSessionId: string): void {
  let names: string[];
  try {
    names = readdirSync(directory);
  } catch (err) {
    legacyCopyStayed({ directory, vendor_session_id: vendorSessionId, step: "list" }, err);
    return;
  }
  for (const name of names.filter((n) => isLegacyCopy(n, vendorSessionId))) {
    try {
      rmSync(path.join(directory, name));
      LOGGER.debug({ directory, removed: name }, "removed an old whole transcript copy");
    } catch (err) {
      legacyCopyStayed({ directory, vendor_session_id: vendorSessionId, step: "remove", removed: name }, err);
    }
  }
}

/** Record that old whole copies stayed on disk, at the step that failed. */
function legacyCopyStayed(fields: { readonly [field: string]: string }, err: unknown): void {
  // warn: a defect because an old whole transcript copy stayed on disk.
  LOGGER.warn(
    { ...fields, cause: err instanceof Error ? err.message : String(err) },
    "could not remove the old whole transcript copies",
  );
}
