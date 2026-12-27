/**
 * sight-observer — WHAT COMES INTO VIEW ON A PAGE SOMEONE CAN SEE.
 *
 * An `IntersectionObserver` says what is laid out in view, which on a page the
 * host is not showing is nothing anybody sees. A page keeps rendering for a
 * while after it is left (host/unshown-animations.ts), so its observers go on
 * reporting there: an answer scrolled into view would count as read, a "load
 * previous page" control would load the rows the page had just freed, a
 * selected response would be deselected as scrolled away.
 *
 * So every viewport watch of the page is this observer, which behaves as if a
 * page not shown had no view at all: nothing is reported while it is not
 * shown, and when it is shown again every element still watched is looked at
 * afresh, as one newly watched is. Whatever was gathered before the show is
 * dropped first, so nothing is reported twice.
 */
import { pageIntersectionObserver } from "./dom.js";
import { pagePresence, type Presence } from "./presence.js";

/** The page's observer of what the reader can see, or null on a page with no `IntersectionObserver`. */
export function pageSightObserver(
  presence: Pick<Presence, "shown" | "onChange"> = pagePresence(),
): typeof IntersectionObserver | null {
  const Native = pageIntersectionObserver();
  if (Native === null) return null;
  return class SightObserver extends Native {
    /** Every element watched now, to look at afresh on a show. */
    private readonly watched = new Set<Element>();
    /** Stops following the page's presence; null while nothing is watched. */
    private stopPresence: (() => void) | null = null;

    constructor(callback: IntersectionObserverCallback, options?: IntersectionObserverInit) {
      super((entries, observer) => {
        if (presence.shown()) callback(entries, observer);
      }, options);
    }

    override observe(target: Element): void {
      this.watched.add(target);
      this.stopPresence ??= this.followPresence();
      super.observe(target);
    }

    override unobserve(target: Element): void {
      this.watched.delete(target);
      if (this.watched.size === 0) this.unfollowPresence();
      super.unobserve(target);
    }

    override disconnect(): void {
      this.watched.clear();
      this.unfollowPresence();
      super.disconnect();
    }

    private followPresence(): () => void {
      let shown = presence.shown();
      return presence.onChange(() => {
        const was = shown;
        shown = presence.shown();
        if (shown && !was) this.lookAfresh();
      });
    }

    private unfollowPresence(): void {
      this.stopPresence?.();
      this.stopPresence = null;
    }

    /** Have every watched element reported as one newly watched is. */
    private lookAfresh(): void {
      this.takeRecords();
      // An element already watched is no new beginning, so all are let go
      // first, at once: letting each go alone searches every element watched.
      super.disconnect();
      for (const target of this.watched) super.observe(target);
    }
  };
}
