/**
 * kept-layers — WHETHER THIS PAGE MAY KEEP ITS DRAWN LAYERS WHILE IT IS NOT
 * SHOWN.
 *
 * A page that keeps them paints at once when it is shown again, and holds
 * their graphics memory until then (unshown-animations.ts). Emacs holds every
 * page's web view and so alone knows which few were left last: it says so with
 * each hide, and again when enough others have been left since (the presence
 * message's `keepsLayers`, host/protocol.ts). A page never told keeps none.
 */
import { createListeners } from "../listeners.js";
import { perDocument } from "../per-document.js";

/** Whether the page may keep its layers, as its reader sees it. */
export interface KeptLayers {
  /** Whether Emacs lets the page keep them now. */
  kept(): boolean;
  /** Tell LISTENER each time that changes; answers the unsubscribe. */
  onChange(listener: (kept: boolean) => void): () => void;
}

/** The same, plus the one writer the page's link to Emacs holds. */
export interface KeptLayersSource extends KeptLayers {
  /** Emacs told KEPT. */
  set(kept: boolean): void;
}

/** A fresh answer: not kept until Emacs says so. */
export function createKeptLayers(): KeptLayersSource {
  let current = false;
  const listeners = createListeners<[boolean]>();
  return {
    kept: () => current,
    onChange(listener) {
      return listeners.add(listener);
    },
    set(kept) {
      if (kept === current) return;
      current = kept;
      listeners.notify(kept);
    },
  };
}

/** The answer of each page, keyed by its document: one per page. */
const keptLayersOf = perDocument(() => createKeptLayers());

/** Whether DOC's page keeps its layers: one per page (per document), made on first use. */
export function pageKeptLayers(doc: Document = document): KeptLayersSource {
  return keptLayersOf(doc);
}
