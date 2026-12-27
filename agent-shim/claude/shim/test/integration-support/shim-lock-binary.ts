import { helperBinary } from "./helper-binary.js";

/**
 * The REAL `shim-lock` binary, built beside the bundle by `pretest:integration`.
 *
 * The kernel claim is a child process (src/shim/lock) because Node
 * cannot take a flock, so a spawned shim here takes REAL locks with the REAL
 * holder — the override exists so it is the binary this checkout just built
 * rather than whatever is deployed on the machine.
 */
export const SHIM_LOCK_BINARY = helperBinary("shim-lock", [
  new URL("../../../../../src/shim/lock/", import.meta.url),
  new URL("../../../../../src/logging/go/", import.meta.url),
]);
