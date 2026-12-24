/** The smallest page that sets its own `window` property, and exports nothing. */
(window as unknown as { selfPublished: { answer: number } }).selfPublished = { answer: 42 };

export {};
