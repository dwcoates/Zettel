/**
 * engine/fork-session.ts — ForkSession: make this shim's conversation a vendor
 * fork of another, cut at a fork point, before any session starts.
 *
 * THE VENDOR WRITES THE FORK (src/proto/src/shim/v1/endpoint_fork_session.proto).
 * Its fork copies the parent's records with their content unchanged, so the
 * fork's first request reads the parent's whole prefix from the prompt cache; a
 * fork the shim wrote itself would be a second spelling of the vendor's format
 * that drifts from it. The vendor files the copy beside the parent's transcript,
 * and this module moves it under this shim's working directory, where a resume
 * of the new id finds it.
 *
 * NOTHING IS WRITTEN UNLESS EVERYTHING CHECKS OUT: the parent transcript, the
 * fork point's record and the parent's book are all resolved before the vendor
 * is asked, so every refusal leaves the disk as it was.
 *
 * A PARENT UNDER ANOTHER ACCOUNT IS IMPORTED FOR THE FORK'S DURATION. The
 * vendor reads the parent from this shim's account root, and a fork between
 * repositories on different accounts names a parent filed under another one.
 * The parent's transcript and its sibling session directory are copied into
 * this root, the vendor forks the copy, and the copy is removed once the fork
 * is filed: left behind, it would be a stale snapshot of a conversation still
 * growing under its own root, and the daemon's port of that conversation
 * between accounts refuses a destination that already exists.
 */
import {
  closeSync,
  copyFileSync,
  cpSync,
  existsSync,
  fstatSync,
  mkdirSync,
  openSync,
  readdirSync,
  readSync,
  renameSync,
  rmdirSync,
  rmSync,
  statSync,
  constants as fsConstants,
} from "node:fs";
import path from "node:path";
import type { conversationv1 } from "../proto.js";
import { bindLog } from "../log.js";
import { workspaceLockKey } from "../locks.js";

import { createAgentIdentityStore } from "./identity.js";
import { createTranscriptIndex, liveEnd, readLiveChain } from "./rollback.js";
import { readLinesFromStart } from "./transcript-lines.js";
import { replaceLines, sessionDirOf, type ReplacedLine } from "./transcript-rewrite.js";
import { transcriptPath } from "./vendor-paths.js";

const LOGGER = bindLog("shim.engine.fork-session", { component: "shim-engine-fork-session", operation: "shim.engine.fork_session" });

/** What the vendor's fork is asked for. */
export interface VendorForkSpec {
  /** The parent conversation's vendor session id. */
  readonly parentSessionId: string;
  /** The parent's working directory: the project the parent's transcript is filed under. */
  readonly parentDir: string;
  /** The last record the fork carries, inclusive. Absent: the whole transcript. */
  readonly upToMessageId?: string;
}

/**
 * The vendor's session fork: the real SDK's `forkSession`, or the mocked
 * vendor's. Answers the fork's new vendor session id, with the new transcript
 * filed beside the parent's. Throws when the vendor refuses.
 */
export type ForkVendorSession = (spec: VendorForkSpec) => Promise<string>;

/** What ForkSession needs that it does not own. */
export interface ForkSessionDeps {
  /** The account root this shim runs under (`CLAUDE_CONFIG_DIR`). */
  readonly configDir: string;
  /** The Zettel state directory the shims keep their identities in. */
  readonly stateDir: string;
  /** This shim's working directory: where the fork is filed. */
  readonly cwd: string;
  readonly forkVendorSession: ForkVendorSession;
}

/** The parent and the point, as ForkSession's request carries them. */
export interface ForkSessionAsk {
  readonly parentVendorSessionId: string;
  readonly parentWorkspaceDir: string;
  /** The account root the parent's transcript is filed under. */
  readonly parentAccountRoot: string;
  readonly point: conversationv1.ForkPoint;
  /** The derived prompt uuids of the parent's rolled-back turns. */
  readonly rolledBackPromptUuids: ReadonlySet<string>;
}

