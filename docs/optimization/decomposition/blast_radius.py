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

The CPU of a package is its units' mean over the merge gates of the metrics
store's window. A package the store has not seen under its present name counts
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
from collections import defaultdict
from collections.abc import Iterable, Iterator
from dataclasses import dataclass, field
from pathlib import Path

HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[2]
DAEMON = ROOT / "daemon"
MODULE = "zettel/daemon/"
INTEGRATION = "integration"

DECLARATION = re.compile(
    r"(?:func (?:\(\w*\s*\*?(?P<recv>\w+)(?:\[[^\]]*\])?\) )?(?P<func>\w+)"
    r"|type (?P<type>\w+)|(?:const|var) (?P<value>\w+)|(?P<block>const|var|type|import) \()"
)
MEMBER = re.compile(r"\t(\w+)")


@dataclass
class Package:
    imports: set[str]
    test_imports: set[str]
    tested: bool


@dataclass
class Commit:
    name: str
    # The declarations each production package changed; "" is one it could not name.
    changed: dict[str, set[str]] = field(default_factory=lambda: defaultdict(set))
    tests: set[str] = field(default_factory=set)


def ours(paths: Iterable[str] | None) -> set[str]:
    return {p.removeprefix(MODULE) for p in paths or () if p.startswith(MODULE)}


def read_packages(tags: str) -> dict[str, Package]:
    out = subprocess.run(
        ["go", "list", f"-tags={tags}", "-json=ImportPath,Imports,TestImports,XTestImports,TestGoFiles,XTestGoFiles", "./..."],
        cwd=DAEMON, check=True, capture_output=True, text=True,
    ).stdout
    decoder, at, packages = json.JSONDecoder(), 0, {}
    while at < len(out):
        listed, at = decoder.raw_decode(out, at)
        while at < len(out) and out[at].isspace():
            at += 1
        name = listed["ImportPath"].removeprefix(MODULE)
        packages[name] = Package(
            imports=ours(listed.get("Imports")),
            test_imports=ours(listed.get("TestImports")) | ours(listed.get("XTestImports")),
            tested=bool(listed.get("TestGoFiles") or listed.get("XTestGoFiles")),
        )
    return packages


def read_commits(since: str, until: str) -> list[Commit]:
    """Every first-parent commit touching the daemon's Go, by declaration."""
    log = subprocess.run(
        ["git", "log", "--first-parent", "-m", "-p", "-U0", "--no-color", "--no-ext-diff", f"--since={since}",
         "--format=%x00%h %s", until, "--", "daemon/*.go"],
        cwd=ROOT, check=True, capture_output=True, text=True, errors="replace",
    ).stdout
    return [parse_commit(entry) for entry in log.split("\0") if entry.strip()]


def parse_commit(entry: str) -> Commit:
    lines = iter(entry.splitlines())
    commit = Commit(next(lines))
    package, test, inside, block = "", False, "", False
    for line in lines:
        if line.startswith("diff --git "):
            path = line.rsplit(" b/", 1)[1].removeprefix("daemon/")
            package, test = path.rpartition("/")[0], path.endswith("_test.go")
            if test:
                commit.tests.add(package)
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
        elif body.startswith(("\t", "}", ")")):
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
    """Each daemon package's mean gate CPU-seconds, its chunks and vet summed."""
    query = f'avg by (unit) (avg_over_time(zettel_test_unit_cpu_seconds{{suite="daemon",trigger="merge_queue"}}[{window}]))'
    out = subprocess.run(
        [str(ROOT / "skills/zettel-metrics/run.sh"), "--query", query], check=True, capture_output=True, text=True,
    ).stdout
    cpu: dict[str, float] = defaultdict(float)
    for line in out.splitlines():
        unit, value = line.removeprefix("unit=daemon:").split("\t")
        cpu[re.sub(r"(#\d+|:vet)$", "", unit)] += float(value)
    return cpu


def quantile(values: list[float], at: float) -> float:
    ordered = sorted(values)
    return ordered[min(len(ordered) - 1, int(at * len(ordered)))]


def spread(values: list[float]) -> str:
    return f"p50 {quantile(values, 0.5):6.0f}   p90 {quantile(values, 0.9):6.0f}   mean {statistics.mean(values):6.1f}"


def replay(commits: list[Commit], packages: dict[str, Package], moves: dict[tuple[str, str], str]) -> Iterator[tuple[set[str], set[str]]]:
    """Each commit's changed production packages and changed test packages, as they are named now."""
    for commit in commits:
        production = {
            home
            for package, names in commit.changed.items()
            for home in ({present_home(package, name, moves) for name in names} or {present_home(package, "", moves)})
            if home in packages
        }
        tests = {home for package in commit.tests if (home := present_home(package, "", moves)) in packages}
        if production or tests:
            yield production, tests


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
    parser.add_argument("--costliest", type=int, default=0, metavar="N",
                        help="name the N packages whose unit tests cost the most CPU a commit")
    args = parser.parse_args()

    packages = read_packages("")
    for spec in args.cut:
        cut(packages, spec)
    for spec in args.cut_edge:
        cut(packages, spec, edges_only=True)
    tested = {name for name, package in packages.items() if package.tested}
    reads = {name: closure({name} | (packages[name].test_imports & packages.keys()), packages) for name in tested}
    daemon = closure({name for name in packages if name.startswith(("cmd/", INTEGRATION))}, packages)
    cpu = {} if args.without_cpu else read_cpu(args.window)

    commits = list(replay(read_commits(args.since, args.until), packages, read_moves(args.moves)))
    if not commits:
        sys.exit(f"no commit since {args.since} touches the daemon's Go")
    affected = [{name for name in tested if name in tests or reads[name] & production} for production, tests in commits]

    print(f"{len(commits)} commits since {args.since}, against {len(tested)} test packages of {len(packages)}\n")
    print(f"test packages rerun and relinked   {spread([len(names) for names in affected])}")
    if cpu:
        print(f"their unit-test CPU-seconds        {spread([sum(cpu.get(name, 0) for name in names) for names in affected])}")
        unseen = sorted(name for name in tested if name not in cpu)
        if unseen:
            print(f"  no CPU recorded for: {', '.join(unseen)}")
    if args.costliest:
        rate = {name: sum(name in names for names in affected) / len(affected) for name in tested}
        print("\nThe costliest unit tests: CPU-seconds a run, how often a commit reruns them, the two multiplied:")
        for name in sorted(tested, key=lambda name: -cpu.get(name, 0) * rate[name])[: args.costliest]:
            print(f"  {name:32} {cpu.get(name, 0):6.1f}   {100 * rate[name]:3.0f}%   {cpu.get(name, 0) * rate[name]:5.1f}")
        print()
    whole = sum(bool(production & daemon) or INTEGRATION in tests for production, tests in commits)
    print(f"the whole-daemon integration suite reruns on {100 * whole / len(commits):.0f}% of them")

    components = json.loads((DAEMON / "components.json").read_text())["components"]
    print("\nHow often a suite linking one component, and all it imports, would rerun:")
    for name, component in components.items():
        linked = closure({p for p in component["packages"] if p in packages}, packages)
        hits = sum(bool(production & linked) for production, _ in commits)
        print(f"  {name:20} {100 * hits / len(commits):3.0f}%   links {len(linked):3} packages")


if __name__ == "__main__":
    main()
