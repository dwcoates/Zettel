/**
 * The one-copy transcript backup.
 *
 * WHAT THIS GUARDS: that a copy of the one unregenerable artifact exists, that
 * it is ONE appended copy per conversation, that damage to the transcript
 * never reaches the copy, and that making it can never cost a turn.
 */
import { appendFileSync, chmodSync, copyFileSync, existsSync, mkdirSync, mkdtempSync, readdirSync, readFileSync, renameSync, rmSync, statSync, truncateSync, utimesSync, writeFileSync } from "node:fs";
import os from "node:os";
import path from "node:path";
import { describe, expect, it, vi } from "vitest";
import {
  backupDir,
  backupName,
  comparedPath,
  isLegacyCopy,
  mirrorTranscript,
  type MirrorMemory,
  removeLegacyCopies,
  type TranscriptBackup,
  TranscriptBackups,
} from "../../src/engine/backup.js";

function scratch(): string {
  return mkdtempSync(path.join(os.tmpdir(), "shim-backup-"));
}

function transcript(contents = "one line\n"): string {
  const dir = scratch();
  const file = path.join(dir, "session.jsonl");
  writeFileSync(file, contents, "utf8");
  return file;
}

const WORKSPACE = "abc12345";

interface Record {
  readonly level: string;
  readonly [field: string]: unknown;
}

/** The records this module wrote while `act` ran, read off the stderr mirror, each its level beside its context fields. */
function recordsOf(act: () => void): Record[] {
  const written: string[] = [];
  const terminal = vi.spyOn(process.stderr, "write").mockImplementation((chunk) => {
    written.push(String(chunk));
    return true;
  });
  try {
    act();
  } finally {
    terminal.mockRestore();
  }
  return written.flatMap((line) => {
    try {
      const parsed = JSON.parse(line) as { level: string; context?: { [field: string]: unknown } };
      return [{ ...parsed.context, level: parsed.level }];
    } catch {
      return [];
    }
  });
}

function backupOf(state: string, id = "v-1"): string {
  return path.join(backupDir(state, WORKSPACE), backupName(id));
}

function back(file: string, state: string, id = "v-1"): void {
  new TranscriptBackups(() => 0).take({ transcript: file, stateDir: state, workspaceKey: WORKSPACE, vendorSessionId: id });
}

describe("the backup name", () => {
  it("is the conversation alone, so a conversation has exactly one file", () => {
    expect(backupName("v-1")).toBe("v-1.jsonl");
  });
});

describe("mirroring a transcript", () => {
  it("copies the whole transcript when there is no backup yet", () => {
    const file = transcript("a\nb\n");
    const target = path.join(scratch(), "copy.jsonl");

    const outcome = mirrorTranscript(file, target);

    expect([outcome, readFileSync(target, "utf8")]).toEqual([{ kind: "mirrored", appended: 4, bytes: 4 }, "a\nb\n"]);
  });

  it("appends only what the transcript grew by", () => {
    const file = transcript("a\n");
    const target = path.join(scratch(), "copy.jsonl");
    mirrorTranscript(file, target);
    appendFileSync(file, "b\n");

    const outcome = mirrorTranscript(file, target);

    expect([outcome, readFileSync(target, "utf8")]).toEqual([{ kind: "mirrored", appended: 2, bytes: 4 }, "a\nb\n"]);
  });

  it("appends nothing when the transcript has not changed", () => {
    const file = transcript("a\n");
    const target = path.join(scratch(), "copy.jsonl");
    mirrorTranscript(file, target);

    expect(mirrorTranscript(file, target)).toEqual({ kind: "mirrored", appended: 0, bytes: 2 });
  });

  it("leaves the backup untouched when the transcript SHRANK", () => {
    const file = transcript("a\nb\n");
    const target = path.join(scratch(), "copy.jsonl");
    mirrorTranscript(file, target);
    writeFileSync(file, "a\n");

    const outcome = mirrorTranscript(file, target);

    expect([outcome, readFileSync(target, "utf8")]).toEqual([
      { kind: "diverged", at: 2, transcriptBytes: 2, backupBytes: 4 },
      "a\nb\n",
    ]);
  });

  it("leaves the backup untouched when bytes it holds CHANGED, naming the first changed offset", () => {
    const file = transcript("abc\n");
    const target = path.join(scratch(), "copy.jsonl");
    mirrorTranscript(file, target);
    writeFileSync(file, "abX\nmore\n");

    const outcome = mirrorTranscript(file, target);

    expect([outcome, readFileSync(target, "utf8")]).toEqual([
      { kind: "diverged", at: 2, transcriptBytes: 9, backupBytes: 4 },
      "abc\n",
    ]);
  });

  it("compares and appends across chunk boundaries byte for byte", () => {
    // Larger than one 1MiB step, so both loops run more than once.
    const head = "x".repeat((1 << 20) + 7);
    const file = transcript(head);
    const target = path.join(scratch(), "copy.jsonl");
    mirrorTranscript(file, target);
    appendFileSync(file, "y".repeat((1 << 20) + 3));

    mirrorTranscript(file, target);

    expect(readFileSync(target).equals(readFileSync(file))).toBe(true);
  });

  it("throws, naming the transcript, when the transcript does not exist", () => {
    const missing = path.join(scratch(), "missing.jsonl");

    let thrown: NodeJS.ErrnoException | undefined;
    try {
      mirrorTranscript(missing, path.join(scratch(), "copy.jsonl"));
    } catch (err) {
      thrown = err as NodeJS.ErrnoException;
    }

    expect([thrown?.code, thrown?.path]).toEqual(["ENOENT", missing]);
  });
});