/** What became of one fork. THE KIND IS THE OUTCOME. */
export type ForkSessionOutcome =
  | { readonly kind: "forked"; readonly vendorSessionId: string; readonly parentBook: string }
  | {
      readonly kind:
        | "unknown_session"
        | "record_absent"
        | "conversation_emptied"
        | "transcript_unreadable"
        | "parent_book_unknown"
        | "vendor_failed"
        | "import_failed";
      readonly detail: string;
    };

/**
 * The record types the vendor's fork counts as transcript messages (its own
 * set, read from the shipped SDK): only these carry a uuid it can cut at.
 */
export const FORKABLE_TYPES: ReadonlySet<string> = new Set(["user", "assistant", "attachment", "system", "progress"]);

/**
 * One forkable record: its uuid, and the send it files when it is a
 * `queued_command` attachment.
 */
export interface ForkableRecord {
  readonly uuid: string;
  /**
   * The client uuid of the send this record files: a `queued_command`
   * attachment's `source_uuid`. Absent on every other record.
   */
  readonly queuedSend?: string;
}

/** Every forkable record in `file`, in file order. */
export function forkableRecords(file: string): ForkableRecord[] {
  const records: ForkableRecord[] = [];
  readLinesFromStart(file, (line) => {
    const record = forkableRecordOf(line);
    if (record !== undefined) records.push(record);
  });
  return records;
}

/** How much of a transcript's end {@link lastForkableRecord} reads at first. */
const TAIL_BYTES = 64 * 1024;

/**
 * The uuid of the last forkable record in `file`, or absence when it holds none
 * or does not exist. It reads back from the end, so a long transcript costs its
 * tail alone.
 */
export function lastForkableRecord(file: string): string | undefined {
  if (!existsSync(file)) return undefined;
  const fd = openSync(file, "r");
  try {
    let start = fstatSync(fd).size;
    let held: Buffer = Buffer.alloc(0);
    while (start > 0) {
      // As much again as is held, so one very long line is not copied over and over.
      const length = Math.min(Math.max(TAIL_BYTES, held.length), start);
      start -= length;
      const chunk = Buffer.alloc(length);
      const got = readSync(fd, chunk, 0, length, start);
      if (got !== length) throw new Error(`fork session: read ${got} of ${length} bytes at ${start} of ${file}`);
      held = Buffer.concat([chunk, held]);
      // The first line held may have begun before START: it waits for the rest.
      const from = start === 0 ? 0 : held.indexOf(0x0a) + 1;
      if (start > 0 && from === 0) continue;
      const last = forkableIn(held.toString("utf8", from)).at(-1);
      if (last !== undefined) return last.uuid;
      held = held.subarray(0, from);
    }
    return undefined;
  } finally {
    closeSync(fd);
  }
}

/** Every forkable record in a transcript's `text`, in order. */
function forkableIn(text: string): ForkableRecord[] {
  return text.split("\n").flatMap((line) => forkableRecordOf(line) ?? []);
}

/** The forkable record LINE states, or absence. */
function forkableRecordOf(line: string): ForkableRecord | undefined {
  const trimmed = line.trim();
  if (trimmed === "") return undefined;
  let record: unknown;
  try {
    record = JSON.parse(trimmed);
  } catch {
    // A half-written trailing line is what a killed CLI leaves; the vendor's
    // own reader skips it, so skipping is faithful, not lenient.
    return undefined;
  }
  const { type, uuid, attachment, isSidechain } = record as { type?: unknown; uuid?: unknown; attachment?: unknown; isSidechain?: unknown };
  // THE VENDOR'S FORK DROPS A SIDECHAIN RECORD, so it can never be cut at one.
  if (isSidechain === true) return undefined;
  if (typeof type !== "string" || !FORKABLE_TYPES.has(type) || typeof uuid !== "string" || uuid === "") return undefined;
  const queuedSend = queuedCommandSource(type, attachment);
  return queuedSend === undefined ? { uuid } : { uuid, queuedSend };
}

