#!/usr/bin/env -S uv run
"""How much of the daemon's test work a typical commit reruns.

Replays the daemon commits of the last weeks against the import graph of the
checkout as it stands now, and says how many test packages each would rerun,
the CPU those cost in a merge gate, and how often it reaches each component.
Run it before and after a change to the package layout: the commits are the
same, so only the layout moves the figures.

A commit is replayed by declaration. `moves.tsv` beside this file says where a
declaration lives now (`old package<TAB>declaration<TAB>new package`), so an old
change to a type that has since moved counts against the package that holds it.

A landing's .proto files are replayed too, by top-level message (protobuf_replay.py):
a changed message counts against every test whose linked code names it, or names a
message that holds it, which is how the runner keys a test. The first figures leave
protobuf out and the second count it.

The CPU of a package is the mean of what its units used in each merge gate of the
metrics store's window. A package the store has not seen under its present name counts
as 0 and is named, so a new package is never silently free.
"""

# /// script
# requires-python = ">=3.10"
# dependencies = []
# ///

from __future__ import annotations

import argparse
import json
import re
import statistics
import subprocess
import sys
from collections import Counter, defaultdict
from collections.abc import Iterable, Iterator
from dataclasses import dataclass, field
from pathlib import Path

import divide_replay
import protobuf_replay
import split_replay

HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[2]
DAEMON = ROOT / "daemon"
MODULE = "zettel/daemon/"
INTEGRATION = "integration"
GENERATED = "zettel/proto/"

DECLARATION = re.compile(
    r"(?:func (?:\((?:\w+\s+)?\*?(?P<recv>\w+)(?:\[[^\]]*\])?\) )?(?P<func>\w+)"
    r"|type (?P<type>\w+)|(?:const|var) (?P<value>\w+)|(?P<block>const|var|type|import) \()"
)
MEMBER = re.compile(r"\t(\w+)")


@dataclass
class Package:
    imports: set[str]
    test_imports: set[str]
    tested: bool
    directory: Path
    # The messages its files name, its test files included, as the runner reads them,
    # and whether one of them walks every message the test links.
    names: frozenset[protobuf_replay.Symbol] = frozenset()
    walks: bool = False


@dataclass
class Commit:
    name: str
    # The commit's full hash, which is how what it changed of the contract is found.
    at: str = ""
    # The declarations each production package changed; "" is one it could not name.
    changed: dict[str, set[str]] = field(default_factory=lambda: defaultdict(set))
    # The test files it changed, by package.
    tests: dict[str, set[str]] = field(default_factory=lambda: defaultdict(set))


def short(path: str) -> str:
    """A daemon package by its path in the module, any other by its import path."""
    return path.removeprefix(MODULE)


def read_packages(tags: str) -> dict[str, Package]:
    """The daemon's packages, and every other package of the checkout they or their tests link."""
    out = subprocess.run(
        ["go", "list", f"-tags={tags}", "-deps", "-test",
         "-json=ImportPath,Dir,ForTest,Standard,Imports,TestImports,XTestImports,TestGoFiles,XTestGoFiles", "./..."],
        cwd=DAEMON, check=True, capture_output=True, text=True,
    ).stdout
    decoder, at, listed = json.JSONDecoder(), 0, []
    while at < len(out):
        package, at = decoder.raw_decode(out, at)
        while at < len(out) and out[at].isspace():
            at += 1
        # A package's test variants and the test's own main repeat what its entry says.
        if not (package.get("Standard") or package.get("ForTest") or package["ImportPath"].endswith(".test")):
            if Path(package["Dir"]).is_relative_to(ROOT):
                listed.append(package)
    inside = {package["ImportPath"] for package in listed}

    def linked(package: dict, *lists: str) -> set[str]:
        return {short(path) for name in lists for path in package.get(name) or () if path in inside}

    return {
        short(package["ImportPath"]): Package(
            imports=linked(package, "Imports"),
            test_imports=linked(package, "TestImports", "XTestImports"),
            tested=package["ImportPath"].startswith(MODULE) and bool(package.get("TestGoFiles") or package.get("XTestGoFiles")),
            directory=Path(package["Dir"]),
        )
        for package in listed
    }