describe("mirroring a transcript again, by what the last step compared", () => {
  /** Longer than the end a later step compares. */
  const EARLY = "e".repeat(2 * (1 << 20));
  const LINES = `first\n${EARLY}\nlast\n`;

  /** A transcript of LINES mirrored in STEPS steps, and what the last one remembers. */
  function mirrored(steps = 2): { file: string; target: string; memory: MirrorMemory } {
    const file = transcript(LINES);
    const target = path.join(scratch(), "copy.jsonl");
    const memory: MirrorMemory = {};
    // The first step appends the whole, and the second compares it: from then
    // on a step compares the end alone.
    for (let step = 0; step < steps; step++) mirrorTranscript(file, target, memory);
    return { file, target, memory };
  }

  it("appends what the transcript grew by, time after time", () => {
    const { file, target, memory } = mirrored();
    appendFileSync(file, "more\n");
    mirrorTranscript(file, target, memory);
    appendFileSync(file, "again\n");

    const outcome = mirrorTranscript(file, target, memory);

    expect(outcome).toEqual({ kind: "mirrored", appended: 6, bytes: LINES.length + 11 });
    expect(readFileSync(target, "utf8") === `${LINES}more\nagain\n`).toBe(true);
  });

  it.each([
    ["a line far before the end was removed", (file: string) => writeFileSync(file, `${EARLY}\nlast\nmore than was removed\n`), 0],
    ["a line far before the end was added", (file: string) => writeFileSync(file, `first\nadded\n${EARLY}\nlast\n`), 6],
    ["bytes in the end changed", (file: string) => writeFileSync(file, `first\n${EARLY}\nLast\n`), LINES.length - 5],
    ["it was cut and grew past the copy again", (file: string) => writeFileSync(file, `first\n${EARLY}\nother, and longer\n`), LINES.length - 5],
  ])("leaves the copy and names the first changed offset when %s", (_name, change, at) => {
    const { file, target, memory } = mirrored();
    change(file);

    const outcome = mirrorTranscript(file, target, memory);

    expect(outcome).toMatchObject({ kind: "diverged", at });
    expect(readFileSync(target, "utf8") === LINES).toBe(true);
  });

  /** The same length, changed only where a later step does not look. */
  const CHANGED = `FIRST\n${EARLY}\nlast\n`;
  const replace = (file: string, text: string): void => {
    writeFileSync(`${file}.next`, text);
    renameSync(`${file}.next`, file);
  };

  it.each([
    ["the transcript is another file", (file: string) => replace(file, CHANGED)],
    ["the copy is another file", (_file: string, target: string) => replace(target, CHANGED)],
    ["the copy grew without this shim", (file: string, target: string) => {
      writeFileSync(file, `${CHANGED}more\n`);
      appendFileSync(target, "more\n");
    }],
    ["the last step found them out of step", (file: string, target: string, memory: MirrorMemory) => {
      writeFileSync(file, "short\n");
      mirrorTranscript(file, target, memory);
      writeFileSync(file, CHANGED);
    }],
    ["the last step failed", (file: string, target: string, memory: MirrorMemory) => {
      expect(() => mirrorTranscript(`${file}.gone`, target, memory)).toThrow(/ENOENT/);
      writeFileSync(file, CHANGED);
    }],
  ])("compares the whole again when %s", (_name, change) => {
    const { file, target, memory } = mirrored();
    change(file, target, memory);

    expect(mirrorTranscript(file, target, memory)).toMatchObject({ kind: "diverged", at: 0 });
  });

  it("compares the end alone once the whole was compared, so the copy keeps the bytes an early edit replaced", () => {
    const { file, target, memory } = mirrored();
    writeFileSync(file, CHANGED);

    expect([mirrorTranscript(file, target, memory), readFileSync(target, "utf8") === LINES]).toEqual([{ kind: "mirrored", appended: 0, bytes: LINES.length }, true]);
  });

  it("compares the last megabyte to its very first byte", () => {
    const edge = (at: number): unknown => {
      const { file, target, memory } = mirrored();
      writeFileSync(file, `${LINES.slice(0, at)}#${LINES.slice(at + 1)}`);
      return mirrorTranscript(file, target, memory);
    };
    const first = LINES.length - (1 << 20);

    expect([edge(first), edge(first - 1)]).toEqual([
      expect.objectContaining({ kind: "diverged", at: first }),
      expect.objectContaining({ kind: "mirrored" }),
    ]);
  });

  it("compares every byte the last step appended, however far from the end", () => {
    // A transcript rewritten WHILE it is copied leaves mixed bytes in the copy,
    // which only comparing what was appended can find.
    const { file, target, memory } = mirrored(1);
    writeFileSync(file, CHANGED);

    expect(mirrorTranscript(file, target, memory)).toMatchObject({ kind: "diverged", at: 0 });
  });

  it("compares the whole again after another conversation was backed up", () => {
    const { file, target, memory } = mirrored();
    mirrorTranscript(transcript("another\n"), path.join(scratch(), "other.jsonl"), memory);
    writeFileSync(file, CHANGED);

    expect(mirrorTranscript(file, target, memory)).toMatchObject({ kind: "diverged", at: 0 });
  });

  it("compares the whole at a shim's first backup, which finds a change no length shows", () => {
    const { file, target } = mirrored();
    writeFileSync(file, CHANGED);

    expect(mirrorTranscript(file, target, {})).toMatchObject({ kind: "diverged", at: 0 });
  });

  it("compares the whole again when the copy was written back to the same length", () => {
    const { file, target, memory } = mirrored();
    writeFileSync(target, CHANGED);

    expect(mirrorTranscript(file, target, memory)).toMatchObject({ kind: "diverged", at: 0 });
  });

  const DAY = 24 * 60 * 60 * 1000;

  it.each([
    ["the end alone just before a day has passed", DAY - 1, "mirrored"],
    ["the whole once a day has passed", DAY, "diverged"],
    ["the whole when the clock went back", -1, "diverged"],
  ])("compares %s since the whole was compared", (_name, afterMs, kind) => {
    const file = transcript(LINES);
    const target = path.join(scratch(), "copy.jsonl");
    const memory: MirrorMemory = {};
    const at = 5 * DAY;
    mirrorTranscript(file, target, memory, at);
    // A step that compares the end alone does not put the day off.
    mirrorTranscript(file, target, memory, at);
    writeFileSync(file, CHANGED);

    expect(mirrorTranscript(file, target, memory, at + afterMs).kind).toBe(kind);
  });

  it("counts the bytes each step compared", () => {
    const { file, target, memory } = mirrored(1);
    const compared = [memory.comparedBytes];
    // What the first step appended is compared whole by the second.
    for (let step = 0; step < 2; step++) {
      mirrorTranscript(file, target, memory);
      compared.push(memory.comparedBytes);
    }

    expect(compared).toEqual([0, LINES.length, 1 << 20]);
  });
});

