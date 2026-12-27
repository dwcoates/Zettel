/**
 * unshown-animations — A PAGE THE WEBHOST IS NOT SHOWING RUNS NO ANIMATIONS,
 * AND A PAGE IT SHOWS AGAIN HAS EVERY ANIMATION WHERE IT WOULD HAVE BEEN.
 *
 * WHY. A page not shown is `visibility: hidden` in the webhost (host.css), and
 * WebKit keeps running its CSS animations: every working workspace's spinner,
 * breathing footer word and status wave forced a style pass on its page every
 * frame, nobody seeing any of it. Most of the webhost's CPU is that rendering
 * update, and most of the update is style recalculation
 * (docs/investigations/2026-10-13-page-cost-by-component.md, addendum).
 *
 * HOW IT PAUSES. While the page is not shown the root wears
 * {@link PAGE_UNSHOWN_ATTRIBUTE}, and the stylesheet pauses every animation
 * under it (`animation-play-state: paused`). A paused animation holds its
 * current time and costs nothing per frame.
 *
 * THE BODY'S RENDERING IS SKIPPED ONLY ONCE THE PAUSE HAS LANDED. A not-shown
 * page also wears {@link PAGE_SKIPPED_ATTRIBUTE}, under which the stylesheet
 * skips the body's rendering so the page gives up its graphics layers. WebKit
 * applies a pause at the animation's next rendered frame, and a skipped
 * subtree renders none: flagged together, every loop kept running under the
 * pause and was then moved on a second time on show (measured in WebKit,
 * 2026-12-22). So the skip waits until a frame has rendered under the pause.
 *
 * AND A PAGE JUST LEFT IS NOT SKIPPED YET. A page whose body was skipped styles
 * and lays out all of it again before its first shown frame, so skipping every
 * page the moment it was left made each switch back to it pay for memory it
 * had given up for seconds. The few pages left last keep their layers, which
 * Emacs says of each (kept-layers.ts), and for {@link SKIP_AFTER_MS} at most;
 * every other page, one never shown among them, is skipped at once.
 *
 * HOW IT RESUMES WITHOUT A JUMP. The loops follow a fixed start time
 * (breathing.ts), so resuming one from where it paused would put it behind,
 * and the next redraw would snap it forward. So every animated element's
 * animations are moved on by exactly how long they were frozen: since the pause
 * landed for an element there then, since its insertion for one the page added
 * while hidden (a paused animation is made at time 0). The move is a delay: each of
 * the element's `animation-delay`s goes that many ms more negative, which
 * advances the animation as far as seeking it would. A one-shot whose moment
 * passed while hidden is thereby past its end, and is left ended.
 *
 * BOTH ENDS OF THE FREEZE ARE FRAMES, NEVER THE HIDE AND THE SHOW. WebKit lands
 * a pause, and a resume, at the next frame, at that frame's own timeline time,
 * before its callbacks run (measured, 2026-12-25). A frame drawn 110ms late on a
 * busy page put a loop dated by the two calls 109ms off. So the first frame
 * after each reads the timeline, and the move is made in the resume's frame,
 * which has painted nothing yet. A page hidden and shown again inside one frame
 * was never frozen, and a page shown and hidden again inside one stays frozen
 * since its first pause.
 *
 * NO ANIMATION OBJECT IS EVER ASKED FOR. On the system WebKit an animation
 * that script has asked for (`getAnimations()`) is never freed, nor the
 * element it animated, and a hidden working page's footer is rebuilt on every
 * push, so asking leaked every fresh letter for good (2026-11-18; the webapp's
 * AGENTS.md, Performance lessons). Elements are read by their computed style
 * only, and dated by the page's mutations, which name each inserted node.
 *
 * A loop on a `::before` or `::after` is moved the same way, through its
 * element (src/animation-delays.ts).
 *
 * WHAT IS DATED. An element is dated by its insertion alone. An element there
 * at the hide that starts a new animation by a class or style change while
 * hidden is moved on from the pause, as its other animations are.
 *
 * THE ORDER ON SHOW IS ENGINE-MEASURED (WebKit, 2026-10-13). The animated
 * elements are read while paused, the pause is lifted and flushed, and only
 * then are the delays moved: a one-shot moved past its end while paused is
 * REWOUND when the play state changes (play() restarts a finished animation),
 * and one moved after keeps its end. The move comes before the first frame's
 * paint, so no frame shows the frozen phase.
 */
import { createLogger } from "../log.js";
import type { Presence } from "../presence.js";
import type { KeptLayers } from "./kept-layers.js";
import { pageMutationObserver, queryAll } from "../dom.js";
import { animatedParts, nth, writeDelays } from "../animation-delays.js";
import { pageAfter, type After } from "../every.js";
import { pageFrame } from "../frame.js";
import { asWork } from "../work-ledger.js";

const log = createLogger("webapp.host.unshown-animations");

/** The root attribute the stylesheet pauses every animation under. */
export const PAGE_UNSHOWN_ATTRIBUTE = "data-page-unshown";

