// schema.mjs -- lays out the injected faults of one module for
// `testrun redundancy vitest`.
//
// It rewrites a module's JavaScript, as vite hands it over once TypeScript is
// stripped, so that every fault stands in it behind a switch
// (runtime.mjs). With no fault active the module does what it did. One
// load therefore serves every fault, and no source on disk is ever written.
//
// The kinds of fault are those of the Go injector (internal/redundancy/gofault)
// and go by the same names where the two languages share them, so that one
// report reads both. JavaScript adds its own: an optional chain, a default
// value, a pattern's parts. A value's fault is chosen from the value's type as
// it runs, since nothing here knows types.
//
// THE REWRITE KEEPS EVERY LINE WHERE IT WAS and adds none, so a stack still
// names the right one.

/**
 * The global a rewritten module reaches its runtime by. A global, and not a
 * declaration of the module's own: in an import cycle a function of a module
 * runs before the module's body has, and its declarations are not there yet.
 */
export const HANDLE = "$zf";

// What an expression is used as, which decides its faults.
const OPERAND = "operand"; // a surrounding site already breaks what it answers
const VALUE = "value"; // it is stored, passed or returned
const CONDITION = "condition"; // it decides a branch

const BOUNDARY = { "<": "<=", "<=": "<", ">": ">=", ">=": ">" };
const ARITHMETIC = { "+": "-", "-": "+", "*": "/", "/": "*", "%": "*", "**": "*" };
const BITS = { "|": "&", "&": "|", "^": "&" };
const LEVELS = { error: "warn", warn: "info", info: "debug", debug: "info" };

/**
 * Lay out every fault of CODE, whose syntax tree is AST (ESTree, with offsets),
 * numbered from FIRST on. Answers the rewritten code and the faults, each
 * `{op, kind, start, end, fn}`: what changes, what kind of change that is, the
 * range of CODE it replaces, and the function holding it.
 */
export function layOut(code, ast, first) {
  const walker = new Walker(code, first);
  walker.statements(ast.body);
  if (walker.faults.length === 0) return { code, faults: [] };
  return { code: walker.rewrite(), faults: walker.faults };
}

class Walker {
  constructor(code, base) {
    this.code = code;
    this.base = base;
    this.faults = [];
    this.sites = [];
    this.fn = "";
  }

  // ------------------------------------------------------------- the sites

  /**
   * Rewrite [start, end) by RENDER, which is given a function drawing a range
   * inside it, and the number of the first of OPS' faults.
   */
  site(start, end, ops, render) {
    const first = this.base + this.faults.length;
    for (const op of ops) this.faults.push({ op, kind: kindOf(op), start, end, fn: this.fn });
    this.sites.push({ start, end, first, render });
  }

  /** Replace NODE by `HANDLE.CALL(id, NODE)`. */
  wrap(node, op, call, prefix = "") {
    this.site(node.start, node.end, [op], (sub, id) => `${prefix}${HANDLE}.${call}(${id}, ${sub(node.start, node.end)})`);
  }

  /** Make a statement removable. The outer braces keep an `else` with its own `if`. */
  guard(node, op) {
    this.site(node.start, node.end, [op], (sub, id) => `{ if (${HANDLE}.off(${id})) { ${sub(node.start, node.end)} } }`);
  }

  rewrite() {
    // Outermost first; sites of one range in the order they were added.
    this.sites.forEach((site, order) => (site.order = order));
    this.sites.sort((a, b) => a.start - b.start || b.end - a.end || a.order - b.order);
    return this.draw(0, this.code.length, 0);
  }

  /** The text of [start, end), every outermost site from index FROM on drawn in place. */
  draw(start, end, from) {
    let low = from;
    let high = this.sites.length;
    while (low < high) {
      const middle = (low + high) >> 1;
      if (this.sites[middle].start < start) low = middle + 1;
      else high = middle;
    }
    let out = "";
    let at = start;
    for (let i = low; i < this.sites.length && this.sites[i].start < end; i += 1) {
      const site = this.sites[i];
      if (site.start < at || site.end > end) continue;
      out += this.code.slice(at, site.start);
      const drawn = site.render((x, y) => this.draw(x, y, i + 1), site.first);
      // What stood between the parts a site draws may have held line breaks.
      out += drawn + "\n".repeat(lines(this.code.slice(site.start, site.end)) - lines(drawn));
      at = site.end;
    }
    return out + this.code.slice(at, end);
  }