describe("going on from what the last shim compared", () => {
  /** Longer than the end a later step compares, so only comparing the whole reads its first byte. */
  const LINES = `first\n${"e".repeat(2 * (1 << 20))}\nlast\n`;

  interface Conversation {
    readonly backup: TranscriptBackup;
    /** The conversation's copy, and the record beside it. */
    readonly copy: string;
    readonly record: string;
  }

  /** A conversation one shim backed up at two turn ends, whose vendor then wrote its last line and exited. */
  function stoodDown(): Conversation {
    const backup = { transcript: transcript(LINES), stateDir: scratch(), workspaceKey: WORKSPACE, vendorSessionId: "v-1" };
    const shim = new TranscriptBackups(() => 0);
    shim.take(backup);
    shim.take(backup);
    appendFileSync(backup.transcript, "cost\n");
    shim.takeLast(backup);
    return { backup, copy: backupOf(backup.stateDir), record: comparedPath(backup.stateDir, WORKSPACE, "v-1") };
  }

  /** What the next shim compares at its first turn end, and the levels it recorded on the way. */
  function nextShim({ backup }: Conversation, nowMs = 0): { compared: unknown; levels: string[]; changed: unknown } {
    const records = recordsOf(() => {
      const shim = new TranscriptBackups(() => nowMs);
      shim.recall(backup);
      appendFileSync(backup.transcript, "turn\n");
      shim.take(backup);
    });
    return { compared: records.at(-1)?.compared_bytes, levels: records.map((r) => r.level), changed: records[0]?.changed };
  }

  const WHOLE = LINES.length + "cost\n".length;
  const END = 1 << 20;

  it("compares the end alone when neither file was written since", () => {
    const conversation = stoodDown();

    expect(nextShim(conversation)).toMatchObject({ compared: END, levels: ["info", "info"] });
    expect(readFileSync(conversation.copy, "utf8") === `${LINES}cost\nturn\n`).toBe(true);
  });

  it("goes on through shim after shim, until a day has passed since the whole was compared", () => {
    const { backup } = stoodDown();
    const day = 24 * 60 * 60 * 1000;

    const compared = [day - 2, day - 1, day, day + 1].map((at) => {
      const records = recordsOf(() => {
        const shim = new TranscriptBackups(() => at);
        shim.recall(backup);
        appendFileSync(backup.transcript, "turn\n");
        shim.take(backup);
        shim.takeLast(backup);
      });
      return records[1]?.compared_bytes;
    });

    expect(compared).toEqual([END, END, WHOLE + 2 * "turn\n".length, END]);
  });

  const inPlace = (file: string): void => {
    writeFileSync(file, readFileSync(file, "utf8").replace("first", "FIRST"));
  };
  /** Set FILE's written time back to what it was before WRITE, as a careful tool does. */
  const keepingItsTime = (file: string, write: (file: string) => void): void => {
    const { atimeMs, mtimeMs } = statSync(file);
    write(file);
    utimesSync(file, atimeMs / 1000, mtimeMs / 1000);
  };
  const replaced = (file: string): void => {
    copyFileSync(file, `${file}.next`);
    renameSync(`${file}.next`, file);
  };

  it.each<[string, (c: Conversation) => void, string[]]>([
    ["the transcript was changed in place", (c) => inPlace(c.backup.transcript), ["transcript"]],
    ["the transcript was changed and its time set back", (c) => keepingItsTime(c.backup.transcript, inPlace), ["transcript"]],
    ["the transcript was replaced", (c) => replaced(c.backup.transcript), ["transcript"]],
    ["the transcript grew", (c) => appendFileSync(c.backup.transcript, "another process\n"), ["transcript"]],
    ["the backup was changed in place", (c) => inPlace(c.copy), ["backup"]],
    ["the backup was replaced", (c) => replaced(c.copy), ["backup"]],
    ["the backup was cut short", (c) => truncateSync(c.copy, 5), ["backup"]],
    ["both were cut short alike", (c) => [c.backup.transcript, c.copy].forEach((file) => truncateSync(file, 5)), ["transcript", "backup"]],
  ])("goes on from nothing when %s", (_name, write, changed) => {
    const conversation = stoodDown();
    write(conversation);

    const next = new TranscriptBackups(() => 0);
    const records = recordsOf(() => next.recall(conversation.backup));

    expect([next.carry().inStep, records]).toEqual([undefined, [expect.objectContaining({ level: "info", changed })]]);
  });

  it("finds a change made between two shims, and keeps the good copy", () => {
    const conversation = stoodDown();
    inPlace(conversation.backup.transcript);

    const { levels } = nextShim(conversation);

    expect([levels, readFileSync(conversation.copy, "utf8") === `${LINES}cost\n`]).toEqual([["info", "warn"], true]);
  });

  it.each<[string, (c: Conversation) => void]>([
    ["the shim before it recorded nothing", (c) => rmSync(c.record)],
    ["the transcript is gone", (c) => rmSync(c.backup.transcript)],
    ["the backup is gone", (c) => rmSync(c.copy)],
  ])("goes on from nothing, and warns of nothing, when %s", (_name, remove) => {
    const conversation = stoodDown();
    remove(conversation);
    const next = new TranscriptBackups(() => 0);

    const records = recordsOf(() => next.recall(conversation.backup));

    expect([next.carry().inStep, records.filter((r) => r.level === "warn")]).toEqual([undefined, []]);
  });

  it.each<[string, (text: string) => string]>([
    ["is not JSON", () => "{"],
    ["is JSON of nothing", () => "{}"],
    ["states a file without its times", (text) => text.replace(/"ctimeNs":"\d+"/, '"ctimeNs":""')],
    ["states more appended than the backup holds", (text) => text.replace(/"appendedFrom":\d+/, `"appendedFrom":${String(WHOLE + 1)}`)],
    ["states a time that is no number", (text) => text.replace(/"wholeAtMs":\d+/, '"wholeAtMs":"0"')],
  ])("warns, and compares the whole, when the record %s", (_name, damage) => {
    const conversation = stoodDown();
    writeFileSync(conversation.record, damage(readFileSync(conversation.record, "utf8")));

    expect(nextShim(conversation)).toMatchObject({ compared: WHOLE, levels: ["warn", "info"] });
  });

  it("leaves no record when this shim never found the two in step", () => {
    const conversation = stoodDown();
    rmSync(conversation.record);
    const shim = new TranscriptBackups(() => 0);

    const records = recordsOf(() => shim.takeLast(conversation.backup));

    expect([records, existsSync(conversation.record)]).toEqual([[], false]);
  });

  it("leaves the record of a damaged transcript unwritten", () => {
    const conversation = stoodDown();
    const shim = new TranscriptBackups(() => 0);
    recordsOf(() => shim.take(conversation.backup));
    rmSync(conversation.record);
    truncateSync(conversation.backup.transcript, 5);

    recordsOf(() => shim.takeLast(conversation.backup));

    expect(existsSync(conversation.record)).toBe(false);
  });

  it("warns, and throws nothing, when the record cannot be written", () => {
    const conversation = stoodDown();
    const directory = path.dirname(conversation.record);
    const shim = new TranscriptBackups(() => 0);
    recordsOf(() => shim.take(conversation.backup));
    chmodSync(directory, 0o500);

    const records = recordsOf(() => shim.takeLast(conversation.backup));
    chmodSync(directory, 0o700);

    expect(records.map((r) => [r.level, r.file])).toEqual([["info", undefined], ["warn", conversation.record]]);
  });

  it("records nothing under a state root that was removed, which stays absent", () => {
    const state = scratch();
    const backup = { transcript: transcript(), stateDir: state, workspaceKey: WORKSPACE, vendorSessionId: "v-1" };
    const shim = new TranscriptBackups(() => 0);
    recordsOf(() => shim.take(backup));
    rmSync(state, { recursive: true });

    const records = recordsOf(() => shim.takeLast(backup));

    // The missing root at error and what it cost at warn, for the backup and then for the record.
    expect(records.map((record) => record.level)).toEqual(["error", "warn", "error", "warn"]);
    expect(existsSync(state)).toBe(false);
  });

  it("keeps the record out of the directory of backups", () => {
    const { backup } = stoodDown();

    expect(readdirSync(backupDir(backup.stateDir, WORKSPACE))).toEqual(["v-1.jsonl"]);
  });

  it("goes on in the shim a session is handed to, which reads no record", () => {
    const conversation = stoodDown();
    const first = new TranscriptBackups(() => 0);
    first.recall(conversation.backup);
    const next = new TranscriptBackups(() => 0);
    next.adopt(structuredClone(first.carry()));
    appendFileSync(conversation.backup.transcript, "turn\n");

    const records = recordsOf(() => next.take(conversation.backup));

    expect(records).toEqual([expect.objectContaining({ level: "info", compared_bytes: END })]);
  });
});

