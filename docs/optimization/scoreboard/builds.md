# 6. Builds: results

## Builds

Workspace `test-builds`.

**Goals.** Compile, link and vet of Go per main gate: under 50 CPU-s, from 117 (average
of 45 gates, 5,248 CPU-s in all). Linking in a full gate: under 20 CPU-s, from 77. A
package compiled twice in one gate: never, from 42 times. A warm typecheck: under 1
CPU-s each. The host's Go build cache: never far over 64 GiB, and at first also growing
under 10 GB an hour, from 33.

**Landed.** Typecheck of the webapp and the shim on TypeScript 7; the Go build cache
trimmed as it grows, checked every minute, instead of once a day; Go compiled without
the debug information every link dropped; a changed lockfile links its own shared
`node_modules` instead of installing a private copy; all 18 Go modules build in one
workspace, so a shared package compiles once; a finished shared `node_modules` is
read-only, and vitest's cache lives in the worktree; calls between daemons, and every
unary call of the generated clients, go through one shared client instead of one per
rpc; the compiler, linker and vet collect garbage less often in a run's build units.

**Measured.** Typecheck, CPU-s, webapp: cold 23.6 to 3.8, warm 4.0 to 0.9. Shim: cold
13.0 to 2.7, warm 3.1 to 0.7. Single runs on 2026-12-23. In the merge gates, before and
after it landed on 2026-12-24, means: webapp 11.6 (25 runs) to 4.3 (21), shim 5.2 (31)
to 1.9 (31). The cache had grown from 69 to 110 GB in 75 minutes that evening; on
2026-12-25 at 22:03, five hours after the last of it landed, it held 64 GiB. Compiling
all 18 Go modules into an empty cache: 320 to 242 CPU-s, and 3.4 to 2.5 GB written.
Compiling and linking every daemon test binary into an empty cache without debug
information: 311 to 276 CPU-s, and 1,957 to 1,446 MB written. One compile without debug
information, three alternating runs on a loaded host, 2026-12-24: the generated
`zettel.v1` client 78.5 to 38.0 MB and 6.7 to 3.8 CPU-s; `daemon/internal/server` 88.7
to 41 MB and 9.1 to 5.7 CPU-s (single runs, 2026-12-23). The `zettel` command: 79.1 to
72.1 MB. Compiling and linking five of the heaviest daemon test binaries under the
runner's pins, means of three alternating runs, 2026-12-24: 59.6 to 51.8 CPU-s.

**In the gates the Go goal is not met.** Compile, link and vet in a full gate (900 units
or more), means, 2026-12-25: 389 CPU-s in the 11 gates before the landing, 322 in the 6
after. Six gates are few and each merge changes other packages, so take it as about a
sixth less, not as settled; over the 25 full gates since 2026-12-23 the mean before was
324, which shows no saving. The units that share packages fell most (e2e build 17 to 6,
the `zettel` program 24 to 12, the repository scans' build and vet 21 to 3);
`daemon:build` is still about 156 of the 322, because a contract change recompiles and
relinks nearly every daemon package. The same package compiled side by side by two
units: at most 18 CPU-s a gate before (42 gates, 2026-12-21 to 2026-12-24), at most 8
after, median 1.8 (23 gates). Protobuf generation costs about 9 CPU-s a run, and 47
where Swift's generator is compiled first; `swift-build-reuse` shares that compile.

## Measured and not worth doing

- Running the Go units one after another (saves at most those 8 CPU-s a gate).
- One Go build for a whole run (saves the same, and a gate is bound by its seats, so
  tests that start earlier gain it nothing).
- Fewer, grouped daemon test binaries (linking was 77 CPU-s of a full gate, so at best
  under 4% of its 2,146, and a change to one package would rerun its whole group).
- Linking without symbols (about 5% of link CPU, and a profile loses its names).
- Reading shell scripts and compiling elisp per file instead of whole (about 16 CPU-s
  each per run, together about 1% of gate CPU).
- A newer Go toolchain (compiling the daemon and the standard library into an empty
  cache: 70 CPU-s on 1.24.6, 76 on 1.26.11, 85 on 1.27.4, and a bigger binary on both;
  single runs, 1.24.6 twice, 2026-12-24).
- Combining a deploy's Go builds (each takes 1 to 4 s of a deploy's 30, 39 deploys,
  2026-12-25).
