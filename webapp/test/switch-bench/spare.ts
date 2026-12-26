/**
 * spare -- how the switch bench stands up a SPARE PAGE, which the webapp does
 * not have: a page loaded for no workspace, its bundle run and its boot held,
 * until a switch hands it one (docs/optimization/SPARE-PAGE.md).
 *
 * The bench builds the webapp with {@link holdBootUntilAssigned} over
 * `src/main.ts`, so what is measured is the production page but for when it
 * boots, and nothing of a design not built yet is in the production source.
 */
import { emacsMessageHandler } from "../../src/host/emacs-handler";

/** What the bench calls to hand a spare page its workspace. */
export interface SparePage {
  /** Take QUERY, a workspace page's `location.search`, and boot as that page. */
  assign(query: string): void;
}

declare global {
  interface Window {
    zettelSpare?: SparePage;
  }
}

/** The boot of a workspace page, as `src/main.ts` ends with it. */
const BOOT = "    : boot();\n";

/**
 * MAIN, the source of `src/main.ts`, with a workspace page's boot held until
 * the page is assigned; SPARE is this module as MAIN imports it. Throws when
 * MAIN does not end in the one boot this holds, so a bench never measures a
 * page that booted as usual.
 */
export function holdBootUntilAssigned(main: string, spare: string): string {
  const parts = main.split(BOOT);
  if (parts.length !== 2) {
    throw new Error(`switch bench: src/main.ts holds ${String(parts.length - 1)} boots of a workspace page, not the one a spare holds`);
  }
  return `import { assigned } from ${JSON.stringify(spare)};\n${parts.join("    : assigned(window).then(boot);\n")}`;
}

/**
 * Settles once the page in WIN is a workspace's: at once for a page loaded at
 * its workspace's address, and for one at `?spare=1` when the bench assigns
 * it, which it may do from the `spareReady` this posts.
 */
export function assigned(win: Window): Promise<void> {
  if (new URLSearchParams(win.location.search).get("spare") !== "1") return Promise.resolve();
  const handler = emacsMessageHandler(win);
  if (handler === undefined) return Promise.reject(new Error("switch bench: a spare page stands in no web view of the bench"));
  return new Promise((resolve) => {
    win.zettelSpare = {
      assign(query) {
        delete win.zettelSpare;
        win.history.replaceState(null, "", query);
        resolve();
      },
    };
    handler.postMessage(JSON.stringify({ kind: "spareReady" }));
  });
}