/** The send a `queued_command` attachment files, or absence for any other record. */
function queuedCommandSource(type: string, attachment: unknown): string | undefined {
  if (type !== "attachment" || typeof attachment !== "object" || attachment === null) return undefined;
  const { type: kind, source_uuid: source } = attachment as { type?: unknown; source_uuid?: unknown };
  return kind === "queued_command" && typeof source === "string" && source !== "" ? source : undefined;
}

/**
 * THE RECORD A FORK-POINT TOKEN NAMES, or absence when the transcript holds
 * none.
 *
 * The parent books each of its sends under the send's CLIENT uuid
 * (engine/session.ts `noteSendRecord`), and the vendor files a send as exactly
 * one record: a `user` record under that uuid when the send opened a turn, or
 * a `queued_command` attachment of its own uuid, whose `source_uuid` is the
 * client uuid, when the send arrived mid-turn and was folded in. The SDK
 * stream never carries the attachment's uuid, so the parent cannot book it;
 * the transcript is the one place both filings are visible, and this is the
 * one place they are resolved. (Measured 2026-10-15 over every local
 * transcript: 2,660 sourced queued commands, none of whose client uuids is
 * also a record's uuid; a repeated attachment line repeats its uuid too.) A
 * send filed both ways, or as two distinct attachments, breaks that filing and
 * fails hard.
 */
export function recordOfToken(records: readonly ForkableRecord[], token: string): string | undefined {
  const direct = records.some((record) => record.uuid === token);
  const queued = [...new Set(records.filter((record) => record.queuedSend === token).map((record) => record.uuid))];
  if (direct && queued.length > 0) {
    throw new Error(`fork session: the send ${token} is filed both as a record of its own and as the queued command ${queued.join(", ")}`);
  }
  if (queued.length > 1) {
    throw new Error(`fork session: the send ${token} is filed as ${queued.length} distinct queued commands: ${queued.join(", ")}`);
  }
  return direct ? token : queued[0];
}

/**
 * Where the record that opened a turn in flight sits in the transcript: not in
 * it, its FIRST record (the turn is the conversation's first, so no finished
 * turn precedes it and a fork before it carries nothing), or after `previous`,
 * the last record a fork before it carries. Read by ForkSession's cut and by
 * GetForkPoint, which refuses up front what the cut would refuse.
 */
export function openerPlace(
  records: readonly ForkableRecord[],
  token: string,
):
  | { readonly kind: "absent" }
  | { readonly kind: "first" }
  | { readonly kind: "after"; readonly previous: string } {
  const record = recordOfToken(records, token);
  const at = record === undefined ? -1 : records.findIndex((each) => each.uuid === record);
  if (at < 0) return { kind: "absent" };
  const previous = records[at - 1];
  return previous === undefined ? { kind: "first" } : { kind: "after", previous: previous.uuid };
}

/** The account of a turn-opening record that is the transcript's first. */
export function openerIsFirstDetail(token: string): string {
  return `the turn-opening record ${token} is the parent's first; no finished turn precedes it`;
}

/** Where a fork's copy ends, or why the point names nothing the parent transcript holds. */
type ResolvedUpTo = { readonly kind: "ok"; readonly upTo: string | undefined } | { readonly kind: "absent"; readonly detail: string };

/** The last record a fork cut just before the turn-opening record TOKEN carries. */
function upToBefore(
  records: readonly ForkableRecord[],
  token: string,
): ResolvedUpTo {
  const place = openerPlace(records, token);
  switch (place.kind) {
    case "absent":
      return { kind: "absent", detail: `the turn-opening record ${token} is not in the parent transcript` };
    case "first":
      return { kind: "absent", detail: openerIsFirstDetail(token) };
    case "after":
      return { kind: "ok", upTo: place.previous };
  }
}

