/**
 * test/fake/turn-gate.test.ts — the turn gate's LOST-EVENT case.
 *
 * The ordinary gate path is covered in index.test.ts, where a real `fs.watch`
 * edge does the waking. This file covers the case that edge never arrives: on
 * macOS FSEvents coalesces and can drop a notification outright, and a gate that
 * trusted the edge alone would then hang forever rather than fail. The gate is
 * handed a watcher that NEVER fires, so the only thing that can
 * release the turn is the gate's own re-check.
 */
import { beforeEach, describe, expect, it, vi } from "vitest";
import { mkdtempSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { TURN_GATE_PATH_ENV, TURN_GATE_TEXT_ENV, type FakeQueryOpts } from "../../src/fake/index.js";
import { driveScenario, theResult } from "./harness.js";

/** A watcher that is installed, is closable, and never reports an edge. */
const watchGate = vi.fn<NonNullable<FakeQueryOpts["watchGate"]>>(() => ({ close: (): void => {} }));

beforeEach(() => {
  watchGate.mockClear();
});

describe("the turn gate without its edge", () => {
  it("releases a parked turn when the watch never reports the gate appearing", async () => {
    // Arrange
    const dir = mkdtempSync(join(tmpdir(), "fake-gate-lost-edge-"));
    const gate = join(dir, "open");
    process.env[TURN_GATE_PATH_ENV] = gate;
    process.env[TURN_GATE_TEXT_ENV] = "gated turn";

    try {
      // Act
      const driven = await driveScenario(["gated turn"], {
        opts: { watchGate },
        during: async () => {
          // Let the turn reach its park before the gate is written, so the
          // release cannot come from the level check that precedes the watch.
          for (let i = 0; i < 1_000; i++) await new Promise((r) => setImmediate(r));
          writeFileSync(gate, "");
        },
      });

      // Assert
      expect(theResult(driven).subtype).toBe("success");
      expect(watchGate.mock.calls.map(([watched]) => watched)).toEqual([dir]);
    } finally {
      delete process.env[TURN_GATE_PATH_ENV];
      delete process.env[TURN_GATE_TEXT_ENV];
    }
  });
});

describe("a parked turn that is killed", () => {
  it("emits its interrupt terminal instead of waiting for a gate that never opens", async () => {
    // Arrange: a gate that is NEVER written. A parked turn is a live turn, and
    // interrupt() is exactly what a consumer sends one that is taking too long
    // -- a gate settling only on the file appearing swallowed the kill, so the
    // shim reported a stopped turn with no terminal behind it.
    const dir = mkdtempSync(join(tmpdir(), "fake-gate-killed-"));
    process.env[TURN_GATE_PATH_ENV] = join(dir, "open");
    process.env[TURN_GATE_TEXT_ENV] = "gated turn";

    try {
      // Act
      const driven = await driveScenario(["gated turn"], {
        opts: { watchGate },
        during: async (query) => {
          for (let i = 0; i < 1_000; i++) await new Promise((r) => setImmediate(r));
          await query.interrupt?.();
        },
      });

      // Assert
      expect(theResult(driven).subtype).toBe("error_during_execution");
      expect(watchGate.mock.calls.map(([watched]) => watched)).toEqual([dir]);
    } finally {
      delete process.env[TURN_GATE_PATH_ENV];
      delete process.env[TURN_GATE_TEXT_ENV];
    }
  });
});
