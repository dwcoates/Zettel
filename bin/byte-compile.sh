#!/usr/bin/env bash
# Byte-compile every non-test elisp source in lisp/ and emacs/ and report warnings: the
# `byte-compile` suite's gate. Exits 1 when any file warns or fails, so a new
# warning fails the merge gate instead of landing.
#
# THE MODULES COMPILE AS THE EDITOR HAS THEM COMPILED: the ones lisp/loader.el
# names go through the cache of compiled modules (lisp/elisp-cache.el), each in
# an Emacs of its own that sees the module and what it requires and nothing
# else, never into the editor's cache. Then what was compiled is loaded, in
# loader.el's order, over the sources, as a deploy's reload does. So a module
# that needs a macro it does not require, or whose compiled code does not
# load, fails here and not in a running editor.
#
# The rest (loader.el, zettel.el, emacs/) compile one by one. Every file made
# goes to a directory of the run's own and is removed with it: this script is
# a gate, not a build step, and lisp/ holds sources only.
#
# The test runner tells the modules' part two things (testrun/roster, the
# suite `compiled-modules'):
#   ZETTEL_UNIT_SLOTS  how many modules to compile at once, 1 when unset
#   ZETTEL_UNIT_KEPT   a directory whose compiled modules outlive the run, so
#                      the next compiles only what changed. It holds none that
#                      warned (bin/compiled-modules.el), and what a run is still
#                      making stands in the run's own directory, so runs side by
#                      side and killed ones leave nothing there to misread.
#
# With no argument it does all of that. The suite `compiled-modules' is the
# modules' part alone (bin/compiled-modules.sh), since loading them reads them
# all:
#   --modules          compile loader.el's modules through the cache and load them
# The suite `byte-compile' gives each source a verdict of its own, by the
# protocol of the test runner's split harnesses, each compiled by itself:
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
THROUGH_CACHE=0   # whether loader.el's modules compile through the cache and load
case "${1:-}" in
  --modules)
    [ -f lisp/loader.el ] || { echo "byte-compile.sh: --modules needs lisp/loader.el, which names them" >&2; exit 2; }
    THROUGH_CACHE=1
    ;;
  ""|--list)
    if [ -z "${1:-}" ] && [ -f lisp/loader.el ]; then THROUGH_CACHE=1; fi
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

# Zettel's own files are this run's: its cache, and the log a loaded module
# writes.
export ZETTEL_HOME="$OUT/home" ZETTEL_STATE_DIR="$OUT/state"

JOBS="${ZETTEL_UNIT_SLOTS:-1}"
case "$JOBS" in
  *[!0-9]*|0*) echo "byte-compile.sh: ZETTEL_UNIT_SLOTS is $JOBS, no number of compiles to run at once" >&2; exit 2 ;;
esac

# Of the cache, only what is whole and checked as it is read is kept: the
# compiled code, and the keys that name it.
if [ "$THROUGH_CACHE" -eq 1 ] && [ -n "${ZETTEL_UNIT_KEPT:-}" ]; then
  case "$ZETTEL_UNIT_KEPT" in
    /*) ;;
    *) echo "byte-compile.sh: ZETTEL_UNIT_KEPT is $ZETTEL_UNIT_KEPT, which is not an absolute path" >&2; exit 2 ;;
  esac
  mkdir -p "$ZETTEL_HOME/elisp-cache" || exit 1
  for kind in artifacts keys; do
    mkdir -p "$ZETTEL_UNIT_KEPT/$kind" && ln -s "$ZETTEL_UNIT_KEPT/$kind" "$ZETTEL_HOME/elisp-cache/$kind" || exit 1
  done
fi

status=0
compiled=0
MODULES=""   # the modules the cache compiled, one a line

if [ "$THROUGH_CACHE" -eq 1 ]; then
  rc=0
  answer="$(emacs -Q --batch -l lisp/home.el -l lisp/elisp-cache.el -l bin/compiled-modules.el \
                  -f zettel-compiled-modules-compile "$MODULE_DIR/" "$JOBS" 2>&1)" || rc=$?
  if [ "$rc" -ne 0 ]; then
    printf '=== lisp/elisp-cache.el\nemacs exited %d\n%s\n' "$rc" "$answer"
    echo 'FAIL: lisp/elisp-cache.el'
    status=1
  else
    # A compile that ends well and clean says nothing at all.
    if grep -q '^=== ' <<<"$answer"; then
      sed '$d' <<<"$answer"
      sed -n 's/^=== /FAIL: /p' <<<"$answer"
      status=1
    fi
    MODULES="$(sed -n 's/^[^;"]*(zettel-workspace--load-module "\([^"]*\)").*/\1/p' lisp/loader.el)"
    compiled="$(grep -c . <<<"$MODULES")"
    printf 'byte-compile.sh: %s\n' "$(sed -n '$s/.*:compiled \([0-9]*\) :reused \([0-9]*\) .*/modules compiled now: \1, compiled clean by an earlier run: \2/p' <<<"$answer")"
    rc=0
    # The editor's perspectives package is not part of a batch Emacs.
    loaded="$(ZETTEL_COMPILED="$answer" emacs -Q --batch --eval '(defvar zettel-perspectives-external t)' \
                    -l lisp/home.el -l lisp/elisp-cache.el -l lisp/loader.el \
                    -l bin/compiled-modules.el -f zettel-compiled-modules-load 2>&1)" || rc=$?
    if [ "$rc" -ne 0 ]; then
      printf '=== the compiled modules, loaded in order\nemacs exited %d\n%s\n' "$rc" "$loaded"
      if grep -q '^=== ' <<<"$loaded"; then
        sed -n 's/^=== /FAIL: /p' <<<"$loaded"
      else
        echo 'FAIL: the compiled modules, loaded in order'
      fi
      status=1
    fi
  fi
fi

dest="(setq byte-compile-dest-file-function
        (lambda (f) (expand-file-name (concat (file-name-nondirectory f) \"c\") \"$OUT\")))"

# lisp/ is searched LAST (a leading ":" appends): some sources share a name with
# a library of Emacs's own (window.el, startup.el), and no compile may take one
# for the library. It is also what lets the runner key a source on what it and
# the sources it requires name (reuse.elispCompileReads).
alone=0
for f in ${SOURCES[@]+"${SOURCES[@]}"}; do
  # A module the cache compiled is not compiled again.
  case "$f" in
    lisp/*) name="${f#lisp/}"; if grep -qxF "${name%.el}" <<<"$MODULES"; then continue; fi ;;
  esac
  alone=$((alone + 1))
  rc=0
  failed=0
  start="${EPOCHREALTIME:-}"
  start="${start//[!0-9]/}"
  out="$(emacs -batch -Q -L :lisp --eval "$dest" \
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
  printf 'byte-compile.sh: %d files compile with no warning\n' "$((compiled + alone))"
fi
exit $status
