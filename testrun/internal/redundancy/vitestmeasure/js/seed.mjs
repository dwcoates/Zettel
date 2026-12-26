// seed.mjs -- the file a fault worker starts on (runner.mjs).
// vitest starts a worker only for a file; the ones the measurement asks for
// follow it.
import { test } from "vitest";

test("a fault worker starts", () => {});
