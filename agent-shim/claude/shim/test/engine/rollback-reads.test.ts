/**
 * engine/rollback.ts — which bytes of a transcript its two readings take, and
 * a read that fails part way. `readSync` is replaced to see and to fail them;
 * the rest of the readings is covered in rollback.test.ts, whose log records a
 * replaced `node:fs` would hide.
 */
import { writeFileSync } from "node:fs";
import path from "node:path";
import { afterAll, beforeEach, describe, expect, it, vi } from "vitest";
import { createTranscriptIndex, readNewestChain, type TranscriptChain } from "../../src/engine/rollback.js";
import { configureLog } from "../../src/log.js";
import { testTempDir } from "../temp-dir.js";

/**
 * The worker is shared with other files (`isolate: false`), and a module an
 * earlier one loaded keeps the real `node:fs`: this file's graph is evaluated
 * afresh over its mock, and dropped again with it.
 */
vi.hoisted(() => vi.resetModules());
afterAll(() => {
  vi.doUnmock("node:fs");
  vi.resetModules();
});

/** Every read's offset, and an error the read numbered `failAt` answers. */
const reads = vi.hoisted(() => ({ offsets: [] as number[], failAt: undefined as number | undefined }));
vi.mock("node:fs", async (importOriginal) => {
  const actual = await importOriginal<typeof import("node:fs")>();
  return {
    ...actual,
    // The suite-wide durable-sink stub, restated because this file's factory
    // replaces the one in test/log-setup.ts rather than composing with it.
    writeSync: vi.fn((_fd: number, _bytes: Buffer, _offset: number, length: number) => length),
    readSync: (fd: number, bytes: Buffer, offset: number, length: number, position: number) => {
      reads.offsets.push(position);
      if (reads.offsets.length === reads.failAt) throw new Error("EIO: injected");
      return actual.readSync(fd, bytes, offset, length, position);
    },
  };
});
configureLog({ fd: 3, warningsFd: 6, cwd: "/test/workspace", workspaceId: "00000000000000aa", zettelSessionId: "rollback-reads", now: () => 0 });
beforeEach(() => {
  reads.offsets = [];
  reads.failAt = undefined;
});

/** Longer than one step of any reading. */
const LONG = "x".repeat(3 * (1 << 20));

function transcript(lines: Record<string, unknown>[]): string {
  const file = path.join(testTempDir("shim-rollback-reads-"), "session.jsonl");
  writeFileSync(file, lines.map((line) => `${JSON.stringify(line)}\n`).join(""));
  return file;
}

const user = (uuid: string, parentUuid: string | null, content = `prompt ${uuid}`): Record<string, unknown> => ({
  type: "user",
  uuid,
  parentUuid,
  message: { role: "user", content },
});

const uuids = (chain: Pick<TranscriptChain, "chain">): string[] => chain.chain.map((record) => record.uuid);

describe("createTranscriptIndex", () => {
  it("reads the whole of what the file gained again after a read that failed part way", () => {
    // Arrange: the second window of the first read fails.
    const file = transcript([user("p0", null), user("p1", "p0", LONG), user("p2", "p1")]);
    const index = createTranscriptIndex(file);
    reads.failAt = 2;
    const failed = index.read();

    // Act.
    const read = index.read();

    // Assert.
    expect([failed.kind, read.kind === "ok" ? uuids(read.transcript) : read.kind]).toEqual(["unreadable", ["p0", "p1", "p2"]]);
  });
});

describe("readNewestChain", () => {
  it("never reads the records before the newest compaction", () => {
    // Arrange.
    const older = Array.from({ length: 8 }, (_, at) => user(`old${String(at)}`, null, LONG));
    const boundary = { type: "system", subtype: "compact_boundary", uuid: "b", parentUuid: null };
    const file = transcript([...older, boundary, user("p0", "b"), user("p1", "p0")]);

    // Act.
    const read = readNewestChain(file);

    // Assert.
    expect(read.kind === "ok" ? uuids(read.transcript) : read.kind).toEqual(["b", "p0", "p1"]);
    expect(reads.offsets).not.toHaveLength(0);
    expect(Math.min(...reads.offsets)).toBeGreaterThan(7 * LONG.length);
  });
});