describe("taking a backup", () => {
  it("fails under a state root that was removed, which stays absent", () => {
    const file = transcript();
    const state = scratch();
    rmSync(state, { recursive: true });

    const records = recordsOf(() => back(file, state));

    // The missing root at error, then the backup it cost at warn.
    expect(records.map((record) => record.level)).toEqual(["error", "warn"]);
    expect(existsSync(state)).toBe(false);
  });

  it("remembers what a session's last backup compared, and nothing across sessions that recall nothing", () => {
    // Arrange: a long transcript backed up twice by one session, then edited
    // where only a comparison of the whole looks.
    const state = scratch();
    const long = "e".repeat(2 * (1 << 20));
    const file = transcript(`first\n${long}\n`);
    const session = new TranscriptBackups(() => 0);
    const once = (backups: TranscriptBackups) => (): void =>
      backups.take({ transcript: file, stateDir: state, workspaceKey: WORKSPACE, vendorSessionId: "v-1" });
    recordsOf(once(session));
    recordsOf(once(session));
    writeFileSync(file, `FIRST\n${long}\n`);

    // Act.
    const levels = [session, new TranscriptBackups(() => 0)].map((backups) => recordsOf(once(backups)).map((r) => r.level));

    // Assert.
    expect(levels).toEqual([["info"], ["warn"]]);
  });

  it("writes the transcript's bytes into the workspace's backup directory", () => {
    const state = scratch();
    const file = transcript("hello\n");

    back(file, state);

    expect(readFileSync(backupOf(state), "utf8")).toBe("hello\n");
  });

  it("keeps ONE file per conversation however many turns back it up", () => {
    const state = scratch();
    const file = transcript("t0\n");

    for (let turn = 1; turn <= 5; turn++) {
      appendFileSync(file, `t${String(turn)}\n`);
      back(file, state);
    }

    expect([readdirSync(backupDir(state, WORKSPACE)), readFileSync(backupOf(state), "utf8")]).toEqual([
      ["v-1.jsonl"],
      "t0\nt1\nt2\nt3\nt4\nt5\n",
    ]);
  });

  it("records a backup at info with what it appended", () => {
    const state = scratch();
    const file = transcript("hello\n");

    const records = recordsOf(() => back(file, state));

    expect(records).toEqual([
      expect.objectContaining({ level: "info", appended_bytes: 6, backup_bytes: 6, compared_bytes: 0, vendor_session_id: "v-1" }),
    ]);
  });

  it("WARNS, and keeps the last good copy, when the transcript was damaged", () => {
    // Arrange: a backed-up transcript that then loses its last line.
    const state = scratch();
    const file = transcript("a\nb\n");
    back(file, state);
    writeFileSync(file, "a\n");

    // Act.
    const records = recordsOf(() => back(file, state));

    // Assert: the refusal is a warning carrying where and how the two differ,
    // and the copy still holds the bytes the transcript lost.
    expect([records, readFileSync(backupOf(state), "utf8")]).toEqual([
      [
        expect.objectContaining({
          level: "warn",
          backup: backupOf(state),
          diverged_at: 2,
          transcript_bytes: 2,
          backup_bytes: 4,
        }),
      ],
      "a\nb\n",
    ]);
  });

  it("calls a transcript that was never written nothing to copy, not a failed backup", () => {
    // Arrange: the id a session rotates away from at its very start, which the
    // vendor never wrote a file for.
    const state = scratch();

    // Act.
    const records = recordsOf(() => back(path.join(scratch(), "missing.jsonl"), state));

    // Assert.
    expect([records.map((r) => r.level), existsSync(backupOf(state))]).toEqual([["info"], false]);
  });

  it("still WARNS about a copy that could have been made and was not", () => {
    // Arrange: the source exists; the target's own directory is a file, so the
    // copy fails for a reason nothing here can explain away.
    const state = scratch();
    const file = transcript("hello\n");
    mkdirSync(path.dirname(backupDir(state, WORKSPACE)), { recursive: true });
    writeFileSync(backupDir(state, WORKSPACE), "not a directory", "utf8");

    // Act.
    const records = recordsOf(() => back(file, state));

    // Assert.
    expect([records.map((r) => [r.level, r.transcript]), typeof records[0]?.cause]).toEqual([[["warn", file]], "string"]);
  });

  it("does not throw when the transcript is missing", () => {
    // A copy is worth less than the conversation it copies.
    const state = scratch();

    expect(() => back(path.join(scratch(), "missing.jsonl"), state)).not.toThrow();
  });

  it("removes the conversation's old timestamped whole copies once its one copy exists", () => {
    // Arrange: a workspace that took whole copies before this backup existed,
    // for this conversation and for another.
    const state = scratch();
    const dir = backupDir(state, WORKSPACE);
    mkdirSync(dir, { recursive: true });
    for (const name of ["v-1-1790905009558.jsonl", "v-1-1790905579254.jsonl", "v-2-1790905009558.jsonl"]) {
      writeFileSync(path.join(dir, name), "old\n", "utf8");
    }

    // Act.
    back(transcript("new\n"), state);

    // Assert: only this conversation's old copies went.
    expect(readdirSync(dir).sort()).toEqual(["v-1.jsonl", "v-2-1790905009558.jsonl"]);
  });

  it("keeps the old whole copies when the transcript was damaged", () => {
    // The old copies may be the only bytes the damage did not reach.
    const state = scratch();
    const file = transcript("a\nb\n");
    back(file, state);
    const old = path.join(backupDir(state, WORKSPACE), "v-1-1790905009558.jsonl");
    writeFileSync(old, "a\nb\n", "utf8");
    writeFileSync(file, "a\n");

    recordsOf(() => back(file, state));

    expect(existsSync(old)).toBe(true);
  });
});