def read_commits(since: str, until: str) -> list[Commit]:
    """Every first-parent commit touching the daemon's Go, by declaration."""
    log = subprocess.run(
        ["git", "log", "--first-parent", "-m", "-p", "-U0", "--no-color", "--no-ext-diff", f"--since={since}",
         f"--format=%x00{protobuf_replay.COMMIT} %h %s", until, "--", "daemon/*.go"],
        cwd=ROOT, check=True, capture_output=True, text=True, errors="replace",
    ).stdout
    return [parse_commit(entry) for entry in log.split("\0") if entry.strip()]


def parse_commit(entry: str) -> Commit:
    lines = iter(entry.splitlines())
    at, _, title = next(lines).partition(" ")
    commit = Commit(title, at)
    package, test, inside, block = "", False, "", False
    for line in lines:
        if line.startswith("diff --git "):
            path = line.rsplit(" b/", 1)[1].removeprefix("daemon/")
            package, test = path.rpartition("/")[0], path.endswith("_test.go")
            if test:
                commit.tests[package].add(path.rpartition("/")[2])
            else:
                commit.changed[package]
            continue
        if line.startswith("@@"):
            found = DECLARATION.match(line.split("@@", 2)[2].strip())
            inside, block = declared(found), bool(found and found["block"])
            continue
        if test or line[:1] not in ("+", "-") or line.startswith(("+++", "---")):
            continue
        body = line[1:]
        if found := DECLARATION.match(body):
            inside, block = declared(found), bool(found["block"])
            if inside:
                commit.changed[package].add(inside)
        elif block and (member := MEMBER.match(body)):
            commit.changed[package].add(member[1])
        elif inside and body.startswith(("\t", "}", ")")):
            commit.changed[package].add(inside)
    return commit


def declared(found: re.Match[str] | None) -> str:
    if not found:
        return ""
    if found["func"]:
        return f"{found['recv']}.{found['func']}" if found["recv"] else found["func"]
    return found["type"] or found["value"] or ""


def read_moves(path: Path) -> dict[tuple[str, str], str]:
    moves: dict[tuple[str, str], str] = {}
    if path.exists():
        for line in path.read_text().splitlines():
            if line and not line.startswith("#"):
                old, name, new = line.split("\t")
                moves[old, name] = new
    return moves


def present_home(package: str, name: str, moves: dict[tuple[str, str], str]) -> str:
    """Where a declaration lives now, a method with the type it is on."""
    seen = {package}
    while True:
        new = moves.get((package, name)) or moves.get((package, name.partition(".")[0])) or moves.get((package, "*"))
        if new is None:
            return package
        if new in seen:
            raise ValueError(f"moves.tsv sends {name} in a circle through {new}")
        seen.add(new)
        package = new


def closure(seeds: Iterable[str], packages: dict[str, Package]) -> set[str]:
    seen, pending = set(seeds), list(seeds)
    while pending:
        for imported in packages[pending.pop()].imports:
            if imported not in seen and imported in packages:
                seen.add(imported)
                pending.append(imported)
    return seen


def read_cpu(window: str) -> dict[str, float]:
    """Each daemon package's mean CPU-seconds a gate run, its chunks and vet summed.

    They are summed run by run. A package runs in more chunks when the gate is wide,
    so the mean of each chunk over the window, added up, counts more chunks than any
    run had: it read internal/merge at 73 when its runs cost 35 (2026-12-26). Two
    minutes hold one run: a run's units are pushed at one instant.
    """
    units = 'last_over_time(zettel_test_unit_cpu_seconds{suite="daemon",trigger="merge_queue"}[2m])'
    packages = f'sum by (package) (label_replace({units}, "package", "$1", "unit", "daemon:(.*?)(#[0-9]+|:vet)?"))'
    out = subprocess.run(
        [str(ROOT / "skills/zettel-metrics/run.sh"), "--query", f"avg_over_time({packages}[{window}:2m])"],
        check=True, capture_output=True, text=True,
    ).stdout
    rows = (line.removeprefix("package=").split("\t") for line in out.splitlines())
    return {package: float(value) for package, value in rows}


