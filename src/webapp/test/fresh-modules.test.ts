/**
 * A FRESH APP OVER KEPT DESCRIPTORS (`test/fresh-modules.ts`).
 */
import { describe, expect, it, vi } from "vitest";
import { resetAppModules } from "./fresh-modules.js";

const importLog = async (): Promise<unknown> => (await import("../src/log.js")).createLogger;
const importDescriptor = async (): Promise<unknown> =>
  (await import("../../../proto/gen/ts/zettel/v1/endpoint_client_log_pb")).ClientLogResponseSchema;

describe("resetAppModules", () => {
  it("evaluates an app module afresh at its next import", async () => {
    // Arrange
    const before = await importLog();

    // Act
    resetAppModules();

    // Assert
    expect(await importLog()).not.toBe(before);
  });

  it("keeps a generated module as it was evaluated", async () => {
    // Arrange
    const before = await importDescriptor();

    // Act
    resetAppModules();

    // Assert
    expect(await importDescriptor()).toBe(before);
  });

  it("applies a substitution registered after it to the next import", async () => {
    // Arrange
    await importLog();
    const substituted = vi.fn();

    // Act
    resetAppModules();
    vi.doMock("../src/log.js", () => ({ createLogger: substituted }));
    const after = await importLog();
    vi.doUnmock("../src/log.js");
    resetAppModules();

    // Assert
    expect(after).toBe(substituted);
  });

  it("fails loudly in a worker that states no module registry", () => {
    // Arrange
    const worker: unknown = Reflect.get(globalThis, "__vitest_worker__");
    Reflect.set(globalThis, "__vitest_worker__", {});

    // Act
    const act = (): void => {
      try {
        resetAppModules();
      } finally {
        Reflect.set(globalThis, "__vitest_worker__", worker);
      }
    };

    // Assert
    expect(act).toThrow(/no module registry/);
  });
});