/**
 * The last record the fork carries, from the point: undefined for the whole
 * transcript, or the refusal when the point's record is not in it.
 */
export function resolveUpTo(
  records: readonly ForkableRecord[],
  point: conversationv1.ForkPoint,
): ResolvedUpTo {
  switch (point.extent.case) {
    case "whole":
      return { kind: "ok", upTo: undefined };
    case "throughRecord": {
      const token = point.extent.value.record?.value ?? "";
      const record = recordOfToken(records, token);
      return record !== undefined
        ? { kind: "ok", upTo: record }
        : { kind: "absent", detail: `the fork point's record ${token} is not in the parent transcript` };
    }
    case "beforeRecord":
      return upToBefore(records, point.extent.value.record?.value ?? "");
    case undefined:
      break;
  }
  // The validator refuses a point with no extent before the engine is reached,
  // so arriving here is a defect in that guard.
  throw new Error("fork session: a fork point with no extent reached the engine");
}

/** Where a fork's copy of a parent's transcript ends, or why it is not made. */
type ForkEnd =
  | { readonly kind: "ok"; readonly upTo: string | undefined }
  | { readonly kind: "record_absent" | "conversation_emptied" | "transcript_unreadable"; readonly detail: string };

/**
 * The last record the fork carries of the transcript at `parentFile`: where the
 * ask's point says, and for a `whole` point of a parent that was rolled back,
 * the parent's live end (engine/rollback.ts, {@link readLiveChain}), because its
 * transcript may still end on the branch a rollback dropped.
 *
 * A NAMED RECORD IS HELD TO THE SAME RULE: one whose own chain holds a
 * rolled-back prompt lies on a dropped branch, and is refused. A parent's shim
 * of a build before the fork point followed a rollback can name one.
 *
 * A refusal is recorded here, but for a chain engine/rollback.ts could not walk,
 * which records that itself.
 */
function forkEnd(parentFile: string, ask: ForkSessionAsk, asked: Record<string, string>): ForkEnd {
  const context = { ...asked, parent_transcript: parentFile };
  const unread = (read: { readonly kind: "no_transcript" } | { readonly kind: "unreadable"; readonly detail: string }): ForkEnd => {
    if (read.kind === "unreadable") return { kind: "transcript_unreadable", detail: read.detail };
    const detail = `the transcript at ${parentFile} went away while it was read`;
    LOGGER.error({ ...context, cause: detail }, "the fork was refused: the parent transcript went away while its rollbacks were read");
    return { kind: "transcript_unreadable", detail };
  };
  if (ask.point.extent.case !== "whole" || ask.rolledBackPromptUuids.size === 0) {
    const upTo = resolveUpTo(forkableRecords(parentFile), ask.point);
    if (upTo.kind === "absent") {
      LOGGER.error({ ...context, cause: upTo.detail }, "the fork was refused: the fork point is not in the parent transcript");
      return { kind: "record_absent", detail: upTo.detail };
    }
    if (upTo.upTo === undefined || ask.rolledBackPromptUuids.size === 0) return upTo;
    const named = createTranscriptIndex(parentFile).read(upTo.upTo);
    if (named.kind !== "ok") return unread(named);
    const passed = liveEnd(named.transcript, ask.rolledBackPromptUuids);
    if (passed.kind === "whole") return upTo;
    const detail = `the fork point's record ${upTo.upTo} is on a branch a rollback dropped (prompt ${passed.promptUuid})`;
    LOGGER.error({ ...context, cause: detail }, "the fork was refused: the fork point is on a branch a rollback dropped");
    return { kind: "record_absent", detail };
  }
  const read = readLiveChain(createTranscriptIndex(parentFile), ask.rolledBackPromptUuids);
  if (read.kind !== "ok") return unread(read);
  switch (read.end.kind) {
    case "whole":
      return { kind: "ok", upTo: undefined };
    case "cut":
      LOGGER.info(
        { ...context, prompt_uuid: read.end.promptUuid, up_to: read.end.forkPoint },
        "the fork ends at the parent's rollback: its transcript still ends on the branch the rollback dropped",
      );
      return { kind: "ok", upTo: read.end.forkPoint };
    case "empty": {
      const detail = `the parent was rolled back to before its first turn (prompt ${read.end.promptUuid} opens its transcript)`;
      LOGGER.error({ ...context, cause: detail }, "the fork was refused: the parent was rolled back to empty");
      return { kind: "conversation_emptied", detail };
    }
  }
}

