#!/usr/bin/env bash
#
# Hermetic tests for test-all.sh, the entry point that builds the test runner
# (runner/) and runs it under the git-state net.
#
# Everything test-all.sh used to do itself -- the roster, --suites, --record,
# the summaries, the regression report -- now lives in testrun and is tested
# there (tools/test/runner/internal/cli). What remains here is the wrapper's own
# contract, exercised against stubs: a fake `go` that "builds" a recording
# testrun, and a recording stand-in for safe-test-run.sh.

# Tests run only at background priority: re-exec once through tools/test/background.sh.
[[ -n ${ZETTEL_BACKGROUND_PRIORITY:-} ]] || exec "$(dirname "${BASH_SOURCE[0]}")/background.sh" bash "${BASH_SOURCE[0]}" "$@"

set -euo pipefail

THIS_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
SCRIPT_SRC="$THIS_DIR/test-all.sh"
REAL_SAFE_TEST_RUN="$(cd "$THIS_DIR/../.." && pwd)/.claude/safe-test-run.sh"
CSVHeader="run_id,recorded_at_utc,commit,branch,suite,duration_seconds,measure"
# shellcheck source=/dev/null
. "$THIS_DIR/../lib/lib-fake-git-fixture.sh"

# shellcheck source=../lib/lib-harness-report.sh
. "$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)/../lib/lib-harness-report.sh"

# make_tree lays out a fake repository: the real test-all.sh, recording
# stand-ins for the two wrappers, and a stub `go` whose `build -o OUT` writes a
# testrun that logs its arguments and exits with $STUB_TESTRUN_EXIT.
make_tree() {
    local tree="$1"
    local module="$tree"
    mkdir -p "$module/tools/test/runner" "$tree/.claude" "$tree/stubs"
    cp "$SCRIPT_SRC" "$module/tools/test/test-all.sh"

    cat >"$tree/.claude/safe-test-run.sh" <<'EOF'
#!/usr/bin/env bash
printf 'safe %s\n' "$1" >>"$STUB_LOG"
[ "$1" = "--" ] || exit 99
shift
exec "$@"
EOF
    cat >"$tree/stubs/go" <<'EOF'
#!/usr/bin/env bash
printf 'go %s (in %s)\n' "$*" "$PWD" >>"$STUB_LOG"
printf 'godebug=%s gowork=%s\n' "${GODEBUG:-}" "${GOWORK:-}" >>"$STUB_LOG"
[ "${STUB_GO_FAIL:-0}" = 1 ] && { printf '%s\n' "${STUB_GO_ERRORS:-stub go: compile error}" >&2; exit 1; }
[ "$1" = build ] || exit 98
while [ "$#" -gt 0 ] && [ "$1" != -o ]; do shift; done
[ "$#" -ge 2 ] || exit 98
out="$2"
cat >"$out" <<'INNER'
#!/usr/bin/env bash
printf 'testrun %s\n' "$*" >>"$STUB_LOG"
printf 'marker=%s\n' "${ZETTEL_TEST_ALL_LOGGED:-}" >>"$STUB_LOG"
printf 'runlog=%s\n' "${ZETTEL_TEST_RUN_LOG:-}" >>"$STUB_LOG"
printf 'eventsenv=%s\n' "${ZETTEL_TEST_EVENTS_FILE:-}" >>"$STUB_LOG"
echo "stub testrun output"
# A blocked run says it is running, then stays until it is told to end.
if [ -n "${STUB_BLOCK:-}" ]; then
    echo ready >"$STUB_BLOCK/ready"
    # Released once the test's second run ends, 0.68 s later (2026-12-23).
    read -r -t 2 _ <"$STUB_BLOCK/release" || exit 97
fi
# A recording run stages its rows where --record-out says, as testrun does;
# any other run leaves the path unwritten.
recording=0 prev="" out=""
for a in "$@"; do
    [ "$a" = --record ] && recording=1
    [ "$prev" = --record-out ] && out="$a"
    prev="$a"
done
[ "$recording" = 1 ] && [ -n "$out" ] && : >"$out"
prev=""
for a in "$@"; do
    [ "$prev" = --events-fd ] && printf 'stub events\n' >&"$a"
    prev="$a"
done
exit "${STUB_TESTRUN_EXIT:-0}"
INNER
chmod +x "$out"
EOF
    chmod +x "$module/tools/test/test-all.sh" \
        "$tree/.claude/safe-test-run.sh" "$tree/stubs/go"
}

run_test_all() {
    local tree="$1" path="$2"
    shift 2
    STUB_LOG="$tree/stub.log"
    : >"$STUB_LOG"
    set +e
    PATH="$path" GODEBUG=gctrace=1 STUB_LOG="$STUB_LOG" ZETTEL_TEST_LOG_ROOT="$tree/test-runs" \
        STUB_GO_FAIL="${STUB_GO_FAIL:-0}" STUB_GO_ERRORS="${STUB_GO_ERRORS:-}" STUB_TESTRUN_EXIT="${STUB_TESTRUN_EXIT:-0}" \
        "$tree/tools/test/test-all.sh" "$@" \
        >"$tree/stdout" 2>"$tree/stderr"
    RUN_RC=$?
    set -e
}

stub_path() { printf '%s:/usr/bin:/bin' "$1/stubs"; }

# ---- Integration: the real git-state net around a --record run -----------
#
# The defect this guards: `testrun run --record` used to append its own row
# to test_time.csv from INSIDE .claude/safe-test-run.sh's net, so the net's
# post-run snapshot saw a tracked file it hadn't seen before the run --
# DRIFT DETECTED, a checkpoint tag preserved, exit 2, forever, for a run that
# did exactly what --record is documented to do.
#
# These cases run the REAL safe-test-run.sh (never stubbed) against a fake
# `git` (tools/test/fake-git.sh, with the real reference-transaction hook), plus a stub testrun
# that models the staging/finishing split precisely enough to prove the
# timing: its `run` subcommand writes ONLY to --record-out (a path outside
# the checkout), and can simulate a suite failure or a HEAD moving mid-run;
# its `finish-record` subcommand is the only thing that ever appends to the
# module's test_time.csv, and test-all.sh never calls it from inside "safe
# --". NO REAL GIT RUNS, and nothing here touches the real test_time.csv.

