/**
 * The real stylesheets a WebKit suite lays its page out over, read from the
 * source the page and the webhost load: every suite reads them here, so none
 * lays out over a copy that drifted from what ships.
 */
import { readFile } from "node:fs/promises";

/** The workspace page's stylesheet (src/styles.css). */
export function pageStylesheet(): Promise<string> {
  return readFile(new URL("../../src/styles.css", import.meta.url), "utf8");
}

/**
 * The webhost's stylesheet: the workspace page's, which the webhost loads too,
 * with the webhost's own (src/host/host.css) after it.
 */
export async function webhostStylesheet(): Promise<string> {
  const [page, host] = await Promise.all([pageStylesheet(), readFile(new URL("../../src/host/host.css", import.meta.url), "utf8")]);
  return `${page}\n${host}`;
}

/**
 * The sidebar page's stylesheet: the workspace page's, which the sidebar page
 * loads too, with its own (src/host/sidebar-page.css) after it.
 */
export async function sidebarPageStylesheet(): Promise<string> {
  const [page, sidebar] = await Promise.all([
    pageStylesheet(),
    readFile(new URL("../../src/host/sidebar-page.css", import.meta.url), "utf8"),
  ]);
  return `${page}\n${sidebar}`;
}
