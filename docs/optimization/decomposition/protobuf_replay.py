"""The protobuf half of blast_radius.py: what a landing changed, and who it reruns.

A test unit is keyed on the messages its code names and on what those hold, never
on the bytes of generated code (testrun/internal/reuse/bindings.go). This reads
both sides of that rule from the sources:

- `changed_symbols` compares each landing's .proto files by top-level message, enum
  and service, comments left out. A file's path, syntax, options and public imports
  count for all it declares, as they do in the runner's fingerprint of a symbol.
- `Schema` holds today's symbols, what each holds, and which of them a source file
  names. In Go a comment names nothing, and a service's bare name only where it is
  written as the service's, since the main service is called what the product is.

It works on top-level symbols: a nested message counts as the one it is declared in.
"""

from __future__ import annotations

import re
import subprocess
from collections import defaultdict
from collections.abc import Iterable, Mapping
from dataclasses import dataclass
from pathlib import Path

# The one line of the repository that may spell the product's former name
# (daemon/reposcans/oldname_test.go).
FORMER_NAME_FILE = Path(__file__).resolve().parents[3] / "daemon/internal/dlog/logname.go"
FORMER_NAME = re.compile(r'^const formerLogPrefix = "([a-z]+)-([a-z]+)-"$', re.MULTILINE)


def former_names() -> tuple[tuple[str, str], ...]:
    """The former name as .proto files spell it, each beside the present one. Every landing before the rename carries it."""
    found = FORMER_NAME.search(FORMER_NAME_FILE.read_text())
    if found is None:
        raise ValueError(f"{FORMER_NAME_FILE} no longer holds the product's former name, which landings before the rename are read by")
    first, second = found.groups()
    return ((first + second, "zettel"), (f"{first}_{second}", "zettel"), (first.title() + second.title(), "Zettel"))


FORMER_NAMES = former_names()

SOURCES = "proto/src/"

# How git names a commit to both halves of the replay, which join a landing's Go to
# its messages by it.
COMMIT = "%H"

LEXEME = re.compile(r'"(?:\\.|[^"\\])*"|\'(?:\\.|[^\'\\])*\'|//[^\n]*|/\*.*?\*/|[A-Za-z0-9_.]+|\S', re.DOTALL)
IDENTIFIER = re.compile(rb"[A-Za-z_][A-Za-z0-9_]*")
TYPE_NAME = re.compile(r"\.?[A-Za-z_][A-Za-z0-9_.]*")

# What reaches every descriptor a unit links (bindings.go, globalTokens and fileWalk).
REGISTRY_WALK = frozenset((b"protoregistry", b"protodesc", b"GlobalFiles", b"GlobalTypes", b"ParentFile", b"FileDescriptor"))
FILE_WALK = re.compile(rb"\bFile_\w+\.Imports\b")

# A bare name written as a service's: after a ".", or opening a string that ends with
# it or goes on with a "/" (bindings.go, namesAService).
AS_A_SERVICE = re.compile(rb"(?:(?<=\.)|(?<=([\"'`])))([A-Za-z_][A-Za-z0-9_]*)(?(1)(?:/|\\|\1))")
GO_LEXEME = re.compile(rb'"(?:\\.|[^"\\\n])*"|`[^`]*`|\'(?:\\.|[^\'\\\n])*\'|//[^\n]*|/\*.*?\*/', re.DOTALL)

Symbol = tuple[str, str]  # The package and the top-level name, such as ("frontend.v1", "FeedRow").


@dataclass
class Declaration:
    kind: str
    # The declaration's own lexemes, comments left out.
    body: tuple[str, ...]


@dataclass
class ProtoFile:
    package: str
    # The syntax, edition, options and public imports, which are part of what each symbol says.
    facts: tuple[tuple[str, ...], ...]
    declares: dict[str, Declaration]