  // -------------------------------------------------------- the statements

  statements(nodes) {
    for (const node of nodes) this.statement(node);
  }

  statement(node) {
    if (!node) return;
    switch (node.type) {
      case "ExpressionStatement":
        if (node.directive === undefined) this.effect(node);
        return;
      case "VariableDeclaration":
        for (const one of node.declarations) this.declarator(one);
        return;
      case "FunctionDeclaration":
        this.function(node, node.id?.name ?? "default");
        return;
      case "ClassDeclaration":
        this.class(node, node.id?.name ?? "default");
        return;
      case "ReturnStatement":
        if (node.argument) this.expression(node.argument, VALUE);
        else this.guard(node, "remove return");
        return;
      case "ThrowStatement":
        this.guard(node, "remove throw");
        this.expression(node.argument, OPERAND);
        return;
      case "BreakStatement":
        this.guard(node, "remove break");
        return;
      case "ContinueStatement":
        this.guard(node, "remove continue");
        return;
      case "BlockStatement":
      case "StaticBlock":
        this.statements(node.body);
        return;
      case "LabeledStatement":
        this.statement(node.body);
        return;
      case "IfStatement":
        this.expression(node.test, CONDITION);
        this.statement(node.consequent);
        this.statement(node.alternate);
        return;
      case "WhileStatement":
        this.once(node);
        this.expression(node.test, CONDITION);
        this.loop(node.body);
        return;
      case "DoWhileStatement":
        this.expression(node.test, CONDITION);
        this.loop(node.body);
        return;
      case "ForStatement":
        if (node.init?.type === "VariableDeclaration") this.statement(node.init);
        else this.expression(node.init, OPERAND);
        this.expression(node.test, CONDITION);
        this.expression(node.update, OPERAND);
        this.loop(node.body);
        return;
      case "ForInStatement":
        this.expression(node.right, OPERAND);
        this.loop(node.body);
        return;
      case "ForOfStatement":
        if (!node.await) this.wrap(node.right, "range: only the first", "first");
        this.expression(node.right, VALUE);
        this.loop(node.body);
        return;
      case "SwitchStatement":
        this.expression(node.discriminant, OPERAND);
        for (const one of node.cases) {
          this.expression(one.test, VALUE);
          this.statements(one.consequent);
        }
        return;
      case "TryStatement":
        this.statement(node.block);
        this.statement(node.handler?.body);
        this.statement(node.finalizer);
        return;
      case "ExportNamedDeclaration":
        this.statement(node.declaration);
        return;
      case "ExportDefaultDeclaration":
        if (/Declaration$/.test(node.declaration.type)) this.statement(node.declaration);
        else this.expression(node.declaration, VALUE);
        return;
      case "ImportDeclaration":
      case "ExportAllDeclaration":
      case "EmptyStatement":
      case "DebuggerStatement":
        return;
      default:
        throw new Error(`schema: no faults are laid out for a ${node.type}; add it`);
    }
  }

  /** A statement run for what it does. */
  effect(node) {
    const what = node.expression;
    const of = what.type === "AwaitExpression" ? what.argument : what;
    const call = of.type === "ChainExpression" ? of.expression : of;
    switch (call.type) {
      case "CallExpression":
        // A constructor without its super call cannot run at all.
        if (call.callee.type === "Super") break;
        this.guard(node, "remove call");
        break;
      case "AssignmentExpression":
        this.guard(node, `remove ${call.operator}`);
        this.replaces(call);
        this.pattern(call.left);
        this.expression(call.right, OPERAND);
        return;
      case "UpdateExpression":
        this.guard(node, `remove ${call.operator}`);
        return;
      default:
        this.guard(node, "remove statement");
    }
    this.inner(what);
  }

  /** Make a compound assignment forget what it adds to. Only a plain name is read again. */
  replaces(assignment) {
    const { left, right } = assignment;
    const operator = assignment.operator.slice(0, -1);
    if (ARITHMETIC[operator] === undefined || !isPlain(left)) return;
    const name = spell(left);
    this.site(assignment.start, assignment.end, [`${operator}= -> =`], (sub, id) =>
      `${name} = ${HANDLE}.assign(${id}, "${operator}", ${name}, ${sub(right.start, right.end)})`);
  }

