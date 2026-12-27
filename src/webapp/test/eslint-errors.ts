/** AN ESLINT RESULT REDUCED to the error lines a failure names. */
import type { ESLint } from "eslint";

/** What `errorLines` reads of one file's result (a subset of `ESLint.LintResult`). */
export type LintedFile = Pick<ESLint.LintResult, "filePath" | "messages">;

/** One line per error-severity message, `file:line:col rule: text`, paths relative to ROOT. Warnings are not errors. */
export function errorLines(results: readonly LintedFile[], root: string): string[] {
  const lines: string[] = [];
  for (const { filePath, messages } of results) {
    const file = filePath.startsWith(`${root}/`) ? filePath.slice(root.length + 1) : filePath;
    for (const m of messages) {
      if (m.severity === 2) lines.push(`${file}:${m.line}:${m.column} ${m.ruleId ?? "parse error"}: ${m.message}`);
    }
  }
  return lines;
}