make_real_net_tree() {
    local tree="$1"
    local repo="$tree/repo"
    local module="$repo"
    mkdir -p "$module/tools/test/runner" "$module/src/emacs/lisp" "$repo/.claude" "$tree/stubs"
    cp "$SCRIPT_SRC" "$module/tools/test/test-all.sh"
    cp "$REAL_SAFE_TEST_RUN" "$repo/.claude/safe-test-run.sh"
    # safe-test-run.sh checks this file exists even in `--` command mode.
    : >"$module/src/emacs/lisp/test-zettel.el"
    printf '%s\n' "$CSVHeader" >"$module/tools/test/test_time.csv"

    # The checkout is a tools/test/fake-git.sh repository with the real
    # reference-transaction hook installed, as .claude/test-safe-test-run.sh's
    # are: the net journals the run's refs through the hook itself.
    "$THIS_DIR/fake-git.sh" --install "$tree/stubs/git"
    PATH="$tree/stubs:/usr/bin:/bin" git -C "$repo" init
    PATH="$tree/stubs:/usr/bin:/bin" git -C "$repo" add -A
    PATH="$tree/stubs:/usr/bin:/bin" git -C "$repo" commit -m base
    install_checked_in_hook "$repo" reference-transaction

    # The stub testrun: `run` stages to --record-out only (and can simulate a
    # suite failure or HEAD moving); `finish-record` is the only thing that
    # appends to the real test_time.csv.
    cat >"$tree/stubs/go" <<'EOF'
#!/usr/bin/env bash
[ "$1" = build ] || exit 98
while [ "$#" -gt 0 ] && [ "$1" != -o ]; do shift; done
[ "$#" -ge 2 ] || exit 98
out="$2"
cat >"$out" <<'INNER'
#!/usr/bin/env bash
set -euo pipefail
printf 'testrun %s\n' "$*" >>"$STUB_LOG"
sub="$1"; shift
RECORD_OUT="" MODULE="" RECORDING=0
prev=""
for a in "$@"; do
    [ "$a" = "--record" ] && RECORDING=1
    [ "$prev" = "--record-out" ] && RECORD_OUT="$a"
    [ "$prev" = "--module" ] && MODULE="$a"
    prev="$a"
done
case "$sub" in
    run)
        if [ "${STUB_MOVE_HEAD:-0}" = 1 ]; then
            (cd "$MODULE" && echo moved >moved && git add -A && git commit -m moved)
        fi
        [ "${STUB_RUN_EXIT:-0}" != 0 ] && exit "$STUB_RUN_EXIT"
        [ "$RECORDING" = 1 ] && [ -n "$RECORD_OUT" ] && printf '{"RunID":"run1","Branch":"main","Commit":"1111111111111111111111111111111111111111","Rows":[{"RunID":"run1","RecordedAt":"t","Commit":"1111111111111111111111111111111111111111","Branch":"main","Suite":"ert","Seconds":1.000,"Measure":"unit-wall-sum"}]}' >"$RECORD_OUT"
        exit 0
        ;;
    finish-record)
        printf 'run1,t,1111111111111111111111111111111111111111,main,ert,1.000,unit-wall-sum\n' >>"$MODULE/tools/test/test_time.csv"
        exit 0
        ;;
esac
INNER
chmod +x "$out"
EOF
    chmod +x "$module/tools/test/test-all.sh" \
        "$repo/.claude/safe-test-run.sh" "$tree/stubs/go"
}

# run_test_all_real_net runs test-all.sh through the REAL safe-test-run.sh
# and the fake git above; the checkout's refs are in REFS, RC/OUT in
# RUN_RC/RUN_OUT.
run_test_all_real_net() {
    local tree="$1"
    shift
    REFS="$tree/repo/.fakegit/refs"
    STUB_LOG="$tree/stub.log"
    : >"$STUB_LOG"
    set +e
    RUN_OUT="$(cd "$tree/repo" && PATH="$tree/stubs:/usr/bin:/bin" STUB_LOG="$STUB_LOG" \
        ZETTEL_TEST_LOG_ROOT="$tree/test-runs" \
        STUB_RUN_EXIT="${STUB_RUN_EXIT:-0}" STUB_MOVE_HEAD="${STUB_MOVE_HEAD:-0}" \
        bash "$tree/repo/tools/test/test-all.sh" "$@" 2>&1)"
    RUN_RC=$?
    set -e
}

test_integration_clean_record_run_exits_0_with_no_tag() {
    local tree
    tree="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    make_real_net_tree "$tree"
    run_test_all_real_net "$tree" --record
    if [ "$RUN_RC" -eq 0 ] \
        && [ "$(cat "$tree/repo/tools/test/test_time.csv")" = "$(printf '%s\nrun1,t,1111111111111111111111111111111111111111,main,ert,1.000,unit-wall-sum' "$CSVHeader")" ] \
        && [ -z "$(grep '^refs/tags/zettel-test-checkpoint-' "$REFS" 2>/dev/null || true)" ]; then
        pass "a clean --record run exits 0, records the row, and leaves no checkpoint tag"
    else
        fail "a clean --record run exits 0, records the row, and leaves no checkpoint tag" \
            "rc=$RUN_RC refs=$(cat "$REFS" 2>/dev/null) csv=$(cat "$tree/repo/tools/test/test_time.csv") out=$RUN_OUT"
    fi
    rm -rf "$tree"
}

