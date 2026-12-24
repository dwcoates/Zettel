/**
 * The one-copy transcript backup.
 *
 * WHAT THIS GUARDS: that a copy of the one unregenerable artifact exists, that
 * it is ONE appended copy per conversation, that damage to the transcript
 * never reaches the copy, and that making it can never cost a turn.
 */
import { appendFileSync, existsSync, mkdirSync, mkdtempSync, readdirSync, readFileSync, renameSync, writeFileSync } from "node:fs";
import os from "node:os";
import path from "node:path";
import { describe, expect, it, vi } from "vitest";
import {
  backupDir,
  backupName,
  createTranscriptBackups,
  isLegacyCopy,
  mirrorTranscript,
  type MirrorMemory,
  removeLegacyCopies,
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
  createTranscriptBackups()({ transcript: file, stateDir: state, workspaceKey: WORKSPACE, vendorSessionId: id });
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
});

describe("taking a backup", () => {
  it("remembers what a session's last backup compared, and nothing across sessions", () => {
    // Arrange: a long transcript backed up twice by one session, then edited
    // where only a comparison of the whole looks.
    const state = scratch();
    const long = "e".repeat(2 * (1 << 20));
    const file = transcript(`first\n${long}\n`);
    const session = createTranscriptBackups();
    const once = (take: ReturnType<typeof createTranscriptBackups>) => (): void =>
      take({ transcript: file, stateDir: state, workspaceKey: WORKSPACE, vendorSessionId: "v-1" });
    recordsOf(once(session));
    recordsOf(once(session));
    writeFileSync(file, `FIRST\n${long}\n`);

    // Act.
    const levels = [session, createTranscriptBackups()].map((take) => recordsOf(once(take)).map((r) => r.level));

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
      expect.objectContaining({ level: "info", appended_bytes: 6, backup_bytes: 6, vendor_session_id: "v-1" }),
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
