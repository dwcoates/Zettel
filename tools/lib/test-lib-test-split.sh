#!/usr/bin/env bash

# shellcheck disable=SC2250,SC2292,SC2312,SC2310
# Opt-in (`-o all`) style checks, declined for the same reasons spelled out at
# the top of build-frontend.sh.
#
# test-lib-test-split.sh — hermetic tests for lib-test-split.sh, the --list /
# --only protocol every splittable shell harness shares.
#
# Each case runs a fixture harness (written here, sourcing the library under
# test) with no fixtures of its own, so the subject is only the protocol: what
# --list prints, what --only accepts and runs, and the TESTRUN-ITEM line each
# group run prints for the test runner.
#
# Run with:   bash tools/lib/test-lib-test-split.sh

# Tests run only at background priority: re-exec once through tools/test/background.sh.
[[ -n ${ZETTEL_BACKGROUND_PRIORITY:-} ]] || exec "$(dirname "${BASH_SOURCE[0]}")/../test/background.sh" bash "${BASH_SOURCE[0]}" "$@"

set -euo pipefail

THIS_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
LIB_UNDER_TEST="$THIS_DIR/lib-test-split.sh"

# shellcheck source=lib-harness-report.sh
. "$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)/lib-harness-report.sh"
TMP="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
trap 'rm -rf "$TMP"' EXIT


# The fixture harness: three groups, each recording that it ran.
HARNESS="$TMP/harness.sh"
cat >"$HARNESS" <<EOF
#!/usr/bin/env bash
set -euo pipefail
. "$LIB_UNDER_TEST"
test_split_init "\${BASH_SOURCE[0]}" "\$@"
group() { echo "ran \$1"; }
test_split_run alpha group alpha
test_split_run beta group beta
    test_split_run gamma group gamma
EOF
chmod +x "$HARNESS"

# run ARGS... — the fixture's stdout in OUT, stderr in ERR, status in RC.
run() {
    RC=0
    "$HARNESS" "$@" >"$TMP/out" 2>"$TMP/err" || RC=$?
    OUT="$(cat "$TMP/out")"
    ERR="$(cat "$TMP/err")"
}

t_list_prints_every_group_in_order_and_runs_none() {
    run --list
    if [ "$RC" -eq 0 ] && [ "$OUT" = $'alpha\nbeta\ngamma' ]; then
        pass "--list prints every group, indented calls included, and runs none"
    else
        fail "--list prints every group, indented calls included, and runs none" "rc=$RC out=$OUT err=$ERR"
    fi
}

t_no_argument_runs_every_group() {
    run
    if [ "$RC" -eq 0 ] && [ "$(grep -c '^ran ' <<<"$OUT")" -eq 3 ] \
        && [ "$(grep -c '^TESTRUN-ITEM ' <<<"$OUT")" -eq 3 ]; then
        pass "no argument runs every group and times each"
    else
        fail "no argument runs every group and times each" "rc=$RC out=$OUT err=$ERR"
    fi
}

t_only_runs_exactly_the_named_groups() {
    run --only gamma,alpha
    if [ "$RC" -eq 0 ] && [ "$(grep '^ran ' <<<"$OUT")" = $'ran alpha\nran gamma' ]; then
        pass "--only runs exactly the named groups"
    else
        fail "--only runs exactly the named groups" "rc=$RC out=$OUT err=$ERR"
    fi
}

t_item_line_is_the_runners_shape() {
    run --only beta
    if [ "$RC" -eq 0 ] && [[ "$(grep '^TESTRUN-ITEM' <<<"$OUT")" =~ ^TESTRUN-ITEM\ beta\ [0-9]+\.[0-9]{6}$ ]]; then
        pass "a group prints TESTRUN-ITEM <group> <seconds.micros>"
    else
        fail "a group prints TESTRUN-ITEM <group> <seconds.micros>" "rc=$RC out=$OUT err=$ERR"
    fi
}

t_each_group_says_it_starts_before_it_runs() {
    run --only beta
    if [ "$RC" -eq 0 ] && [ "$(head -n 2 <<<"$OUT")" = $'TESTRUN-START beta\nran beta' ]; then
        pass "a group prints TESTRUN-START <group> before its own output"
    else
        fail "a group prints TESTRUN-START <group> before its own output" "rc=$RC out=$OUT err=$ERR"
    fi
}

t_only_refuses_an_unknown_group() {
    run --only alpha,delta
    if [ "$RC" -eq 2 ] && [[ "$ERR" == *"unknown harness item: delta"* ]] && [ -z "$OUT" ]; then
        pass "--only refuses an unknown group before running anything"
    else
        fail "--only refuses an unknown group before running anything" "rc=$RC out=$OUT err=$ERR"
    fi
}

