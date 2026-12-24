#!/usr/bin/env bash
# Hermetic tests for bin/byte-compile.sh, the elisp warning gate: each case
# copies the script into a fixture module whose lisp/ holds the sources the
# case names, and runs the real Emacs over them.

# shellcheck disable=SC2329
# SC2329: the tests are found and run by name (declare -F), so shellcheck sees
# no caller for them.

# Tests run only at background priority: re-exec once through bin/background.sh.
[[ -n ${ZETTEL_BACKGROUND_PRIORITY:-} ]] || exec "$(dirname "${BASH_SOURCE[0]}")/background.sh" bash "${BASH_SOURCE[0]}" "$@"

set -euo pipefail

THIS_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)"
TMP="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
trap 'rm -rf "$TMP"' EXIT

# shellcheck source=lib-harness-report.sh
. "$THIS_DIR/lib-harness-report.sh"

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

# fixture NAME=BODY...: a module directory holding the gate, with lisp/NAME
# holding BODY for each argument. Prints the module's path.
fixture() {
  local module
  module="$(mktemp -d "$TMP/module.XXXXXX")"
  mkdir -p "$module/bin" "$module/lisp"
  cp "$THIS_DIR/byte-compile.sh" "$module/bin/"
  local pair
  for pair in "$@"; do
    printf '%s\n' "${pair#*=}" >"$module/lisp/${pair%%=*}"
  done
  printf '%s\n' "$module"
}

# with_loader MODULE NAME...: give the fixture a lisp/loader.el that loads the
# modules NAME, and the cache they compile through.
with_loader() {
  local module=$1 name
  shift
  cp "$THIS_DIR/../lisp/home.el" "$THIS_DIR/../lisp/elisp-cache.el" "$module/lisp/"
  {
    printf ';;; loader.el --- a loader -*- lexical-binding: t; -*-\n;;; Code:\n'
    printf '(defmacro zettel-workspace--load-module (name)\n  "Load NAME from its source."\n'
    printf '  `(load (expand-file-name (concat "lisp/" ,name ".el")) nil t t))\n'
    for name in home elisp-cache "$@"; do printf '(zettel-workspace--load-module "%s")\n' "$name"; done
    printf ';;; loader.el ends here\n'
  } >"$module/lisp/loader.el"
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
  OUT="$(PATH="$2" TMPDIR="$1/tmp" "$1/bin/byte-compile.sh" 2>&1)" || RC=$?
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
  if [ "$RC" -eq 1 ] && grep -qF '=== lisp/clean.el' <<<"$OUT" && grep -qF 'emacs exited 3' <<<"$OUT" && grep -qF 'blew up' <<<"$OUT"; then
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
  if [ "$RC" -eq 1 ] && grep -qF '=== lisp/warns.el' <<<"$OUT" && grep -qF 'warns-undefined-function-xyz' <<<"$OUT" && ! grep -qF '=== lisp/clean.el' <<<"$OUT"; then
    pass "a source that warns fails the gate, which names that file and its warning alone"
  else
    fail "a source that warns fails the gate, which names that file and its warning alone" "rc=$RC" "$OUT"
  fi
}

test_the_init_directory_is_compiled_too() {
  local module
  module="$(fixture "clean.el=$CLEAN")"
  mkdir "$module/emacs"; printf '%s\n' "$WARNS" >"$module/emacs/init.el"
  run_gate "$module"
  if [ "$RC" -eq 1 ] && grep -qF '=== emacs/init.el' <<<"$OUT"; then
    pass "a source of emacs/ that warns fails the gate"
  else
    fail "a source of emacs/ that warns fails the gate" "rc=$RC" "$OUT"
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
  OUT="$(TMPDIR="$module/tmp" "$module/bin/byte-compile.sh" "$@" 2>&1)" || RC=$?
}

test_list_names_the_sources_and_compiles_none() {
  local module
  module="$(fixture "warns.el=$WARNS" "clean.el=$CLEAN" "test-warns.el=$WARNS")"
  mkdir "$module/emacs"; printf '%s\n' "$CLEAN" >"$module/emacs/init.el"
  run_gate_args "$module" --list
  if [ "$RC" -eq 0 ] && [ "$OUT" = $'lisp/clean.el\nlisp/warns.el\nemacs/init.el' ]; then
    pass "--list names every source, no test file, and compiles none"
  else
    fail "--list names every source, no test file, and compiles none" "rc=$RC" "$OUT"
  fi
}

test_only_compiles_the_named_sources_and_ends_each_with_its_item_line() {
  local module
  module="$(fixture "clean.el=$CLEAN" "warns.el=$WARNS" "other.el=$WARNS")"
  run_gate_args "$module" --only lisp/clean.el,lisp/warns.el
  if [ "$RC" -eq 1 ] && [ "$(grep -cE '^TESTRUN-ITEM lisp/(clean|warns)\.el [0-9]+\.[0-9]{6}$' <<<"$OUT")" -eq 2 ] \
    && [ "$(grep '^FAIL: ' <<<"$OUT")" = "FAIL: lisp/warns.el" ] && ! grep -qF other.el <<<"$OUT"; then
    pass "--only compiles the named sources alone, times each, and names the one that warned"
  else
    fail "--only compiles the named sources alone, times each, and names the one that warned" "rc=$RC" "$OUT"
  fi
}