def parse(source: str) -> ProtoFile:
    source = present_name(source)
    parsed, facts = ProtoFile("", (), {}), []
    statement: list[str] = []
    depth = 0
    for lexeme in LEXEME.findall(source):
        if lexeme.startswith(("//", "/*")):
            continue
        statement.append(lexeme)
        depth += (lexeme == "{") - (lexeme == "}")
        if depth or lexeme not in (";", "}"):
            continue
        kind = statement[0]
        if kind == "package":
            parsed.package = statement[1]
        elif kind in ("syntax", "edition", "option") or statement[:2] == ["import", "public"]:
            facts.append(tuple(statement))
        elif kind in ("message", "enum", "service"):
            parsed.declares[statement[1]] = Declaration(kind, tuple(statement))
        elif kind == "extend":
            # Each extension is a symbol by itself, named by its field.
            for at, following in enumerate(statement):
                if following == "=":
                    parsed.declares[statement[at - 1]] = Declaration(kind, tuple(statement))
        elif kind not in ("import", ";"):
            raise ValueError(f"a .proto statement this reader does not know: {' '.join(statement[:6])}")
        statement = []
    if statement:
        raise ValueError(f"a .proto file ends inside a statement: {' '.join(statement[:6])}")
    parsed.facts = tuple(sorted(facts))
    return parsed


def changed_symbols(root: Path, since: str, until: str) -> dict[str, set[Symbol]]:
    """What each first-parent commit changed of the contract, by the commit's full hash."""
    log = subprocess.run(
        ["git", "log", "--first-parent", "-m", "--raw", "--no-abbrev", "--no-renames", f"--since={since}",
         f"--format=%x00{COMMIT}", until, "--", f"{SOURCES}*.proto"],
        cwd=root, check=True, capture_output=True, text=True,
    ).stdout
    edits: dict[str, list[tuple[str, str, str]]] = {}
    for entry in log.split("\0"):
        if entry.strip():
            name, *lines = entry.split("\n")
            edits[name] = [(present_name(path), *said.split()[2:4]) for said, _, path in (line.partition("\t") for line in lines) if said.startswith(":")]
    parsed = read_blobs(root, {blob for files in edits.values() for _, *blobs in files for blob in blobs})
    return {name: changed_between([(path, parsed[old]) for path, old, _ in files if old in parsed],
                                  [(path, parsed[new]) for path, _, new in files if new in parsed])
            for name, files in edits.items()}


def present_name(text: str) -> str:
    for old, new in FORMER_NAMES:
        text = text.replace(old, new)
    return text


def read_blobs(root: Path, blobs: set[str]) -> dict[str, ProtoFile]:
    wanted = sorted(blob for blob in blobs if blob.strip("0"))
    out = subprocess.run(["git", "cat-file", "--batch"], cwd=root, check=True, capture_output=True,
                         input="\n".join(wanted).encode()).stdout
    parsed, at = {}, 0
    for blob in wanted:
        end = out.index(b"\n", at)
        size = int(out[at:end].split()[2])
        parsed[blob] = parse(out[end + 1 : end + 1 + size].decode())
        at = end + 1 + size + 1
    return parsed


def changed_between(before: Iterable[tuple[str, ProtoFile]], after: Iterable[tuple[str, ProtoFile]]) -> set[Symbol]:
    """The symbols one side lacks, or says otherwise. One that moved to another file is changed."""
    def said(files: Iterable[tuple[str, ProtoFile]]) -> dict[Symbol, object]:
        return {(file.package, name): (path, file.facts, declared.body) for path, file in files for name, declared in file.declares.items()}

    old, new = said(before), said(after)
    return {symbol for symbol in old.keys() | new.keys() if old.get(symbol) != new.get(symbol)}


def go_code(text: bytes) -> bytes:
    """Go source without its comments, a string that holds what looks like one left whole."""
    return GO_LEXEME.sub(lambda found: b" " if found[0].startswith((b"//", b"/*")) else found[0], text)


