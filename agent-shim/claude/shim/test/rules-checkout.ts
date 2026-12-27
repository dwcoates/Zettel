/** A throwaway checkout's layout file, naming where its rules files stand. */
import fs from "node:fs";
import path from "node:path";
import { LAYOUT_FILE } from "../src/layout.js";
import { LANDING_ENTRIES, LEAD_PRESCRIPTION_ENTRY, METAPROMPT_ENTRY } from "../src/metaprompt.js";

/** Every rules entry of the layout, each with the file a throwaway checkout keeps it in. */
export const RULES_FILES: Readonly<Record<string, string>> = {
  [METAPROMPT_ENTRY]: "rules/core.md",
  [LANDING_ENTRIES.through_queue]: "rules/queue.md",
  [LANDING_ENTRIES.bypassing_queue]: "rules/bypass.md",
  [LEAD_PRESCRIPTION_ENTRY]: "rules/lead.md",
};

/** Make ROOT a checkout whose layout names FILES, each in a directory that stands. */
export function writeRulesLayout(root: string, files: Readonly<Record<string, string>> = RULES_FILES): void {
  for (const rel of Object.values(files)) fs.mkdirSync(path.dirname(path.join(root, rel)), { recursive: true });
  const file = path.join(root, LAYOUT_FILE);
  fs.mkdirSync(path.dirname(file), { recursive: true });
  fs.writeFileSync(file, JSON.stringify({ sources: files }), "utf8");
}
