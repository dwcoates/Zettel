/**
 * THE LOGGER EVERY WEBKIT PAGE INSTALLS before it mounts anything.
 *
 * Production installs the ClientLog-forwarding logger before any component
 * draws, and `log` refuses a record with no bound identity, so a page without
 * one fails inside the logger rather than inside the code under test. This is
 * the webapp's own logger at LEVEL, its identity bound to the page's NAME, with
 * a forwarding sink that accepts and drops. Its console line, written for
 * every record before the forwarding throttle, is kept as `level operation`
 * for the test to read. A page that needs what a record says, not only that it
 * was written, takes each one whole as it is written (onRecord).
 */
import { ForwardingLogger, bindLogContext, setLogger } from "../../src/log.js";

/** One record as the page wrote it: its operation, and its context still to be narrowed by its reader. */
export interface PageRecord {
  readonly operation: string;
  readonly context: unknown;
}

/**
 * Install the page logger for the page called NAME, handing ONRECORD each
 * record as it is written. Answers a reader of every record written so far.
 */
export function installPageLogger(
  name: string,
  level: "debug" | "info" = "debug",
  onRecord: (record: PageRecord) => void = () => undefined,
): () => string[] {
  const written: string[] = [];
  setLogger(
    new ForwardingLogger(
      () => Promise.resolve("accepted"),
      (recordLevel, line) => {
        const record = JSON.parse(line) as PageRecord;
        written.push(`${recordLevel} ${record.operation}`);
        onRecord(record);
      },
      {},
      level,
    ),
  );
  bindLogContext({ connection_id: `webkit-${name}-page` });
  return () => [...written];
}
