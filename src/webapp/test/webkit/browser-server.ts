/**
 * THE ONE WEBKIT OF A VITEST PROCESS, launched once by vitest's global setup
 * (vitest.webkit.config.ts) before any file and closed after the last. Every
 * file connects to it through `openBrowser` (browser.ts). Each used to launch
 * its own, about forty a merge gate.
 *
 * It listens on a random path of a loopback port, which only this process is told.
 */
import { webkit, type BrowserServer } from "playwright-core";
import type { TestProject } from "vitest/node";

declare module "vitest" {
  export interface ProvidedContext {
    /** Where the process's WebKit listens (browser-server.ts). */
    webkitEndpoint: string;
  }
}

/** How long the launch may take (src/webapp/AGENTS.md "Wait/timeout bounds"). */
export const LAUNCH_TIMEOUT_MS = 15_000;

/** What launches the server: Playwright's WebKit, or a test's stand-in. */
export interface BrowserLauncher {
  launchServer(options: { host: string; timeout: number }): Promise<Pick<BrowserServer, "wsEndpoint" | "close">>;
}

/** Launch the process's WebKit and hand its address to every file. Answers its teardown. */
export default async function launchBrowserServer(
  project: Pick<TestProject, "provide">,
  launcher: BrowserLauncher = webkit,
): Promise<() => Promise<void>> {
  const server = await launcher.launchServer({ host: "127.0.0.1", timeout: LAUNCH_TIMEOUT_MS });
  project.provide("webkitEndpoint", server.wsEndpoint());
  return () => server.close();
}