  declarator(node) {
    this.pattern(node.id);
    if (!node.init) return;
    const outer = this.fn;
    if (node.id.type === "Identifier" && isFunction(node.init)) {
      this.function(node.init, node.id.name);
      return;
    }
    if (node.id.type === "Identifier" && outer === "") this.fn = node.id.name;
    this.expression(node.init, node.id.type === "Identifier" ? VALUE : OPERAND);
    this.fn = outer;
  }

  /** The default values a pattern holds. */
  pattern(node) {
    switch (node?.type) {
      case "AssignmentPattern":
        this.pattern(node.left);
        this.expression(node.right, VALUE);
        return;
      case "ObjectPattern":
        for (const one of node.properties) this.pattern(one.type === "RestElement" ? one.argument : one.value);
        return;
      case "ArrayPattern":
        for (const one of node.elements) this.pattern(one);
        return;
      case "RestElement":
        this.pattern(node.argument);
        return;
      case "MemberExpression":
        if (node.object.type !== "Super") this.expression(node.object, OPERAND);
        if (node.computed) this.expression(node.property, OPERAND);
        return;
      default:
    }
  }

  /**
   * A loop's body. Its first act is a tick, which ends a run whose fault made
   * the loop endless: nothing else can, in the process that runs the tests.
   */
  loop(body) {
    if (body.type === "BlockStatement") this.site(body.start + 1, body.start + 1, [], () => ` ${HANDLE}.tick();`);
    else this.site(body.start, body.end, [], (sub) => `{ ${HANDLE}.tick(); ${sub(body.start, body.end)} }`);
    this.statement(body);
  }

  /** Make a loop on a condition alone end after its first turn. */
  once(node) {
    const { test, body } = node;
    if (test.type === "Literal") return;
    this.site(node.start, body.start, ["loop: only once"], (sub, id) =>
      `for (let $zn = 0; ${HANDLE}.once(${id}, ${sub(test.start, test.end)}, ++$zn);) `);
  }

  // ------------------------------------------------ functions and classes

  function(node, name) {
    const outer = this.fn;
    this.fn = outer === "" ? name : `${outer}.${name}`;
    for (const one of node.params) this.pattern(one);
    if (node.body.type === "BlockStatement") this.statements(node.body.body);
    else this.expression(node.body, VALUE);
    this.fn = outer;
  }

  class(node, name) {
    const outer = this.fn;
    this.fn = outer === "" ? name : `${outer}.${name}`;
    for (const one of node.body.body) {
      if (one.type === "StaticBlock") this.statement(one);
      else if (one.value) this.member(one.key, one.value);
    }
    this.fn = outer;
  }

  /** What a class or an object holds under KEY. */
  member(key, value) {
    if (isFunction(value)) this.function(value, key.name ?? String(key.value ?? "computed"));
    else this.expression(value, VALUE);
  }

  // ------------------------------------------------------- the expressions

  /** Break what an expression answers, where no operator's site does. */
  leaf(node, used, prefix = "") {
    if (used === CONDITION) this.wrap(node, "negate", "flip", prefix);
    else if (used === VALUE) this.wrap(node, "value -> zero", "zero", prefix);
  }

