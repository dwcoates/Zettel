import type ts from "typescript";

/** One file of the lint's program, or one declaration of a generated bindings file (which has no text of its own): hashes of its text, of what another file sees of it and of what it puts in the global scope ("" for nothing), what its imports resolved to, and whether it is global as a whole. */
export interface FileShape {
  text?: string;
  outside: string;
  imports: Record<string, string>;
  global: string;
  whole: boolean;
}
export interface Shape {
  libraries: string;
  files: Record<string, FileShape>;
}
export declare function outsideOf(source: ts.SourceFile): string;
export declare function globalsOf(source: ts.SourceFile): { declared: string; names: string[] | undefined };
export declare function programOf(root: string, read: (file: string) => string | undefined, before: Shape | undefined): { program: ts.Program; asksKeys: () => boolean; shape: Shape };
export declare function reached(before: Shape | undefined, after: Shape, asksKeys: () => boolean): Set<string>;
