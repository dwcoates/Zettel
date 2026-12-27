#!/usr/bin/env bash
# Byte-compile every non-test elisp source in src/emacs/lisp/ and src/emacs/init/ and report warnings: the
# `byte-compile` suite's gate. Exits 1 when any file warns or fails, so a new
# warning fails the merge gate instead of landing.
#
# THE MODULES COMPILE AS THE EDITOR HAS THEM COMPILED: the ones src/emacs/lisp/loader.el
# names go through the cache of compiled modules (src/emacs/lisp/elisp-cache.el), each in
# an Emacs of its own that sees the module and what it requires and nothing
# else, never into the editor's cache. Then what was compiled is loaded, in
# loader.el's order, over the sources, as a deploy's reload does. So a module
# that needs a macro it does not require, or whose compiled code does not
# load, fails here and not in a running editor.
#
# The rest (loader.el, zettel.el, src/emacs/init/) compile one by one. Every file made
# goes to a directory of the run's own and is removed with it, but for what
# ZETTEL_UNIT_KEPT keeps: this script is a gate, not a build step, and src/emacs/lisp/
# holds sources only.
#
# The test runner tells the modules' part two things (tools/test/runner/roster, the
# suite `compiled-modules'):
#   ZETTEL_UNIT_SLOTS  how many modules to compile at once, 1 when unset
#   ZETTEL_UNIT_KEPT   a directory whose compiled modules outlive the run, so
#                      the next compiles only what changed. None that warned
#                      ever reaches it (tools/lint/compiled-modules.el).
#
# With no argument it does all of that. The suite `compiled-modules' is the
# modules' part alone (tools/lint/compiled-modules.sh), since loading them reads them
# all:
#   --modules          compile loader.el's modules through the cache and load them
# The suite `byte-compile' gives each source a verdict of its own, by the
# protocol of the test runner's split harnesses, each compiled by itself:
#   --list             print the sources, one a line, and compile nothing
#   --only FILE[,FILE] compile these alone, and end each with the runner's
#                      line `TESTRUN-ITEM <file> <seconds>`
# A source that fails prints `FAIL: <file>`, the harnesses' failure line.
set -uo pipefail

MODULE_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
cd "$MODULE_DIR" || exit 1

# is_source FILE: whether FILE is one of the sources, by its name alone.
is_source() {
  case "$1" in
    src/emacs/lisp/test-*|src/emacs/lisp/*/*|src/emacs/init/*/*) return 1 ;;
    src/emacs/lisp/*.el|src/emacs/init/*.el) [ -f "$1" ] ;;
    *) return 1 ;;
  esac
}

SOURCES=()
ITEMS=0
THROUGH_CACHE=0   # whether loader.el's modules compile through the cache and load
case "${1:-}" in
  --modules)
    [ -f src/emacs/lisp/loader.el ] || { echo "byte-compile.sh: --modules needs src/emacs/lisp/loader.el, which names them" >&2; exit 2; }
    THROUGH_CACHE=1
    ;;
  ""|--list)
    if [ -z "${1:-}" ] && [ -f src/emacs/lisp/loader.el ]; then THROUGH_CACHE=1; fi
    for f in src/emacs/lisp/*.el src/emacs/init/*.el; do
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

if [ "$THROUGH_CACHE" -eq 1 ] && [ -n "${ZETTEL_UNIT_KEPT:-}" ]; then
  case "$ZETTEL_UNIT_KEPT" in
    /*) ;;
    *) echo "byte-compile.sh: ZETTEL_UNIT_KEPT is $ZETTEL_UNIT_KEPT, which is not an absolute path" >&2; exit 2 ;;
  esac
  mkdir -p "$ZETTEL_UNIT_KEPT" || exit 1
fi

status=0
compiled=0
MODULES=""   # the modules the cache compiled, one a line

if [ "$THROUGH_CACHE" -eq 1 ]; then
  rc=0
  answer="$(emacs -Q --batch -l src/emacs/lisp/home.el -l src/emacs/lisp/elisp-cache.el -l tools/lint/compiled-modules.el \
                  -f zettel-compiled-modules-compile "$MODULE_DIR/" "$JOBS" 2>&1)" || rc=$?
  # elisp-cache.el heads a module's warnings `=== lisp/NAME.el', the marker the
  # running editor reads; the gate names each source by its path.
  answer="$(sed 's|^=== lisp/|=== src/emacs/lisp/|' <<<"$answer")"
  if [ "$rc" -ne 0 ]; then
    printf '=== src/emacs/lisp/elisp-cache.el\nemacs exited %d\n%s\n' "$rc" "$answer"
    echo 'FAIL: src/emacs/lisp/elisp-cache.el'
    status=1
  else
    # A compile that ends well and clean says nothing at all.
    if grep -q '^=== ' <<<"$answer"; then
      sed '$d' <<<"$answer"
      sed -n 's/^=== /FAIL: /p' <<<"$answer"
      status=1
    fi
    MODULES="$(sed -n 's/^[^;"]*(zettel-workspace--load-module "\([^"]*\)").*/\1/p' src/emacs/lisp/loader.el)"
    compiled="$(grep -c . <<<"$MODULES")"
    printf 'byte-compile.sh: %s\n' "$(sed -n '$s/.*:compiled \([0-9]*\) :reused \([0-9]*\) .*/modules compiled now: \1, compiled clean by an earlier run: \2/p' <<<"$answer")"
    rc=0
    # The editor's perspectives package is not part of a batch Emacs.
    loaded="$(ZETTEL_COMPILED="$answer" emacs -Q --batch --eval '(defvar zettel-perspectives-external t)' \
                    -l src/emacs/lisp/home.el -l src/emacs/lisp/elisp-cache.el -l src/emacs/lisp/loader.el \
                    -l tools/lint/compiled-modules.el -f zettel-compiled-modules-load 2>&1)" || rc=$?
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

# src/emacs/lisp/ is searched LAST (a leading ":" appends): some sources share a name with
# a library of Emacs's own (window.el, startup.el), and no compile may take one
# for the library. It is also what lets the runner key a source on what it and
# the sources it requires name (reuse.elispCompileReads).
alone=0
for f in ${SOURCES[@]+"${SOURCES[@]}"}; do
  # A module the cache compiled is not compiled again.
  case "$f" in
    src/emacs/lisp/*) name="${f#src/emacs/lisp/}"; if grep -qxF "${name%.el}" <<<"$MODULES"; then continue; fi ;;
  esac
  alone=$((alone + 1))
  rc=0
  failed=0
  start="${EPOCHREALTIME:-}"
  start="${start//[!0-9]/}"
  out="$(emacs -batch -Q -L :src/emacs/lisp --eval "$dest" \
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