  expression(node, used, prefix = "") {
    if (!node) return;
    switch (node.type) {
      case "Literal":
        this.literal(node, used);
        return;
      case "Identifier":
        if (node.name !== "undefined") this.leaf(node, used, prefix);
        else if (used === VALUE) this.wrap(node, "undefined -> a value", "some", prefix);
        return;
      case "TemplateLiteral":
        if (used === VALUE) this.wrap(node, 'string -> ""', "zero");
        for (const one of node.expressions) this.expression(one, VALUE);
        return;
      case "ConditionalExpression":
        this.expression(node.test, CONDITION);
        this.expression(node.consequent, used);
        this.expression(node.alternate, used);
        return;
      case "LogicalExpression":
        this.logical(node, used);
        return;
      case "BinaryExpression":
        this.binary(node);
        return;
      case "UnaryExpression":
        this.unary(node, used);
        return;
      case "SequenceExpression":
        node.expressions.forEach((one, i) => this.expression(one, i === node.expressions.length - 1 ? used : OPERAND));
        return;
      case "ArrowFunctionExpression":
      case "FunctionExpression":
        this.function(node, node.id?.name ?? "");
        return;
      case "ClassExpression":
        this.class(node, node.id?.name ?? "");
        return;
      case "ArrayExpression":
        for (const one of node.elements) this.expression(one?.type === "SpreadElement" ? one.argument : one, VALUE);
        return;
      case "ObjectExpression":
        this.object(node);
        return;
      case "ThisExpression":
      case "Super":
      case "MetaProperty":
      case "ImportExpression":
      case "PrivateIdentifier":
        return;
      case "CallExpression":
        if (node.callee.type === "Super" || node.callee.type === "Import") break;
        this.leaf(node, used);
        this.skips(node);
        break;
      case "MemberExpression":
      case "ChainExpression":
      case "NewExpression":
      case "AwaitExpression":
        this.leaf(node, used);
        break;
      case "AssignmentExpression":
      case "UpdateExpression":
      case "YieldExpression":
      case "TaggedTemplateExpression":
        break;
      default:
        throw new Error(`schema: no faults are laid out for a ${node.type}; add it`);
    }
    this.inner(node);
  }

  /** What an expression holds, its own answer aside. */
  inner(node) {
    switch (node.type) {
      case "CallExpression":
        this.callee(node.callee);
        this.args(node.arguments);
        return;
      case "NewExpression":
        this.args(node.arguments);
        return;
      case "MemberExpression":
        this.object_of(node);
        return;
      case "ChainExpression":
      case "ParenthesizedExpression":
        this.inner(node.expression);
        return;
      case "AwaitExpression":
        this.expression(node.argument, OPERAND);
        return;
      case "AssignmentExpression":
        this.pattern(node.left);
        this.expression(node.right, VALUE);
        return;
      case "YieldExpression":
        this.expression(node.argument, node.delegate ? OPERAND : VALUE);
        return;
      case "TaggedTemplateExpression":
        for (const one of node.quasi.expressions) this.expression(one, VALUE);
        return;
      case "UpdateExpression":
        return;
      default:
        this.expression(node, OPERAND);
    }
  }

  args(nodes) {
    for (const one of nodes) this.expression(one.type === "SpreadElement" ? one.argument : one, VALUE);
  }

  callee(node) {
    if (node.type === "MemberExpression") {
      if (!this.level(node)) this.object_of(node);
    } else if (node.type !== "Identifier" && node.type !== "Super") {
      this.expression(node, OPERAND);
    }
  }

  /** What a member is read from. */
  object_of(node) {
    if (node.object.type === "Super") return;
    if (node.optional) this.wrap(node.object, "drop ?.", "must");
    // Inside a chain the object is a link of it, whose own answer is broken
    // by nothing, or the links after it would not be skipped with it.
    if (node.object.type === "MemberExpression" || node.object.type === "CallExpression") this.inner(node.object);
    else this.expression(node.object, OPERAND);
    if (node.computed) this.expression(node.property, OPERAND);
  }

  object(node) {
    for (const one of node.properties) {
      if (one.type === "SpreadElement") {
        this.expression(one.argument, VALUE);
      } else if (one.shorthand) {
        this.expression(one.value, VALUE, `${this.code.slice(one.key.start, one.key.end)}: `);
      } else {
        if (one.computed) this.expression(one.key, VALUE);
        this.member(one.key, one.value);
      }
    }
  }

  literal(node, used) {
    if (node.regex) {
      const variants = regexVariants(node.regex.pattern, node.regex.flags);
      if (variants.length === 0) return;
      this.site(node.start, node.end, variants.map((one) => one.op), (_sub, id) =>
        `${HANDLE}.pick(${id}, ${node.raw}, ${variants.map((one) => `/${one.pattern}/${node.regex.flags}`).join(", ")})`);
      return;
    }
    if (used !== VALUE) {
      if (used === CONDITION && typeof node.value === "boolean") this.wrap(node, "flip constant", "flip");
      return;
    }
    if (node.value === null) this.wrap(node, "null -> a value", "some");
    else if (typeof node.value === "boolean") this.wrap(node, "flip constant", "flip");
    else if (node.value === "") this.wrap(node, '"" -> "mutant"', "some");
    else if (typeof node.value === "string") this.wrap(node, 'string -> ""', "zero");
    else if (node.value === 0 || node.value === 0n) this.wrap(node, "0 -> 1", "more");
    else {
      this.site(node.start, node.end, ["literal -> 0", "literal + 1"], (_sub, id) => `${HANDLE}.number(${id}, ${node.raw})`);
    }
  }

