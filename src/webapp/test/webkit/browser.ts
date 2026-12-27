/**
 * A WEBKIT FILE'S BROWSER: its own connection to its process's one WebKit
 * (browser-server.ts). Pages and contexts belong to the connection that opened
 * them, so closing the answered browser closes this file's pages and nothing
 * else, and no file can see another's.
 */
import { webkit, type Browser } from "playwright-core";
import { inject } from "vitest";

/** How long connecting may take (src/webapp/AGENTS.md "Wait/timeout bounds"). */
const CONNECT_TIMEOUT_MS = 5_000;

/** Connect to the process's WebKit; the caller closes what it is given. */
export function openBrowser(): Promise<Browser> {
  return webkit.connect(inject("webkitEndpoint"), { timeout: CONNECT_TIMEOUT_MS });
}