def quantile(values: list[float], at: float) -> float:
    ordered = sorted(values)
    return ordered[min(len(ordered) - 1, int(at * len(ordered)))]


def spread(values: list[float]) -> str:
    return f"p50 {quantile(values, 0.5):6.0f}   p90 {quantile(values, 0.9):6.0f}   mean {statistics.mean(values):6.1f}"


@dataclass
class Landing:
    """One commit as the packages are named now."""

    production: set[str]
    tests: set[str]
    symbols: set[protobuf_replay.Symbol]


def replay(commits: list[Commit], contract: dict[str, set[protobuf_replay.Symbol]], packages: dict[str, Package],
           moves: dict[tuple[str, str], str]) -> list[Landing]:
    landings = []
    for commit in commits:
        production = {
            home
            for package, names in commit.changed.items()
            for home in ({present_home(package, name, moves) for name in names} or {present_home(package, "", moves)})
            if home in packages
        }
        tests = {home for package in commit.tests if (home := present_home(package, "", moves)) in packages}
        if production or tests:
            landings.append(Landing(production, tests, contract.pop(commit.at, set())))
    # What is left changed the contract and none of the daemon's Go.
    landings += [Landing(set(), set(), symbols) for symbols in contract.values() if symbols]
    return landings


def note_names(packages: dict[str, Package], schema: protobuf_replay.Schema) -> None:
    for name, package in packages.items():
        if not name.startswith(GENERATED):
            package.names, package.walks = schema.named(package_text(package.directory))


def package_text(directory: Path, tests_alone: bool = False) -> bytes:
    """What the runner reads of a package for a test that links it: its directory, tests included, and its testdata."""
    held = [*(path for path in directory.iterdir() if path.name.endswith("_test.go") or not tests_alone),
            *(directory / "testdata").rglob("*")]
    texts = ((path, path.read_bytes()) for path in sorted(held) if path.is_file() and path.suffix != ".md")
    return b"\n".join(protobuf_replay.go_code(text) if path.suffix == ".go" else text for path, text in texts)


def keyed_symbols(linked: set[str], packages: dict[str, Package], schema: protobuf_replay.Schema) -> set[protobuf_replay.Symbol]:
    """The messages the key of a test that links these packages holds."""
    generated = {name.removeprefix(GENERATED).replace("/", ".") for name in linked if name.startswith(GENERATED)}
    walks = any(packages[name].walks for name in linked)
    named = schema.symbols if walks else set().union(*(packages[name].names for name in linked))
    return schema.closed(symbol for symbol in named if symbol[0] in generated)


def cut(packages: dict[str, Package], spec: str, edges_only: bool = False) -> None:
    """Drops the imports a layout still to be made would not have.

    SPEC is `packages:prefixes`, both separated by commas: each of the packages
    loses every direct import that reaches a package under one of the prefixes.
    That cuts its ties to whatever else lies on the way too, so naming many
    packages at once cuts the components from each other as well. With EDGES_ONLY
    a package loses only its own import of a package under a prefix.
    """
    names, _, prefixes = spec.partition(":")
    under = tuple(prefixes.split(","))
    if not prefixes or (unknown := [name for name in names.split(",") if name not in packages]):
        sys.exit(f"--cut {spec}: want packages:prefixes" + (f", and no package is named {', '.join(unknown)}" if prefixes else ""))
    for name in names.split(","):
        package = packages[name]
        reaching = {
            d for d in (package.imports | package.test_imports) & packages.keys()
            if d != name and any(p.startswith(under) and p != name for p in ({d} if edges_only else closure({d}, packages)))
        }
        package.imports -= reaching
        package.test_imports -= reaching


def unname(packages: dict[str, Package], spec: str, schema: protobuf_replay.Schema) -> None:
    name, _, messages = spec.partition(":")
    gone = {tuple(message.rsplit(".", 1)) for message in messages.split(",")}
    if name not in packages or gone - packages[name].names:
        sys.exit(f"--unname {spec}: want a package and messages it names")
    packages[name].names -= gone


def rerun_rate(affected: list[set[str]], tested: set[str]) -> dict[str, float]:
    return {name: sum(name in names for names in affected) / len(affected) for name in tested}


