// scripts/carry-shape.d.mts — the types of carry-shape.mjs, for the TypeScript
// suite that reads it (test/carry-shape.test.ts).
import type { Program } from "typescript";

/** Expand the exported type `name` of `program`'s source `file`, one line per distinct object type. */
export function expandType(program: Program, file: string, name: string): string;

/** The hash of the state's shape this build bakes in. */
export function carryShape(): string;