test_integration_real_drift_during_record_run_is_still_caught() {
    local tree
    tree="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    make_real_net_tree "$tree"
    STUB_MOVE_HEAD=1 run_test_all_real_net "$tree" --record
    if [ "$RUN_RC" -eq 2 ] \
        && [[ "$RUN_OUT" == *"DRIFT DETECTED"* ]] \
        && [[ "$RUN_OUT" == *"refs this run's own git moved"* ]] \
        && [ -n "$(grep '^refs/tags/zettel-test-checkpoint-' "$REFS" 2>/dev/null || true)" ] \
        && [ "$(cat "$tree/repo/tools/test/test_time.csv")" = "$CSVHeader" ]; then
        pass "a HEAD moved by something other than the record write is still caught, and nothing is recorded"
    else
        fail "real drift during a --record run is still caught" \
            "rc=$RUN_RC refs=$(cat "$REFS" 2>/dev/null) csv=$(cat "$tree/repo/tools/test/test_time.csv") out=$RUN_OUT"
    fi
    rm -rf "$tree"
}

test_integration_failed_suite_records_nothing() {
    local tree
    tree="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    make_real_net_tree "$tree"
    STUB_RUN_EXIT=1 run_test_all_real_net "$tree" --record
    if [ "$RUN_RC" -eq 1 ] \
        && ! grep -q '^testrun finish-record ' "$STUB_LOG" \
        && [ "$(cat "$tree/repo/tools/test/test_time.csv")" = "$CSVHeader" ] \
        && [ -z "$(grep '^refs/tags/zettel-test-checkpoint-' "$REFS" 2>/dev/null || true)" ]; then
        pass "a failed suite under the real net records nothing and leaves no checkpoint"
    else
        fail "a failed suite under the real net records nothing" \
            "rc=$RUN_RC csv=$(cat "$tree/repo/tools/test/test_time.csv") out=$RUN_OUT"
    fi
    rm -rf "$tree"
}

test_integration_moved_commit_during_record_run_records_nothing() {
    local tree
    tree="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    make_real_net_tree "$tree"
    # The commit moves mid-run (simulated by the stub testrun moving the fake
    # git HEAD): the net's ref journal attributes the move to the run's own
    # git and catches it, and finish-record never runs.
    STUB_MOVE_HEAD=1 run_test_all_real_net "$tree" --record
    if [ "$RUN_RC" -eq 2 ] \
        && ! grep -q '^testrun finish-record ' "$STUB_LOG" \
        && [ "$(cat "$tree/repo/tools/test/test_time.csv")" = "$CSVHeader" ]; then
        pass "a commit that moves during a --record run records nothing"
    else
        fail "a commit that moves during a --record run records nothing" \
            "rc=$RUN_RC csv=$(cat "$tree/repo/tools/test/test_time.csv") out=$RUN_OUT"
    fi
    rm -rf "$tree"
}

test_runs_testrun_inside_the_git_net() {
    local tree
    tree="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    make_tree "$tree"
    run_test_all "$tree" "$(stub_path "$tree")" --suites ert,daemon
    local module want record_out
    module="$(cd "$tree" && pwd)"
    record_out="$(sed -n 's/^testrun run .*--record-out \(.*\)$/\1/p' "$STUB_LOG")"
    want="$(printf 'safe --\ntestrun run --module %s --suites ert,daemon --record-out %s' "$module" "$record_out")"
    if [ "$RUN_RC" -eq 0 ] && [ -n "$record_out" ] && [ "$(grep -v -e '^go ' -e '^godebug=' -e '^marker=' -e '^runlog=' -e '^eventsenv=' "$STUB_LOG")" = "$want" ]; then
        pass "testrun runs under the git net, with every argument"
    else
        fail "wrapper order or arguments (rc=$RUN_RC): $(cat "$STUB_LOG")"
    fi
    rm -rf "$tree"
}

test_record_stages_inside_the_net_then_finishes_outside_it() {
    local tree
    tree="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    make_tree "$tree"
    run_test_all "$tree" "$(stub_path "$tree")" --suites ert,daemon --record
    local module
    module="$(cd "$tree" && pwd)"
    # finish-record is a SEPARATE testrun invocation, outside "safe --": the
    # whole point of the split is that committing this run's own history
    # never happens from inside the git-state net. Both calls share one
    # --record-out path.
    local run_line finish_line record_out
    run_line="$(grep '^testrun run ' "$STUB_LOG")"
    finish_line="$(grep '^testrun finish-record ' "$STUB_LOG")"
    record_out="$(printf '%s' "$run_line" | sed -n 's/.*--record-out \(.*\)$/\1/p')"
    if [ "$RUN_RC" -eq 0 ] \
        && [ "$run_line" = "testrun run --module $module --suites ert,daemon --record --record-out $record_out" ] \
        && [ "$finish_line" = "testrun finish-record --module $module --record-out $record_out" ] \
        && [[ "$(grep -c '^safe --$' "$STUB_LOG")" -eq 1 ]]; then
        pass "a --record run stages inside the net and finishes in a separate call outside it"
    else
        fail "record staging/finishing split (rc=$RUN_RC)" "$(cat "$STUB_LOG")"
    fi
    rm -rf "$tree"
}

test_an_events_file_is_the_runners_events_stream() {
    local tree
    tree="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    make_tree "$tree"
    ZETTEL_TEST_EVENTS_FILE="$tree/events.pb" run_test_all "$tree" "$(stub_path "$tree")" --suites daemon
    local run_line
    run_line="$(grep '^testrun run ' "$STUB_LOG")"
    if [ "$RUN_RC" -eq 0 ] && [[ "$run_line" == *"--suites daemon --events-fd 9 --record-out "* ]] \
        && [ "$(cat "$tree/events.pb")" = "stub events" ] && grep -qx 'eventsenv=' "$STUB_LOG"; then
        pass "ZETTEL_TEST_EVENTS_FILE hands the runner its events stream as --events-fd, written to the file, and the runner does not inherit it"
    else
        fail "an events file (rc=$RUN_RC)" "$run_line / $(cat "$tree/events.pb" 2>&1) / $(cat "$STUB_LOG")"
    fi
    rm -rf "$tree"
}

