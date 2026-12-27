/**
 * engine/outranks.ts — a setting asked of a shim with no session, against the
 * one its StartSession states.
 */

/**
 * Whether the ask made at ASKED_AT_MS stands instead of what a start states,
 * when the daemon began reading that statement from its record at READ_AT_MS
 * (both on the host's clock). The daemon records a change before asking it, so
 * an ask no older than the read is newer than the statement. One asked before
 * it gives way: a daemon that never held this shim may have recorded a newer
 * change since. Never true when nothing was asked.
 */
export function askOutranksStart(askedAtMs: number | undefined, readAtMs: bigint): boolean {
  return askedAtMs !== undefined && BigInt(askedAtMs) >= readAtMs;
}