  unary(node, used) {
    switch (node.operator) {
      case "!":
        this.wrap(node, "drop !", "flip");
        break;
      case "delete":
        this.pattern(node.argument);
        return;
      case "typeof":
        this.leaf(node, used);
        // A name nothing declares may be asked its type, and read no other way.
        if (node.argument.type === "Identifier") return;
        break;
      case "void":
        // How esbuild spells undefined.
        if (node.argument.type !== "Literal") break;
        if (used === VALUE) this.wrap(node, "undefined -> a value", "some");
        return;
      default:
        this.leaf(node, used);
    }
    this.expression(node.argument, OPERAND);
  }

  binary(node) {
    const { left, right, operator } = node;
    const two = (ops, call) => {
      this.site(node.start, node.end, ops, (sub, id) =>
        `${HANDLE}.${call}(${id}, "${operator}", ${sub(left.start, left.end)}, ${sub(right.start, right.end)})`);
    };
    if (BOUNDARY[operator] !== undefined) two([`${operator} -> ${BOUNDARY[operator]}`, `negate ${operator}`], "compare");
    else if (ARITHMETIC[operator] !== undefined) two([`${operator} -> ${ARITHMETIC[operator]}`], "arithmetic");
    else if (BITS[operator] !== undefined) two([`${operator} -> ${BITS[operator]}`], "bits");
    else if (/^(===?|!==?|in|instanceof)$/.test(operator)) this.wrap(node, `negate ${operator}`, "flip");
    this.expression(left, OPERAND);
    this.expression(right, OPERAND);
  }

  /**
   * `&&`, `||` and `??`, each answering as another does. The right operand goes
   * into a function of its own, so one that waits or yields has no such fault.
   */
  logical(node, used) {
    const { left, right, operator } = node;
    const call = { "&&": "and", "||": "or", "??": "nullish" }[operator];
    const op = { "&&": ["&& -> ||"], "||": ["|| -> &&"], "??": ["drop the default", "always the default"] }[operator];
    if (!suspends(right)) {
      this.site(node.start, node.end, op, (sub, id) =>
        `${HANDLE}.${call}(${id}, ${sub(left.start, left.end)}, () => (${sub(right.start, right.end)}))`);
    }
    const each = used === VALUE && operator !== "&&" ? VALUE : operator === "??" ? OPERAND : CONDITION;
    this.expression(left, operator === "??" ? OPERAND : each);
    this.expression(right, used === OPERAND ? (operator === "??" ? OPERAND : CONDITION) : used);
  }

  /**
   * Make a call answer what it was given: what a trim, a filter or a clamp does
   * shows only to a test handing it something it changes. Only a plain name is
   * read again, since anything else might act twice.
   */
  skips(node) {
    const { callee } = node;
    const given = callee.type === "MemberExpression" && !callee.optional ? [callee.object, ...node.arguments] : node.arguments;
    const plain = given.find((one) => isPlain(one));
    if (plain === undefined) return;
    this.site(node.start, node.end, ["call -> its argument"], (sub, id) =>
      `${HANDLE}.instead(${id}, ${sub(node.start, node.end)}, () => ${spell(plain)})`);
  }

  /** Break the level a record is written at, saying whether NODE names a logger's method. */
  level(node) {
    const from = node.property.name;
    const to = Object.hasOwn(LEVELS, from ?? "") ? LEVELS[from] : undefined;
    if (to === undefined || node.computed || node.optional || !isPlain(node.object)) return false;
    this.site(node.start, node.end, [`level ${from} -> ${to}`], (_sub, id) =>
      `${HANDLE}.level(${id}, ${spell(node.object)}, "${from}", "${to}")`);
    return true;
  }
}

function lines(text) {
  return text.split("\n").length;
}

function isFunction(node) {
  return node.type === "ArrowFunctionExpression" || node.type === "FunctionExpression";
}

