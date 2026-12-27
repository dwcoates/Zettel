/**
 * WHICH FILES A CHANGE CAN REACH: what the webapp's lint (lint.mjs) lints again.
 *
 * A type-aware rule reads its own file and the types that file sees, and a type
 * is seen only through imports or through the global scope. So a file's result
 * stands while its text stands, and nothing it imports, at any distance, changed
 * what another file can see of it.
 *
 * WHAT ANOTHER FILE CAN SEE is judged on syntax alone (`outsideOf`): everything
 * but comments and the body of a function whose return type is written out, of
 * which only the variables it assigns are told. An unannotated body stays, since
 * its type is inferred from it, and so does the body of a function called where
 * it stands, since it narrows what follows. TypeScript's own
 * incremental builder is NOT asked: it judges a file by its declarations, which
 * leave out a private member's type and how a property was initialized, and it
 * stops at a file that only NAMES a changed type, though that file's importers
 * see through it.
 *
 * THE GLOBAL SCOPE IS SEEN BY EVERY FILE, so a change to anything put there
 * reaches every file. An addition to another module (`declare module "x"`)
 * counts as global too. When only a type that such a declaration names has
 * changed, the files that see it are those that mention a name declared there:
 * a mention counts as an import of the declaring file. Where a name is not
 * needed, every file is reached.
 *
 * A GENERATED BINDINGS FILE IS SEEN BY ITS DECLARATIONS (`declarationsOf`), each
 * held apart: half the package imports something of the feed's messages, and
 * half of all landings regenerate some message, so while such a file was seen
 * whole, a comment in a `.proto` linted 630 files again (2026-12-26). A file that
 * imports a declaration by name sees that one and, at any distance, what its
 * type names. One that takes the file any other way sees all of it.
 */
import { createHash } from "node:crypto";
import path from "node:path";
import ts from "typescript";

const hashOf = (text) => createHash("sha256").update(text).digest("hex");

const LIBRARY = "/node_modules/";

/** An identifier, as `matchAll` finds the words of a file. */
const WORDS = /[\p{ID_Start}$_][\p{ID_Continue}$]*/gu;
const WORD = new RegExp(`^${WORDS.source}$`, "u");

/** Comments that are more than prose: what they say changes what another file sees. */
const SPEAKING_COMMENT = /@deprecated|@jsx|^\s*\/\/\/\s*</m;

const isAssignment = (node) =>
  ts.isBinaryExpression(node) && node.operatorToken.kind >= ts.SyntaxKind.FirstAssignment && node.operatorToken.kind <= ts.SyntaxKind.LastAssignment;

const isStep = (node) =>
  (ts.isPrefixUnaryExpression(node) || ts.isPostfixUnaryExpression(node)) && (node.operator === ts.SyntaxKind.PlusPlusToken || node.operator === ts.SyntaxKind.MinusMinusToken);

/** Whether the function FN is called where it stands. */
function isCalledInPlace(fn) {
  let at = fn;
  while (ts.isParenthesizedExpression(at.parent)) at = at.parent;
  return ts.isCallExpression(at.parent) && at.parent.expression === at;
}

/** Everything another file can see of SOURCE, as one text: equal texts are seen alike. */
export function outsideOf(source) {
  if (source.isDeclarationFile || ts.isJsonSourceFile(source) || SPEAKING_COMMENT.test(source.text)) return source.text;
  return seenOf(source, [source]);
}

