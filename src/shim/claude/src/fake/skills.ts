/**
 * fake/skills.ts — the skills the mocked vendor finds on disk when it is asked
 * to load them again (`Query.reloadSkills`).
 *
 * READ ON THE ASK ALONE. The mock's catalog at its start is its fixed one,
 * which its suites pin; the real vendor loads the same directories then too.
 */
import { existsSync, readdirSync, readFileSync } from "node:fs";
import path from "node:path";
import { SKILL_FILE, skillDirsOf } from "../engine/skill-watch.js";
import type { SlashCommandLike } from "../sdk/types.js";

/** Every skill the account root and the worktree hold, as catalog rows. */
export function skillsOnDisk(configDir: string, cwd: string): SlashCommandLike[] {
  return skillDirsOf(configDir, cwd)
    .filter((dir) => existsSync(dir))
    .flatMap((dir) => readdirSync(dir).map((entry) => path.join(dir, entry, SKILL_FILE)))
    .filter((file) => existsSync(file))
    .map((file) => {
      const text = readFileSync(file, "utf8");
      const field = (name: string): string => new RegExp(`^${name}: *(.*)$`, "m").exec(text)?.[1] ?? "";
      return { name: field("name"), description: field("description"), argumentHint: "" };
    });
}