/** Whether NODE is a name or a member of one, which reads the same twice. */
function isPlain(node) {
  if (node.type === "Identifier") return node.name !== "undefined";
  if (node.type === "ThisExpression") return true;
  return node.type === "MemberExpression" && !node.computed && !node.optional && node.property.type === "Identifier" && isPlain(node.object);
}

/** A plain name on one line, however the source breaks it. */
function spell(node) {
  if (node.type === "Identifier") return node.name;
  if (node.type === "ThisExpression") return "this";
  return `${spell(node.object)}.${node.property.name}`;
}

/** What an operator's faults break, in the words of the Go injector's kinds. */
export function kindOf(op) {
  if (op.startsWith("regex")) return "patterns";
  if (/^(range|loop):|= -> =$/.test(op)) return "repetition";
  if (op.startsWith("remove")) return "statements";
  if (/^(value|call|string|literal|undefined|null|""|0) |^flip constant$/.test(op)) return "values";
  if (/^(negate|drop !|&& -> \|\||\|\| -> &&)$/.test(op)) return "conditions";
  return "operators";
}

/** Whether NODE waits or yields, itself and not in a function it holds. */
function suspends(node) {
  if (node === null || typeof node !== "object") return false;
  if (Array.isArray(node)) return node.some(suspends);
  if (node.type === "AwaitExpression" || node.type === "YieldExpression") return true;
  if (isFunction(node)) return false;
  return Object.values(node).some(suspends);
}

/**
 * The patterns PATTERN becomes by losing one of its parts: an anchor, an
 * alternative, a repetition, a class's sense. Each is one a row of a parser's
 * table may be the only test of.
 */
export function regexVariants(pattern, flags) {
  const out = [];
  const add = (op, changed) => {
    try {
      new RegExp(changed, flags);
    } catch {
      return; // the part was needed for the pattern to be one
    }
    if (changed !== "" && changed !== pattern) out.push({ op, pattern: changed });
  };
  const without = (from, to, by = "") => pattern.slice(0, from) + by + pattern.slice(to);
  // Each open group's start and its alternatives' bounds.
  const groups = [{ bars: [], from: 0 }];
  const close = (to) => {
    const { bars, from } = groups.pop();
    if (bars.length === 0) return;
    const starts = [from, ...bars.map((bar) => bar + 1)];
    const ends = [...bars, to];
    starts.forEach((start, i) => {
      const gone = i === 0 ? without(start, ends[i] + 1) : without(start - 1, ends[i]);
      add(`regex: drop /${pattern.slice(start, ends[i])}/`, gone);
    });
  };
  for (let i = 0; i < pattern.length; i += 1) {
    const char = pattern[i];
    if (char === "\\") {
      const next = pattern[i + 1];
      if (/[dDsSwWbB]/.test(next)) {
        const other = next === next.toLowerCase() ? next.toUpperCase() : next.toLowerCase();
        add(`regex: \\${next} -> \\${other}`, without(i + 1, i + 2, other));
      }
      i += 1;
    } else if (char === "[") {
      const negated = pattern[i + 1] === "^";
      add(negated ? "regex: [^ -> [" : "regex: [ -> [^", negated ? without(i + 1, i + 2) : without(i + 1, i + 1, "^"));
      for (i += negated ? 2 : 1; i < pattern.length && pattern[i] !== "]"; i += 1) if (pattern[i] === "\\") i += 1;
    } else if (char === "(") {
      const head = /^\((\?(:|=|!|<=|<!|<[^>]*>))?/.exec(pattern.slice(i))[0];
      groups.push({ bars: [], from: i + head.length });
      i += head.length - 1;
    } else if (char === ")") {
      close(i);
    } else if (char === "|") {
      groups.at(-1).bars.push(i);
    } else if (char === "^" || char === "$") {
      add(`regex: drop ${char}`, without(i, i + 1));
    } else {
      const repeat = /^([*+?]|\{\d+(,\d*)?\})\??/.exec(pattern.slice(i));
      if (repeat === null) continue;
      add(`regex: drop ${repeat[0]}`, without(i, i + repeat[0].length));
      i += repeat[0].length - 1;
    }
  }
  close(pattern.length);
  return out;
}