/** What another file can see of NODES, parts of SOURCE. */
function seenOf(source, nodes) {
  const seen = [];
  // A variable a hidden body assigns is narrowed differently outside that body.
  const assigned = (node) => {
    if (isAssignment(node) && !ts.isPropertyAccessExpression(node.left) && !ts.isElementAccessExpression(node.left)) seen.push(`=${node.left.getText(source)}`);
    if (isStep(node)) seen.push(`=${node.operand.getText(source)}`);
    if ((ts.isForOfStatement(node) || ts.isForInStatement(node)) && !ts.isVariableDeclarationList(node.initializer)) seen.push(`=${node.initializer.getText(source)}`);
    ts.forEachChild(node, assigned);
  };
  const see = (node) => {
    if (ts.isJSDoc(node)) return;
    if (ts.isBlock(node) && ts.isFunctionLike(node.parent) && node.parent.type !== undefined && !isCalledInPlace(node.parent)) {
      assigned(node);
      return;
    }
    const children = node.getChildren(source);
    // The kinds and brackets keep two trees of the same words apart.
    if (children.length === 0) seen.push(node.getText(source));
    else {
      seen.push(`${node.kind}(`);
      children.forEach(see);
      seen.push(")");
    }
  };
  nodes.forEach(see);
  return seen.join("\n");
}

/** A generated bindings file, by its name relative to the package. */
const BINDINGS = /^\.\..*_pb\.ts$/;

/** Every identifier in NODES. */
function wordsIn(nodes) {
  const words = new Set();
  const read = (node) => {
    if (ts.isIdentifier(node)) words.add(node.text);
    ts.forEachChild(node, read);
  };
  nodes.forEach(read);
  return words;
}

/**
 * What each name that SOURCE, a generated bindings file, declares looks like to
 * a file importing it: `seen`, its text, and `words`, every name that text
 * holds. Undefined when a statement is none of what the generator writes: an
 * import by name, and an exported type, enum or constant of a written type. Such
 * a constant's value is seen by no other file.
 */
function declarationsOf(source) {
  const found = new Map();
  for (const statement of source.statements) {
    if (ts.isImportDeclaration(statement)) {
      if (importedNames(statement.moduleSpecifier) === undefined) return undefined;
      continue;
    }
    if (!ts.getModifiers(statement)?.some((modifier) => modifier.kind === ts.SyntaxKind.ExportKeyword)) return undefined;
    let name;
    let nodes = [statement];
    if (ts.isTypeAliasDeclaration(statement) || ts.isEnumDeclaration(statement)) name = statement.name;
    else if (ts.isVariableStatement(statement) && (statement.declarationList.flags & ts.NodeFlags.Const) !== 0 && statement.declarationList.declarations.length === 1) {
      const [constant] = statement.declarationList.declarations;
      if (!ts.isIdentifier(constant.name) || constant.type === undefined) return undefined;
      name = constant.name;
      nodes = [constant.name, constant.type];
    } else return undefined;
    const text = SPEAKING_COMMENT.test(statement.getFullText(source)) ? statement.getFullText(source) : seenOf(source, nodes);
    const known = found.get(name.text) ?? { seen: "", words: new Set() };
    found.set(name.text, { seen: `${known.seen}${statement.kind} ${text}\n`, words: new Set([...known.words, ...wordsIn(nodes)]) });
  }
  return found;
}

/**
 * The names the import or re-export that LITERAL is the module of takes from
 * it, or undefined for one that may take anything: a whole module, a default, an
 * `import()`, an import for its effect.
 */
function importedNames(literal) {
  const statement = literal.parent;
  let named;
  if (statement !== undefined && ts.isImportDeclaration(statement) && statement.importClause !== undefined && statement.importClause.name === undefined) named = statement.importClause.namedBindings;
  if (statement !== undefined && ts.isExportDeclaration(statement)) named = statement.exportClause;
  if (named === undefined || !(ts.isNamedImports(named) || ts.isNamedExports(named))) return undefined;
  return named.elements.map((element) => ({ name: (element.propertyName ?? element.name).text, as: element.name.text }));
}

/**
 * Every name BODY, a block of declarations, declares: the names one of which a
 * file must mention to see a type written in BODY. Undefined when something in
 * it can be seen without any: an interface or class that extends another, a
 * member with no name, or one whose name is not a plain word.
 *
 * `Window` ITSELF IS NO SUCH NAME, since half the package takes a window: what is
 * added to it is seen by a member's name, or by its keys (`asksForGlobals`).
 */