t_an_unknown_group_names_what_the_script_listed() {
    local sum
    sum="$(cksum <"$HARNESS")"
    run --only delta
    if [ "$RC" -eq 2 ] && [[ "$ERR" == *"$HARNESS lists: alpha,beta,gamma; read as cksum $sum"* ]]; then
        pass "an unknown group's refusal names the groups the script listed and the bytes it read"
    else
        fail "an unknown group's refusal names the groups the script listed and the bytes it read" "rc=$RC out=$OUT err=$ERR"
    fi
}

t_only_refuses_an_empty_list() {
    run --only ""
    if [ "$RC" -eq 2 ] && [[ "$ERR" == *"--only needs a nonempty test list"* ]]; then
        pass "--only refuses an empty list"
    else
        fail "--only refuses an empty list" "rc=$RC out=$OUT err=$ERR"
    fi
}

t_only_refuses_a_missing_list() {
    run --only
    if [ "$RC" -eq 2 ] && [[ "$ERR" == *"--only needs one comma-separated test list"* ]]; then
        pass "--only refuses a missing list"
    else
        fail "--only refuses a missing list" "rc=$RC out=$OUT err=$ERR"
    fi
}

t_unknown_argument_is_refused() {
    run --bogus
    if [ "$RC" -eq 2 ] && [[ "$ERR" == *"unknown harness argument: --bogus"* ]]; then
        pass "an unknown argument is refused"
    else
        fail "an unknown argument is refused" "rc=$RC out=$OUT err=$ERR"
    fi
}

t_a_harness_with_no_groups_is_refused() {
    local empty="$TMP/empty.sh" rc=0 err
    printf '#!/usr/bin/env bash\n. "%s"\ntest_split_init "${BASH_SOURCE[0]}" "$@"\n' "$LIB_UNDER_TEST" >"$empty"
    chmod +x "$empty"
    err="$("$empty" --list 2>&1 >/dev/null)" || rc=$?
    if [ "$rc" -eq 2 ] && [[ "$err" == *"no test_split_run items"* ]]; then
        pass "a harness with no groups is refused"
    else
        fail "a harness with no groups is refused" "rc=$rc err=$err"
    fi
}

t_a_failing_group_fails_the_harness() {
    local failing="$TMP/failing.sh" rc=0
    printf '#!/usr/bin/env bash\nset -euo pipefail\n. "%s"\ntest_split_init "${BASH_SOURCE[0]}" "$@"\nboom() { return 1; }\ntest_split_run broken boom\n' "$LIB_UNDER_TEST" >"$failing"
    chmod +x "$failing"
    "$failing" >"$TMP/out" 2>&1 || rc=$?
    if [ "$rc" -ne 0 ] && ! grep -q '^TESTRUN-ITEM' "$TMP/out"; then
        pass "a failing group fails the harness and reports no timing"
    else
        fail "a failing group fails the harness and reports no timing" "rc=$rc out=$(cat "$TMP/out")"
    fi
}

t_a_group_with_a_failing_case_alone_is_named_failed() {
    local mixed="$TMP/mixed.sh" rc=0
    printf '#!/usr/bin/env bash\nset -euo pipefail\n. "%s"\n. "%s"\ntest_split_init "${BASH_SOURCE[0]}" "$@"\ngood() { pass fine; }\nbad() { fail broken; pass fine; }\ntest_split_run before good\ntest_split_run middle bad\ntest_split_run after good\nharness_finish\n' "$LIB_UNDER_TEST" "$THIS_DIR/lib-harness-report.sh" >"$mixed"
    chmod +x "$mixed"
    "$mixed" --only before,middle,after >"$TMP/out" 2>"$TMP/err" || rc=$?
    if [ "$rc" -eq 1 ] && [ "$(grep '^TESTRUN-FAILED' "$TMP/out")" = "TESTRUN-FAILED middle" ] \
        && [ "$(grep -c '^TESTRUN-ITEM ' "$TMP/out")" -eq 3 ]; then
        pass "the group a case failed in is named failed, and the groups before and after it are not"
    else
        fail "the group a case failed in is named failed, and the groups before and after it are not" "rc=$rc out=$(cat "$TMP/out")"
    fi
}

