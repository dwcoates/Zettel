// A page module importing a file under a query no bundle spells: refused, never bundled as something else.
import entry from "./bundle-entry.ts?url";

export const address = entry;
