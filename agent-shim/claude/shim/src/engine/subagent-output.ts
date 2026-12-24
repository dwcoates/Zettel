/**
 * engine/subagent-output.ts — what each subagent's calls wrote, read off the
 * vendor's transcript of the subagent for the spend ledger.
 *
 * WHY A FILE IS READ FOR THIS. The SDK forwards a subagent's assistant messages
 * but none of its stream events, and an assistant message states only the usage
 * its response opened with (engine/vendor-spend.ts). The vendor's transcript of
 * the subagent holds the same messages under the same ids with the final usage.
 *
 * A FILE IS READ FORWARD, ONCE. The vendor only appends to it, so each read
 * starts where the last one ended, at the first byte of a line not yet whole.
 * A call the ledger never counted (one an earlier run of a resumed subagent
 * made) is skipped there, so where a run begins in the file never matters.
 *
 * NOTHING WAITS ON A READ. It runs beside the message loop. An agent is read
 * when its task reports progress or an end, and once more at the next turn's
 * result, so a line the vendor had not flushed at one read is taken by a later
 * one, and an agent that ended is not read forever.
 */
import { open } from "node:fs/promises";
import path from "node:path";
import { bindLog } from "../log.js";
import { sessionDirOf } from "./transcript-rewrite.js";
import { isTokenCount, type VendorSpendLedger } from "./vendor-spend.js";

const LOGGER = bindLog("shim.engine.subagent-output", {
  component: "shim-subagent-output",
  operation: "shim.engine.subagent_output",
});

/** How much of a transcript one read takes into memory at a time. */
const CHUNK_BYTES = 256 * 1024;

const NEWLINE = 0x0a;

/** The vendor's transcript of the subagent its task AGENTTASKID runs, beside its session's TRANSCRIPT. */
export function subagentTranscriptPath(transcript: string, agentTaskId: string): string {
  return path.join(sessionDirOf(transcript), "subagents", `agent-${agentTaskId}.jsonl`);
}

/** One subagent's transcript and how far it was read. */
export interface Followed {
  readonly file: string;
  /** The first byte not yet read as part of a whole line. */
  offset: number;
  /** Its task said something since the last turn's result, so that result reads it again. */
  due: boolean;
}

/** Read each subagent's final output counts into LEDGER. */
export class SubagentOutput {
  private followed = new Map<string, Followed>();
  /** The read each agent has running; a read asked for meanwhile runs after it. */
  private readonly reads = new Map<string, Promise<void>>();

  constructor(private readonly ledger: VendorSpendLedger) {}

  /**
   * Follow what MESSAGE says of a subagent: its start names its transcript,
   * beside TRANSCRIPT, and its progress, its end and a turn's result are when
   * calls of it may have ended.
   */
  note(message: { readonly type?: unknown; readonly subtype?: unknown; readonly task_id?: unknown; readonly task_type?: unknown }, transcript: () => string): void {
    if (message.type === "result") {
      for (const [taskId, followed] of this.followed) {
        if (!followed.due) continue;
        followed.due = false;
        this.read(taskId, followed);
      }
      return;
    }
    if (message.type !== "system" || typeof message.task_id !== "string") return;
    const known = this.followed.get(message.task_id);
    switch (message.subtype) {
      case "task_started":
        // A RESUMED SUBAGENT keeps its file, and so its place in it.
        if (message.task_type !== "local_agent") return;
        if (known !== undefined) known.due = true;
        else this.followed.set(message.task_id, { file: subagentTranscriptPath(transcript(), message.task_id), offset: 0, due: true });
        return;
      case "task_progress":
      case "task_updated":
      case "task_notification":
        if (known === undefined) return;
        known.due = true;
        this.read(message.task_id, known);
        return;
      default:
        return;
    }
  }

  /** Every read asked for so far, ended. */
  async settled(): Promise<void> {
    while (this.reads.size > 0) await Promise.all(this.reads.values());
  }

  /** The state a detaching shim hands over (engine/carry.ts). */
  carry() {
    return { followed: this.followed };
  }

  /**
   * Take over the state {@link carry} answered in the shim before this one. A
   * read running at the cut carried the place it began at, so its lines are
   * read again here, which counts nothing twice.
   */
  adopt(carried: ReturnType<SubagentOutput["carry"]>): void {
    this.followed = carried.followed;
  }

  private read(taskId: string, followed: Followed): void {
    const next = (this.reads.get(taskId) ?? Promise.resolve())
      .then(() => this.readOn(followed))
      .catch((err: unknown) => {
        LOGGER.error(
          { task_id: taskId, transcript: followed.file, offset: followed.offset, cause: err instanceof Error ? err.message : String(err) },
          "a subagent's transcript could not be read; its calls keep the output they opened with until the next read",
        );
      })
      .then(() => {
        if (this.reads.get(taskId) === next) this.reads.delete(taskId);
      });
    this.reads.set(taskId, next);
  }

  /** Read FOLLOWED from where it stands to its last whole line. */
  private async readOn(followed: Followed): Promise<void> {
    let file;
    try {
      file = await open(followed.file, "r");
    } catch (err) {
      // THE VENDOR CREATES THE FILE WITH ITS FIRST LINE, which can follow the
      // task's first messages; the next read finds it.
      if ((err as NodeJS.ErrnoException).code !== "ENOENT") throw err;
      LOGGER.debug({ transcript: followed.file }, "a subagent's transcript is not written yet");
      return;
    }
    try {
      let settled = 0;
      let rest: Buffer = Buffer.alloc(0);
      let at = followed.offset;
      for (;;) {
        const chunk = Buffer.allocUnsafe(CHUNK_BYTES);
        const { bytesRead } = await file.read(chunk, 0, CHUNK_BYTES, at);
        if (bytesRead === 0) break;
        at += bytesRead;
        const held = Buffer.concat([rest, chunk.subarray(0, bytesRead)]);
        const end = held.lastIndexOf(NEWLINE) + 1;
        for (const line of held.subarray(0, end).toString("utf8").split("\n")) {
          if (this.settle(line, followed.file)) settled += 1;
        }
        rest = held.subarray(end);
        followed.offset = at - rest.length;
      }
      if (settled > 0) LOGGER.debug({ transcript: followed.file, calls: settled, offset: followed.offset }, "read what a subagent's calls wrote");
    } finally {
      await file.close();
    }
  }

  /** Settle the call LINE records, when it records one that ended; whether the ledger knew it. */
  private settle(line: string, file: string): boolean {
    // MOST LINES ARE TOOL RESULTS, and some are megabytes: only a line that can
    // state an output is parsed.
    if (!line.includes('"output_tokens"')) return false;
    let record: { type?: unknown; message?: { id?: unknown; stop_reason?: unknown; usage?: { output_tokens?: unknown } } };
    try {
      record = JSON.parse(line) as typeof record;
    } catch (err) {
      LOGGER.error({ transcript: file, cause: err instanceof Error ? err.message : String(err) }, "a whole line of a subagent's transcript is not JSON; it is passed over");
      return false;
    }
    const message = record.message;
    // A RESPONSE THAT NEVER ENDED STATES NO STOP REASON, and its usage is the
    // one it opened with.
    if (record.type !== "assistant" || typeof message?.id !== "string" || typeof message.stop_reason !== "string") return false;
    const output = message.usage?.output_tokens;
    return isTokenCount(output) && this.ledger.settleOutput(message.id, output);
  }
}
