/** A page installs its latency reporter in one place (src/latency-report.ts's installDaemonLatencyReport). */
import { describe, expect, it } from "vitest";
import { codeUnder, srcDir } from "./files-under.js";

describe("installDaemonLatencyReport", () => {
  it("is the one place a page installs its reporter", () => {
    // Arrange
    const sources = codeUnder(srcDir);

    // Act
    const installers = [...sources]
      .filter(([path]) => path !== "latency-report.ts")
      .filter(([, source]) => /\binstallLatencyReport\(/.test(source))
      .map(([path]) => path);

    // Assert
    expect(installers).toEqual([]);
    expect(sources.get("main.ts")).toMatch(/installDaemonLatencyReport\(ctx, ctx\.workspace\)/);
    expect(sources.get("host/sidebar-page.ts")).toMatch(/installDaemonLatencyReport\)\(started\.ctx\)/);
  });
});
