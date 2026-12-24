import { tearDownPage } from "../src/page-teardown.js";

/**
 * THE PAGE THE WORKER'S FILES SHARE, made new before every file of an
 * un-isolated unit run: what no test's own reset takes off it.
 *
 * - THE HEAD. A module importing a stylesheet has vitest put it there at the
 *   module's one evaluation, and nothing takes it off: evaluating `src/main.ts`
 *   (test/main-boot-logger.test.ts) left the whole of `styles.css` and KaTeX's
 *   sheet on the page, so every later file of the process computed its styles
 *   against them, and paid for the matching (found by reading, 2026-12-24).
 * - WHAT LISTENS FOR THE WHOLE PAGE: its presence, its one overlay dismissal and
 *   the rest that src/per-document.ts makes once a document. An overlay a test
 *   never disposed stayed registered in the next file's dismissal, which a test
 *   listing it read (test/overlay/dismiss.test.ts, found by reading, 2026-12-24).
 *   The page is torn down as a booted one is, so each is made anew.
 * - THE ADDRESS and the storage, which a file that boots a page writes.
 *
 * Per FILE and not per test, because a file may arrange any of these once for
 * all its cases. A setup file loads before the test file does, so what the
 * file's own imports put on the page stays.
 */
export function restoreWorkerPage(): void {
  tearDownPage();
  document.head.replaceChildren();
  window.history.replaceState(null, "", "/");
  window.localStorage.clear();
  window.sessionStorage.clear();
}