test_a_run_with_no_events_file_writes_no_events() {
    local tree
    tree="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    make_tree "$tree"
    run_test_all "$tree" "$(stub_path "$tree")" --suites daemon
    if [ "$RUN_RC" -eq 0 ] && ! grep -q -- '--events-fd' "$STUB_LOG"; then
        pass "a run with no events file hands the runner no events stream"
    else
        fail "a run with no events file (rc=$RUN_RC)" "$(cat "$STUB_LOG")"
    fi
    rm -rf "$tree"
}

test_a_run_that_records_nothing_never_finishes() {
    local tree
    tree="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    make_tree "$tree"
    run_test_all "$tree" "$(stub_path "$tree")" --suites ert
    if [ "$RUN_RC" -eq 0 ] && grep -q '^testrun run .*--record-out ' "$STUB_LOG" && ! grep -q '^testrun finish-record ' "$STUB_LOG"; then
        pass "every run is offered the staging path, and one that staged nothing never calls finish-record"
    else
        fail "a run that records nothing (rc=$RUN_RC)" "$(cat "$STUB_LOG")"
    fi
    rm -rf "$tree"
}

test_a_redundancy_request_runs_the_measurement_inside_the_net() {
    local tree module repo
    tree="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    make_tree "$tree"
    run_test_all "$tree" "$(stub_path "$tree")" --redundancy /req.pb
    module="$(cd "$tree" && pwd)"
    repo="$(cd "$tree" && pwd)"
    if [ "$RUN_RC" -eq 0 ] && [ "$(grep -e '^safe ' -e '^testrun ' "$STUB_LOG")" = "$(printf 'safe --\ntestrun redundancy --request /req.pb --repo %s' "$repo")" ] \
        && grep -q "^go build .* (in $module/tools/test/runner)$" "$STUB_LOG"; then
        pass "--redundancy builds the runner and runs the request's measurement inside the net"
    else
        fail "--redundancy (rc=$RUN_RC)" "$(cat "$STUB_LOG")"
    fi
    rm -rf "$tree"
}

test_a_redundancy_request_names_exactly_one_file() {
    local tree
    tree="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    make_tree "$tree"
    run_test_all "$tree" "$(stub_path "$tree")" --redundancy
    if [ "$RUN_RC" -eq 2 ] && grep -q 'ERROR: --redundancy takes exactly one request file' "$tree/stdout" && ! grep -q '^testrun ' "$STUB_LOG"; then
        pass "--redundancy without its request file is refused before anything runs"
    else
        fail "--redundancy without a file (rc=$RUN_RC)" "$(cat "$STUB_LOG")"
    fi
    rm -rf "$tree"
}

test_a_failed_record_run_never_finishes() {
    local tree
    tree="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    make_tree "$tree"
    STUB_TESTRUN_EXIT=1 run_test_all "$tree" "$(stub_path "$tree")" --record
    if [ "$RUN_RC" -eq 1 ] && ! grep -q '^testrun finish-record ' "$STUB_LOG"; then
        pass "a failed --record run never calls finish-record"
    else
        fail "a failed --record run never calls finish-record (rc=$RUN_RC)" "$(cat "$STUB_LOG")"
    fi
    rm -rf "$tree"
}

test_builds_the_runner_from_its_own_tree() {
    local tree
    tree="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    make_tree "$tree"
    run_test_all "$tree" "$(stub_path "$tree")"
    if grep -q "^go build -buildvcs=false -trimpath -gcflags=all=-dwarf=false -ldflags=-w -o .*/testrun \. (in $(cd "$tree/tools/test/runner" && pwd))$" "$STUB_LOG" &&
        grep -q '^godebug=gctrace=1,goindex=0 gowork=off$' "$STUB_LOG"; then
        pass "the runner is built from the checkout test-all.sh lives in, alone, into cache entries every checkout's runner shares, without the module index"
    else
        fail "runner build: $(cat "$STUB_LOG")"
    fi
    rm -rf "$tree"
}

test_the_runners_exit_status_is_the_runs() {
    local tree
    tree="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    make_tree "$tree"
    STUB_TESTRUN_EXIT=3 run_test_all "$tree" "$(stub_path "$tree")"
    if [ "$RUN_RC" -eq 3 ]; then
        pass "a failing runner fails test-all with its own status"
    else
        fail "runner exit 3 became $RUN_RC"
    fi
    rm -rf "$tree"
}

test_a_failed_build_fails_before_anything_runs() {
    local tree
    tree="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    make_tree "$tree"
    STUB_GO_FAIL=1 run_test_all "$tree" "$(stub_path "$tree")"
    if [ "$RUN_RC" -eq 75 ] &&
        grep -q 'ERROR: building the test runner in .*/tools/test/runner failed' "$tree/stdout" &&
        ! grep -qE '^(safe|testrun)' "$STUB_LOG"; then
        pass "a runner that does not build fails the run before any suite, as the runner unavailable (75)"
    else
        fail "build failure (rc=$RUN_RC): $(cat "$tree/stdout") / $(cat "$STUB_LOG")"
    fi
    rm -rf "$tree"
}

# failed_build runs test-all.sh in a fresh tree whose `go build` fails
# printing ERRORS, the tree holding the source file tools/test/runner/internal/reuse/reuse.go,
# and leaves the run's status in RUN_RC and its tree in FAILED_BUILD_TREE.
failed_build() {
    FAILED_BUILD_TREE="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    make_tree "$FAILED_BUILD_TREE"
    mkdir -p "$FAILED_BUILD_TREE/tools/test/runner/internal/reuse"
    : >"$FAILED_BUILD_TREE/tools/test/runner/internal/reuse/reuse.go"
    STUB_GO_FAIL=1 STUB_GO_ERRORS="$1" run_test_all "$FAILED_BUILD_TREE" "$(stub_path "$FAILED_BUILD_TREE")"
}