# old_bash ARGS...: a harness under a bash before 5, which has no EPOCHREALTIME;
# unsetting it reproduces that shell. Its output in OUT, stderr in ERR, status in RC.
old_bash() {
    local old="$TMP/old-bash.sh"
    printf '#!/usr/bin/env bash\nset -euo pipefail\nunset EPOCHREALTIME\n. "%s"\ntest_split_init "${BASH_SOURCE[0]}" "$@"\ntest_split_run alpha echo ran alpha\ntest_split_run broken "${BROKEN:-true}"\n' "$LIB_UNDER_TEST" >"$old"
    chmod +x "$old"
    RC=0
    "$old" "$@" >"$TMP/out" 2>"$TMP/err" || RC=$?
    OUT="$(cat "$TMP/out")"
    ERR="$(cat "$TMP/err")"
}

t_only_without_epochrealtime_is_refused() {
    old_bash --only alpha
    if [ "$RC" -eq 2 ] && [[ "$ERR" == *"--only needs bash 5 or later (EPOCHREALTIME)"* ]] && [ -z "$OUT" ]; then
        pass "--only under a bash without EPOCHREALTIME is refused rather than timing every group as zero"
    else
        fail "--only under a bash without EPOCHREALTIME is refused rather than timing every group as zero" "rc=$RC out=$OUT err=$ERR"
    fi
}

t_a_whole_run_without_epochrealtime_runs_and_prints_no_times() {
    old_bash
    if [ "$RC" -eq 0 ] && [ "$OUT" = "ran alpha" ]; then
        pass "a whole run under a bash without EPOCHREALTIME runs every group and prints no times"
    else
        fail "a whole run under a bash without EPOCHREALTIME runs every group and prints no times" "rc=$RC out=$OUT err=$ERR"
    fi
    BROKEN=false old_bash
    if [ "$RC" -ne 0 ]; then
        pass "a failing group fails that run too"
    else
        fail "a failing group fails that run too" "rc=$RC out=$OUT err=$ERR"
    fi
}

# cases_harness BODY: a harness of two groups, one and two, whose cases and
# group functions are BODY, run whole.
cases_harness() {
    { printf '#!/usr/bin/env bash\nset -euo pipefail\n. "%s"\ntest_split_init "${BASH_SOURCE[0]}" "$@"\n%s\n' "$LIB_UNDER_TEST" "$1"
      printf 'test_split_run one group_one\ntest_split_run two group_two\n'; } >"$TMP/cases.sh"
    RC=0
    bash "$TMP/cases.sh" "${@:2}" >"$TMP/out" 2>"$TMP/err" || RC=$?
    OUT="$(cat "$TMP/out")"
    ERR="$(cat "$TMP/err")"
}

t_every_case_in_one_group_runs() {
    cases_harness $'t_a() { echo a; }\ntest_b() {\n    echo "b $1"\n}\ngroup_one() {\n    t_a\n    test_b 1\n    test_b 2\n}\ngroup_two() {\n    echo other\n}'
    if [ "$RC" -eq 0 ] && [ -z "$ERR" ] && [ "$(grep -v '^TESTRUN-' <<<"$OUT")" = $'a\nb 1\nb 2\nother' ]; then
        pass "a harness whose every case is in one group runs, a case called twice with other arguments included"
    else
        fail "a harness whose every case is in one group runs, a case called twice with other arguments included" "rc=$RC out=$OUT err=$ERR"
    fi
}

# misplaced WHAT BODY MESSAGE: BODY's harness runs nothing, naming MESSAGE, whole
# and for one group alike, and still lists its groups.
misplaced() {
    local bad=""
    cases_harness "$2"
    { [ "$RC" -eq 2 ] && [ -z "$OUT" ] && [ "$ERR" = "$TMP/cases.sh: $3" ]; } || bad="$bad whole(rc=$RC out=$OUT err=$ERR)"
    cases_harness "$2" --only two
    { [ "$RC" -eq 2 ] && [ -z "$OUT" ] && [ "$ERR" = "$TMP/cases.sh: $3" ]; } || bad="$bad only(rc=$RC out=$OUT err=$ERR)"
    cases_harness "$2" --list
    { [ "$RC" -eq 0 ] && [ "$OUT" = $'one\ntwo' ]; } || bad="$bad list(rc=$RC out=$OUT err=$ERR)"
    if [ -z "$bad" ]; then pass "$1"; else fail "$1" "$bad"; fi
}

t_a_case_in_no_group_is_refused() {
    misplaced "a case in no group is refused by name" \
        $'t_a() { echo a; }\nt_lost() {\n    echo lost\n}\ngroup_one() {\n    t_a\n}\ngroup_two() {\n    : t_lost\n}' \
        "t_lost is in no group, so no run would run it"
}

