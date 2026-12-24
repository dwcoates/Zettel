#!/usr/bin/env bash
# Byte-compile every non-test elisp source in lisp/ and emacs/ and report warnings: the
# `byte-compile` suite's gate. Exits 1 when any file warns or fails, so a new
# warning fails the merge gate instead of landing.
#
# The compile runs under bin/compile-prelude.el, which supplies the macro
# shapes of the packages `emacs -Q' lacks.  The .elc files go to a directory of the run's own and
# are removed with it: this script is a warning gate, not a build step.
# loader.el loads every source by its full .el name with no suffix search, so
# an .elc left in lisp/ shadows nothing, but lisp/ holds sources only.
#
# With no argument it compiles every source. The test runner gives each source
# a verdict of its own, by the protocol of its split harnesses:
#   --list             print the sources, one a line, and compile nothing
#   --only FILE[,FILE] compile these alone, and end each with the runner's
#                      line `TESTRUN-ITEM <file> <seconds>`
# A source that fails prints `FAIL: <file>`, the harnesses' failure line.
set -uo pipefail

MODULE_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$MODULE_DIR" || exit 1

# is_source FILE: whether FILE is one of the sources, by its name alone.
is_source() {
  case "$1" in
    lisp/test-*|*/*/*) return 1 ;;
    lisp/*.el|emacs/*.el) [ -f "$1" ] ;;
    *) return 1 ;;
  esac
}

SOURCES=()
ITEMS=0
case "${1:-}" in
  ""|--list)
    for f in lisp/*.el emacs/*.el; do
      if is_source "$f"; then SOURCES+=("$f"); fi
    done
    ;;
  --only)
    [ "$#" -eq 2 ] && [ -n "$2" ] || { echo "byte-compile.sh: --only needs one comma-separated list of sources" >&2; exit 2; }
    # THE DIRECTORIES ARE NOT LISTED HERE: a source's compile is confined to
    # what it reads, which no listing is.
    IFS=, read -r -a SOURCES <<<"$2"
    for f in "${SOURCES[@]}"; do
      is_source "$f" || { echo "byte-compile.sh: $f is no source it compiles" >&2; exit 2; }
    done
    # EPOCHREALTIME is bash 5's; an older bash expands it to nothing, which
    # would time every source as zero.
    [ -n "${EPOCHREALTIME:-}" ] || { echo "byte-compile.sh: --only needs bash 5 or later (EPOCHREALTIME), running $BASH_VERSION" >&2; exit 2; }
    ITEMS=1
    ;;
  *) echo "byte-compile.sh: unknown argument $1" >&2; exit 2 ;;
esac
if [ "${1:-}" = --list ]; then
  printf '%s\n' "${SOURCES[@]}"
  exit 0
fi

# NO EMACS, NO GATE: a PATH without emacs once passed every source as clean
# (2026-12-21), because the shell's "command not found" matched no warning and
# the compile's exit status went unread. The gate refuses to run instead.
if ! command -v emacs >/dev/null 2>&1; then
  printf 'byte-compile.sh: no emacs on PATH (%s); nothing was compiled\n' "$PATH" >&2
  exit 2
fi

OUT="$(mktemp -d "${TMPDIR:-/tmp}/byte-compile.XXXXXX")" || exit 1
trap 'rm -rf "$OUT"' EXIT

dest="(setq byte-compile-dest-file-function
        (lambda (f) (expand-file-name (concat (file-name-nondirectory f) \"c\") \"$OUT\")))"

# lisp/ is searched LAST (a leading ":" appends): some sources share a name with
# a library of Emacs's own (window.el, startup.el), and no compile may take one
# for the library. It is also what lets the runner key a source on what it and
# the sources it requires name (reuse.elispCompileReads).
status=0
for f in "${SOURCES[@]}"; do
  rc=0
  failed=0
  start="${EPOCHREALTIME:-}"
  start="${start//[!0-9]/}"
  out="$(emacs -batch -Q -L :lisp -l bin/compile-prelude.el --eval "$dest" \
               -f batch-byte-compile "$f" 2>&1)" || rc=$?
  # A COMPILE THAT DID NOT END WELL FAILS THE FILE whatever it printed: emacs
  # exiting nonzero is a failure the warning grep cannot be trusted to see.
  if [ "$rc" -ne 0 ]; then
    printf '=== %s\nemacs exited %d\n%s\n' "$f" "$rc" "$out"
    failed=1
  elif grep -q 'Warning:\|Error' <<<"$out"; then
    printf '=== %s\n%s\n' "$f" "$out"
    failed=1
  fi
  if [ "$failed" -eq 1 ]; then
    printf 'FAIL: %s\n' "$f"
    status=1
  fi
  if [ "$ITEMS" -eq 1 ]; then
    # EPOCHREALTIME is seconds.microseconds with the locale's radix; dropping
    # every non-digit leaves whole microseconds.
    us=$((10#${EPOCHREALTIME//[!0-9]/} - 10#$start))
    printf 'TESTRUN-ITEM %s %d.%06d\n' "$f" "$((us / 1000000))" "$((us % 1000000))"
  fi
done

if [ "$status" -eq 0 ]; then
  printf 'byte-compile.sh: %d files compile with no warning\n' "${#SOURCES[@]}"
fi
exit $status
