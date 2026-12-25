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
 * What it states of a call whose message this shim has not handled yet waits in
 * the ledger for that message, so neither the file nor the message loop has to
 * be ahead of the other.
 *
 * NOTHING WAITS ON A READ. It runs beside the message loop. An agent is read
 * when its task reports progress or an end, and at each turn's result until one
 * such read succeeds, so a line the vendor had not flushed at one read is taken
 * by a later one, and an agent that ended is not read again once its transcript
 * was.
 */
import * as fs from "node:fs/promises";
import path from "node:path";
import { isAgentTaskType } from "../convert/detached.js";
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
  /** How many times its task said something. */
  said: number;
  /** What {@link said} was at the last read a turn's result asked for that succeeded. */
  taken: number;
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
      this.readDue();
      return;
    }
    if (message.type !== "system" || typeof message.task_id !== "string") return;
    const known = this.followed.get(message.task_id);
    switch (message.subtype) {
      case "task_started":
        // A RESUMED SUBAGENT keeps its file, and so its place in it.
        if (!isAgentTaskType(typeof message.task_type === "string" ? message.task_type : undefined)) return;
        if (known !== undefined) known.said += 1;
        else this.followed.set(message.task_id, { file: subagentTranscriptPath(transcript(), message.task_id), offset: 0, said: 1, taken: 0 });
        return;
      case "task_progress":
      case "task_updated":
      case "task_notification":
        if (known === undefined) return;
        known.said += 1;
        this.read(message.task_id, known, known.taken);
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
   * read running at the cut had not taken what it was asked for, so it is asked
   * for again here, from the place it had reached.
   */
  adopt(carried: ReturnType<SubagentOutput["carry"]>): void {
    this.followed = carried.followed;
    this.readDue();
  }

  /** Read every agent whose task said something no such read has taken. */
  private readDue(): void {
    for (const [taskId, followed] of this.followed) {
      if (followed.said !== followed.taken) this.read(taskId, followed, followed.said);
    }
  }

  /** Read FOLLOWED behind any read of it already running, and note it took what its task had said by TAKES. */
  private read(taskId: string, followed: Followed, takes: number): void {
    const next = (this.reads.get(taskId) ?? Promise.resolve())
      .then(async () => {
        if (await this.readOn(followed)) followed.taken = Math.max(followed.taken, takes);
      })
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

  /** Read FOLLOWED from where it stands to its last whole line; whether the vendor has written it at all. */
  private async readOn(followed: Followed): Promise<boolean> {
    let file;
    try {
      file = await fs.open(followed.file, "r");
    } catch (err) {
      // THE VENDOR CREATES THE FILE WITH ITS FIRST LINE, which can follow the
      // task's first messages; the next read finds it.
      if ((err as NodeJS.ErrnoException).code !== "ENOENT") throw err;
      LOGGER.debug({ transcript: followed.file }, "a subagent's transcript is not written yet");
      return false;
    }
    try {
      const ended = new Set<string>();
      const open = new Set<string>();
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
          this.settle(line, followed.file, ended, open);
        }
        rest = held.subarray(end);
        followed.offset = at - rest.length;
      }
      if (ended.size > 0) LOGGER.debug({ transcript: followed.file, calls: ended.size, offset: followed.offset }, "read what a subagent's calls wrote");
      const unended = [...open].filter((id) => !ended.has(id)).length;
      // AN INTERRUPTED CALL IS ONE OF THESE. Many of them mean the vendor's CLI
      // stopped writing what its calls wrote, as builds before 2.1.311 often did.
      if (unended > 0) LOGGER.info({ transcript: followed.file, calls: unended }, "a subagent's transcript states no end of some calls yet; until it does they keep the output they opened with");
      return true;
    } finally {
      await file.close();
    }
  }

  /** Settle the call LINE records, when it records one that ended, and note its id in ENDED, or in OPEN for one that did not. */
  private settle(line: string, file: string, ended: Set<string>, open: Set<string>): void {
    // MOST LINES ARE TOOL RESULTS, and some are megabytes: only a line that can
    // state an output is parsed.
    if (!line.includes('"output_tokens"')) return;
    let record: { type?: unknown; message?: { id?: unknown; stop_reason?: unknown; usage?: { output_tokens?: unknown } } };
    try {
      record = JSON.parse(line) as typeof record;
    } catch (err) {
      LOGGER.error({ transcript: file, cause: err instanceof Error ? err.message : String(err) }, "a whole line of a subagent's transcript is not JSON; it is passed over");
      return;
    }
    const message = record.message;
    // A RESPONSE THAT NEVER ENDED STATES NO STOP REASON, and its usage is the
    // one it opened with.
    if (record.type !== "assistant" || typeof message?.id !== "string") return;
    const output = message.usage?.output_tokens;
    if (typeof message.stop_reason !== "string" || !isTokenCount(output)) {
      open.add(message.id);
      return;
    }
    ended.add(message.id);
    this.ledger.settleOutput(message.id, output);
  }
}
