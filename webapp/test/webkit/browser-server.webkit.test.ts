/**
 * THE LAUNCH OF THE ONE WEBKIT EVERY FILE OF A PROCESS CONNECTS TO
 * (browser-server.ts), over a stand-in launcher that starts nothing.
 */
import type { TestProject } from "vitest/node";
import { describe, expect, it } from "vitest";
import launchBrowserServer, { LAUNCH_TIMEOUT_MS, type BrowserLauncher } from "./browser-server";

describe("launchBrowserServer", () => {
  /** A launcher that records what is asked of it, and starts nothing. */
  function standIn(): { launcher: BrowserLauncher; asked: { host: string; timeout: number }[]; closed: () => number } {
    const asked: { host: string; timeout: number }[] = [];
    let closes = 0;
    return {
      asked,
      closed: () => closes,
      launcher: {
        launchServer: (options) => {
          asked.push(options);
          return Promise.resolve({
            wsEndpoint: () => "ws://stand-in",
            close: () => {
              closes += 1;
              return Promise.resolve();
            },
          });
        },
      },
    };
  }

  it("hands every file the browser's address", async () => {
    // Arrange
    const provided: unknown[] = [];
    const project = { provide: (key: string, value: unknown) => provided.push([key, value]) } as unknown as TestProject;

    // Act
    await launchBrowserServer(project, standIn().launcher);

    // Assert
    expect(provided).toEqual([["webkitEndpoint", "ws://stand-in"]]);
  });

  it("listens on the loopback alone", async () => {
    // Arrange
    const { launcher, asked } = standIn();

    // Act
    await launchBrowserServer({ provide: () => undefined }, launcher);

    // Assert
    expect(asked.map(({ host }) => host)).toEqual(["127.0.0.1"]);
  });

  it("bounds the launch", async () => {
    // Arrange
    const { launcher, asked } = standIn();

    // Act
    await launchBrowserServer({ provide: () => undefined }, launcher);

    // Assert
    expect(asked.map(({ timeout }) => timeout)).toEqual([LAUNCH_TIMEOUT_MS]);
  });

  it("closes the browser at its teardown", async () => {
    // Arrange
    const { launcher, closed } = standIn();
    const teardown = await launchBrowserServer({ provide: () => undefined }, launcher);

    // Act
    await teardown();

    // Assert
    expect(closed()).toBe(1);
  });

  it("fails the run when the browser does not launch", async () => {
    // Arrange
    const launcher: BrowserLauncher = { launchServer: () => Promise.reject(new Error("no such build")) };

    // Act / Assert
    await expect(launchBrowserServer({ provide: () => undefined }, launcher)).rejects.toThrow("no such build");
  });
});
