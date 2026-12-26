// runtime.mjs -- what the sites schema.mjs lays out call.
//
// With no fault active and nothing traced, every site answers what the original
// expression did.
//
// A TRACE RECORDS TWO THINGS OF EACH FAULT: that its site ran, and that the
// fault would have changed what the site answered there. A fault that changes
// nothing in a test's whole run cannot fail that test, so the test need not run
// under it. The Go injector's runtime (internal/redundancy/gofault/runtime.go)
// holds the same contract.
//
// One runtime serves a process, as the global every rewritten module calls
// (schema.mjs, HANDLE).
import { HANDLE } from "./schema.mjs";

// Captured before any test fakes the clock.
const now = process.hrtime.bigint.bind(process.hrtime);

/** What ends a run whose fault made a loop endless. */
export class Hang extends Error {
  constructor() {
    super("zettel.faults: a loop outlived its test's bound");
    this.name = "Hang";
  }
}

/** Turns between two looks at the clock, which costs as much as a cheap turn. */
const TICKS = 1024;

/** What a fault leaves of a value: the empty one of its type, and nothing where it has none. */
function emptied(value) {
  switch (typeof value) {
    case "string":
      return "";
    case "number":
      return 0;
    case "bigint":
      return 0n;
    case "boolean":
      return !value;
    case "object":
      if (Array.isArray(value)) return [];
      if (value instanceof Map) return new Map();
      if (value instanceof Set) return new Set();
      return value === null ? null : undefined;
    default: // a function, a symbol, undefined
      return value;
  }
}

function isEmpty(value) {
  if (Array.isArray(value)) return value.length === 0;
  if (value instanceof Map || value instanceof Set) return value.size === 0;
  return Object.is(value, emptied(value));
}

function compared(operator, a, b) {
  switch (operator) {
    case "<":
      return a < b;
    case "<=":
      return a <= b;
    case ">":
      return a > b;
    case ">=":
      return a >= b;
    default:
      throw new Error(`zettel.faults: comparison ${operator}`);
  }
}
const BOUNDARY = { "<": "<=", "<=": "<", ">": ">=", ">=": ">" };

function calculated(operator, a, b) {
  switch (operator) {
    case "+":
      return a + b;
    case "-":
      return a - b;
    case "*":
      return a * b;
    case "/":
      return a / b;
    case "%":
      return a % b;
    case "**":
      return a ** b;
    case "|":
      return a | b;
    case "&":
      return a & b;
    case "^":
      return a ^ b;
    default:
      throw new Error(`zettel.faults: arithmetic ${operator}`);
  }
}
const SWAPPED = { "+": "-", "-": "+", "*": "/", "/": "*", "%": "*", "**": "*", "|": "&", "&": "|", "^": "&" };

/** A process's faults, numbered from 1 to COUNT, and what its sites call. */
export class Faults {
  constructor(count) {
    this.count = count;
    this.active = new Set();
    this.trace = undefined;
    this.deadline = undefined;
    this.ticks = 0;
    this.hung = false;
  }

  /** Install this as the process's runtime. */
  install() {
    globalThis[HANDLE] = this;
    return this;
  }

  /**
   * Run with the faults numbered IDS active until `clear`, ending any loop
   * still turning BOUND milliseconds after the last `next`.
   */
  activate(ids, bound) {
    this.active = new Set(ids);
    this.trace = undefined;
    this.ticks = 0;
    this.bound = BigInt(Math.ceil(bound * 1e6));
    this.deadline = now() + this.bound;
    this.hung = false;
  }

  /**
   * Give what begins now the whole bound, and say whether a loop was ended in
   * what went before, which may have caught the error that ended it.
   */
  next() {
    const { hung } = this;
    this.hung = false;
    if (this.deadline !== undefined) this.deadline = now() + this.bound;
    return hung;
  }

  /** Run with no fault active, recording what each would have done. */
  record() {
    this.active = new Set();
    this.deadline = undefined;
    this.hung = false;
    this.trace = { reached: new Uint8Array(this.count + 1), changed: new Uint8Array(this.count + 1) };
    return this.trace;
  }

  /** Run with no fault active and nothing recorded. */
  clear() {
    this.active = new Set();
    this.trace = undefined;
    this.deadline = undefined;
  }

  // ------------------------------------------------------------- the sites

  on(id) {
    return this.active.has(id);
  }

  hit(id, changed) {
    const { trace } = this;
    if (trace === undefined) return;
    trace.reached[id] = 1;
    if (changed) trace.changed[id] = 1;
  }

  /** ORIGINAL, or with fault ID active what it becomes. */
  either(id, original, faulted) {
    this.hit(id, !Object.is(original, faulted));
    return this.on(id) ? faulted : original;
  }

  /** Guards a removable statement. */
  off(id) {
    this.hit(id, true);
    return !this.on(id);
  }

  flip(id, value) {
    this.hit(id, true);
    return this.on(id) ? !value : value;
  }

