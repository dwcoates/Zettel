import { helperBinary } from "./helper-binary.js";

/**
 * The REAL `vendor-holder` binary, built beside the bundle by
 * `pretest:integration`. A spawned shim here runs the mocked vendor, which is
 * no process to hold, so only test/integration/held-child.test.ts uses it.
 */
export const VENDOR_HOLDER_BINARY = helperBinary("vendor-holder", [
  new URL("../../../../../src/shim/vendor-holder/", import.meta.url),
  new URL("../../../../../src/logging/go/", import.meta.url),
]);
