"""What cutting one package in two could save of its own edits' reruns, over the landings replayed.

The packages that cost the most are rerun for their own edits, so the question for each
is whether its edits keep to one side of any line through it. A landing counts when it
edits the package and no other package it or its tests link. Its files are those that
hold what it changed now.

The cut found is fitted to those landings and to nothing else, so it flatters every cut:

- The two halves share nothing, and the contract between them and its edits are free.
- What a landing changed that no file holds any more is left out, and so are the test
  files named for no file. A landing with nothing else is counted and never spared.
- Every test costs the same CPU.

It is still no upper bound:

- It does not count what a half saves by linking less than the whole did, such as the
  real store in its tests. Ask --cut-edge for that.
- It cuts between files alone, and the climb may miss the best cut.
"""

from __future__ import annotations

import random
from collections.abc import Callable, Iterable
from dataclasses import dataclass
from pathlib import Path

TESTS = "_test.go"
STARTS = 40


@dataclass(frozen=True)
class Division:
    """One package's landings, each the files it edited, and each file's share of the tests."""

    edits: tuple[frozenset[str], ...]
    shares: dict[str, float]

    def spared(self, part: frozenset[str]) -> float:
        """The runs of the whole package's tests a cut saves: a landing inside one half spares the other's tests."""
        inside = sum(self.shares[name] for name in part)
        return sum((1 - inside) if edited <= part else inside if not edited & part else 0 for edited in self.edits if edited)

    def best(self) -> tuple[float, frozenset[str]]:
        """The best cut a climb from many random ones finds, the same at every run."""
        chance, found = random.Random(1), (0.0, frozenset())
        for start in range(STARTS):
            part = frozenset(name for name in sorted(self.shares) if chance.random() < (0.1, 0.3, 0.5)[start % 3])
            saves, moved = self.spared(part), True
            while moved:
                moved = False
                for name in chance.sample(sorted(self.shares), len(self.shares)):
                    if (other := self.spared(part ^ {name})) > saves + 1e-9:
                        saves, part, moved = other, part ^ {name}, True
            found = max(found, (saves, part), key=lambda each: each[0])
        return found


def divide(directory: Path, landings: Iterable[tuple[set[str], set[str]]], declared: Callable[[str], Iterable[str]]) -> Division:
    """The package in DIRECTORY, each landing as the declarations it changed and the test files it edited.

    DECLARED answers the declarations of one file's text.
    """
    files = [path.name for path in sorted(directory.glob("*.go")) if not path.name.endswith(TESTS)]
    home = {name: file for file in files for name in declared((directory / file).read_text())}
    tests = {file: tests_beside(directory, file) for file in files}
    whole = max(sum(tests.values()), 1)
    paired = {file.removesuffix(".go") + TESTS: file for file in files}
    edits = tuple(frozenset({home[name] for name in changed & home.keys()} | {paired[name] for name in edited & paired.keys()})
                  for changed, edited in landings)
    return Division(edits, {file: tests[file] / whole for file in files})


def tests_beside(directory: Path, file: str) -> int:
    beside = directory / (file.removesuffix(".go") + TESTS)
    return sum(line.startswith("func Test") for line in beside.read_text().splitlines()) if beside.exists() else 0