  /** Nothing in place of something: what is empty already stays the same object. */
  zero(id, value) {
    const empty = isEmpty(value);
    this.hit(id, !empty);
    return this.on(id) && !empty ? emptied(value) : value;
  }

  /** Something in place of nothing. */
  some(id, value) {
    return this.either(id, value, "mutant");
  }

  more(id, value) {
    return this.either(id, value, typeof value === "bigint" ? value + 1n : value + 1);
  }

  /** A number that is not zero: its first fault zeroes it, its second adds one. */
  number(id, value) {
    const zeroed = this.either(id, value, typeof value === "bigint" ? 0n : 0);
    return this.on(id) ? zeroed : this.more(id + 1, value);
  }

  /** VALUE, or the variant the active fault names. */
  pick(id, value, ...variants) {
    let picked = value;
    variants.forEach((one, i) => {
      this.hit(id + i, true);
      if (this.on(id + i)) picked = one;
    });
    return picked;
  }

  /** An ordered comparison: its first fault moves the boundary, its second negates it. */
  compare(id, operator, a, b) {
    const answer = compared(operator, a, b);
    const moved = this.either(id, answer, compared(BOUNDARY[operator], a, b));
    return this.on(id) ? moved : this.flip(id + 1, answer);
  }

  /** Arithmetic with its operator swapped, and a joined text without its right part. */
  arithmetic(id, operator, a, b) {
    const answer = calculated(operator, a, b);
    if (typeof answer === "string") return this.either(id, answer, String(a));
    // A bigint's division by zero throws; the swap must not where the original did not.
    if (typeof answer === "bigint" && operator === "*" && b === 0n) return this.either(id, answer, a);
    return this.either(id, answer, calculated(SWAPPED[operator], a, b));
  }

  /** What a compound assignment gives its target: WAS and VALUE put together, or VALUE alone. */
  assign(id, operator, was, value) {
    return this.either(id, calculated(operator, was, value), value);
  }

  bits(id, operator, a, b) {
    return this.either(id, calculated(operator, a, b), calculated(SWAPPED[operator], a, b));
  }

  /** `&&` for `||`. Where the swap would run the right operand and the original does not, its answer is unknown, and so counts as a change. */
  and(id, left, right) {
    if (this.on(id)) return left || right();
    if (!left) {
      this.hit(id, true);
      return left;
    }
    return this.right(id, left, right);
  }

  or(id, left, right) {
    if (this.on(id)) return left && right();
    if (left) {
      this.hit(id, true);
      return left;
    }
    return this.right(id, left, right);
  }

  /** The right operand, which the swap leaves out: a change where it answers other than LEFT, and where it throws. */
  right(id, left, right) {
    let answer;
    let ended = false;
    try {
      answer = right();
      ended = true;
    } finally {
      this.hit(id, !ended || !Object.is(answer, left));
    }
    return answer;
  }

  /** `??`: its first fault never takes the default, its second always does. */
  nullish(id, left, right) {
    const absent = left === null || left === undefined;
    this.hit(id, absent);
    this.hit(id + 1, !absent);
    if (this.on(id)) return left;
    return absent || this.on(id + 1) ? right() : left;
  }

  /** What an optional chain is read from, which with the fault must be there. */
  must(id, value) {
    const absent = value === null || value === undefined;
    this.hit(id, absent);
    if (absent && this.on(id)) throw new TypeError("zettel.faults: read from nothing");
    return value;
  }

  /**
   * A call that answered ANSWER: its fault answers what the call was given,
   * which READ reads again, where the two are of a kind.
   */
  instead(id, answer, read) {
    // Reading may run a getter, so nothing but a fault or a trace does.
    if (this.trace === undefined && !this.on(id)) return answer;
    const given = read();
    const alike = typeof answer === typeof given && Array.isArray(answer) === Array.isArray(given) && (answer === null) === (given === null);
    return this.either(id, answer, alike && typeof answer !== "function" && typeof answer !== "undefined" ? given : answer);
  }

  /** The first element alone of what a loop runs over. */
  first(id, values) {
    const many = Array.isArray(values) ? values.length > 1 : (values instanceof Map || values instanceof Set) && values.size > 1;
    this.hit(id, many);
    if (!many || !this.on(id)) return values;
    const [first] = values;
    return [first];
  }

  /** Whether a loop on CONDITION goes on into turn N. */
  once(id, condition, n) {
    this.hit(id, n > 1 && Boolean(condition));
    return condition && (n === 1 || !this.on(id));
  }

  /** LOGGER's method FROM, called on LOGGER, or with the fault its method TO. */
  level(id, logger, from, to) {
    const other = typeof logger[to] === "function";
    this.hit(id, other);
    const name = other && this.on(id) ? to : from;
    return (...args) => logger[name](...args);
  }

  /** A loop's turn. */
  tick() {
    if (this.deadline === undefined || (this.ticks += 1) % TICKS !== 0) return;
    if (now() < this.deadline) return;
    this.hung = true;
    throw new Hang();
  }
}