def print_widest(count: int, landings: list[Landing], by_go: list[set[str]], reads: dict[str, set[str]],
                 packages: dict[str, Package], schema: protobuf_replay.Schema) -> None:
    """The packages whose edits rerun the most tests, and those whose names of messages do."""
    readers = defaultdict(set)
    for name, linked in reads.items():
        for package in linked:
            readers[package].add(name)
    edits = {package: sum(package in landing.production for landing in landings) for package in packages}
    print("\nThe packages whose edits rerun the most: landings that edit them, test packages each reruns, the two multiplied:")
    for package in sorted(packages, key=lambda each: -edits[each] * len(readers[each]))[:count]:
        print(f"  {package:36} {edits[package]:4} {len(readers[package]):4} {edits[package] * len(readers[package]):6}")

    alone, through = defaultdict(int), defaultdict(lambda: defaultdict(int))
    for landing, rerun in zip(landings, by_go):
        changed = schema.reach(landing.symbols)
        naming = {name: hit for name, package in packages.items() if (hit := changed if package.walks else package.names & changed)}
        for test, linked in reads.items() if naming else ():
            if test in rerun:
                continue
            generated = {name.removeprefix(GENERATED).replace("/", ".") for name in linked if name.startswith(GENERATED)}
            tied = [(name, hit) for name in naming.keys() & linked if (hit := {symbol for symbol in naming[name] if symbol[0] in generated})]
            if len(tied) == 1:
                [(name, hit)] = tied
                alone[name] += 1
                for symbol in hit:
                    through[name][symbol] += 1
    print("\nThe packages whose names of messages rerun the most: the reruns only they cause, over all landings, and the messages"
          "\nthey name that a landing changed, or that hold one it changed:")
    for package in sorted(alone, key=lambda each: -alone[each])[:count]:
        named = sorted(through[package].items(), key=lambda each: -each[1])[:6]
        print(f"  {package:36} {alone[package]:5}   {', '.join(f'{name} {times}' for (_, name), times in named)}")


def simulate_split(packages: dict[str, Package], homes: dict[str, dict[str, str]], schema: protobuf_replay.Schema) -> None:
    """Lays the packages out as a list of moves still to be made would (split_replay.py)."""
    made = {old: split_replay.split(old, packages[old].directory, homes, short) for old in homes}
    for name, package in packages.items():
        for tests, imports in ((False, package.imports), (True, package.test_imports)):
            if imports & homes.keys():
                imports.difference_update(homes)
                imports.update(split_replay.used_homes(package.directory, tests, homes, short) - {name})
    for old, parts in made.items():
        packages[old].imports = set()
        # Its tests and their data are taken to stay.
        packages[old].names, packages[old].walks = schema.named(package_text(packages[old].directory, tests_alone=True))
        packages[old].test_imports |= parts.keys() - {old}
    for old, parts in made.items():
        for name, moved in parts.items():
            text = "\n".join(moved.text).encode()
            named, walks = schema.named(protobuf_replay.go_code(text))
            package = packages.setdefault(name, Package(set(), set(), False, packages[old].directory))
            package.imports |= moved.imports
            package.names, package.walks = package.names | named, package.walks or walks
    for package in packages.values():
        package.imports.intersection_update(packages)


def declarations(text: str) -> Iterator[str]:
    """The top-level declarations of a Go file, spelled as a commit's are."""
    block = False
    for line in text.splitlines():
        if found := DECLARATION.match(line):
            block = bool(found["block"]) and found["block"] != "import"
            if name := declared(found):
                yield name
        elif block and (member := MEMBER.match(line)):
            yield member[1]