/** The root attribute the stylesheet skips the body's rendering under. */
export const PAGE_SKIPPED_ATTRIBUTE = "data-page-skipped";

/**
 * How long a page that keeps its layers (kept-layers.ts) stays hidden before its
 * body's rendering is skipped all the same, in ms.
 *
 * PERFORMANCE: a page told it is shown drew its first frame in 32ms with its
 * layers kept, against 54ms skipped (p50 of 24 switches each over served
 * pages, test/switch-bench, 2026-12-23). 75% of the returns to a hidden page
 * come within three minutes of its hide, and 91% of those are to one of the
 * four pages left last (1,806 returns over 10 days, read 2026-12-23), so those
 * four keep their layers for that long. A page left for longer gives its
 * layers up, as every page did at once until 2026-12-23.
 *
 * WHAT IT COSTS IS NOT MEASURED YET: until the skip, each push to the hidden
 * page is styled, laid out and painted, which a skipped body spares it, and
 * its feed's resizes run and log as a shown page's do. The web content
 * processes' CPU (`zettel_process_cpu_seconds_total`) says how much.
 */
export const SKIP_AFTER_MS = 180_000;

/** An element running at least one animation, which the show moves on. */
export interface AnimatedElement {
  readonly element: Element;
  /** Move every one of the element's animations on by BY_MS. */
  advance(byMs: number): void;
}

/** What the pause needs from the page; every field is the live page's in production. */
export interface UnshownAnimationsEnv {
  readonly doc: Document;
  readonly presence: Presence;
  /** Whether the page keeps its layers while not shown. */
  readonly layers: KeptLayers;
  /** The page's clock, in ms. */
  readonly now: () => number;
  /** The time of the frame running now, on the page's animation timeline and NOW's clock. */
  readonly frameTime: () => number;
  /** Every element of the page running an animation now (flushing style). */
  readonly animated: () => Iterable<AnimatedElement>;
  /** Flush the page's style, so a lifted pause takes effect. */
  readonly flush: () => void;
  /** Run FN on the next animation frame. */
  readonly frame: (fn: () => void) => void;
  /** Run FN once after a time; answers the cancel. */
  readonly after: After;
  /** Call FN with the elements each batch of the page's mutations inserted; answers the stop. */
  readonly observe: (fn: (inserted: Iterable<Element>) => void) => () => void;
}

/** The live page's environment. */
export function liveUnshownAnimationsEnv(doc: Document, presence: Presence, layers: KeptLayers): UnshownAnimationsEnv {
  const view = doc.defaultView;
  if (view === null) throw new Error("unshown-animations: the document has no window");
  return {
    doc,
    presence,
    layers,
    now: () => performance.now(),
    frameTime: () => {
      const time = doc.timeline.currentTime;
      if (typeof time !== "number") throw new Error(`unshown-animations: a frame ran with no timeline time (${String(time)})`);
      return time;
    },
    animated: () => animatedElements(doc, view),
    // A layout read resolves every element's style; a computed-style read
    // of one element resolves only its own (WebKit, 2026-11-18).
    flush: () => void doc.documentElement.offsetWidth,
    frame: pageFrame("unshown-animations"),
    after: pageAfter("unshown-animations"),
    observe: (fn) => {
      const observer = pageMutationObserver(
        doc,
        asWork("observer", "unshown-animations", (records: MutationRecord[]) => fn(insertedElements(records))),
      );
      observer.observe(doc.documentElement, { subtree: true, childList: true });
      return () => observer.disconnect();
    },
  };
}

/**
 * Every element under DOC running an animation on itself or a pseudo-element,
 * read off its computed style (src/animation-delays.ts).
 */
export function animatedElements(doc: Document, view: Window & typeof globalThis): AnimatedElement[] {
  const found: AnimatedElement[] = [];
  const walker = doc.createTreeWalker(doc.documentElement, NodeFilter.SHOW_ELEMENT);
  for (let node: Node | null = walker.currentNode; node !== null; node = walker.nextNode()) {
    const element = node as Element;
    const parts = animatedParts(element, view);
    if (parts.length === 0) continue;
    found.push({
      element,
      advance: (byMs) => {
        for (const { element: styled, part, names, delays } of parts) {
          writeDelays(styled, part, names.map((_, i) => nth(delays, i) - byMs));
        }
      },
    });
  }
  return found;
}

/** Every element RECORDS inserted, with everything under it. */
export function insertedElements(records: Iterable<MutationRecord>): Element[] {
  const found: Element[] = [];
  for (const record of records) {
    for (const node of record.addedNodes) {
      if (!(node instanceof Element)) continue;
      found.push(node, ...queryAll(node, "*"));
    }
  }
  return found;
}

/** One freeze of the page's animations, from the hide to the frame its resume lands at. */
interface Freeze {
  /** When the page was hidden. */
  readonly hiddenAt: number;
  /** The frame the pause landed at, or null while none has rendered under it. */
  landedAt: number | null;
  /**
   * When each element the page inserted since the hide was inserted. An element
   * not here was there at the hide. Weak, so a hidden page whose footer
   * redraws for hours holds none of the letters it dropped.
   */
  readonly insertedAt: WeakMap<Element, number>;
  readonly stopObserving: () => void;
}

