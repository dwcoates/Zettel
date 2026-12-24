/**
 * Every arm of one oneof, read off the GENERATED SCHEMA rather than a list
 * written out by hand: the source's own reader (`src/rpc/oneof.ts`), so the
 * suites enumerate exactly what the call sites do.
 *
 * A refusal suite's job is to prove the call site says something for every arm
 * the contract can send. Enumerating from the schema is what makes an arm added
 * to the proto fail the existing tests instead of quietly going undrawn.
 */
import type { DescMessage } from "@bufbuild/protobuf";
import { oneofArms } from "../src/rpc/oneof.js";
import { CROSS_CUTTING_REFUSAL_ARMS } from "../src/rpc/refusal.js";

export { oneofArms };

/**
 * The refusal arms of SCHEMA (an `<Rpc>Error`) that are the rpc's OWN: every
 * arm of its cause but the cross-cutting four, which `rpc/refusal.ts` words
 * for every call site.
 */
export function ownRefusalArms(schema: DescMessage): readonly string[] {
  return oneofArms(schema, "cause").filter((arm) => !CROSS_CUTTING_REFUSAL_ARMS.includes(arm));
}