# A build the compiler rejected at the tree's own source is the tree's
# failure (exit 65, a status no runner exits), never the runner unavailable (75).
test_a_build_the_compiler_rejected_at_the_trees_source_is_the_trees_failure() {
    local name errors
    while IFS='|' read -r name errors; do
        failed_build "$(printf '%b' "$errors")"
        if [ "$RUN_RC" -eq 65 ] &&
            grep -q 'ERROR: the test runner in .*/tools/test/runner does not compile' "$FAILED_BUILD_TREE/stdout" &&
            grep -qF 'internal/reuse/reuse.go:252:37' "$FAILED_BUILD_TREE/stdout" &&
            ! grep -qE '^(safe|testrun)' "$STUB_LOG"; then
            pass "$name is the tree's failure (65), with the compiler's report in the run's output"
        else
            fail "$name (rc=$RUN_RC): $(cat "$FAILED_BUILD_TREE/stdout")"
        fi
        rm -rf "$FAILED_BUILD_TREE"
    done <<'CASES'
a call with too few arguments|# zettel/testrun/internal/reuse\ninternal/reuse/reuse.go:252:37: not enough arguments in call to addProgramGraphs\n\thave (Deps, *InputSet, roster.Suite, []string)\n\twant (Deps, *InputSet, roster.Suite, []string, placeGo)
a report cut at the compiler's cap|# zettel/testrun/internal/reuse\ninternal/reuse/reuse.go:252:37: undefined: placeGo\ninternal/reuse/reuse.go:260:2: undefined: placeGo\ntoo many errors
an import the runner's go.mod does not require|internal/reuse/reuse.go:252:37: no required module provides package example.com/x; to add it:\n\tgo get example.com/x
an import the runner's go.sum does not cover|internal/reuse/reuse.go:252:37: missing go.sum entry for module providing package example.com/x (imported by zettel/testrun/internal/reuse); to add:\n\tgo get zettel/testrun/internal/reuse
CASES
}

# So is a module of the tree that names a newer Go than the host's.
test_a_module_naming_a_newer_go_is_the_trees_failure() {
    failed_build 'go: module ../src/logging/go requires go >= 1.24.9 (running go 1.24.6)'
    if [ "$RUN_RC" -eq 65 ] && grep -q 'ERROR: the test runner in .*/tools/test/runner does not compile' "$FAILED_BUILD_TREE/stdout"; then
        pass "a module of the tree naming a newer Go is the tree's failure (65)"
    else
        fail "a module naming a newer Go (rc=$RUN_RC): $(cat "$FAILED_BUILD_TREE/stdout")"
    fi
    rm -rf "$FAILED_BUILD_TREE"
}

# Any other failed build is the runner unavailable (75): the host's fault.
test_a_build_that_failed_for_anything_else_is_the_runner_unavailable() {
    local name errors
    while IFS='|' read -r name errors; do
        failed_build "$(printf '%b' "$errors")"
        if [ "$RUN_RC" -eq 75 ] &&
            grep -q 'ERROR: building the test runner in .*/tools/test/runner failed' "$FAILED_BUILD_TREE/stdout" &&
            ! grep -q 'does not compile' "$FAILED_BUILD_TREE/stdout" &&
            ! grep -qE '^(safe|testrun)' "$STUB_LOG"; then
            pass "$name is the runner unavailable (75)"
        else
            fail "$name (rc=$RUN_RC): $(cat "$FAILED_BUILD_TREE/stdout")"
        fi
        rm -rf "$FAILED_BUILD_TREE"
    done <<'CASES'
a package that could not be loaded for a full descriptor table|go/src/crypto/tls/handshake_client.go:14:2: open go/src/crypto/internal/fips140/tls13/cast.go: too many open files in system
a positioned line under no package header|internal/reuse/reuse.go:252:37: open internal/reuse/reuse.go: too many open files in system
a diagnostic in a file the tree does not hold|# zettel/testrun/internal/reuse\ninternal/elsewhere/gone.go:3:1: undefined: x
a diagnostic at an absolute path|# crypto/tls\n/usr/local/go/src/crypto/tls/conn.go:3:1: undefined: x
an import the compiler could not read|# zettel/testrun/internal/reuse\ninternal/reuse/reuse.go:5:2: could not import os (open /cache/os.a: too many open files in system)
a compiler that could not write its output|# zettel/testrun/internal/reuse\ncompile: writing output: no space left on device
an unstated import in a file the tree does not hold|internal/elsewhere/gone.go:3:1: no required module provides package example.com/x; to add it:\n\tgo get example.com/x
a downloaded module naming a newer Go|go: example.com/x@v1.0.0 requires go >= 1.25.0 (running go 1.24.6)
a header with no diagnostic|# zettel/testrun/internal/reuse
a continuation line before any diagnostic|# zettel/testrun/internal/reuse\n\thave (Deps)
CASES
}

test_no_go_toolchain_fails_loudly() {
    local tree
    tree="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    make_tree "$tree"
    run_test_all "$tree" "/usr/bin:/bin"
    if [ "$RUN_RC" -eq 75 ] && grep -q 'ERROR: go is not on PATH' "$tree/stdout" && [ ! -s "$STUB_LOG" ]; then
        pass "a host without go fails loudly before anything runs, as the runner unavailable (75)"
    else
        fail "missing go (rc=$RUN_RC): $(cat "$tree/stdout")"
    fi
    rm -rf "$tree"
}

# ---- --select: the tree answers which suites its own gate runs ------------

