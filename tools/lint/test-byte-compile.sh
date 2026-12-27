#!/usr/bin/env bash
# Hermetic tests for tools/lint/byte-compile.sh, the elisp warning gate: each case
# copies the script into a fixture module whose src/emacs/lisp/ holds the sources the
# case names, and runs the real Emacs over them.

# shellcheck disable=SC2329
# SC2329: the tests are found and run by name (declare -F), so shellcheck sees
# no caller for them.

# Tests run only at background priority: re-exec once through tools/test/background.sh.
[[ -n ${ZETTEL_BACKGROUND_PRIORITY:-} ]] || exec "$(dirname "${BASH_SOURCE[0]}")/../test/background.sh" bash "${BASH_SOURCE[0]}" "$@"

set -euo pipefail

THIS_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)"
TMP="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
trap 'rm -rf "$TMP"' EXIT

# shellcheck source=../lib/lib-harness-report.sh
. "$THIS_DIR/../lib/lib-harness-report.sh"

CLEAN=';;; clean.el --- a clean source -*- lexical-binding: t; -*-
;;; Code:
(defun clean-fn ()
  "Return one."
  1)
(provide (quote clean))
;;; clean.el ends here'

# An undeclared function call: the warning the gate exists to catch.
WARNS=';;; warns.el --- a source that warns -*- lexical-binding: t; -*-
;;; Code:
(defun warns-fn ()
  "Call what nothing defines."
  (warns-undefined-function-xyz))
(provide (quote warns))
;;; warns.el ends here'

# A macro, and a module that requires its file and uses it.
MACROS=";;; its-macros.el --- defines a macro -*- lexical-binding: t; -*-
;;; Code:
(defmacro its-macro (x)
  \"Return X.\"
  x)