function declaredNames(body) {
  const names = [];
  const add = (name) => {
    if (ts.isIdentifier(name) || (ts.isStringLiteral(name) && WORD.test(name.text))) names.push(name.text);
    else if (ts.isObjectBindingPattern(name) || ts.isArrayBindingPattern(name)) return name.elements.every((part) => ts.isOmittedExpression(part) || add(part.name));
    else return false;
    return true;
  };
  const declare = (statement) => {
    if (ts.isVariableStatement(statement)) return statement.declarationList.declarations.every((d) => add(d.name));
    if (ts.isInterfaceDeclaration(statement) || ts.isClassDeclaration(statement)) {
      if (statement.heritageClauses !== undefined) return false;
      if (ts.isInterfaceDeclaration(statement) && !statement.members.every((member) => member.name !== undefined && add(member.name))) return false;
      return statement.name.text === "Window" || add(statement.name);
    }
    if (ts.isModuleDeclaration(statement)) return add(statement.name) && statement.body !== undefined && ts.isModuleBlock(statement.body) && statement.body.statements.every(declare);
    if (ts.isFunctionDeclaration(statement) || ts.isTypeAliasDeclaration(statement) || ts.isEnumDeclaration(statement)) return add(statement.name);
    return false;
  };
  return body.statements.every(declare) ? names : undefined;
}

/** The blocks of SOURCE that add to the global scope or to another module. */
const addedBlocks = (source) =>
  source.statements.filter((s) => ts.isModuleDeclaration(s) && (ts.isStringLiteral(s.name) || (s.flags & ts.NodeFlags.GlobalAugmentation) !== 0));

/**
 * Whether a file of SOURCES asks for the keys of something, `keyof` or
 * `for … in`, that may hold what a DECLARER adds: the way to see an added member
 * without its name. It may when it is, wraps or extends what is added to, so
 * when it has a property a declarer wrote, or when a type parameter, which may
 * stand for anything, is any part of it.
 *
 * THE LIMIT: a generic that INFERS the keys of what it is handed (`T extends
 * Record<infer K, infer V>`, a `Record<K, V>` parameter) asks for them with
 * neither, and is not found. The package hands no window or element to one.
 */
function asksForGlobals(program, sources, declarers) {
  const checker = program.getTypeChecker();
  const declares = (symbol) => (symbol?.declarations ?? []).some((d) => declarers.has(d.getSourceFile()) && !ts.isSourceFile(d.parent));
  const added = (type) => {
    if (type.isUnionOrIntersection()) return type.types.some(added);
    if ((type.flags & ts.TypeFlags.Instantiable) !== 0) return true;
    return type.symbol?.name === "globalThis" || declares(type.symbol) || checker.getPropertiesOfType(checker.getApparentType(type)).some(isAddedMember);
  };
  // A member's own block is an interface's, so it is told by the block around that.
  const isAddedMember = (property) => (property.declarations ?? []).some((d) => declarers.has(d.getSourceFile()) && ts.findAncestor(d, (at) => addedBlocks(d.getSourceFile()).includes(at)) !== undefined);
  const holdsParameter = (node) =>
    (ts.isTypeReferenceNode(node) && (checker.getTypeFromTypeNode(node).flags & ts.TypeFlags.TypeParameter) !== 0) || ts.forEachChild(node, holdsParameter) === true;
  const asks = (node) => {
    if (ts.isTypeOperatorNode(node) && node.operator === ts.SyntaxKind.KeyOfKeyword && (holdsParameter(node.type) || added(checker.getTypeFromTypeNode(node.type)))) return true;
    if (ts.isForInStatement(node) && added(checker.getTypeAtLocation(node.expression))) return true;
    return ts.forEachChild(node, asks) === true;
  };
  return sources.some(asks);
}

/**
 * What SOURCE puts where every file sees it: `declared`, the text of it ("" for
 * nothing), and `names`, every name declared there. `names` is undefined for a
 * file that is global as a whole: a script, one that references others, or one
 * that declares what can be seen without a name.
 */