/** Make the fork, or answer why not. */
export async function forkSession(deps: ForkSessionDeps, ask: ForkSessionAsk): Promise<ForkSessionOutcome> {
  const context = {
    parent_vendor_session_id: ask.parentVendorSessionId,
    parent_workspace_dir: ask.parentWorkspaceDir,
    parent_account_root: ask.parentAccountRoot,
    point: ask.point.extent.case ?? "",
  };
  const parentFile = transcriptPath(ask.parentAccountRoot, ask.parentWorkspaceDir, ask.parentVendorSessionId);
  if (!existsSync(parentFile)) {
    const detail = `no transcript at ${parentFile}`;
    LOGGER.error({ ...context, parent_transcript: parentFile, detail }, "the fork was refused: no parent transcript under the parent's account root");
    return { kind: "unknown_session", detail };
  }
  const end = forkEnd(parentFile, ask, context);
  if (end.kind !== "ok") return end;
  const parentBook = await createAgentIdentityStore(deps.stateDir, workspaceLockKey(ask.parentWorkspaceDir)).read();
  if (parentBook === undefined) {
    const detail = `no persisted identity for ${ask.parentWorkspaceDir}`;
    LOGGER.error({ ...context, detail }, "the fork was refused: the parent workspace has no persisted book identity");
    return { kind: "parent_book_unknown", detail };
  }
  let imported: ParentImport | undefined;
  if (path.resolve(ask.parentAccountRoot) !== path.resolve(deps.configDir)) {
    const made = importParent(ask.parentAccountRoot, deps.configDir, ask.parentWorkspaceDir, ask.parentVendorSessionId);
    if (made.kind === "failed") {
      LOGGER.error(
        { ...context, source: made.source, destination: made.destination, cause: made.cause },
        "the fork was refused: the parent transcript could not be imported into this account root",
      );
      return { kind: "import_failed", detail: `import ${made.source} into ${made.destination}: ${made.cause}` };
    }
    imported = made.import;
    LOGGER.info(
      { ...context, source: parentFile, destination: imported.transcript, session_dir_imported: imported.sessionDir !== undefined },
      "imported the parent transcript from its account root into this one for the fork",
    );
  }
  try {
    return await forkImported(deps, ask, context, end.upTo, parentBook);
  } finally {
    if (imported !== undefined) removeImport(imported, context);
  }
}

