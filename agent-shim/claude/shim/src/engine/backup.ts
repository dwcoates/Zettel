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
 * THE WHOLE COPY IS COMPARED ONCE, THEN ONLY ITS END. A shim's first backup
 * of a conversation compares every byte the copy already holds. While both
 * files stay the ones it compared and the copy has only what the shim appended,
 * a later backup compares the copy from {@link END_BYTES} before its end, or
 * from where the last backup began appending when that is earlier, so every
 * appended byte is compared once after it was written. A line removed, added or
 * cut anywhere before that place moves every byte after it, so the ends differ
 * and the whole is compared to name where. Two changes are seen only when the
 * whole is next compared (the next shim's first backup, or after a rotation, a
 * failure or a divergence): one that keeps every later byte in its place, in
 * the transcript or in the copy, and one that moves an end which repeats itself
 * exactly at that distance, which complete lines never do, since each carries
 * its own uuid. The copy keeps its good bytes through both. Comparing the whole
 * at each of 1,788 turn ends read 46 GB in a day to append 1.2 (measured
 * 2026-12-24); comparing it once per shim and then the end reads 15.
 *
 * A FAILED BACKUP NEVER FAILS A TURN. It is recorded at `warn` and the turn
 * ends normally: refusing to conclude a turn because a copy could not be made
 * would trade the conversation for the copy of it.
 *
 * A TRANSCRIPT THAT WAS NEVER WRITTEN IS NOT A FAILED BACKUP. It is recorded,
 * at `info`, as the nothing-to-copy it is; only a copy that could have been
 * made and was not is a warning.
 */
import { appendFileSync, closeSync, fstatSync, mkdirSync, openSync, readdirSync, rmSync } from "node:fs";
import path from "node:path";
import { bindLog } from "../log.js";
import { identityDir } from "./identity.js";
import { firstDifference, readExactly } from "./transcript-lines.js";

const LOGGER = bindLog("shim.engine.backup", { component: "shim-engine-backup", operation: "shim.engine.backup" });

/** How many bytes one append step reads at a time. */
const CHUNK_BYTES = 1 << 20;

/** The least of a copy already compared that each backup compares again, up to its end. */
const END_BYTES = 1 << 20;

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

/** One file, however it is named. */
interface FileIdentity {
  readonly dev: number;
  readonly ino: number;
}

/**
 * The two files one shim last found in step, how much the copy held then, and
 * where the bytes that step appended begin, which nothing has compared yet.
 */
interface InStep {
  readonly transcript: FileIdentity;
  readonly backup: FileIdentity;
  readonly appendedFrom: number;
  readonly bytes: number;
}

/** What a shim remembers of its last mirror step, which {@link mirrorTranscript} keeps. */
export interface MirrorMemory {
  inStep?: InStep | undefined;
}

/** What one backup is of, and where it goes. */
export interface TranscriptBackup {
  readonly transcript: string;
  readonly stateDir: string;
  readonly workspaceKey: string;
  readonly vendorSessionId: string;
}

/** A session's backups, which remember what the last one compared. */
export function createTranscriptBackups(): (backup: TranscriptBackup) => void {
  const memory: MirrorMemory = {};
  return (backup) => backupTranscript(backup, memory);
}

/** Mirror the transcript and record the outcome; never throws. */
function backupTranscript(options: TranscriptBackup, memory: MirrorMemory): void {
  const directory = backupDir(options.stateDir, options.workspaceKey);
  const target = backupPath(options.stateDir, options.workspaceKey, options.vendorSessionId);
  let outcome: MirrorOutcome;
  try {
    mkdirSync(directory, { recursive: true });
    outcome = mirrorTranscript(options.transcript, target, memory);
  } catch (err) {
    // THERE IS NOTHING TO COPY IS NOT A FAILED COPY. A vendor session id whose
    // transcript file was never written — the id a session ROTATES AWAY FROM at
    // its very start, before the vendor has taken a single turn under it — has
    // no bytes to lose, and every rotation announced one of these as a defect.
    // Matched on the SOURCE path specifically: the target's directory is
    // created recursively one line above, so a `ENOENT` naming anything else is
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
 * {@link END_BYTES}.
 */
export function mirrorTranscript(source: string, target: string, memory: MirrorMemory = {}): MirrorOutcome {
  const last = memory.inStep;
  // Forgotten until this step ends in step, whichever way it ends otherwise.
  memory.inStep = undefined;
  const from = openSync(source, "r");
  try {
    const to = openSync(target, "a+");
    try {
      const transcript = fstatSync(from);
      const backup = fstatSync(to);
      const transcriptBytes = transcript.size;
      const backupBytes = backup.size;
      if (transcriptBytes < backupBytes) {
        return { kind: "diverged", at: transcriptBytes, transcriptBytes, backupBytes };
      }
      const compared =
        last !== undefined && last.bytes === backupBytes && sameFile(last.transcript, transcript) && sameFile(last.backup, backup);
      const endInStep =
        compared && firstDifference(from, to, backupBytes, Math.max(0, Math.min(last.appendedFrom, backupBytes - END_BYTES))) < 0;
      const at = endInStep ? -1 : firstDifference(from, to, backupBytes);
      if (at >= 0) return { kind: "diverged", at, transcriptBytes, backupBytes };
      const theirs = Buffer.allocUnsafe(CHUNK_BYTES);
      for (let at = backupBytes; at < transcriptBytes; at += CHUNK_BYTES) {
        const length = Math.min(CHUNK_BYTES, transcriptBytes - at);
        readExactly(from, theirs, length, at);
        appendFileSync(to, theirs.subarray(0, length));
      }
      memory.inStep = { transcript: identityOf(transcript), backup: identityOf(backup), appendedFrom: backupBytes, bytes: transcriptBytes };
      return { kind: "mirrored", appended: transcriptBytes - backupBytes, bytes: transcriptBytes };
    } finally {
      closeSync(to);
    }
  } finally {
    closeSync(from);
  }
}

function identityOf({ dev, ino }: FileIdentity): FileIdentity {
  return { dev, ino };
}

function sameFile(a: FileIdentity, b: FileIdentity): boolean {
  return a.dev === b.dev && a.ino === b.ino;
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