test_a_select_request_asks_the_trees_runner_outside_the_test_net() {
    local tree
    tree="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    make_tree "$tree"
    run_test_all "$tree" "$(stub_path "$tree")" --select /in/request.pb /out/answer.pb
    if [ "$RUN_RC" -eq 0 ] &&
        grep -qx 'testrun select --request /in/request.pb --answer /out/answer.pb' "$STUB_LOG" &&
        grep -q "^go build -buildvcs=false -trimpath -gcflags=all=-dwarf=false -ldflags=-w -o .*/testrun \. (in $(cd "$tree/tools/test/runner" && pwd))$" "$STUB_LOG" &&
        ! grep -q '^safe' "$STUB_LOG" && [ ! -e "$tree/test-runs" ]; then
        pass "--select builds the tree's runner and asks it, with no test net and no run log"
    else
        fail "--select (rc=$RUN_RC): $(cat "$tree/stdout") $(cat "$tree/stderr") / $(cat "$STUB_LOG")"
    fi
    rm -rf "$tree"
}

test_a_select_request_names_exactly_a_request_and_an_answer() {
    local tree args
    tree="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    make_tree "$tree"
    for args in "/in/request.pb" "/in/request.pb /out/answer.pb extra"; do
        # shellcheck disable=SC2086
        run_test_all "$tree" "$(stub_path "$tree")" --select $args
        if [ "$RUN_RC" -eq 2 ] && [ ! -s "$STUB_LOG" ] &&
            grep -q 'ERROR: --select takes a request file and an answer file' "$tree/stderr"; then
            pass "--select $args is refused before anything is built"
        else
            fail "--select $args (rc=$RUN_RC): $(cat "$tree/stderr") / $(cat "$STUB_LOG")"
        fi
    done
    rm -rf "$tree"
}

test_a_refused_selection_fails_with_the_runners_status() {
    local tree
    tree="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    make_tree "$tree"
    STUB_TESTRUN_EXIT=2 run_test_all "$tree" "$(stub_path "$tree")" --select /in/request.pb /out/answer.pb
    if [ "$RUN_RC" -eq 2 ]; then
        pass "a selection the runner refuses fails with the runner's status"
    else
        fail "runner exit 2 became $RUN_RC"
    fi
    rm -rf "$tree"
}

test_a_select_whose_runner_does_not_build_says_whose_fault_it_is() {
    local name errors want tree
    while IFS='|' read -r name want errors; do
        tree="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
        make_tree "$tree"
        mkdir -p "$tree/tools/test/runner/internal/reuse"
        : >"$tree/tools/test/runner/internal/reuse/reuse.go"
        STUB_GO_FAIL=1 STUB_GO_ERRORS="$(printf '%b' "$errors")" \
            run_test_all "$tree" "$(stub_path "$tree")" --select /in/request.pb /out/answer.pb
        if [ "$RUN_RC" -eq "$want" ] && ! grep -q '^testrun' "$STUB_LOG"; then
            pass "--select with $name exits $want and asks nothing"
        else
            fail "--select with $name (rc=$RUN_RC): $(cat "$tree/stderr") / $(cat "$STUB_LOG")"
        fi
        rm -rf "$tree"
    done <<'CASES'
a runner the compiler rejected|65|# zettel/testrun/internal/reuse\ninternal/reuse/reuse.go:252:37: undefined: placeGo
a build the host failed|75|compile: writing output: no space left on device
CASES
}

# ---- Every run writes its own full log and names it ----------------------

# run_log_of answers the log path the run printed on its first stdout line.
run_log_of() {
    sed -n "1s/^\[zettel-tests\] this run's full log: //p" "$1/stdout"
}

test_the_run_names_its_own_log_first() {
    local tree log
    tree="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    make_tree "$tree"
    run_test_all "$tree" "$(stub_path "$tree")"
    log="$(run_log_of "$tree")"
    if [ -n "$log" ] && [[ "$log" == "$tree/test-runs/"*"/test-all.log" ]] && [ -f "$log" ]; then
        pass "the run's first line names its own log, under the log root"
    else
        fail "first line names the run's log" "$(cat "$tree/stdout")"
    fi
    rm -rf "$tree"
}

test_the_run_names_its_log_and_exit_last() {
    local tree log last
    tree="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    make_tree "$tree"
    STUB_TESTRUN_EXIT=3 run_test_all "$tree" "$(stub_path "$tree")"
    log="$(run_log_of "$tree")"
    last="$(sed -n '$p' "$tree/stdout")"
    if [ "$last" = "[zettel-tests] exit 3; this run's full log: $log" ]; then
        pass "the run's last line names its exit status and its log"
    else
        fail "last line names exit and log" "last=$last"
    fi
    rm -rf "$tree"
}

test_the_log_holds_the_runners_output() {
    local tree log
    tree="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    make_tree "$tree"
    run_test_all "$tree" "$(stub_path "$tree")"
    log="$(run_log_of "$tree")"
    if grep -qx 'stub testrun output' "$log"; then
        pass "the run's log holds what the runner printed"
    else
        fail "the log holds the runner's output" "$(cat "$log")"
    fi
    rm -rf "$tree"
}

test_the_log_holds_the_scripts_own_errors() {
    local tree log
    tree="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    make_tree "$tree"
    STUB_GO_FAIL=1 run_test_all "$tree" "$(stub_path "$tree")"
    log="$(run_log_of "$tree")"
    if grep -q 'ERROR: building the test runner' "$log"; then
        pass "the run's log holds the script's own error lines"
    else
        fail "the log holds the script's errors" "$(cat "$log")"
    fi
    rm -rf "$tree"
}

test_two_runs_write_two_logs() {
    local tree first second
    tree="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    make_tree "$tree"
    run_test_all "$tree" "$(stub_path "$tree")"
    first="$(run_log_of "$tree")"
    run_test_all "$tree" "$(stub_path "$tree")"
    second="$(run_log_of "$tree")"
    if [ -n "$first" ] && [ -n "$second" ] && [ "$first" != "$second" ] && [ -f "$first" ] && [ -f "$second" ]; then
        pass "two runs write two logs, neither overwriting the other"
    else
        fail "two runs, two logs" "first=$first second=$second"
    fi
    rm -rf "$tree"
}

