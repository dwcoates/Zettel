/**
 * next-task — the end of the microtask checkpoint a test runs in, as an event:
 * a message to itself is a task of its own, delivered only after every
 * microtask queued before it and all they queue.
 */
export function nextTask(): Promise<void> {
  return new Promise((resolve) => {
    const { port1, port2 } = new MessageChannel();
    port1.onmessage = () => {
      port1.close();
      resolve();
    };
    port2.postMessage(null);
  });
}