/** Ask the vendor for the fork and file it under this shim's directory. */
async function forkImported(
  deps: ForkSessionDeps,
  ask: ForkSessionAsk,
  context: Record<string, string>,
  upTo: string | undefined,
  parentBook: string,
): Promise<ForkSessionOutcome> {
  let forkedId: string;
  try {
    forkedId = await deps.forkVendorSession({
      parentSessionId: ask.parentVendorSessionId,
      parentDir: ask.parentWorkspaceDir,
      ...(upTo === undefined ? {} : { upToMessageId: upTo }),
    });
  } catch (err) {
    const detail = err instanceof Error ? err.message : String(err);
    LOGGER.error({ ...context, up_to: upTo ?? "", cause: detail }, "the fork was refused: the vendor's fork failed");
    return { kind: "vendor_failed", detail };
  }
  const written = transcriptPath(deps.configDir, ask.parentWorkspaceDir, forkedId);
  const filed = transcriptPath(deps.configDir, deps.cwd, forkedId);
  if (written !== filed) {
    // The vendor answered an id whose file it did not write: an invariant of
    // its fork, so it fails loudly rather than resuming nothing.
    if (!existsSync(written)) throw new Error(`fork session: the vendor answered ${forkedId} but wrote no ${written}`);
    mkdirSync(path.dirname(filed), { recursive: true });
    renameSync(written, filed);
  }
  const remapped = repairForkedTranscript(filed);
  LOGGER.info(
    { ...context, up_to: upTo ?? "", vendor_session_id: forkedId, parent_book: parentBook, transcript: filed, boundary_references_remapped: remapped },
    "forked the parent conversation through the vendor and filed it under this workspace",
  );
  return { kind: "forked", vendorSessionId: forkedId, parentBook };
}

/**
 * What one import wrote into this shim's account root, so exactly that is
 * removed once the fork is filed.
 */
interface ParentImport {
  /** The copied transcript. */
  readonly transcript: string;
  /** The copied sibling session directory. Absent: the parent has none. */
  readonly sessionDir?: string;
  /** The project directory the import created. Absent: it already existed. */
  readonly createdProjectDir?: string;
}

/** What became of one import. THE KIND IS THE OUTCOME. */
type ParentImportOutcome =
  | { readonly kind: "imported"; readonly import: ParentImport }
  | { readonly kind: "failed"; readonly source: string; readonly destination: string; readonly cause: string };

/**
 * Copy the parent's transcript, and its sibling session directory when it has
 * one, from `sourceRoot` into `destinationRoot` under the same project.
 *
 * A DESTINATION THAT EXISTS IS REFUSED, never overwritten: it is a file this
 * import did not write. A copy that fails part-way removes what it wrote, so a
 * failed import leaves the destination root as it was.
 */
export function importParent(sourceRoot: string, destinationRoot: string, parentDir: string, vendorSessionId: string): ParentImportOutcome {
  const source = transcriptPath(sourceRoot, parentDir, vendorSessionId);
  const destination = transcriptPath(destinationRoot, parentDir, vendorSessionId);
  const sourceDir = sessionDirOf(source);
  const destinationDir = sessionDirOf(destination);
  for (const taken of [destination, destinationDir]) {
    if (existsSync(taken)) return { kind: "failed", source, destination, cause: `${taken} already exists` };
  }
  const projectDir = path.dirname(destination);
  const createdProjectDir = existsSync(projectDir) ? undefined : projectDir;
  const hasSessionDir = existsSync(sourceDir) && statSync(sourceDir).isDirectory();
  try {
    mkdirSync(projectDir, { recursive: true });
    copyFileSync(source, destination, fsConstants.COPYFILE_EXCL);
    if (hasSessionDir) cpSync(sourceDir, destinationDir, { recursive: true, errorOnExist: true, force: false });
  } catch (err) {
    rmSync(destination, { force: true });
    rmSync(destinationDir, { recursive: true, force: true });
    if (createdProjectDir !== undefined) rmSync(createdProjectDir, { recursive: true, force: true });
    return { kind: "failed", source, destination, cause: err instanceof Error ? err.message : String(err) };
  }
  return {
    kind: "imported",
    import: {
      transcript: destination,
      ...(hasSessionDir ? { sessionDir: destinationDir } : {}),
      ...(createdProjectDir === undefined ? {} : { createdProjectDir }),
    },
  };
}

/**
 * Remove what an import wrote. A copy that cannot be removed fails hard: it is
 * the stale snapshot the removal exists to prevent.
 */