# old_run_logs TREE YEAR COUNT makes COUNT finished runs' directories dated in
# YEAR, so 1970 sorts before every real run and 2999 after it, all named by
# ENDED_PID, the pid of a process that has exited.
old_run_logs() {
    local tree="$1" year="$2" count="$3" i
    sh -c ':' &
    ENDED_PID=$!
    wait "$ENDED_PID"
    for ((i = 0; i < count; i++)); do
        mkdir -p "$tree/test-runs/${year}0101T00$(printf '%02d' $((i / 60)))$(printf '%02d' $((i % 60)))Z-$ENDED_PID"
    done
}

test_finished_run_logs_past_the_keep_are_removed() {
    local tree kept
    tree="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    make_tree "$tree"
    old_run_logs "$tree" 1970 101
    run_test_all "$tree" "$(stub_path "$tree")"
    kept=("$tree/test-runs"/*/)
    # The 100 newest finished runs, and the run itself, which is live.
    if [ "$RUN_RC" -eq 0 ] && [ "${#kept[@]}" -eq 101 ] \
        && [ ! -d "$tree/test-runs/19700101T000000Z-$ENDED_PID" ] \
        && [ ! -e "$tree/test-runs/.19700101T000000Z-$ENDED_PID.lock" ] \
        && [ -d "$tree/test-runs/19700101T000001Z-$ENDED_PID" ] && [ -f "$(run_log_of "$tree")" ]; then
        pass "the newest 100 finished run logs are kept and the oldest past them removed, with its lock file"
    else
        fail "run-log retention" "rc=$RUN_RC kept=${#kept[@]}"
    fi
    rm -rf "$tree"
}

# start_blocked_run starts a run of TREE that stays running, in its own process
# group, and leaves the group's leader in BLOCKED_PID and its log directory in
# BLOCKED_DIR. Descriptor 5 is the run's "ready" fifo and 4 its "release" one.
start_blocked_run() {
    local tree="$1"
    mkdir "$tree/block"
    mkfifo "$tree/block/ready" "$tree/block/release"
    exec 5<>"$tree/block/ready" 4<>"$tree/block/release"
    set -m
    PATH="$(stub_path "$tree")" STUB_LOG="$tree/blocked-stub.log" STUB_BLOCK="$tree/block" \
        ZETTEL_TEST_LOG_ROOT="$tree/test-runs" \
        "$tree/tools/test/test-all.sh" >"$tree/blocked-stdout" 2>&1 &
    BLOCKED_PID=$!
    set +m
    # The run reached its runner in at most 0.11 s (2026-12-23); 1 s is the
    # smallest bound read takes in every bash.
    if ! read -r -t 1 -u 5 _; then
        fail "the blocked run never reached its runner" "$(cat "$tree/blocked-stdout")"
    fi
    BLOCKED_DIR="$(dirname "$(sed -n "1s/^\[zettel-tests\] this run's full log: //p" "$tree/blocked-stdout")")"
}

test_a_live_runs_log_survives_past_the_keep() {
    local tree rc=0
    tree="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    make_tree "$tree"
    start_blocked_run "$tree"
    old_run_logs "$tree" 2999 101
    run_test_all "$tree" "$(stub_path "$tree")"
    if [ "$RUN_RC" -eq 0 ] && [ -f "$BLOCKED_DIR/test-all.log" ] && [ ! -d "$tree/test-runs/29990101T000000Z-$ENDED_PID" ]; then
        pass "a live run's log survives past the keep, while a finished one past it is removed"
    else
        fail "a live run past the keep" "rc=$RUN_RC dir=$BLOCKED_DIR"
    fi
    echo go >&4
    wait "$BLOCKED_PID" || rc=$?
    if [ "$rc" -eq 0 ]; then
        pass "the run that waited through newer runs ends passed"
    else
        fail "the waiting run ends passed (rc=$rc)" "$(cat "$tree/blocked-stdout")"
    fi
    exec 4>&- 5>&-
    rm -rf "$tree"
}

test_a_killed_runs_log_is_removed_past_the_keep() {
    local tree
    tree="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    make_tree "$tree"
    start_blocked_run "$tree"
    kill -9 -- "-$BLOCKED_PID"
    wait "$BLOCKED_PID" 2>/dev/null || true
    # The leader is reaped, but the rest of its group may still be exiting:
    # block on the run's own lock until the last of them has let it go. The
    # bound is lockf's smallest whole second: the release after a SIGKILL of
    # a group took 0.01 s at a load average of 34 (2026-12-23).
    exec 6>>"$tree/test-runs/.${BLOCKED_DIR##*/}.lock"
    case "$(uname -s)" in
        Darwin) lockf -s -t 1 6 ;;
        *) flock -w 1 6 ;;
    esac
    exec 6>&-
    old_run_logs "$tree" 2999 100
    run_test_all "$tree" "$(stub_path "$tree")"
    if [ "$RUN_RC" -eq 0 ] && [ ! -d "$BLOCKED_DIR" ]; then
        pass "a run killed outright leaves a log directory that is removed past the keep"
    else
        fail "a killed run past the keep" "rc=$RUN_RC dir=$BLOCKED_DIR"
    fi
    exec 4>&- 5>&-
    rm -rf "$tree"
}

# stub_lock_failure makes the lock tool fail on the descriptor named by
# STUB_LOCK_FAIL_FD (8 the run's own lock, 7 the prune's probe).
stub_lock_failure() {
    local tool
    for tool in lockf flock; do
        cat >"$1/stubs/$tool" <<EOF
#!/usr/bin/env bash
[ "\${!#}" = "\$STUB_LOCK_FAIL_FD" ] && exit 71
exec /usr/bin/$tool "\$@"
EOF
        chmod +x "$1/stubs/$tool"
    done
}