(provide 'its-macros)
;;; its-macros.el ends here"
USES=";;; uses.el --- uses a macro -*- lexical-binding: t; -*-
;;; Code:
(require 'its-macros)
(defun uses-fn ()
  \"Use the macro.\"
  (its-macro 1))
(provide 'uses)
;;; uses.el ends here"

# Its source loads; compiled, it signals.
BREAKS=";;; breaks.el --- breaks compiled -*- lexical-binding: t; -*-
;;; Code:
(defmacro breaks-when-compiled ()
  \"Signal at load, in compiled code alone.\"
  (if (bound-and-true-p byte-compile-current-file) '(error \"Broken compiled\") nil))
(breaks-when-compiled)
(provide 'breaks)
;;; breaks.el ends here"

# fixture NAME=BODY...: a module directory holding the gate, with src/emacs/lisp/NAME
# holding BODY for each argument. Prints the module's path.
fixture() {
  local module
  module="$(mktemp -d "$TMP/module.XXXXXX")"
  mkdir -p "$module/tools/lint" "$module/src/emacs/lisp"
  cp "$THIS_DIR/byte-compile.sh" "$module/tools/lint/"
  local pair
  for pair in "$@"; do
    printf '%s\n' "${pair#*=}" >"$module/src/emacs/lisp/${pair%%=*}"
  done
  printf '%s\n' "$module"
}

# with_loader MODULE NAME...: give the fixture a src/emacs/lisp/loader.el that loads the
# modules NAME, and the cache they compile through.
with_loader() {
  local module=$1 name
  shift
  cp "$THIS_DIR/../../src/emacs/lisp/home.el" "$THIS_DIR/../../src/emacs/lisp/checkout-layout.el" "$THIS_DIR/../../src/emacs/lisp/elisp-cache.el" "$module/src/emacs/lisp/"
  mkdir -p "$module/.zettel"
  cp "$THIS_DIR/../../.zettel/layout.json" "$module/.zettel/"
  cp "$THIS_DIR/compiled-modules.el" "$module/tools/lint/"
  {
    printf ';;; loader.el --- a loader -*- lexical-binding: t; -*-\n;;; Code:\n'
    printf '(defmacro zettel-workspace--load-module (name)\n  "Load NAME from its source."\n'
    printf '  `(load (expand-file-name (concat "src/emacs/lisp/" ,name ".el")) nil t t))\n'
    for name in home elisp-cache "$@"; do printf '(zettel-workspace--load-module "%s")\n' "$name"; done
    printf ';;; loader.el ends here\n'
  } >"$module/src/emacs/lisp/loader.el"
}

# run_gate MODULE: the gate's output and exit code, in OUT and RC, with its
# TMPDIR at MODULE/tmp so a case sees what it leaves behind.
run_gate() {
  run_gate_with_path "$1" "$PATH"
}

# utilities_only_path DIR: a PATH holding only the utilities the gate itself
# runs (bash for its shebang, never emacs), as symlinks under DIR/bin, so a case controls which
# emacs the gate finds. Prints that bin directory.
utilities_only_path() {
  local bin tool
  bin="$1/bin-utilities"
  mkdir -p "$bin"
  for tool in bash mktemp grep rm dirname; do
    ln -s "$(command -v "$tool")" "$bin/$tool"
  done
  printf '%s\n' "$bin"
}

# run_gate_with_path MODULE PATH: run_gate under PATH alone.
run_gate_with_path() {
  mkdir -p "$1/tmp"
  RC=0
  OUT="$(PATH="$2" TMPDIR="$1/tmp" "$1/tools/lint/byte-compile.sh" 2>&1)" || RC=$?
}

test_no_emacs_on_path_refuses_the_gate() {
  local module utilities
  module="$(fixture "clean.el=$CLEAN")"
  utilities="$(utilities_only_path "$module")"
  run_gate_with_path "$module" "$utilities"
  if [ "$RC" -eq 2 ] && grep -qF 'no emacs on PATH' <<<"$OUT" && ! grep -qF 'compile with no warning' <<<"$OUT"; then
    pass "a PATH with no emacs exits 2 naming the missing emacs, and passes nothing as clean"
  else
    fail "a PATH with no emacs exits 2 naming the missing emacs, and passes nothing as clean" "rc=$RC" "$OUT"
  fi
}

test_an_emacs_that_exits_nonzero_fails_the_file() {
  local module utilities fake
  module="$(fixture "clean.el=$CLEAN")"
  utilities="$(utilities_only_path "$module")"
  fake="$module/bin-fake-emacs"
  mkdir -p "$fake"
  printf '#!/usr/bin/env bash\necho "the compile blew up with no Warning: in its output"\nexit 3\n' >"$fake/emacs"
  chmod +x "$fake/emacs"
  run_gate_with_path "$module" "$fake:$utilities:/usr/bin:/bin"
  if [ "$RC" -eq 1 ] && grep -qF '=== src/emacs/lisp/clean.el' <<<"$OUT" && grep -qF 'emacs exited 3' <<<"$OUT" && grep -qF 'blew up' <<<"$OUT"; then
    pass "an emacs that exits nonzero fails its file, naming the exit status and its output"
  else
    fail "an emacs that exits nonzero fails its file, naming the exit status and its output" "rc=$RC" "$OUT"
  fi
}

test_a_clean_tree_passes_and_counts_its_sources() {
  local module
  module="$(fixture "clean.el=$CLEAN")"
  run_gate "$module"
  if [ "$RC" -eq 0 ] && grep -qF 'byte-compile.sh: 1 files compile with no warning' <<<"$OUT"; then
    pass "a clean tree exits 0 and counts the sources it compiled"
  else
    fail "a clean tree exits 0 and counts the sources it compiled" "rc=$RC" "$OUT"
  fi
}

test_a_warning_fails_the_gate_naming_its_file() {
  local module
  module="$(fixture "clean.el=$CLEAN" "warns.el=$WARNS")"
  run_gate "$module"
  if [ "$RC" -eq 1 ] && grep -qF '=== src/emacs/lisp/warns.el' <<<"$OUT" && grep -qF 'warns-undefined-function-xyz' <<<"$OUT" && ! grep -qF '=== src/emacs/lisp/clean.el' <<<"$OUT"; then
    pass "a source that warns fails the gate, which names that file and its warning alone"
  else
    fail "a source that warns fails the gate, which names that file and its warning alone" "rc=$RC" "$OUT"
  fi
}

test_the_init_directory_is_compiled_too() {
  local module
  module="$(fixture "clean.el=$CLEAN")"
  mkdir "$module/src/emacs/init"; printf '%s\n' "$WARNS" >"$module/src/emacs/init/init.el"
  run_gate "$module"
  if [ "$RC" -eq 1 ] && grep -qF '=== src/emacs/init/init.el' <<<"$OUT"; then
    pass "a source of src/emacs/init/ that warns fails the gate"
  else
    fail "a source of src/emacs/init/ that warns fails the gate" "rc=$RC" "$OUT"
  fi
}

test_a_test_file_is_not_compiled() {
  local module
  module="$(fixture "clean.el=$CLEAN" "test-warns.el=$WARNS")"
  run_gate "$module"
  if [ "$RC" -eq 0 ] && ! grep -qF 'test-warns.el' <<<"$OUT"; then
    pass "a test-*.el file is not one of the gate's sources"
  else
    fail "a test-*.el file is not one of the gate's sources" "rc=$RC" "$OUT"
  fi
}

# run_gate_args MODULE ARG...: run_gate with arguments.
run_gate_args() {
  local module="$1"
  shift
  mkdir -p "$module/tmp"
  RC=0
  OUT="$(TMPDIR="$module/tmp" "$module/tools/lint/byte-compile.sh" "$@" 2>&1)" || RC=$?
}

test_list_names_the_sources_and_compiles_none() {
  local module
  module="$(fixture "warns.el=$WARNS" "clean.el=$CLEAN" "test-warns.el=$WARNS")"
  mkdir "$module/src/emacs/init"; printf '%s\n' "$CLEAN" >"$module/src/emacs/init/init.el"
  run_gate_args "$module" --list
  if [ "$RC" -eq 0 ] && [ "$OUT" = $'src/emacs/lisp/clean.el\nsrc/emacs/lisp/warns.el\nsrc/emacs/init/init.el' ]; then
    pass "--list names every source, no test file, and compiles none"
  else
    fail "--list names every source, no test file, and compiles none" "rc=$RC" "$OUT"
  fi
}

test_only_compiles_the_named_sources_and_ends_each_with_its_item_line() {
  local module
  module="$(fixture "clean.el=$CLEAN" "warns.el=$WARNS" "other.el=$WARNS")"
  run_gate_args "$module" --only src/emacs/lisp/clean.el,src/emacs/lisp/warns.el
  if [ "$RC" -eq 1 ] && [ "$(grep -cE '^TESTRUN-ITEM src/emacs/lisp/(clean|warns)\.el [0-9]+\.[0-9]{6}$' <<<"$OUT")" -eq 2 ] \
    && [ "$(grep '^FAIL: ' <<<"$OUT")" = "FAIL: src/emacs/lisp/warns.el" ] && ! grep -qF other.el <<<"$OUT"; then
    pass "--only compiles the named sources alone, times each, and names the one that warned"
  else
    fail "--only compiles the named sources alone, times each, and names the one that warned" "rc=$RC" "$OUT"
  fi
}

test_what_is_no_source_is_refused() {
  local module arg refused=1 seen=""
  module="$(fixture "clean.el=$CLEAN" "test-clean.el=$CLEAN")"
  mkdir "$module/src/emacs/lisp/deep"; printf '%s\n' "$CLEAN" >"$module/src/emacs/lisp/deep/clean.el"
  for arg in src/emacs/lisp/gone.el src/emacs/lisp/test-clean.el src/emacs/lisp/deep/clean.el tools/lint/byte-compile.sh src/emacs/lisp/clean.el,src/emacs/lisp/gone.el; do
    run_gate_args "$module" --only "$arg"
    seen+="$arg: rc=$RC $OUT"$'\n'
    if [ "$RC" -ne 2 ] || ! grep -qF 'is no source it compiles' <<<"$OUT" || grep -qF TESTRUN-ITEM <<<"$OUT"; then refused=0; fi
  done
  if [ "$refused" -eq 1 ]; then
    pass "--only refuses a name that is no source, and compiles nothing beside it"
  else
    fail "--only refuses a name that is no source, and compiles nothing beside it" "$seen"
  fi
}

test_arguments_it_does_not_know_are_refused() {
  local module arg refused=1 seen=""
  module="$(fixture "clean.el=$CLEAN")"
  for arg in --all --only; do
    run_gate_args "$module" "$arg"
    seen+="$arg: rc=$RC $OUT"$'\n'
    if [ "$RC" -ne 2 ] || grep -qF 'compile with no warning' <<<"$OUT"; then refused=0; fi
  done
  if [ "$refused" -eq 1 ]; then
    pass "an unknown argument, and --only with no source, exit 2"
  else
    fail "an unknown argument, and --only with no source, exit 2" "$seen"
  fi
}

test_a_source_never_takes_the_place_of_a_library_of_emacs() {
  local module
  # map.el is a library of Emacs's own, which src/emacs/lisp/ here holds a broken one of.
  module="$(fixture "map.el=(error \"the wrong map\")" "clean.el=$CLEAN
(require 'map)")"
  run_gate_args "$module" --only src/emacs/lisp/clean.el
  if [ "$RC" -eq 0 ]; then
    pass "a source sharing a library's name is not loaded in its place"
  else
    fail "a source sharing a library's name is not loaded in its place" "rc=$RC" "$OUT"
  fi
}

test_the_loaders_modules_compile_through_the_cache_and_load() {
  local module
  module="$(fixture "clean.el=$CLEAN")"
  with_loader "$module" clean
  run_gate "$module"
  if [ "$RC" -eq 0 ] && grep -qF 'byte-compile.sh: 5 files compile with no warning' <<<"$OUT"; then
    pass "the modules loader.el names compile through the cache, load, and are counted with the rest"
  else
    fail "the modules loader.el names compile through the cache, load, and are counted with the rest" "rc=$RC" "$OUT"
  fi
}

test_a_module_that_warns_fails_the_gate_naming_its_file() {
  local module
  module="$(fixture "clean.el=$CLEAN" "warns.el=$WARNS")"
  with_loader "$module" clean warns
  run_gate "$module"
  if [ "$RC" -eq 1 ] && grep -qF '=== src/emacs/lisp/warns.el' <<<"$OUT" && grep -qF 'warns-undefined-function-xyz' <<<"$OUT" && ! grep -qF '=== src/emacs/lisp/clean.el' <<<"$OUT" && ! grep -qF ':manifest' <<<"$OUT"; then
    pass "a module of loader.el's that warns fails the gate, which names that file and its warning alone"
  else
    fail "a module of loader.el's that warns fails the gate, which names that file and its warning alone" "rc=$RC" "$OUT"
  fi
}

test_a_module_that_needs_a_file_it_does_not_require_fails_the_gate() {
  local module
  module="$(fixture "clean.el=$CLEAN" "needy.el=${WARNS//warns-undefined-function-xyz/clean-fn}")"
  with_loader "$module" clean needy
  run_gate "$module"
  if [ "$RC" -eq 1 ] && grep -qF '=== src/emacs/lisp/needy.el' <<<"$OUT" && grep -qF 'clean-fn' <<<"$OUT"; then
    pass "a module that uses another it neither requires nor declares fails the gate"
  else
    fail "a module that uses another it neither requires nor declares fails the gate" "rc=$RC" "$OUT"
  fi
}

test_a_module_that_uses_a_macro_it_does_not_require_fails_the_gate() {
  local module
  # The declaration hides the call from the compiler's own warning.
  module="$(fixture "its-macros.el=$MACROS" "uses.el=${USES/(require \'its-macros)/(declare-function its-macro \"its-macros\")}")"
  with_loader "$module" its-macros uses
  run_gate "$module"
  if [ "$RC" -eq 1 ] && grep -qF '=== src/emacs/lisp/uses.el' <<<"$OUT" && grep -qF 'is a macro of src/emacs/lisp/its-macros.el' <<<"$OUT"; then
    pass "a module that uses a macro it does not require fails the gate, declared or not"
  else
    fail "a module that uses a macro it does not require fails the gate, declared or not" "rc=$RC" "$OUT"
  fi
}

test_a_module_whose_compiled_code_does_not_load_fails_the_gate() {
  local module
  module="$(fixture "breaks.el=$BREAKS")"
  with_loader "$module" breaks
  run_gate "$module"
  if [ "$RC" -eq 1 ] && grep -qF '=== src/emacs/lisp/breaks.el' <<<"$OUT" && grep -qxF 'FAIL: src/emacs/lisp/breaks.el' <<<"$OUT" && grep -qF 'Broken compiled' <<<"$OUT"; then
    pass "a module whose compiled code does not load fails the gate, named with its error"
  else
    fail "a module whose compiled code does not load fails the gate, named with its error" "rc=$RC" "$OUT"
  fi
}

test_a_cache_that_cannot_compile_fails_the_gate() {
  local module
  module="$(fixture "clean.el=$CLEAN")"
  with_loader "$module" clean
  printf '(error "No cache today")\n' >"$module/src/emacs/lisp/elisp-cache.el"
  run_gate "$module"
  if [ "$RC" -eq 1 ] && grep -qF '=== src/emacs/lisp/elisp-cache.el' <<<"$OUT" && grep -qF 'No cache today' <<<"$OUT"; then
    pass "a compile that cannot begin fails the gate, with what it said"
  else
    fail "a compile that cannot begin fails the gate, with what it said" "rc=$RC" "$OUT"
  fi
}

test_modules_compiles_and_loads_the_loaders_modules_alone() {
  local module
  module="$(fixture "clean.el=$CLEAN" "warns.el=$WARNS")"
  with_loader "$module" clean
  run_gate_args "$module" --modules
  if [ "$RC" -eq 0 ] && grep -qF 'byte-compile.sh: 3 files compile with no warning' <<<"$OUT"; then
    pass "--modules compiles and loads what loader.el names, and no source beside it"
  else
    fail "--modules compiles and loads what loader.el names, and no source beside it" "rc=$RC" "$OUT"
  fi
}

test_modules_fails_on_a_module_that_warns() {
  local module
  module="$(fixture "warns.el=$WARNS")"
  with_loader "$module" warns
  run_gate_args "$module" --modules
  if [ "$RC" -eq 1 ] && grep -qF '=== src/emacs/lisp/warns.el' <<<"$OUT" && grep -qxF 'FAIL: src/emacs/lisp/warns.el' <<<"$OUT"; then
    pass "--modules fails on a module that warns, naming it"
  else
    fail "--modules fails on a module that warns, naming it" "rc=$RC" "$OUT"
  fi
}

test_modules_with_no_loader_is_refused() {
  local module
  module="$(fixture "clean.el=$CLEAN")"
  run_gate_args "$module" --modules
  if [ "$RC" -eq 2 ] && grep -qF 'needs src/emacs/lisp/loader.el' <<<"$OUT"; then
    pass "--modules in a tree with no loader.el exits 2 instead of passing nothing"
  else
    fail "--modules in a tree with no loader.el exits 2 instead of passing nothing" "rc=$RC" "$OUT"
  fi
}

# run_kept MODULE: the modules' part as the test runner runs it, two compiles at
# once and what is clean kept in MODULE/kept. What it leaves behind in its
# TMPDIR is in LEFT.
run_kept() {
  mkdir -p "$1/tmp"
  RC=0
  OUT="$(TMPDIR="$1/tmp" ZETTEL_UNIT_SLOTS="${SLOTS:-2}" ZETTEL_UNIT_KEPT="${KEPT:-$1/kept}" "$1/tools/lint/byte-compile.sh" --modules 2>&1)" || RC=$?
  LEFT="$(find "$1/tmp" -mindepth 1)"
}

# compiling MODULE NAME COMMAND: give the fixture a module NAME whose compile
# runs the shell's COMMAND. Loaded from source it runs nothing.
compiling() {
  printf '%s\n' "${CLEAN//clean/$2}" "(eval-when-compile
  (when (bound-and-true-p byte-compile-current-file)
    (call-process \"/bin/sh\" nil nil nil \"-c\" \"$3\")))" >"$1/src/emacs/lisp/$2.el"
}

# compiled_and_kept OUT N M: whether a gate said it compiled N and found M.
compiled_and_kept() {
  grep -qxF "byte-compile.sh: modules compiled now: $2, compiled clean by an earlier run: $3" <<<"$1"
}

# count_files DIR: how many files DIR holds.
count_files() { find "$1" -type f | wc -l | tr -d ' '; }

test_what_compiled_clean_is_not_compiled_again_until_it_changes() {
  local module seen="" ok=1
  module="$(fixture "clean.el=$CLEAN" "other.el=${CLEAN//clean/other}")"
  with_loader "$module" clean other
  expect_split() {
    run_kept "$module"
    seen+="$1: rc=$RC left=$LEFT $OUT"$'\n'
    if [ "$RC" -ne 0 ] || [ -n "$LEFT" ] || ! compiled_and_kept "$OUT" "$2" "$3"; then ok=0; fi
  }
  expect_split "nothing kept" 4 0
  expect_split "nothing changed" 0 4
  printf ';; edited\n' >>"$module/src/emacs/lisp/clean.el"
  expect_split "one module edited" 1 3
  printf ';; edited\n' >>"$module/tools/lint/compiled-modules.el"
  expect_split "what judges a compile edited" 4 0
  printf ';; edited\n' >>"$module/src/emacs/lisp/home.el"
  expect_split "what every compile loads edited" 4 0
  if [ "$ok" -eq 1 ]; then
    pass "a kept module is compiled again only when it, or what every compile goes through, changed"
  else
    fail "a kept module is compiled again only when it, or what every compile goes through, changed" "$seen"
  fi
}

test_a_module_that_fails_the_gate_fails_it_again_from_the_kept_modules() {
  local name module want first
  # Each compiles or loads badly: a warning, a macro of a file it does not
  # require, and compiled code that signals as it loads.
  for name in warns uses breaks; do
    case "$name" in
      warns) module="$(fixture "warns.el=$WARNS")"; want=warns-undefined-function-xyz ;;
      uses)
        module="$(fixture "its-macros.el=$MACROS" "uses.el=${USES/(require \'its-macros)/(declare-function its-macro \"its-macros\")}")"
        want='is a macro of src/emacs/lisp/its-macros.el' ;;
      breaks) module="$(fixture "breaks.el=$BREAKS")"; want='Broken compiled' ;;
    esac
    if [ "$name" = uses ]; then with_loader "$module" its-macros uses; else with_loader "$module" "$name"; fi
    run_kept "$module"
    first="rc=$RC $OUT"
    if [ "$RC" -ne 1 ] || ! grep -qF "$want" <<<"$OUT"; then fail "$name fails with nothing kept" "$first"; continue; fi
    run_kept "$module"
    if [ "$RC" -eq 1 ] && grep -qxF "FAIL: src/emacs/lisp/$name.el" <<<"$OUT" && grep -qF "$want" <<<"$OUT"; then
      pass "$name fails the gate again when the rest is kept, saying the same"
    else
      fail "$name fails the gate again when the rest is kept, saying the same" "first: $first" "second: rc=$RC $OUT"
    fi
  done
}

test_a_module_that_warned_is_never_kept() {
  local module
  module="$(fixture "clean.el=$CLEAN" "warns.el=$WARNS")"
  with_loader "$module" clean warns
  run_kept "$module"
  if [ "$RC" -eq 1 ] && [ "$(count_files "$module/kept")" -eq 3 ]; then
    pass "a module that warned is not kept, so nothing can find it clean"
  else
    fail "a module that warned is not kept, so nothing can find it clean" "rc=$RC $OUT" "$(find "$module/kept")"
  fi
}

test_a_macro_changed_in_a_file_others_use_is_judged_in_them_again() {
  local module first
  module="$(fixture "its-macros.el=$MACROS" "uses.el=$USES")"
  with_loader "$module" its-macros uses
  run_kept "$module"
  first="rc=$RC $OUT"
  # The macro still compiles; what it now writes into its user does not.
  printf '%s\n' "${MACROS/  x)/  (list (quote gone-function-xyz) x))}" >"$module/src/emacs/lisp/its-macros.el"
  run_kept "$module"
  if [[ "$first" == rc=0* ]] && [ "$RC" -eq 1 ] && [ "$(grep '^FAIL: ' <<<"$OUT")" = "FAIL: src/emacs/lisp/uses.el" ] && grep -qF gone-function-xyz <<<"$OUT"; then
    pass "a changed macro is judged again in the module that requires it"
  else
    fail "a changed macro is judged again in the module that requires it" "first: $first" "second: rc=$RC $OUT"
  fi
}

test_what_a_killed_run_or_a_bad_disk_left_is_never_read() {
  local module file
  module="$(fixture "clean.el=$CLEAN")"
  with_loader "$module" clean
  run_kept "$module"
  # Half of one entry, an empty one, and what a write that never ended leaves.
  file="$(find "$module/kept" -type f | sort | sed -n 1p)"
  head -c 200 "$file" >"$module/half"; cp "$module/half" "$file"; cp "$module/half" "$file.writing-abc"
  file="$(find "$module/kept" -type f | sort | tail -n 1)"; : >"$file"
  run_kept "$module"
  if [ "$RC" -eq 0 ] && compiled_and_kept "$OUT" 2 1; then
    run_kept "$module"
    if [ "$RC" -eq 0 ] && compiled_and_kept "$OUT" 0 3; then
      pass "a half-written entry is compiled again and written over"
      return
    fi
  fi
  fail "a half-written entry is compiled again and written over" "rc=$RC" "$OUT"
}

test_two_gates_at_once_share_what_is_kept() {
  local module one=0 two=0 pid meet
  # The two compile one module at the same moment: each waits there for the
  # other, through a pair of pipes, so neither has kept anything before both are
  # compiling.
  module="$(fixture "clean.el=$CLEAN" "warns.el=$WARNS")"
  mkfifo "$module/to-two" "$module/to-one"
  meet="if [ \$GATE = one ]; then echo >'$module/to-two'; cat '$module/to-one'; else cat '$module/to-two'; echo >'$module/to-one'; fi"
  compiling "$module" meets "$meet"
  with_loader "$module" clean meets warns
  mkdir "$module/tmp"
  GATE=one TMPDIR="$module/tmp" ZETTEL_UNIT_KEPT="$module/kept" "$module/tools/lint/byte-compile.sh" --modules >"$module/one" 2>&1 &
  pid=$!
  GATE=two TMPDIR="$module/tmp" ZETTEL_UNIT_KEPT="$module/kept" "$module/tools/lint/byte-compile.sh" --modules >"$module/two" 2>&1 || two=$?
  wait "$pid" || one=$?
  run_kept "$module"
  if [ "$one" -eq 1 ] && [ "$two" -eq 1 ] && compiled_and_kept "$(cat "$module/one")" 4 0 && compiled_and_kept "$(cat "$module/two")" 4 0 \
    && [ "$RC" -eq 1 ] && compiled_and_kept "$OUT" 0 4 && [ "$(grep '^FAIL: ' <<<"$OUT")" = "FAIL: src/emacs/lisp/warns.el" ]; then
    pass "two gates compiling at once both name the module that warned, and keep every other whole"
  else
    fail "two gates compiling at once both name the module that warned, and keep every other whole" "one=$one $(cat "$module/one")" "two=$two $(cat "$module/two")" "rc=$RC $OUT"
  fi
}

test_an_entry_deleted_while_a_gate_runs_costs_it_nothing() {
  local module first
  module="$(fixture "clean.el=$CLEAN")"
  with_loader "$module" clean changes
  compiling "$module" changes true
  run_kept "$module"
  first="rc=$RC $OUT"
  # The gate has taken the kept modules by the time it compiles this one.
  compiling "$module" changes "rm '$module/kept/'*"
  run_kept "$module"
  if [[ "$first" == rc=0* ]] && [ "$RC" -eq 0 ] && compiled_and_kept "$OUT" 1 3 && [ "$(count_files "$module/kept")" -eq 1 ]; then
    pass "a gate whose kept entries another deletes still loads them and passes"
  else
    fail "a gate whose kept entries another deletes still loads them and passes" "first: $first" "second: rc=$RC $OUT" "$(ls "$module/kept")"
  fi
}

test_old_entries_go_and_used_ones_stay() {
  local module month_ago
  module="$(fixture "clean.el=$CLEAN")"
  with_loader "$module" clean
  run_kept "$module"
  # Two weeks is how long an entry nothing uses is kept (elisp-cache.el).
  month_ago="$(( $(date +%s) - 30 * 86400 ))"
  month_ago="$(date -r "$month_ago" +%Y%m%d%H%M 2>/dev/null || date -d "@$month_ago" +%Y%m%d%H%M)"
  printf 'old' >"$module/kept/old"
  mkdir "$module/kept/old-directory"; printf 'old' >"$module/kept/old-directory/old"
  find "$module/kept" -mindepth 1 -exec touch -t "$month_ago" {} +
  run_kept "$module"
  if [ "$RC" -eq 0 ] && compiled_and_kept "$OUT" 0 3 && [ ! -e "$module/kept/old" ] && [ ! -e "$module/kept/old-directory" ] && [ "$(count_files "$module/kept")" -eq 3 ]; then
    run_kept "$module"
    if [ "$RC" -eq 0 ] && compiled_and_kept "$OUT" 0 3; then
      pass "an entry unused for a month goes, and one the run uses stays, however old"
      return
    fi
  fi
  fail "an entry unused for a month goes, and one the run uses stays, however old" "rc=$RC $OUT" "$(find "$module/kept")"
}

test_the_width_is_how_many_compile_at_once() {
  local module
  # Each end of a pipe opens only once the other has, so neither module compiles
  # unless both are compiling.
  module="$(fixture "clean.el=$CLEAN")"
  mkfifo "$module/pipe"
  compiling "$module" writes "echo >'$module/pipe'"
  compiling "$module" reads "cat '$module/pipe'"
  with_loader "$module" writes reads
  run_kept "$module"
  if [ "$RC" -eq 0 ] && compiled_and_kept "$OUT" 4 0; then
    pass "a width of two compiles two modules at once"
  else
    fail "a width of two compiles two modules at once" "rc=$RC" "$OUT"
  fi
}

test_a_width_or_a_kept_directory_that_is_none_is_refused() {
  local module seen="" refused=1
  module="$(fixture "clean.el=$CLEAN")"
  with_loader "$module" clean
  for SLOTS in 0 two -1; do
    run_kept "$module"; seen+="width $SLOTS: rc=$RC $OUT"$'\n'
    if [ "$RC" -ne 2 ] || ! grep -qF ZETTEL_UNIT_SLOTS <<<"$OUT"; then refused=0; fi
  done
  SLOTS=1 KEPT=beside
  run_kept "$module"; seen+="kept $KEPT: rc=$RC $OUT"$'\n'
  if [ "$RC" -ne 2 ] || ! grep -qF 'not an absolute path' <<<"$OUT"; then refused=0; fi
  unset SLOTS KEPT
  if [ "$refused" -eq 1 ]; then
    pass "a width that is no count, and a kept directory that is relative, exit 2"
  else
    fail "a width that is no count, and a kept directory that is relative, exit 2" "$seen"
  fi
}

test_a_cache_the_gate_cannot_filter_fails_it() {
  local module
  module="$(fixture "warns.el=$WARNS")"
  with_loader "$module" warns
  sed 's/zettel-elisp-cache--collect/zettel-elisp-cache--gather/g' "$THIS_DIR/../../src/emacs/lisp/elisp-cache.el" >"$module/src/emacs/lisp/elisp-cache.el"
  run_kept "$module"
  if [ "$RC" -eq 1 ] && grep -qF 'zettel-elisp-cache--collect' <<<"$OUT" && [ "$(count_files "$module/kept")" -eq 0 ]; then
    pass "a cache whose compiles the gate cannot filter fails it, and nothing is kept"
  else
    fail "a cache whose compiles the gate cannot filter fails it, and nothing is kept" "rc=$RC" "$OUT"
  fi
}

test_no_elc_is_left_in_lisp_or_the_temporary_directory() {
  local module left
  module="$(fixture "clean.el=$CLEAN" "warns.el=$WARNS")"
  run_gate "$module"
  left="$(find "$module/src/emacs/lisp" -name '*.elc'; find "$module/tmp" -mindepth 1)"
  if [ -z "$left" ]; then
    pass "the gate leaves no .elc in src/emacs/lisp/ and removes its own directory"
  else
    fail "the gate leaves no .elc in src/emacs/lisp/ and removes its own directory" "$left"
  fi
}

for t in $(declare -F | awk '{print $3}' | grep '^test_'); do
  "$t"
done

harness_finish
