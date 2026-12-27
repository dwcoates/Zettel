import type { ESLint } from "eslint";

export declare const STATE_FILE: string;
export declare const SETUP_FILES: readonly string[];
export declare function lintPackage(root: string): Promise<{ results: ESLint.LintResult[]; unreached: number; touched: string[]; eslint: ESLint }>;