class Schema:
    """Today's contract: its symbols, what each holds, and the names generated code gives them."""

    def __init__(self, root: Path) -> None:
        files = {str(path.relative_to(root / SOURCES)): parse(path.read_text()) for path in sorted((root / SOURCES).rglob("*.proto"))}
        self.symbols: set[Symbol] = {(file.package, name) for file in files.values() for name in file.declares}
        self.by_token: dict[bytes, set[Symbol]] = defaultdict(set)
        self.by_service: dict[bytes, set[Symbol]] = defaultdict(set)
        self.held_by: dict[Symbol, set[Symbol]] = defaultdict(set)
        self.packages = {file.package for file in files.values()}
        for path, file in files.items():
            for name, declared in file.declares.items():
                symbol = (file.package, name)
                for token in tokens(name, declared):
                    self.by_token[token.encode()].add(symbol)
                self.by_token[f"File_{re.sub(r'[^A-Za-z0-9_]', '_', path.removesuffix('.proto'))}_proto".encode()].add(symbol)
                if declared.kind == "service":
                    self.by_service[name.encode()].add(symbol)
                for held in self.holds(file.package, declared):
                    self.held_by[held].add(symbol)

    def holds(self, package: str, declared: Declaration) -> set[Symbol]:
        """The top-level symbols a declaration's fields, or a service's methods, name. An option holds nothing."""
        found = set()
        brackets, option, before = 0, False, ""
        for lexeme in declared.body:
            brackets += (lexeme == "[") - (lexeme == "]")
            option = lexeme == "option" and before in ("{", ";", "}") or option and before != ";"
            before = lexeme
            if brackets or option or not TYPE_NAME.fullmatch(lexeme):
                continue
            parts = lexeme.strip(".").split(".")
            qualified = ".".join(parts[:2])
            symbol = (qualified, parts[2]) if qualified in self.packages and len(parts) > 2 else (package, parts[0])
            if symbol in self.symbols:
                found.add(symbol)
        return found

    def named(self, text: bytes) -> tuple[frozenset[Symbol], bool]:
        """The symbols a file names, and whether it walks the global registry."""
        words = set(IDENTIFIER.findall(text))
        hit: set[Symbol] = set()
        for word in words:
            hit |= self.by_token.get(word, set())
            at = word.find(b"_", 1)
            while at > 0:
                hit |= self.by_token.get(word[:at], set())
                at = word.find(b"_", at + 1)
        for found in AS_A_SERVICE.finditer(text):
            hit |= self.by_service.get(found[2], set())
        return frozenset(hit), bool(words & REGISTRY_WALK) or bool(FILE_WALK.search(text))

    def reach(self, changed: Iterable[Symbol]) -> set[Symbol]:
        """CHANGED and every symbol that holds one of them, however far up."""
        seen = set(changed)
        pending = list(seen)
        while pending:
            for holder in self.held_by.get(pending.pop(), ()):
                if holder not in seen:
                    seen.add(holder)
                    pending.append(holder)
        return seen

    def closed(self, named: Iterable[Symbol]) -> set[Symbol]:
        """NAMED and every symbol one of them holds, however far down: what a unit's key has."""
        holds: Mapping[Symbol, set[Symbol]] = defaultdict(set)
        for held, holders in self.held_by.items():
            for holder in holders:
                holds[holder].add(held)
        seen = set(named)
        pending = list(seen)
        while pending:
            for held in holds[pending.pop()] - seen:
                seen.add(held)
                pending.append(held)
        return seen


def tokens(name: str, declared: Declaration) -> list[str]:
    """What generated Go calls a symbol. A name that goes on with an underscore is a name of it too."""
    camel = re.sub(r"_([a-z])", lambda found: found[1].upper(), name)
    if declared.kind == "extend":
        camel = camel[0].upper() + camel[1:]
        return [name, f"E_{camel}"]
    if declared.kind != "service":
        return [name, camel, f"{name}Schema", f"{camel}Schema"]
    methods = [declared.body[at + 1] for at, lexeme in enumerate(declared.body) if lexeme == "rpc"]
    return [*(f"{name}{suffix}" for suffix in ("Client", "Handler", "Name")), f"New{name}Client", f"New{name}Handler",
            f"Unimplemented{name}Handler", *(f"{name}{method}Procedure" for method in methods)]