def print_division(name: str, commits: list[Commit], go: int, reads: dict[str, set[str]], packages: dict[str, Package],
                   moves: dict[tuple[str, str], str], cpu: dict[str, float]) -> None:
    """What cutting the package NAME in two could save of its own edits' reruns (divide_replay.py)."""
    if name not in reads:
        sys.exit(f"--divide {name}: no package of that name has tests")
    alone = []
    for commit in commits:
        changed = defaultdict(set)
        for package, names in commit.changed.items():
            for each in names or {""}:
                changed[present_home(package, each, moves)].add(each)
        edited = {test for package, tests in commit.tests.items() if present_home(package, "", moves) == name for test in tests}
        if (name in changed or edited) and not changed.keys() & (reads[name] - {name}):
            alone.append((changed[name], edited))
    division = divide_replay.divide(packages[name].directory, alone, declarations)
    runs, part = division.best()
    counted = (lambda times: f"{times * cpu[name] / go:.1f} CPU-seconds a commit") if name in cpu else (lambda times: f"{times:.1f} runs of its tests")
    print(f"\n{name} cut in two: {len(alone)} landings edit it and nothing else it links, {counted(len(alone))}."
          f"\nThe best cut found spares {counted(runs)} of that, with nothing shared and the contract free. Its smaller half:"
          f"\n  {', '.join(sorted(min(part, division.shares.keys() - part, key=len)))}")