t_a_case_in_two_groups_is_refused() {
    misplaced "a case in two groups is refused, naming both" \
        $'t_a() { echo a; }\ngroup_one() {\n    t_a\n}\ngroup_two() {\n    t_a\n}' \
        "t_a is in 2 groups: one, two"
}

t_a_case_called_twice_alike_is_refused() {
    misplaced "a case a group calls twice with the same arguments is refused" \
        $'t_a() { echo a; }\ngroup_one() {\n    t_a 1\n    t_a 2\n    t_a 1\n}\ngroup_two() {\n    echo other\n}' \
        "a group calls it twice alike: t_a 1"
}

t_a_case_is_seen_however_it_is_defined() {
    local form bad=""
    for form in 't_x () { :; }' 'function t_x { :; }' 'function t_x() { :; }' $'  t_x() {\n    :\n  }' $'t_x()\n{\n    :\n}' 'test_x() ( : )'; do
        cases_harness "$form"$'\ngroup_one() {\n    echo one\n}\ngroup_two() {\n    echo two\n}'
        { [ "$RC" -eq 2 ] && [[ "$ERR" == *"_x is in no group"* ]]; } || bad="$bad [$form: rc=$RC err=$ERR]"
    done
    if [ -z "$bad" ]; then pass "a case in no group is refused however bash allows it to be defined"; else fail "a case in no group is refused however bash allows it to be defined" "$bad"; fi
}

t_a_case_whose_definition_cannot_be_read_is_refused() {
    local form bad=""
    for form in 't_x-y() { :; }' 't_x.y() { :; }' 'X=1; t_x() { :; }' 't_a() { :; }; t_x() { :; }' 'if true; then t_x() { :; }; fi' "eval 't_x() { :; }'"; do
        cases_harness "$form"$'\ngroup_one() {\n    echo one\n    t_a\n}\ngroup_two() {\n    echo two\n}'
        { [ "$RC" -eq 2 ] && [ -z "$OUT" ] && [[ "$ERR" == *": t_x"*" is a case whose definition cannot be read"* ]]; } || bad="$bad [$form: rc=$RC out=$OUT err=$ERR]"
    done
    if [ -z "$bad" ]; then pass "a case the check cannot read is refused before any group runs"; else fail "a case the check cannot read is refused before any group runs" "$bad"; fi
}

t_a_group_function_defined_twice_is_refused() {
    misplaced "a group's function defined twice is refused" \
        $'t_a() { echo a; }\nt_b() { echo b; }\ngroup_one() {\n    t_a\n}\ngroup_one() {\n    t_b\n}\ngroup_two() {\n    echo other\n}' \
        "group_one, group one's function, is defined 2 times, so only the last would run"
}

t_a_case_called_twice_alike_but_for_a_comment_is_refused() {
    misplaced "a case called twice alike but for a comment is refused" \
        $'t_a() { echo a; }\ngroup_one() {\n    t_a\n    t_a # again\n}\ngroup_two() {\n    echo other\n}' \
        "a group calls it twice alike: t_a"
}

t_a_case_defined_twice_is_refused() {
    misplaced "a case defined twice is refused" \
        $'t_a() { echo a; }\nt_a() { echo again; }\ngroup_one() {\n    t_a\n}\ngroup_two() {\n    echo other\n}' \
        "t_a is defined 2 times, so only the last would run"
}

t_list_prints_every_group_in_order_and_runs_none
t_no_argument_runs_every_group
t_only_runs_exactly_the_named_groups
t_item_line_is_the_runners_shape
t_each_group_says_it_starts_before_it_runs
t_only_refuses_an_unknown_group
t_an_unknown_group_names_what_the_script_listed
t_only_refuses_an_empty_list
t_only_refuses_a_missing_list
t_unknown_argument_is_refused
t_a_harness_with_no_groups_is_refused
t_a_failing_group_fails_the_harness
t_a_group_with_a_failing_case_alone_is_named_failed
t_only_without_epochrealtime_is_refused
t_a_whole_run_without_epochrealtime_runs_and_prints_no_times
t_every_case_in_one_group_runs
t_a_case_in_no_group_is_refused
t_a_case_in_two_groups_is_refused
t_a_case_called_twice_alike_is_refused
t_a_case_is_seen_however_it_is_defined
t_a_case_defined_twice_is_refused
t_a_case_whose_definition_cannot_be_read_is_refused
t_a_group_function_defined_twice_is_refused
t_a_case_called_twice_alike_but_for_a_comment_is_refused

harness_finish
