#!/usr/bin/env bash
# Hermetic tests for tools/lint/shellcheck.sh, the shell scripts' lint gate: each
# case copies the script into a fixture repository (repo)
# whose roots hold the scripts the case names, and runs the real shellcheck.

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

CLEAN='#!/usr/bin/env bash
echo "clean"'
# SC2043: a loop over one literal, the warning the gate first caught.
WARNS='#!/usr/bin/env bash
for x in one; do echo "$x"; done'

# fixture PATH=BODY...: a repository whose Zettel module holds the gate,
# with every root the gate reads present and PATH (relative to the
# repository) holding BODY for each argument. Prints the module's path.
fixture() {
  local repo module root pair
  repo="$(mktemp -d "$TMP/repo.XXXXXX")"
  module="$repo"
  mkdir -p "$module/tools/lint"
  cp "$THIS_DIR/shellcheck.sh" "$module/tools/lint/"
  while IFS= read -r root; do
    case "$root" in
      /*) mkdir -p "$repo/${root#/}" ;;
      *) mkdir -p "$module/$root" ;;
    esac
  done < <("$module/tools/lint/shellcheck.sh" --roots)
  for pair in "$@"; do
    mkdir -p "$(dirname "$repo/${pair%%=*}")"
    printf '%s\n' "${pair#*=}" >"$repo/${pair%%=*}"
  done
  printf '%s\n' "$module"
}

# run_gate MODULE [ARG...]: the gate's output and exit code, in OUT and RC.
run_gate() {
  local module="$1"
  shift
  RC=0
  OUT="$("$module/tools/lint/shellcheck.sh" "$@" 2>&1)" || RC=$?
}

test_the_roots_are_the_ones_the_roster_declares() {
  local module
  module="$(fixture)"
  run_gate "$module" --roots
  if [ "$RC" -eq 0 ] && grep -qx 'bin/' <<<"$OUT" && grep -qx '.githooks/' <<<"$OUT"; then
    pass "--roots prints every root the roster declares"
  else
    fail "--roots prints every root the roster declares" "rc=$RC" "$OUT"
  fi
}

test_the_list_lists_scripts_and_bin_shebang_files_alone() {
  local module want
  module="$(fixture \
    "bin/a.sh=$CLEAN" \
    "bin/tool=$CLEAN" \
    "bin/data.txt=plain text" \
    "bin/helper.py=#!/usr/bin/env python3" \
    "bin/notes.md=$CLEAN" \
    "skills/s/run.sh=$CLEAN" \
    "skills/s/node_modules/dep/x.sh=$WARNS" \
    ".githooks/pre-commit=$CLEAN" \
    "bin/zettel-install=$CLEAN" \
    "bin/workspace=$CLEAN")"
  run_gate "$module" --list
  want='.githooks/pre-commit
bin/a.sh
bin/tool
bin/workspace
bin/zettel-install
skills/s/run.sh
tools/lint/shellcheck.sh'
  if [ "$RC" -eq 0 ] && [ "$OUT" = "$want" ]; then
    pass "--list lists every *.sh and every sh shebang file of a bin/ or hooks directory, sorted, skipping node_modules"
  else
    fail "--list lists every *.sh and every sh shebang file of a bin/ or hooks directory, sorted, skipping node_modules" "rc=$RC" "$OUT"
  fi
}

test_the_list_never_descends_into_another_checkout() {
  local module
  module="$(fixture \
    "bin/zettel-install=$CLEAN" \
    ".claude/worktrees/copy/bin/zettel-install=$WARNS" \
    ".claude/skills/nested/.git=gitdir: elsewhere" \
    ".claude/skills/nested/run.sh=$WARNS")"
  run_gate "$module" --list
  if [ "$RC" -eq 0 ] && grep -qx 'bin/zettel-install' <<<"$OUT" && ! grep -qF 'worktrees' <<<"$OUT" && ! grep -qF 'nested' <<<"$OUT"; then
    pass "--list skips .claude/worktrees and every directory holding a .git of its own"
  else
    fail "--list skips .claude/worktrees and every directory holding a .git of its own" "rc=$RC" "$OUT"
  fi
}

test_a_clean_tree_passes_and_counts_its_scripts() {
  local module
  module="$(fixture "bin/a.sh=$CLEAN" ".githooks/pre-push=$CLEAN")"
  run_gate "$module"
  if [ "$RC" -eq 0 ] && grep -qF 'shellcheck.sh: 3 scripts are clean' <<<"$OUT"; then
    pass "a clean tree exits 0 and counts the scripts it checked"
  else
    fail "a clean tree exits 0 and counts the scripts it checked" "rc=$RC" "$OUT"
  fi
}

test_a_warning_fails_the_gate_naming_its_script() {
  local module
  module="$(fixture "bin/a.sh=$CLEAN" ".claude/loop.sh=$WARNS")"
  run_gate "$module"
  if [ "$RC" -eq 1 ] && grep -qF '.claude/loop.sh' <<<"$OUT" && grep -qF 'SC2043' <<<"$OUT" && grep -qF 'shellcheck reported the warnings above' <<<"$OUT"; then
    pass "a script that warns fails the gate, which names the script and the warning"
  else
    fail "a script that warns fails the gate, which names the script and the warning" "rc=$RC" "$OUT"
  fi
}

# verdict MODULE FILE: what the gate says of FILE alone, in OUT and RC.
verdict() { run_gate "$1" --only "$2"; }

test_a_script_has_a_verdict_and_a_time_of_its_own() {
  local module bad=""
  module="$(fixture "bin/a.sh=$CLEAN" "skills/s/b.sh=$WARNS")"
  verdict "$module" bin/a.sh
  [ "$RC" -eq 0 ] && grep -qE '^TESTRUN-ITEM bin/a\.sh [0-9]+\.[0-9]+$' <<<"$OUT" || bad="$bad [alone, a.sh: rc=$RC $OUT]"
  verdict "$module" bin/a.sh,skills/s/b.sh
  [ "$RC" -eq 1 ] && [ "$(grep -c '^TESTRUN-ITEM ' <<<"$OUT")" -eq 2 ] && [ "$(grep '^FAIL: ' <<<"$OUT")" = 'FAIL: skills/s/b.sh' ] \
    && grep -qF 'skills/s/b.sh:2:10: warning:' <<<"$OUT" || bad="$bad [both: rc=$RC $OUT]"
  if [ -z "$bad" ]; then
    pass "--only checks the scripts it names, each with its time, and fails the one that warns"
  else
    fail "--only checks the scripts it names, each with its time, and fails the one that warns" "$bad"
  fi
}

test_only_refuses_what_it_does_not_check() {
  local module arg bad=""
  module="$(fixture "bin/a.sh=$CLEAN" "bin/notes.md=$CLEAN" "docs/x.sh=$CLEAN")"
  for arg in bin/gone.sh bin/notes.md docs/x.sh bin/../docs/x.sh bin "" bin/a.sh,bin/gone.sh; do
    verdict "$module" "$arg"
    if [ "$RC" -ne 2 ] || grep -qF TESTRUN-ITEM <<<"$OUT"; then bad="$bad [$arg: rc=$RC $OUT]"; fi
  done
  if [ -z "$bad" ]; then pass "--only refuses a path that is no script of the roots"; else fail "--only refuses a path that is no script of the roots" "$bad"; fi
}

# A source that is not followed is checked for less, and shellcheck says so in a
# note alone. Each row is a script's name, its body, and what the gate says; LINT
# stands for shellcheck's name, so that no row is a directive to this script. The
# locale is one in which a byte that is no UTF-8 can hide a line from grep.
test_a_source_that_is_not_followed_fails_the_script() {
  local module name body want bad=""
  module="$(fixture "bin/lib-gap.sh=. \"\$HERE/lib-gone.sh\"" "bin/lib-shut.sh=$CLEAN")"
  chmod 000 "$module/bin/lib-shut.sh"
  while IFS='|' read -r name body want; do
    printf '#!/usr/bin/env bash\n%b\n' "${body//LINT/shellcheck}" >"$module/$name"
    LC_ALL=en_US.UTF-8 verdict "$module" "$name"
    if [ "$RC" -ne 1 ] || ! grep -qF "$want" <<<"$OUT" || ! grep -qxF "FAIL: $name" <<<"$OUT"; then bad="$bad [$name: rc=$RC $OUT]"; fi
  done <<'ROWS'
bin/gone.sh|. "$HERE/lib-gone.sh"|Not following: ./lib-gone.sh
bin/named.sh|# LINT source=lib-gone.sh\n. "$1"|Not following: lib-gone.sh
bin/shut.sh|. "$HERE/lib-shut.sh"|Not following
bin/deep.sh|. "$HERE/lib-gap.sh"|/lib-gap.sh:1:3: note: Not following
bin/computed.sh|. "$1"|can't follow non-constant source
bin/hidden.sh|# LINT disable=SC2034,SC1091\n. "$HERE/lib-gone.sh"|hides a source that is not followed
bin/bare.sh|# LINT disable=1090\n. "$1"|hides a source that is not followed
bin/ranged.sh|# LINT source=lib-gone.sh disable=SC1000-SC1999\n. "$1"|hides a source that is not followed
bin/all.sh|# LINT disable=all\n. "$1"|hides a source that is not followed
bin/brace.sh|{ # LINT disable=SC1091 source=lib-gone.sh\n. "$1"\n}|hides a source that is not followed
bin/bytes.sh|{ # LINT source=\0377.sh disable=SC1091\n. "$1"\n}|hides a source that is not followed
bin/then.sh|if true; then # LINT disable=SC1091\n. "$HERE/lib-gone.sh"\nfi|hides a source that is not followed
ROWS
  if [ -z "$bad" ]; then
    pass "a source shellcheck did not follow fails the script, its own or a library's, hidden or not"
  else
    fail "a source shellcheck did not follow fails the script, its own or a library's, hidden or not" "$bad"
  fi
}

test_a_source_not_to_be_followed_passes() {
  local module
  module="$(fixture "bin/a.sh=#!/usr/bin/env bash
# shellcheck source=/dev/null
. \"\$1\"")"
  verdict "$module" bin/a.sh
  if [ "$RC" -eq 0 ]; then pass "source=/dev/null is a source that is not to be followed"; else fail "source=/dev/null is a source that is not to be followed" "rc=$RC" "$OUT"; fi
}

# A library is followed from every directory, and never from beside the
# checkout, where no key holds it.
test_a_sourced_file_is_looked_for_in_the_script_s_directory_and_the_libraries() {
  local module bad=""
  # shellcheck disable=SC2016 # the scripts' own words
  module="$(fixture 'tools/lib/lib-low.sh=export low_value=1' 'tools/lib/lib-mid.sh=. "$HERE/lib-low.sh"' \
    'tools/diagnose/far.sh=#!/usr/bin/env bash
# shellcheck source=../lib/lib-mid.sh
. "$BIN/lib-mid.sh"
echo "$low_value"' 'tools/diagnose/beside.sh=#!/usr/bin/env bash
. "$HERE/../../beside/lib.sh"')"
  mkdir "$module/../beside"
  printf '%s\n' "$CLEAN" >"$module/../beside/lib.sh"
  verdict "$module" tools/diagnose/far.sh
  [ "$RC" -eq 0 ] || bad="$bad [far: rc=$RC $OUT]"
  OUT="" RC=0
  OUT="$(cd "$module" && tools/lint/shellcheck.sh --only tools/diagnose/beside.sh 2>&1)" || RC=$?
  [ "$RC" -eq 1 ] && grep -qF 'Not following' <<<"$OUT" || bad="$bad [beside: rc=$RC $OUT]"
  if [ -z "$bad" ]; then
    pass "a sourced file is looked for in the script's directory and tools/lib/, and nowhere else"
  else
    fail "a sourced file is looked for in the script's directory and tools/lib/, and nowhere else" "$bad"
  fi
}

# A fault of a library that shows only where the library is used is the using
# script's; a library's own is its own check's alone.
test_a_library_s_fault_is_reported_where_it_shows() {
  local module bad="" uses
  # shellcheck disable=SC2016 # the scripts' own words
  uses='#!/usr/bin/env bash
. "$HERE/lib.sh"
echo "$lib_value"'
  module="$(fixture 'bin/lib.sh=export lib_value=1' "bin/uses.sh=$uses")"
  verdict "$module" bin/uses.sh
  [ "$RC" -eq 0 ] || bad="$bad [sound: rc=$RC $OUT]"
  printf 'export lib_valeu=1\n' >"$module/bin/lib.sh"
  verdict "$module" bin/uses.sh
  [ "$RC" -eq 1 ] && grep -qF 'bin/uses.sh:3:7: warning: lib_value is referenced but not assigned' <<<"$OUT" || bad="$bad [renamed: rc=$RC $OUT]"
  printf 'export lib_value=1\n%s\n' "${WARNS#*$'\n'}" >"$module/bin/lib.sh"
  verdict "$module" bin/uses.sh
  [ "$RC" -eq 0 ] || bad="$bad [the library's own: rc=$RC $OUT]"
  verdict "$module" bin/lib.sh
  [ "$RC" -eq 1 ] && grep -qF 'SC2043' <<<"$OUT" || bad="$bad [the library: rc=$RC $OUT]"
  if [ -z "$bad" ]; then
    pass "a library's fault fails the script it shows in, and its own warning the library alone"
  else
    fail "a library's fault fails the script it shows in, and its own warning the library alone" "$bad"
  fi
}

# macOS's own bash is 3.2, which reads some expansions its own way.
test_the_system_s_bash_gives_the_same_verdicts() {
  local module bad=""
  module="$(fixture "bin/a.sh=$CLEAN" "bin/b.sh=$WARNS")"
  RC=0
  OUT="$(/bin/bash "$module/tools/lint/shellcheck.sh" --only bin/a.sh,bin/b.sh 2>&1)" || RC=$?
  [ "$RC" -eq 1 ] && [ "$(grep '^FAIL: ' <<<"$OUT")" = 'FAIL: bin/b.sh' ] && grep -qF 'bin/b.sh:2:10: warning:' <<<"$OUT" \
    && [ "$(grep -c '^TESTRUN-ITEM ' <<<"$OUT")" -eq 2 ] || bad="$bad [two: rc=$RC $OUT]"
  RC=0
  OUT="$(/bin/bash "$module/tools/lint/shellcheck.sh" 2>&1)" || RC=$?
  [ "$RC" -eq 1 ] && [ "$(grep '^FAIL: ' <<<"$OUT")" = 'FAIL: bin/b.sh' ] || bad="$bad [all: rc=$RC $OUT]"
  if [ -z "$bad" ]; then pass "/bin/bash fails the script that warns, and it alone"; else fail "/bin/bash fails the script that warns, and it alone" "$bad"; fi
}

test_no_setting_of_the_host_changes_a_verdict() {
  local module home
  module="$(fixture "bin/a.sh=$WARNS")"
  home="$(mktemp -d "$TMP/home.XXXXXX")"
  printf 'disable=SC2043\n' >"$home/.shellcheckrc"
  printf 'disable=SC2043\n' >"$module/.shellcheckrc"
  RC=0
  OUT="$(HOME="$home" SHELLCHECK_OPTS='-e SC2043' "$module/tools/lint/shellcheck.sh" --only bin/a.sh 2>&1)" || RC=$?
  if [ "$RC" -eq 1 ] && grep -qF 'SC2043' <<<"$OUT"; then
    pass "neither a settings file nor SHELLCHECK_OPTS hides a warning"
  else
    fail "neither a settings file nor SHELLCHECK_OPTS hides a warning" "rc=$RC" "$OUT"
  fi
}

# Each row is what a shellcheck that is not to be trusted says and exits with,
# and what the gate says of it.
test_an_answer_that_is_not_understood_fails_the_script() {
  local module bin said code want bad=""
  module="$(fixture "bin/a.sh=$CLEAN")"
  bin="$(mktemp -d "$TMP/bin.XXXXXX")"
  while IFS='|' read -r said code want; do
    printf '#!/bin/sh\necho "%s"\nexit %s\n' "$said" "$code" >"$bin/shellcheck"
    chmod +x "$bin/shellcheck"
    RC=0
    OUT="$(PATH="$bin:$PATH" "$module/tools/lint/shellcheck.sh" --only bin/a.sh 2>&1)" || RC=$?
    if [ "$RC" -ne 1 ] || ! grep -qF "$want" <<<"$OUT" || ! grep -qx 'FAIL: bin/a.sh' <<<"$OUT"; then bad="$bad [$said, $code: rc=$RC $OUT]"; fi
  done <<'ROWS'
no such option|3|no such option
|1|bin/a.sh: shellcheck exited 1
|2|bin/a.sh: shellcheck exited 2
bin/a.sh:1:1: note: a nicety. [SC2250]|2|bin/a.sh: shellcheck exited 2
a new way to say it|0|a new way to say it
/elsewhere/a.sh:1:1: warning: a fault. [SC2043]|1|/elsewhere/a.sh:1:1: warning
ROWS
  if [ -z "$bad" ]; then pass "an answer of shellcheck's that is not understood fails the script"; else fail "an answer of shellcheck's that is not understood fails the script" "$bad"; fi
}

test_a_missing_root_is_an_error_naming_it() {
  local module
  module="$(fixture)"
  rmdir "$module/wifi-helper"
  run_gate "$module"
  if [ "$RC" -eq 1 ] && grep -qF 'the root wifi-helper/' <<<"$OUT"; then
    pass "a root that is not a directory fails the gate, naming the root"
  else
    fail "a root that is not a directory fails the gate, naming the root" "rc=$RC" "$OUT"
  fi
}

test_a_missing_shellcheck_is_an_error_naming_the_installer() {
  local module bin rc=0 out
  module="$(fixture "bin/a.sh=$CLEAN")"
  bin="$(mktemp -d "$TMP/bin.XXXXXX")"
  ln -s "$(command -v dirname)" "$bin/dirname"
  out="$(PATH="$bin" "$BASH" "$module/tools/lint/shellcheck.sh" 2>&1)" || rc=$?
  if [ "$rc" -eq 1 ] && grep -qF 'shellcheck is not installed' <<<"$out"; then
    pass "a host without shellcheck fails the gate, saying so"
  else
    fail "a host without shellcheck fails the gate, saying so" "rc=$rc" "$out"
  fi
}

test_an_unknown_argument_is_refused() {
  local module
  module="$(fixture)"
  run_gate "$module" --bogus
  if [ "$RC" -eq 2 ] && grep -qF 'usage:' <<<"$OUT"; then
    pass "an unknown argument exits 2 with the usage"
  else
    fail "an unknown argument exits 2 with the usage" "rc=$RC" "$OUT"
  fi
}

for t in $(declare -F | awk '{print $3}' | grep '^test_'); do
  "$t"
done

harness_finish