test_a_failed_lock_of_its_own_fails_the_run() {
    local tree made
    tree="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    make_tree "$tree"
    stub_lock_failure "$tree"
    STUB_LOCK_FAIL_FD=8 run_test_all "$tree" "$(stub_path "$tree")"
    made="$(find "$tree/test-runs" -mindepth 1 -type d)"
    if [ "$RUN_RC" -eq 71 ] && [ -z "$made" ] && [ ! -s "$STUB_LOG" ] \
        && grep -q "ERROR: locking this run's log directory .* failed with status 71" "$tree/stderr"; then
        pass "a run that cannot lock its log directory fails loudly and makes none"
    else
        fail "a failed own lock" "rc=$RUN_RC made=$made err=$(cat "$tree/stderr")"
    fi
    rm -rf "$tree"
}

test_a_failed_lock_probe_fails_the_run_and_removes_nothing() {
    local tree kept
    tree="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    make_tree "$tree"
    stub_lock_failure "$tree"
    old_run_logs "$tree" 1970 101
    STUB_LOCK_FAIL_FD=7 run_test_all "$tree" "$(stub_path "$tree")"
    kept=("$tree/test-runs"/*/)
    if [ "$RUN_RC" -eq 71 ] && [ "${#kept[@]}" -eq 102 ] && [ ! -s "$STUB_LOG" ] \
        && grep -q 'ERROR: probing the lock of the log directory .* failed with status 71' "$tree/stderr"; then
        pass "a lock probe that fails fails the run loudly and removes nothing"
    else
        fail "a failed lock probe" "rc=$RUN_RC kept=${#kept[@]} err=$(cat "$tree/stderr")"
    fi
    rm -rf "$tree"
}

test_a_run_still_going_keeps_its_log_past_the_keep() {
    local tree going
    tree="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    make_tree "$tree"
    old_run_logs "$tree" 1970 101
    # This harness's own shell stands for the run still going.
    going="$tree/test-runs/19700101T000000Z-$$"
    mkdir -p "$going"
    run_test_all "$tree" "$(stub_path "$tree")"
    if [ -d "$going" ]; then
        pass "a run still going keeps its log directory however many runs are newer"
    else
        fail "a run still going lost its log directory" "$(cat "$tree/stdout")"
    fi
    rm -rf "$tree"
}

test_a_removed_run_log_is_named_in_the_removing_runs_log() {
    local tree run_dirs oldest log
    tree="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    make_tree "$tree"
    old_run_logs "$tree" 1970 101
    run_dirs=("$tree/test-runs"/*/)
    oldest="${run_dirs[0]%/}"
    run_test_all "$tree" "$(stub_path "$tree")"
    log="$(run_log_of "$tree")"
    if [ ! -d "$oldest" ] && grep -qxF "[zettel-tests] removed the log directory of an ended run past the newest 100: $oldest" "$log"; then
        pass "a run names in its own log each older run's directory it removed"
    else
        fail "the removal is named in the log" "oldest=$oldest log=$(cat "$log")"
    fi
    rm -rf "$tree"
}

test_the_runner_does_not_inherit_the_logging_marker() {
    local tree
    tree="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    make_tree "$tree"
    run_test_all "$tree" "$(stub_path "$tree")"
    if grep -qx 'marker=' "$STUB_LOG"; then
        pass "nothing the run starts inherits the logged-run marker"
    else
        fail "the marker leaked into the runner" "$(cat "$STUB_LOG")"
    fi
    rm -rf "$tree"
}

test_the_runner_is_told_its_log() {
    local tree log
    tree="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    make_tree "$tree"
    run_test_all "$tree" "$(stub_path "$tree")"
    log="$(run_log_of "$tree")"
    if [ -n "$log" ] && grep -qxF "runlog=$log" "$STUB_LOG"; then
        pass "the runner is told the run's log in ZETTEL_TEST_RUN_LOG"
    else
        fail "the runner is told its log" "log=$log stub=$(cat "$STUB_LOG")"
    fi
    rm -rf "$tree"
}

test_runs_testrun_inside_the_git_net
test_record_stages_inside_the_net_then_finishes_outside_it
test_an_events_file_is_the_runners_events_stream
test_a_run_with_no_events_file_writes_no_events
test_a_run_that_records_nothing_never_finishes
test_a_redundancy_request_runs_the_measurement_inside_the_net
test_a_redundancy_request_names_exactly_one_file
test_a_failed_record_run_never_finishes
test_builds_the_runner_from_its_own_tree
test_the_runners_exit_status_is_the_runs
test_a_failed_build_fails_before_anything_runs
test_a_build_the_compiler_rejected_at_the_trees_source_is_the_trees_failure
test_a_module_naming_a_newer_go_is_the_trees_failure
test_a_build_that_failed_for_anything_else_is_the_runner_unavailable
test_no_go_toolchain_fails_loudly
test_a_select_request_asks_the_trees_runner_outside_the_test_net
test_a_select_request_names_exactly_a_request_and_an_answer
test_a_refused_selection_fails_with_the_runners_status
test_a_select_whose_runner_does_not_build_says_whose_fault_it_is
test_integration_clean_record_run_exits_0_with_no_tag
test_integration_real_drift_during_record_run_is_still_caught
test_integration_failed_suite_records_nothing
test_integration_moved_commit_during_record_run_records_nothing
test_the_run_names_its_own_log_first
test_the_run_names_its_log_and_exit_last
test_the_log_holds_the_runners_output
test_the_log_holds_the_scripts_own_errors
test_two_runs_write_two_logs
test_finished_run_logs_past_the_keep_are_removed
test_a_live_runs_log_survives_past_the_keep
test_a_killed_runs_log_is_removed_past_the_keep
test_a_failed_lock_of_its_own_fails_the_run
test_a_failed_lock_probe_fails_the_run_and_removes_nothing
test_the_runner_does_not_inherit_the_logging_marker
test_the_runner_is_told_its_log

harness_finish
