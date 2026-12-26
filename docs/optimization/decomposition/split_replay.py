"""What a split still to be made would change in blast_radius.py's figures.

Reads a list in movedecls' own form (`old package<TAB>declaration<TAB>new package`)
and rebuilds the import graph as it would stand after it: each package that imports
the old one imports the new ones whose names it uses, and each new one what its own
declarations use. Nothing is moved, and names are read from the text, so it is an
estimate: movedecls is what says whether the list can be made.
"""

from __future__ import annotations

import re
from collections import defaultdict
from collections.abc import Callable, Iterable, Iterator
from dataclasses import dataclass, field
from pathlib import Path

IMPORT = re.compile(r'^\s*(?:import\s+)?(?:(\w+)\s+)?"([^"]+)"')
STARTS = re.compile(r"(?:func (?:\((?:\w+\s+)?\*?(?P<recv>\w+)(?:\[[^\]]*\])?\) )?(?P<func>\w+)|(?:type|const|var) (?P<name>\w+)|(?P<block>const|var|type|import) \()")
MEMBER = re.compile(r"\t(\w+)")
WORD = re.compile(r"(?<![\w.])\w+")


@dataclass
class Source:
    """One Go file: what its imports are called, and its text by top-level declaration."""

    imports: dict[str, str] = field(default_factory=dict)
    declares: list[tuple[str, str]] = field(default_factory=list)


def read_source(path: Path) -> Source:
    source, lines, at, doc = Source(), path.read_text().splitlines(), 0, []
    while at < len(lines):
        line = lines[at]
        found = STARTS.match(line)
        if not found:
            doc = [*doc, line] if line.startswith("//") else []
            if line.startswith("import "):
                note_import(source, line)
            at += 1
            continue
        end = at
        if line.endswith(("{", "(")) or found["block"]:
            while end + 1 < len(lines) and not lines[end].startswith(("}", ")")):
                end += 1
        body = lines[at : end + 1]
        if found["block"] == "import":
            for each in body[1:-1]:
                note_import(source, each)
        elif found["block"]:
            source.declares.extend(members(doc, body[1:-1]))
        else:
            name = found["recv"] or found["func"] or found["name"]
            source.declares.append((name, "\n".join([*doc, *body])))
        doc, at = [], end + 1
    return source


def note_import(source: Source, line: str) -> None:
    if found := IMPORT.match(line):
        source.imports[found[1] or re.sub(r"^.*/(?=[^/]+$)", "", re.sub(r"/v\d+$", "", found[2]))] = found[2]


def members(doc: list[str], body: list[str]) -> Iterator[tuple[str, str]]:
    """The members of a const, var or type block, each with the comment above it."""
    name, text = "", list(doc)
    for line in body:
        found = MEMBER.match(line)
        if name and (found or line.startswith("\t//")):
            yield name, "\n".join(text)
            name, text = "", []
        text.append(line)
        name = name or (found[1] if found else "")
    if name:
        yield name, "\n".join(text)


def sources(directory: Path, tests: bool) -> list[Source]:
    return [read_source(path) for path in sorted(directory.glob("*.go")) if path.name.endswith("_test.go") == tests]


@dataclass
class Moved:
    """A package a split leaves or makes: the text it holds and what that text imports."""

    text: list[str] = field(default_factory=list)
    imports: set[str] = field(default_factory=set)


def split(old: str, directory: Path, homes: dict[str, dict[str, str]], short: Callable[[str], str]) -> dict[str, Moved]:
    """The packages OLD becomes, HOMES naming the new home of each declaration that leaves any package."""
    files, leaving = sources(directory, tests=False), homes[old]
    declared = {name for source in files for name, _ in source.declares}
    if unknown := leaving.keys() - declared:
        raise SystemExit(f"--split: {old} declares no {', '.join(sorted(unknown))}")
    made: dict[str, Moved] = defaultdict(Moved)
    made[old]
    for source in files:
        for name, text in source.declares:
            at = leaving.get(name, old)
            words = set(WORD.findall(without_comments(text)))
            made[at].text.append(text)
            made[at].imports |= {leaving.get(used, old) for used in words & declared} | homes_used(source, text, homes, short)
            made[at].imports |= {path for path in (short(source.imports[each]) for each in words & source.imports.keys()) if path not in homes}
    for at, package in made.items():
        package.imports.discard(at)
    return dict(made)


def used_homes(directory: Path, tests: bool, homes: dict[str, dict[str, str]], short: Callable[[str], str]) -> set[str]:
    """Where the split leaves what the files of DIRECTORY use of the packages it takes from."""
    return {home for source in sources(directory, tests) for _, text in source.declares for home in homes_used(source, text, homes, short)}


def homes_used(source: Source, text: str, homes: dict[str, dict[str, str]], short: Callable[[str], str]) -> set[str]:
    """Where the split leaves what TEXT, of the file SOURCE, uses of the packages it takes from."""
    found = set()
    for alias, path in source.imports.items():
        if (old := short(path)) in homes:
            found |= {homes[old].get(name, old) for name in re.findall(rf"\b{alias}\.(\w+)", without_comments(text))}
    return found


def without_comments(text: str) -> str:
    return re.sub(r"//[^\n]*", "", text)


def read_split(paths: Iterable[Path]) -> dict[str, dict[str, str]]:
    """The new home of each declaration that leaves, by the package it leaves."""
    homes: dict[str, dict[str, str]] = defaultdict(dict)
    for path in paths:
        for line in path.read_text().splitlines():
            if line.strip() and not line.startswith("#"):
                old, name, new = line.split("\t")[:3]
                if new != "-":
                    homes[old][name] = new
    return dict(homes)
