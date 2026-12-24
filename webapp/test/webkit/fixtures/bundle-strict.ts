/** A page module that writes to a frozen object: an error in strict mode, and silence out of it. */
export const frozen: { answer: number } = Object.freeze({ answer: 42 });

frozen.answer = 7;