def check_records(directory: Path, reads: dict[str, set[str]], packages: dict[str, Package], schema: protobuf_replay.Schema) -> None:
    """Holds the messages this gives each test to those in the runner's newest record of it."""
    records = {name: json.loads(path.read_text()) for name in reads
               if (path := directory / f"daemon@{name.replace('/', '%')}" / "newest.pass").exists()}
    # The newest commit that a whole gate ran, not one a targeted run left a few records of.
    gates = Counter(record["commit"] for record in records.values())
    newest = max((record for record in records.values() if gates[record["commit"]] >= len(records) // 5), key=lambda record: record["passed_at"])["commit"]
    off = {}
    for name, record in records.items():
        if record["commit"] == newest:
            named = (key.removeprefix("@proto ").split(".") for key in record["manifest"] if key.startswith("@proto "))
            recorded = {(".".join(parts[:2]), parts[2]) for parts in named}
            mine = keyed_symbols(reads[name], packages, schema)
            off[name] = len(mine - recorded), len(recorded - mine), len(recorded)
    print(f"\nThe messages of {sum(not (more or fewer) for more, fewer, _ in off.values())} of {len(off)} test packages "
          f"are those of the runner's records at {newest[:10]}. The rest, too many, missing and recorded:")
    for name, (more, fewer, recorded) in sorted(off.items(), key=lambda each: -sum(each[1][:2])):
        if more or fewer:
            print(f"  {name:32} {more:5} {fewer:5} {recorded:6}")


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--since", default="4 weeks", help="how far back to replay, as git log takes it")
    parser.add_argument("--until", default="master", help="the last commit replayed; name one commit to compare two layouts")
    parser.add_argument("--window", default="30d", help="the metrics window the CPU is averaged over")
    parser.add_argument("--moves", type=Path, default=HERE / "moves.tsv")
    parser.add_argument("--without-cpu", action="store_true", help="count packages alone, asking the metrics store nothing")
    parser.add_argument("--cut", action="append", default=[], metavar="PACKAGES:PREFIXES",
                        help="replay as if these packages imported nothing that reaches a package under these prefixes")
    parser.add_argument("--cut-edge", action="append", default=[], metavar="PACKAGES:PREFIXES",
                        help="replay as if these packages did not themselves import a package under these prefixes")
    parser.add_argument("--split", action="append", default=[], type=Path, metavar="SPEC",
                        help="replay as if the moves of this list, in movedecls' form, had been made")
    parser.add_argument("--divide", action="append", default=[], metavar="PACKAGE",
                        help="say what cutting this package in two could save of the reruns its own edits cause")
    parser.add_argument("--unname", action="append", default=[], metavar="PACKAGE:MESSAGES",
                        help="replay as if this package named none of these messages, such as frontend.v1.FeedRow")
    parser.add_argument("--widest", type=int, default=0, metavar="N",
                        help="name the N packages whose edits, and the N whose names of messages, cause the most reruns")
    parser.add_argument("--check-records", type=Path, metavar="DIRECTORY",
                        help="compare the messages of each test with the runner's records, in test-passes of Zettel's home")
    parser.add_argument("--costliest", type=int, default=0, metavar="N",
                        help="name the N packages whose unit tests cost the most CPU a commit")
    args = parser.parse_args()

    packages = read_packages("")
    schema = protobuf_replay.Schema(ROOT)
    note_names(packages, schema)
    moves, homes = read_moves(args.moves), split_replay.read_split(args.split)
    simulate_split(packages, homes, schema)
    moves |= {(old, name): new for old, leaving in homes.items() for name, new in leaving.items()}
    for spec in args.cut:
        cut(packages, spec)
    for spec in args.cut_edge:
        cut(packages, spec, edges_only=True)
    for spec in args.unname:
        unname(packages, spec, schema)
    tested = {name for name, package in packages.items() if package.tested}
    reads = {name: closure({name} | (packages[name].test_imports & packages.keys()), packages) for name in tested}
    keyed = {name: keyed_symbols(linked, packages, schema) for name, linked in reads.items()}
    daemon = closure({name for name in packages if name.startswith(("cmd/", INTEGRATION))}, packages)
    cpu = {} if args.without_cpu else read_cpu(args.window)

    commits = read_commits(args.since, args.until)
    landings = replay(commits, protobuf_replay.changed_symbols(ROOT, args.since, args.until), packages, moves)
    go = [landing for landing in landings if landing.production or landing.tests]
    if not go:
        sys.exit(f"no commit since {args.since} touches the daemon's Go")
    by_go = [{name for name in tested if name in landing.tests or reads[name] & landing.production} for landing in landings]
    reruns = [names | {name for name in tested if keyed[name] & landing.symbols} for names, landing in zip(by_go, landings)]

    print(f"{len(go)} commits since {args.since}, against {len(tested)} test packages of "
          f"{sum(not name.startswith('zettel/') for name in packages)}, and {len(landings) - len(go)} of the contract alone\n")
    for title, affected in (("by Go alone", by_go[: len(go)]), ("protobuf counted", reruns)):
        print(f"{title:17} test packages rerun and relinked   {spread([len(names) for names in affected])}")
        if cpu:
            print(f"{'':17} their unit-test CPU-seconds        {spread([sum(cpu.get(name, 0) for name in names) for names in affected])}")
    if cpu and (unseen := sorted(name for name in tested if name not in cpu)):
        print(f"  no CPU recorded for: {', '.join(unseen)}")
    if args.costliest:
        by_go_alone, rate = rerun_rate(by_go[: len(go)], tested), rerun_rate(reruns, tested)
        print("\nThe costliest unit tests: CPU-seconds a run, how often a commit reruns them by Go alone and with protobuf, the first by the last:")
        for name in sorted(tested, key=lambda name: -cpu.get(name, 0) * rate[name])[: args.costliest]:
            print(f"  {name:32} {cpu.get(name, 0):6.1f}   {100 * by_go_alone[name]:3.0f}%   {100 * rate[name]:3.0f}%   {cpu.get(name, 0) * rate[name]:5.1f}")
    for name in args.divide:
        print_division(name, commits, len(go), reads, packages, moves, cpu)
    if args.widest:
        print_widest(args.widest, landings, by_go, reads, packages, schema)
    whole = sum(bool(landing.production & daemon) or INTEGRATION in landing.tests for landing in go)
    print(f"\nthe whole-daemon integration suite reruns on {100 * whole / len(go):.0f}% of them")

    components = json.loads((DAEMON / "components.json").read_text())["components"]
    print("\nHow often a suite linking one component, and all it imports, would rerun by Go alone, and how many of the landings"
          "\nthat edit the component edit no other:")
    owner = {package: name for name, component in components.items() for package in component["packages"]}
    edited = [{owner[package] for package in landing.production if package in owner} for landing in go]
    for name, component in components.items():
        linked = closure({p for p in component["packages"] if p in packages}, packages)
        hits = sum(bool(landing.production & linked) for landing in go)
        ours = sum(not each.startswith("zettel/") for each in linked)
        editing = [names for names in edited if name in names]
        inside = sum(len(names) == 1 for names in editing)
        share = f"{100 * inside / len(editing):3.0f}% of {len(editing):3}" if editing else "none edits it"
        print(f"  {name:20} {100 * hits / len(go):3.0f}%   links {ours:3} packages   {share}")
    if args.check_records:
        check_records(args.check_records, reads, packages, schema)


if __name__ == "__main__":
    main()