test_what_is_no_source_is_refused() {
  local module arg refused=1 seen=""
  module="$(fixture "clean.el=$CLEAN" "test-clean.el=$CLEAN")"
  mkdir "$module/lisp/deep"; printf '%s\n' "$CLEAN" >"$module/lisp/deep/clean.el"
  for arg in lisp/gone.el lisp/test-clean.el lisp/deep/clean.el bin/byte-compile.sh lisp/clean.el,lisp/gone.el; do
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
  # map.el is a library of Emacs's own, which lisp/ here holds a broken one of.
  module="$(fixture "map.el=(error \"the wrong map\")" "clean.el=$CLEAN
(require 'map)")"
  run_gate_args "$module" --only lisp/clean.el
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
  if [ "$RC" -eq 0 ] && grep -qF 'byte-compile.sh: 4 files compile with no warning' <<<"$OUT"; then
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
  if [ "$RC" -eq 1 ] && grep -qF '=== lisp/warns.el' <<<"$OUT" && grep -qF 'warns-undefined-function-xyz' <<<"$OUT" && ! grep -qF '=== lisp/clean.el' <<<"$OUT" && ! grep -qF ':manifest' <<<"$OUT"; then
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
  if [ "$RC" -eq 1 ] && grep -qF '=== lisp/needy.el' <<<"$OUT" && grep -qF 'clean-fn' <<<"$OUT"; then
    pass "a module that uses another it neither requires nor declares fails the gate"
  else
    fail "a module that uses another it neither requires nor declares fails the gate" "rc=$RC" "$OUT"
  fi
}

test_a_module_that_uses_a_macro_it_does_not_require_fails_the_gate() {
  local module
  # The declaration hides the call from the compiler's own warning.
  module="$(fixture "macros.el=;;; macros.el --- defines a macro -*- lexical-binding: t; -*-
;;; Code:
(defmacro hidden-macro (x)
  \"Return X.\"
  x)
(provide 'macros)
;;; macros.el ends here" "uses.el=;;; uses.el --- uses a macro -*- lexical-binding: t; -*-
;;; Code:
(declare-function hidden-macro \"macros\")
(defun uses-fn ()
  \"Use the macro.\"
  (hidden-macro 1))
(provide 'uses)
;;; uses.el ends here")"
  with_loader "$module" macros uses
  run_gate "$module"
  if [ "$RC" -eq 1 ] && grep -qF '=== lisp/uses.el' <<<"$OUT" && grep -qF 'is a macro of lisp/macros.el' <<<"$OUT"; then
    pass "a module that uses a macro it does not require fails the gate, declared or not"
  else
    fail "a module that uses a macro it does not require fails the gate, declared or not" "rc=$RC" "$OUT"
  fi
}

test_a_module_whose_compiled_code_does_not_load_fails_the_gate() {
  local module
  # Its source loads; compiled, it signals.
  module="$(fixture "breaks.el=;;; breaks.el --- breaks compiled -*- lexical-binding: t; -*-
;;; Code:
(defmacro breaks-when-compiled ()
  \"Signal at load, in compiled code alone.\"
  (if (bound-and-true-p byte-compile-current-file) '(error \"Broken compiled\") nil))
(breaks-when-compiled)
(provide 'breaks)
;;; breaks.el ends here")"
  with_loader "$module" breaks
  run_gate "$module"
  if [ "$RC" -eq 1 ] && grep -qF '=== lisp/breaks.el' <<<"$OUT" && grep -qxF 'FAIL: lisp/breaks.el' <<<"$OUT" && grep -qF 'Broken compiled' <<<"$OUT"; then
    pass "a module whose compiled code does not load fails the gate, named with its error"
  else
    fail "a module whose compiled code does not load fails the gate, named with its error" "rc=$RC" "$OUT"
  fi
}

test_a_cache_that_cannot_compile_fails_the_gate() {
  local module
  module="$(fixture "clean.el=$CLEAN")"
  with_loader "$module" clean
  printf '(error "No cache today")\n' >"$module/lisp/elisp-cache.el"
  run_gate "$module"
  if [ "$RC" -eq 1 ] && grep -qF '=== lisp/elisp-cache.el' <<<"$OUT" && grep -qF 'No cache today' <<<"$OUT"; then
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
  if [ "$RC" -eq 1 ] && grep -qF '=== lisp/warns.el' <<<"$OUT" && grep -qxF 'FAIL: lisp/warns.el' <<<"$OUT"; then
    pass "--modules fails on a module that warns, naming it"
  else
    fail "--modules fails on a module that warns, naming it" "rc=$RC" "$OUT"
  fi
}

test_modules_with_no_loader_is_refused() {
  local module
  module="$(fixture "clean.el=$CLEAN")"
  run_gate_args "$module" --modules
  if [ "$RC" -eq 2 ] && grep -qF 'needs lisp/loader.el' <<<"$OUT"; then
    pass "--modules in a tree with no loader.el exits 2 instead of passing nothing"
  else
    fail "--modules in a tree with no loader.el exits 2 instead of passing nothing" "rc=$RC" "$OUT"
  fi
}

test_no_elc_is_left_in_lisp_or_the_temporary_directory() {
  local module left
  module="$(fixture "clean.el=$CLEAN" "warns.el=$WARNS")"
  run_gate "$module"
  left="$(find "$module/lisp" -name '*.elc'; find "$module/tmp" -mindepth 1)"
  if [ -z "$left" ]; then
    pass "the gate leaves no .elc in lisp/ and removes its own directory"
  else
    fail "the gate leaves no .elc in lisp/ and removes its own directory" "$left"
  fi
}

for t in $(declare -F | awk '{print $3}' | grep '^test_'); do
  "$t"
done

harness_finish
