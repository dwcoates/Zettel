/**
 * A PSEUDO-ELEMENT'S COMPUTED STYLE FOR JSDOM — an environment substitution,
 * because jsdom lacks the capability rather than because the app has a seam.
 *
 * jsdom computes no pseudo-element styles: `getComputedStyle(el, "::before")`
 * answers the ELEMENT's own, so an element running one animation would read
 * as running it three times (src/animation-delays.ts reads every part). The
 * truthful answer in a page with no stylesheet pseudo-element rules is a
 * style declaring nothing, which runs no animation.
 */

/**
 * The substitution built over jsdom's own `getComputedStyle`, kept on the
 * WINDOW (which outlives every file of an un-isolated run) so every file's
 * install finds the same one.
 */
const SUBSTITUTED = Symbol.for("zettel.test.pseudo-aware-computed-style");

/**
 * ELEMENT's computed style, computed by COMPUTE at its first read of anything
 * but an animation property on a page with no stylesheet.
 *
 * WHY. jsdom computes a WHOLE style at every `getComputedStyle` call, matching
 * its own default sheet against the element, and the rail's wall clock
 * (`src/sidebar/wall-phase.ts`) asks every element of the rail for its
 * animations on every draw: 2.3 of the 7.8 CPU-seconds of a profiled
 * integration run (2026-12-23). With no stylesheet on the page an animation
 * property the element's own `style` does not declare needs no matching:
 * jsdom's default sheet animates nothing and no animation property inherits,
 * so it is the property's INITIAL value (`auto`, `0s`, never the empty string
 * the element's `style` reads). One it does declare is jsdom's to compute.
 */
function computedOnRead(
  element: Element,
  compute: (element: Element) => CSSStyleDeclaration,
  initial: (name: string, document: Document) => unknown,
): CSSStyleDeclaration {
  let computed: CSSStyleDeclaration | undefined;
  return new Proxy({} as CSSStyleDeclaration, {
    get(_, name) {
      if (typeof name === "string" && name.startsWith("animation") && element.ownerDocument.styleSheets.length === 0 && "style" in element) {
        if (Reflect.get(element.style as CSSStyleDeclaration, name) === "") return initial(name, element.ownerDocument);
      }
      computed ??= compute(element);
      const value: unknown = Reflect.get(computed, name);
      return typeof value === "function" ? (value.bind(computed) as unknown) : value;
    },
  });
}

/**
 * Each animation property's initial value as COMPUTE answers it for an element
 * declaring nothing, computed at the property's first read and kept. The element
 * is made in the DOCUMENT asked about, which has no stylesheet, so no page's
 * rules can be kept as an initial.
 */
function initialValues(compute: (element: Element) => CSSStyleDeclaration): (name: string, document: Document) => unknown {
  const kept = new Map<string, unknown>();
  return (name, document) => {
    if (!kept.has(name)) kept.set(name, Reflect.get(compute(document.createElement("div")), name));
    return kept.get(name);
  };
}

/**
 * Install the substitution on the window, replacing whatever `getComputedStyle`
 * stands there now. Called before every file, as the other substitutions are;
 * a node-environment file has no window to install on.
 *
 * IT NEVER WRAPS WHAT STANDS. A suite's own `getComputedStyle` (tree-layout.ts,
 * a `vi.spyOn`) is that suite's to remove, and one a file left standing (a
 * spy restored after the wrapper it spied on was uninstalled reinstates that
 * wrapper) would be wrapped again by every later file's install, each layer
 * calling the one beneath it: at 146 files in one process the stack overflowed
 * (2026-11-20). Built once over jsdom's own function, the substitution is
 * installed whole each file, and what a file left behind goes with it.
 */
export function installPseudoElementStyle(): void {
  if (typeof window === "undefined") return;
  let substituted: unknown = Reflect.get(window, SUBSTITUTED);
  if (substituted === undefined) {
    const native: unknown = Reflect.get(window, "getComputedStyle");
    if (typeof native !== "function") throw new Error("jsdom: the window has no getComputedStyle to substitute");
    const elementOnly = (native as typeof window.getComputedStyle).bind(window);
    const initial = initialValues(elementOnly);
    const declaringNothing = document.createElement("div").style;
    substituted = (element: Element, pseudo?: string | null): CSSStyleDeclaration =>
      pseudo === undefined || pseudo === null || pseudo === "" ? computedOnRead(element, elementOnly, initial) : declaringNothing;
    Reflect.set(window, SUBSTITUTED, substituted);
  }
  window.getComputedStyle = substituted as typeof window.getComputedStyle;
}

/**
 * `Element.animate` FOR JSDOM: jsdom runs no animations, so the element is
 * left as it is and a finished animation is answered. A suite that asserts on
 * an animation drives the app's own seam (`collapse-motion.ts`'s deps) or spies
 * on this method.
 */
export function installAnimate(): void {
  if (typeof Element === "undefined") return;
  if (typeof Element.prototype.animate === "function") return;
  Element.prototype.animate = function inert(): Animation {
    return { finished: Promise.resolve(), cancel: () => {} } as unknown as Animation;
  };
}
