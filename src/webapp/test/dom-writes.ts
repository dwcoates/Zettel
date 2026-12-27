/**
 * Hand the DOM back as it was for a test file that boots `main.ts`, which
 * patches the page's own prototypes (src/removed-children.ts). The unit files
 * of one worker share them, so each file undoes what it installs.
 */
import { afterAll, beforeAll } from "vitest";

/** Each property `releaseRemovedChildren` defines again. innerText is not among them: jsdom has none. */
const written = (): [proto: Node, name: string][] => [
  [Element.prototype, "replaceChildren"],
  [Element.prototype, "innerHTML"],
  [Node.prototype, "textContent"],
];

/** Record the file's DOM writes before its tests, and define them again as they were after. */
export function restoreDomWritesAfterFile(): void {
  let made: [proto: Node, name: string, descriptor: PropertyDescriptor][] = [];
  beforeAll(() => {
    made = written().map(([proto, name]) => [proto, name, Object.getOwnPropertyDescriptor(proto, name)!]);
  });
  afterAll(() => {
    for (const [proto, name, descriptor] of made) Object.defineProperty(proto, name, descriptor);
  });
}