export function globalsOf(source) {
  if (ts.isJsonSourceFile(source)) return { declared: "", names: [] };
  const whole =
    !ts.isExternalModule(source) ||
    source.referencedFiles.length + source.typeReferenceDirectives.length + source.libReferenceDirectives.length > 0 ||
    source.statements.some(ts.isNamespaceExportDeclaration);
  if (whole) return { declared: source.text, names: undefined };
  const blocks = addedBlocks(source);
  const names = blocks.map((block) => (block.body === undefined ? [] : declaredNames(block.body)));
  return { declared: blocks.map((block) => block.getText(source)).join("\n"), names: names.includes(undefined) ? undefined : [...new Set(names.flat())] };
}

/**
 * The typed program of the package at ROOT, every file read through READ, and
 * its SHAPE: one hash of the installed packages' files, and of every other file
 * its text, its outside, what each of its imports resolved to (a mention of a
 * global is an import of the file declaring it), and what it declares globally.
 * A file whose text BEFORE holds keeps the outside found then. `asksKeys` answers
 * whether a file may see an added global by its keys, for `reached`.
 */
export function programOf(root, read, before) {
  const config = path.join(root, "tsconfig.json");
  const parsed = ts.getParsedCommandLineOfConfigFile(config, {}, {
    ...ts.sys,
    onUnRecoverableConfigFileDiagnostic: (d) => {
      throw new Error(ts.flattenDiagnosticMessageText(d.messageText, "\n"));
    },
  });
  if (parsed.errors.length > 0) {
    throw new Error(ts.formatDiagnostics(parsed.errors, { getCanonicalFileName: (f) => f, getCurrentDirectory: () => root, getNewLine: () => "\n" }));
  }
  const { options, fileNames: rootNames } = parsed;
  const nameOf = (file) => {
    const library = file.indexOf(LIBRARY);
    return library === -1 ? path.relative(root, file) : file.slice(library + 1);
  };

  const imports = new Map();
  const host = ts.createCompilerHost(options, true);
  host.getCurrentDirectory = () => root;
  host.readFile = read;
  const resolved = ts.createModuleResolutionCache(root, host.getCanonicalFileName, options);
  host.resolveModuleNameLiterals = (literals, from, redirected, opts, source) =>
    literals.map((literal) => {
      const answer = ts.resolveModuleName(literal.text, from, opts, host, resolved, redirected, ts.getModeForUsageLocation(source, literal, opts));
      const target = answer.resolvedModule === undefined ? "" : nameOf(answer.resolvedModule.resolvedFileName);
      if (!imports.has(from)) imports.set(from, []);
      imports.get(from).push({ spec: literal.text, target, names: importedNames(literal) });
      return answer;
    });
  const program = ts.createProgram({ rootNames, options, host });

  const libraries = [];
  const own = [];
  for (const source of program.getSourceFiles()) {
    if (source.fileName.includes(LIBRARY)) libraries.push(`${nameOf(source.fileName)} ${hashOf(source.text)}`);
    else own.push({ source, name: nameOf(source.fileName), globals: globalsOf(source) });
  }
  const declarers = new Map();
  for (const { name, globals } of own) {
    for (const declared of globals.names ?? []) declarers.set(declared, [...(declarers.get(declared) ?? []), name]);
  }

  const bindings = new Map();
  for (const { source, name, globals } of own) {
    // The compiler asks for the JSX runtime of every file, and finds none from outside the package.
    const byName = (imports.get(source.fileName) ?? []).every(({ target, names }) => names !== undefined || target === "");
    if (!BINDINGS.test(name) || globals.declared !== "" || !byName) continue;
    const declarations = declarationsOf(source);
    if (declarations !== undefined) bindings.set(name, declarations);
  }
  /** What importing NAMES of TARGET sees: those declarations of a bindings file, else the file. */
  const seenBy = ({ spec, target, names }) =>
    bindings.has(target) && names !== undefined && names.every(({ name }) => bindings.get(target).has(name))
      ? names.map(({ name }) => [`${spec} ${name}`, `${target}#${name}`])
      : [[spec, target]];
  const sorted = (seen) => Object.fromEntries([...seen].sort(([a], [b]) => (a < b ? -1 : 1)));

  const files = {};
  for (const { source, name, globals } of own) {
    const text = hashOf(source.text);
    const known = before?.files[name];
    const seen = new Map((imports.get(source.fileName) ?? []).flatMap(seenBy));
    const mention = (words, into) => {
      for (const word of words) {
        for (const declarer of declarers.get(word) ?? []) if (declarer !== name) into.set(`global ${word} of ${declarer}`, declarer);
      }
    };
    if (declarers.size > 0) mention([...source.text.matchAll(WORDS)].map(([word]) => word), seen);
    const declarations = bindings.get(name);
    if (declarations !== undefined) {
      const taken = new Map((imports.get(source.fileName) ?? []).flatMap(({ spec, target, names = [] }) => names.map((one) => [one.as, seenBy({ spec, target, names: [one] })[0]])));
      const parts = new Map();
      for (const [declared, { seen: look, words }] of declarations) {
        const sees = new Map();
        for (const word of words) {
          if (taken.has(word)) sees.set(...taken.get(word));
          else if (word !== declared && declarations.has(word)) sees.set(word, `${name}#${word}`);
        }
        mention(words, sees);
        const part = `${name}#${declared}`;
        parts.set(declared, part);
        files[part] = { outside: hashOf(look), imports: sorted(sees), global: "", whole: false };
      }
      // Whoever takes the file whole sees each of its declarations.
      files[name] = { text, outside: "", imports: sorted(parts), global: "", whole: false };
      continue;
    }
    files[name] = {
      text,
      // Outside the package lie generated bindings and small shared modules: their whole text is their outside.
      outside: known?.text === text ? known.outside : name.startsWith("..") ? text : hashOf(outsideOf(source)),
      imports: sorted(seen),
      global: globals.declared === "" ? "" : hashOf(globals.declared),
      whole: globals.names === undefined,
    };
  }
  const asksKeys = () => asksForGlobals(program, own.map(({ source }) => source), new Set(own.filter(({ globals }) => globals.declared !== "").map(({ source }) => source)));
  return { program, asksKeys, shape: { libraries: hashOf(libraries.sort().join("\n")), files } };
}