describe("which files are old whole copies", () => {
  it.each([
    ["v-1-1790905009558.jsonl", true],
    ["v-1.jsonl", false],
    ["v-1-abc.jsonl", false],
    ["v-2-1790905009558.jsonl", false],
    ["v-1-1790905009558.jsonl.tmp", false],
  ])("%s is an old copy of v-1: %s", (name, expected) => {
    expect(isLegacyCopy(name, "v-1")).toBe(expected);
  });
});

describe("removing old whole copies", () => {
  it("does not throw, and warns, when the directory cannot be listed", () => {
    const records = recordsOf(() => removeLegacyCopies(path.join(scratch(), "absent"), "v-1"));

    expect(records).toEqual([expect.objectContaining({ level: "warn", vendor_session_id: "v-1", step: "list" })]);
  });

  it("keeps going past a copy it cannot remove, and warns about it", () => {
    // Arrange: one old copy is a non-empty directory, so the un-recursive
    // rmSync refuses it, the same shape a copy owned by another user has.
    const dir = scratch();
    mkdirSync(path.join(dir, "v-1-1.jsonl", "held"), { recursive: true });
    writeFileSync(path.join(dir, "v-1-2.jsonl"), "", "utf8");

    // Act.
    const records = recordsOf(() => removeLegacyCopies(dir, "v-1"));

    // Assert.
    expect([readdirSync(dir), records.filter((r) => r.level === "warn")]).toEqual([
      ["v-1-1.jsonl"],
      [expect.objectContaining({ removed: "v-1-1.jsonl", step: "remove" })],
    ]);
  });
});