/** Pause the page's animations while ENV's page is not shown; answers the stop. */
export function pauseAnimationsWhileUnshown(env: UnshownAnimationsEnv): () => void {
  const { doc, presence, layers } = env;
  const root = doc.documentElement;
  /** The freeze that stands, until the frame its resume lands at. */
  let freeze: Freeze | null = null;
  /** Which hide or show stands, so a frame asked for by an earlier one does nothing. */
  let spell = 0;
  /** Whether a frame has rendered under this hide's pause, so its body may be skipped. */
  let pauseLanded = false;
  /** Drops the skip this hide is waiting to make. */
  let cancelSkip = (): void => undefined;

  const beginFreeze = (): Freeze => {
    const insertedAt = new WeakMap<Element, number>();
    return {
      hiddenAt: env.now(),
      landedAt: null,
      insertedAt,
      stopObserving: env.observe((inserted) => {
        const moment = env.now();
        // A reinserted element restarts its animations, so its latest
        // insertion is the one it is frozen since.
        for (const element of inserted) insertedAt.set(element, moment);
      }),
    };
  };

  const endFreeze = (): void => {
    freeze?.stopObserving();
    freeze = null;
  };

  /** Skip the body's rendering, in place of a skip still waiting. */
  const skip = (): void => {
    cancelSkip();
    if (root.hasAttribute(PAGE_SKIPPED_ATTRIBUTE)) return;
    root.setAttribute(PAGE_SKIPPED_ATTRIBUTE, "");
    log.debug("the page is not shown; its body's rendering is skipped", {
      operation: "page.rendering-skipped",
      context: { layers_kept: layers.kept() },
    });
  };

  /** Lift the pause and the skip, and drop a skip still waiting. */
  const lift = (): void => {
    pauseLanded = false;
    cancelSkip();
    root.removeAttribute(PAGE_UNSHOWN_ATTRIBUTE);
    root.removeAttribute(PAGE_SKIPPED_ATTRIBUTE);
  };

  const hide = (): void => {
    const mine = ++spell;
    root.setAttribute(PAGE_UNSHOWN_ATTRIBUTE, "");
    // A freeze whose resume has not landed goes on: nothing ever ran.
    const standing = (freeze ??= beginFreeze());
    // The first callback runs once the pause has landed but BEFORE its frame
    // renders, so the second is the first to run after one did.
    env.frame(() => {
      if (mine !== spell) return;
      standing.landedAt ??= env.frameTime();
      env.frame(() => {
        if (mine !== spell) return;
        // A page that keeps its layers is skipped later.
        pauseLanded = true;
        if (layers.kept()) cancelSkip = env.after(skip, SKIP_AFTER_MS);
        else skip();
      });
    });
    log.debug("the page is not shown; its animations are paused", { operation: "page.animations-paused" });
  };

  const show = (): void => {
    const standing = freeze;
    if (standing === null) throw new Error("unshown-animations: a hidden page has no freeze to resume from");
    const mine = ++spell;
    const began = performance.now();
    const skipped = root.hasAttribute(PAGE_SKIPPED_ATTRIBUTE);
    const shownAt = env.now();
    // The elements are read WHILE PAUSED.
    const targets = [...env.animated()];
    lift();
    // Flush the lifted pause before moving, or a one-shot past its end
    // rewinds (see the header).
    env.flush();
    const readMs = performance.now() - began;
    env.frame(() => {
      if (mine !== spell) return;
      const moving = performance.now();
      const resumedAt = env.frameTime();
      let moved = 0;
      for (const animated of targets) {
        const inserted = standing.insertedAt.get(animated.element);
        // Inserted again since the show, so it started afresh, running.
        if (inserted !== undefined && inserted >= shownAt) continue;
        const frozenSince = inserted ?? standing.landedAt;
        // There at the hide, and the pause never landed.
        if (frozenSince === null) continue;
        animated.advance(resumedAt - frozenSince);
        moved += 1;
      }
      endFreeze();
      log.info("the page is shown again; its animations resumed where they would have been", {
        operation: "page.animations-resumed",
        context: {
          animated_elements: moved,
          hidden_ms: Math.round(shownAt - standing.hiddenAt),
          skipped,
          took_ms: Math.round((readMs + performance.now() - moving) * 10) / 10,
        },
      });
    });
  };

  /** Whether the page wears the pause. */
  let hidden = false;
  const follow = (): void => {
    const shown = presence.shown();
    if (shown === !hidden) return;
    hidden = !shown;
    if (hidden) hide();
    else show();
  };
  follow();
  const unsubscribe = presence.onChange(follow);
  // ENOUGH OTHER PAGES HAVE BEEN LEFT SINCE: this one gives its layers up now.
  const stopLayers = layers.onChange((kept) => {
    if (!kept && pauseLanded) skip();
  });
  return () => {
    unsubscribe();
    stopLayers();
    spell += 1;
    endFreeze();
    lift();
  };
}