/**
 * The files of AFTER whose result a change since BEFORE can reach: every one when
 * BEFORE is undefined. ASKSKEYS is `programOf`'s, asked at most once and only when
 * a file that declares something global is reached, since it needs the checker.
 */
export function reached(before, after, asksKeys) {
  const names = Object.keys(after.files);
  const every = new Set(names);
  if (before === undefined || before.libraries !== after.libraries) return every;
  // What stands in the global scope changed: nothing need name it to see it.
  const both = new Set([...Object.keys(before.files), ...names]);
  if ([...both].some((name) => (before.files[name]?.global ?? "") !== (after.files[name]?.global ?? ""))) return every;

  const importers = new Map();
  for (const name of names) {
    for (const target of Object.values(after.files[name].imports)) {
      if (!importers.has(target)) importers.set(target, []);
      importers.get(target).push(name);
    }
  }
  const looksOther = (name) => {
    const [was, is] = [before.files[name], after.files[name]];
    return was === undefined || was.outside !== is.outside || JSON.stringify(was.imports) !== JSON.stringify(is.imports);
  };
  const reach = new Set(names.filter(looksOther));
  // A set grows while it is walked, so this ends at the last importer.
  let asked = false;
  for (const name of reach) {
    if (after.files[name].whole) return every;
    if (after.files[name].global !== "" && !asked) {
      if (asksKeys()) return every;
      asked = true;
    }
    for (const importer of importers.get(name) ?? []) reach.add(importer);
  }
  for (const name of names) if (before.files[name]?.text !== after.files[name].text) reach.add(name);
  return reach;
}