export function removeImport(imported: ParentImport, context: Record<string, string>): void {
  try {
    rmSync(imported.transcript);
    if (imported.sessionDir !== undefined) rmSync(imported.sessionDir, { recursive: true });
    // The vendor files the fork beside the copy, and it is moved out before
    // this runs, so a project directory the import created is empty again.
    if (imported.createdProjectDir !== undefined && readdirSync(imported.createdProjectDir).length === 0) {
      rmdirSync(imported.createdProjectDir);
    }
  } catch (err) {
    const cause = err instanceof Error ? err.message : String(err);
    LOGGER.error(
      { ...context, destination: imported.transcript, session_dir: imported.sessionDir ?? "", cause },
      "the imported parent transcript could not be removed after the fork",
    );
    throw new Error(`fork session: remove the imported parent transcript ${imported.transcript}: ${cause}`, { cause: err });
  }
  LOGGER.info({ ...context, destination: imported.transcript }, "removed the imported parent transcript after the fork");
}

/**
 * Point a forked transcript's compaction boundaries at the forked records,
 * rewriting the file in place; answers how many references were remapped.
 *
 * THE VENDOR'S FORK GIVES EVERY RECORD A NEW UUID (`forkedFrom.messageUuid`
 * names the parent record it was copied from) but copies each
 * `compact_boundary`'s `compactMetadata` whole, so its preserved segment and
 * preserved messages -- the tail of the conversation a resumed session
 * re-attaches after the summary -- still name the PARENT's uuids. Nothing in
 * the fork answers to them, so the fork's first request left that tail out:
 * its history differed from the parent's right after the summary, every cache
 * breakpoint after the system prompt missed, and the server dropped every
 * thinking block as `prefix_mismatch` (measured 2026-10-14: a 600k-token fork
 * read 28,550 from the cache; the same fork with the boundaries remapped read
 * 769,496 and wrote 10,020).
 *
 * ONLY THE BOUNDARY LINES ARE REWRITTEN; every other line keeps its bytes, so
 * nothing the request carries changes but the boundaries the vendor reads.
 */
export function repairForkedTranscript(file: string): number {
  const forkedOf = new Map<string, string>();
  const boundaries: { readonly start: number; readonly end: number; readonly record: Record<string, unknown> }[] = [];
  // EVERY LINE IS PARSED, and one that is not JSON fails the fork: the vendor
  // has just written the file whole. None is kept but the boundaries, since a
  // forked transcript of 202 MB held whole took this step to 1.2 GB
  // (measured 2026-12-23).
  readLinesFromStart(file, (line, start, end) => {
    if (line.trim() === "") return;
    const record = JSON.parse(line) as Record<string, unknown> | null;
    if (record === null) return;
    const from = record["forkedFrom"] as { messageUuid?: unknown } | undefined;
    if (typeof from?.messageUuid === "string" && typeof record["uuid"] === "string") forkedOf.set(from.messageUuid, record["uuid"]);
    if (record["type"] === "system" && record["subtype"] === "compact_boundary" && record["compactMetadata"] !== undefined) {
      boundaries.push({ start, end, record });
    }
  });
  let remapped = 0;
  // A reference naming no forked record (one the fork did not copy) is left as it is.
  const remap = (value: unknown): unknown => {
    if (typeof value === "string") {
      const forked = forkedOf.get(value);
      if (forked === undefined) return value;
      remapped++;
      return forked;
    }
    if (Array.isArray(value)) return value.map(remap);
    if (value !== null && typeof value === "object") {
      return Object.fromEntries(Object.entries(value).map(([key, inner]) => [key, remap(inner)]));
    }
    return value;
  };
  const rewritten: ReplacedLine[] = [];
  for (const { start, end, record } of boundaries) {
    const before = remapped;
    const compactMetadata = remap(record["compactMetadata"]);
    if (remapped > before) rewritten.push({ start, end, text: JSON.stringify({ ...record, compactMetadata }) });
  }
  // A new fork has never been backed up.
  if (rewritten.length > 0) replaceLines(file, rewritten);
  return remapped;
}
