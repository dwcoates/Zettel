/**
 * WHO PAYS THE COLD BOOT (`test/integration/harness.ts`): every integration
 * file that boots the app pays its first boot in a `beforeAll` with the cold
 * boot's own bound, never in a test body: the file's `sharedMount`, or
 * `bootColdOnce` in a file that shares no mount. Both would boot a page
 * nothing reads.
 */
import { readFileSync, readdirSync } from "node:fs";
import { resolve } from "node:path";
import { describe, expect, it } from "vitest";

/** test/integration's test files that boot the app, read off disk. */
function bootingFiles(): { file: string; source: string }[] {
  const dir = resolve(process.cwd(), "test/integration");
  return readdirSync(dir)
    .filter((file) => /\.test\.tsx?$/.test(file))
    .map((file) => ({ file, source: readFileSync(resolve(dir, file), "utf8") }))
    .filter(({ source }) => /\b(startHarness|sharedMount)\(/.test(source));
}

describe("the cold boot", () => {
  it("finds the files that boot the app", () => {
    // Arrange / Act: the scan the per-file check below runs over.
    const files = bootingFiles().map(({ file }) => file);

    // Assert: a scan that found nothing would pass every file vacuously.
    expect(files).toContain("harness.self.test.ts");
  });

  it.each(bootingFiles())("is paid before the first test of $file", ({ source }) => {
    // Arrange / Act: the file's own top-level statements.
    const payers = source.match(/^(bootColdOnce\(\);$|const \w+ = sharedMount\()/gm) ?? [];

    // Assert: exactly one top-level payer, so the file's first boot is warm.
    expect(payers).toHaveLength(1);
  });
});
