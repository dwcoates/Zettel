#!/usr/bin/env bash
#
# test-all.sh — run every Zettel test suite from one command,
# spread across this host's cores.
#
# Usage:
#   tools/test/test-all.sh
#   tools/test/test-all.sh --record
#   tools/test/test-all.sh --coverage
#   tools/test/test-all.sh --suites webapp,build-frontend-harness
#   tools/test/test-all.sh --suites repo-scans,webapp --first repo-scans
#   tools/test/test-all.sh --selection REQUEST.pb [--events-fd N]
#   ZETTEL_TEST_EVENTS_FILE=PATH tools/test/test-all.sh [--suites a,b]
#   tools/test/test-all.sh --redundancy REQUEST.pb
#   tools/test/test-all.sh --select REQUEST.pb ANSWER.pb
#
# The daemon is the one caller (zettel.v1.RunTests, RunRedundancy, and the
# merge queue's gate): tools/test/background.sh refuses a test run it did not start.
# --redundancy runs `testrun redundancy` on a testrun.v1.RedundancyRequest
# from the module root, inside the same git-state net.
#
# THE WORK IS SCHEDULED, NOT RUN SUITE BY SUITE. testrun (runner/, a Go
# program this script builds and runs) turns every selected suite into units —
# one Go package, one chunk of ERT files, one chunk of vitest files, one chunk
# of e2e tests, one harness script — each pinned to ONE core, and runs them on
# the host's core budget (at most 35% of its cores, 50% on AC power in High
# Power Mode, less while the rest of the host is busy, shared by every run on
# the host),
# the unit the most of the run waits on first (tools/test/runner/internal/sched). How
# many chunks a suite is cut into is chosen per run by simulating the schedule
# against this host's measured timings
# ($ZETTEL_HOME/test-history.<conditions>.json). The root AGENTS.md has the whole
# model.
#
# The output contract: one "<suite>: starting" line followed by its
# "<suite>: N units planned" line, one "unit <id> [<suite>] ok|FAILED|..." line
# per unit, one "<suite>: passed in Ns" / "<suite> failed after Ns with exit
# code N" line per suite, then the summaries.
# The merge gate (src/daemon/internal/merge/testgate.go) parses those lines, and
# counts each suite's unit verdicts against its planned total.
#
# The roster is tools/test/runner/roster/roster.go — the one list --suites is validated
# against and the merge gate selects from. --suites narrows the run; WITHOUT IT
# EVERY SUITE RUNS. An unknown suite name is a hard error, never a silently
# empty run.
#
# A failing suite is reported loudly the moment it fails, the run continues
# through everything else, and it ends with a summary of every failure plus a
# non-zero exit status. No suite may skip: one whose precondition is unmet
# (the e2e sandbox, say) fails like any other.
#
# --record appends one row per passing suite to test_time.csv (its own
# units' summed wall time, measure unit-wall-sum) and compares the run with
# recent rows of the same branch and measure. Failed runs never record, and
# --record refuses --coverage.
# --coverage adds Go and vitest instrumentation and reports. Ordinary runs do
# not pay that cost.
#
# The whole suite run runs at background priority (tools/test/background.sh), which
# keeps the owner's live runtime ahead of it, and inside
# .claude/safe-test-run.sh's git-state net, so a ref a unit's own git moved
# is caught. Every run on the host shares one core
# budget, held unit by unit in priority order, that keeps the host's total
# CPU use under its limits (tools/test/runner/internal/cores; owner rulings 2026-10-20,
# 2026-10-26, 2026-10-30, 2026-11-13 and 2026-11-17).
#
# --record ITSELF NEVER RUNS INSIDE THAT NET. `testrun run --record` only
# STAGES this run's timing rows (to $RUN_TMP, outside the checkout); this
# script commits them to test_time.csv via `testrun finish-record` only
# after the net has returned clean, so a run that failed or moved a ref
# records nothing.
# See tools/test/runner/internal/cli/run.go's "testrun run only STAGES --record".

# Tests run only at background priority: re-exec once through tools/test/background.sh.
[[ -n ${ZETTEL_BACKGROUND_PRIORITY:-} ]] || exec "$(dirname "${BASH_SOURCE[0]}")/background.sh" bash "${BASH_SOURCE[0]}" "$@"

err() {
    printf '[zettel-tests] ERROR: %s\n' "$*" >&2
}

# RUNNER_UNAVAILABLE is the exit status of a run whose runner could not be
# built or started for a reason that is not the tree's own: no suite ran, so
# nothing of the tree was judged. The merge gate reads it as a fault of the
# HOST, never as a test failure. The runner itself exits it for a failed run
# during which the host's file table was full (tools/test/runner/internal/hostfiles).
# The gate (src/daemon/internal/merge/gate.go
# gateRunnerUnavailable): it holds the queue naming the cause, and spends no
# fixing attempt (2026-11-14 20:47:31: the build hit "too many open files in
# system", and the queue sent the merge to fix tests that never ran). 75 is
# sysexits' EX_TEMPFAIL.
RUNNER_UNAVAILABLE=75

# RUNNER_DOES_NOT_COMPILE is the exit status of a run whose runner the
# compiler rejected at the tree's own source: the tree's failure, which the
# merge gate reads as any failed run and sends to a fixing attempt
# (2026-12-22 22:09:11: reusable-e2e-and-scans, rebased onto a master whose
# addProgramGraphs had gained an argument, no longer compiled; the run exited
# RUNNER_UNAVAILABLE and the whole queue was held for a branch's own error).
# It is a status of its own, which no runner exits, so the daemon tells it
# from a runner that compiled and died before reporting its end
# (src/daemon/internal/mergeapi/gate.go TestRunnerDoesNotCompile). 65 is sysexits'
# EX_DATAERR.
RUNNER_DOES_NOT_COMPILE=65

# build_rejected_the_source answers whether the failed build whose standard
# error is the file $1 failed ONLY because of the tree's own source or go.mod
# files. That is so when the output is nothing but:
#   - the compiler's own report: package headers ("# <package>"), diagnostics
#     positioned in a file that exists in this tree, read relative to the
#     runner's directory $2, their indented continuation lines, and the "too
#     many errors" cap;
#   - the go command's report of an import, in such a file, that the module's
#     go.mod does not require or its go.sum does not cover;
#   - its report of a module of the tree naming a newer Go than the host's.
# Any other line (a package that could not be loaded, a tool that could not
# start), a position outside the tree, or an import the compiler could not
# read is not the source's doing, and neither is a report with no diagnostic
# at all.
build_rejected_the_source() {
    local log=$1 dir=$2 line path diagnostics=0 headed=0
    while IFS= read -r line || [ -n "$line" ]; do
        case "$line" in
            '') continue ;;
            '# '*) headed=1; continue ;;
            'too many errors') continue ;;
            [[:space:]]*) [ "$diagnostics" -gt 0 ] || return 1; continue ;;
            'go: module ../'*' requires go >= '*) diagnostics=$((diagnostics + 1)); continue ;;
        esac
        [[ "$line" =~ ^([^[:space:]:]+\.go):[0-9]+(:[0-9]+)?:\ (.*)$ ]] || return 1
        case "${BASH_REMATCH[3]}" in
            'no required module provides package '* | 'missing go.sum entry for module providing package '*) ;;
            *) [ "$headed" -eq 1 ] || return 1 ;;
        esac
        path=${BASH_REMATCH[1]}
        case "$path" in /*) return 1 ;; esac
        [ -f "$dir/$path" ] || return 1
        case "${BASH_REMATCH[3]}" in 'could not import '*) return 1 ;; esac
        diagnostics=$((diagnostics + 1))
    done <"$log"
    [ "$diagnostics" -gt 0 ]
}

# build_runner DIR builds the tree's test runner into DIR, naming it in
# TESTRUN, or exits with the status that says why it could not.
build_runner() {
    TESTRUN="$1/testrun"
    BUILD_ERRORS="$1/testrun-build.stderr"
    command -v go >/dev/null 2>&1 || {
        err "go is not on PATH; the test runner (testrun) is a Go program"
        exit "$RUNNER_UNAVAILABLE"
    }
    # -trimpath shares one cached copy of every package with every other
    # worktree's runner, compiled without DWARF as the units' own builds are
    # (testrun's gobuild.NoDWARF); the module index is off as in the units' own
    # builds (testrun's suites.GoDebugEnv).
    # THE RUNNER BUILDS OUTSIDE THE WORKSPACE (GOWORK=off): a go.work, or a
    # go.mod of a module the runner does not import, that the go command cannot
    # read would otherwise stop the runner itself, which reads as the host's
    # fault and holds the merge queue. Built alone, the runner refuses such a
    # workspace as the tree's own failure (tools/test/runner/internal/gowork). The price
    # is a second compile of the few modules it imports, which the units
    # compile in the workspace.
    if ! (cd "$MODULE_ROOT/tools/test/runner" && GOWORK=off GODEBUG="${GODEBUG:+$GODEBUG,}goindex=0" go build -buildvcs=false -trimpath -gcflags=all=-dwarf=false -ldflags=-w -o "$TESTRUN" .) 2>"$BUILD_ERRORS"; then
        cat "$BUILD_ERRORS" >&2
        if build_rejected_the_source "$BUILD_ERRORS" "$MODULE_ROOT/tools/test/runner"; then
            err "the test runner in $MODULE_ROOT/tools/test/runner does not compile: the tree's own failure, to fix in its source"
            exit "$RUNNER_DOES_NOT_COMPILE"
        fi
        err "building the test runner in $MODULE_ROOT/tools/test/runner failed"
        exit "$RUNNER_UNAVAILABLE"
    fi
    cat "$BUILD_ERRORS" >&2
}

# --select REQUEST ANSWER answers which suites this tree's merge gate runs
# (tools/test/runner/gatesuites; testrun.v1.SuiteSelectionRequest in, SuiteSelection
# out). The merge gate asks the tree it is about to test, so every suite name
# it hands back to --suites is one this tree's roster holds. It is no test run:
# it runs no suite and takes no log directory.
if [ "${1:-}" = "--select" ]; then
    set -euo pipefail
    if [ "$#" -ne 3 ]; then
        err "--select takes a request file and an answer file"
        exit 2
    fi
    MODULE_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
    SELECT_TMP="$(mktemp -d "${TMPDIR:-/tmp}/zettel-test-select.XXXXXX")"
    trap 'rm -rf "$SELECT_TMP"' EXIT
    build_runner "$SELECT_TMP"
    "$TESTRUN" select --request "$2" --answer "$3"
    exit 0
fi

set -euo pipefail

# EVERY RUN WRITES ITS OWN FULL LOG, named by this run alone, and says where at
# its start and at its end. A caller reads that file and never redirects the run
# into a path of its own choosing: two agents that both chose
# `<shared scratchpad>/testall.log` read each other's runs (2026-10-06, a
# report that named suites the caller never selected). The directory is
# <ZETTEL_TEST_LOG_ROOT>/<UTC timestamp>-<pid>.
#
# AS EACH RUN STARTS, finished runs past the newest TEST_LOG_KEEP are removed.
# A live run is neither counted nor removed, however old: it can wait for its
# turn while a hundred newer runs start (2026-12-23: one lost its directory
# that way and failed with every unit passed). A run is live while the kernel
# holds its lock, <root>/.<run>.lock, taken on fd 8 BEFORE the directory is
# made, so no directory is ever seen unlocked. Every process the run starts
# inherits the descriptor, so the lock lasts while any of them lives and dies
# with the last, however it dies. The prune removes a directory only while
# holding that directory's lock itself (fd 7), and names it in its own log.
#
# A directory with NO lock file was made by a copy of this script that takes
# none (a worktree behind master). The pid in its name is the shell that made
# it, so it is live while that pid is.
#
# The script runs itself once more as the logged run; the marker says which of
# the two this is, and the logged run drops it at once so nothing it starts (a
# harness running a copy of this script) inherits it.
# try_lock FD takes an exclusive kernel lock (flock(2)) on the open descriptor
# FD without waiting: 0 taken, 75 held by another, anything else a failure.
try_lock() {
    case "$(uname -s)" in
        Darwin) lockf -s -t 0 "$1" ;;
        *) flock -n -E 75 "$1" ;;
    esac
}

if [ -z "${ZETTEL_TEST_ALL_LOGGED:-}" ]; then
    TEST_LOG_ROOT="${ZETTEL_TEST_LOG_ROOT:-/tmp/zettel-test-runs}"
    TEST_LOG_KEEP=100
    RUN_NAME="$(date -u +%Y%m%dT%H%M%SZ)-$$"
    RUN_LOG_DIR="$TEST_LOG_ROOT/$RUN_NAME"
    mkdir -p "$TEST_LOG_ROOT"
    exec 8>>"$TEST_LOG_ROOT/.$RUN_NAME.lock"
    LOCK_RC=0
    try_lock 8 || LOCK_RC=$?
    if [ "$LOCK_RC" -ne 0 ]; then
        err "locking this run's log directory $RUN_LOG_DIR failed with status $LOCK_RC"
        exit "$LOCK_RC"
    fi
    mkdir -p "$RUN_LOG_DIR"
    RUN_LOG="$RUN_LOG_DIR/test-all.log"
    : >"$RUN_LOG"

    printf "[zettel-tests] this run's full log: %s\n" "$RUN_LOG" | tee -a "$RUN_LOG"

    # Newest first: the glob sorts by the timestamp each directory is named by.
    LOG_DIRS=("$TEST_LOG_ROOT"/*/)
    FINISHED=0
    for ((i = ${#LOG_DIRS[@]} - 1; i >= 0; i--)); do
        dir="${LOG_DIRS[$i]%/}"
        lock="$TEST_LOG_ROOT/.${dir##*/}.lock"
        if [ ! -e "$lock" ] && kill -0 "${dir##*-}" 2>/dev/null; then
            continue
        fi
        exec 7>>"$lock"
        LOCK_RC=0
        try_lock 7 || LOCK_RC=$?
        case "$LOCK_RC" in
            0)
                if [ ! -d "$dir" ]; then
                    # Another run's prune removed it since the listing.
                    rm -f "$lock"
                else
                    FINISHED=$((FINISHED + 1))
                    if [ "$FINISHED" -gt "$TEST_LOG_KEEP" ]; then
                        rm -rf "$dir" "$lock"
                        printf '[zettel-tests] removed the log directory of an ended run past the newest %d: %s\n' "$TEST_LOG_KEEP" "$dir" | tee -a "$RUN_LOG"
                    fi
                fi
                ;;
            75) ;; # live, or another run's prune holds it
            *)
                err "probing the lock of the log directory $dir failed with status $LOCK_RC" 2>&1 | tee -a "$RUN_LOG" >&2
                exit "$LOCK_RC"
                ;;
        esac
        exec 7>&-
    done

    set +e
    # The runner is told its log (ZETTEL_TEST_RUN_LOG), so a run that falls
    # back from its RAM disk names this file to the workspace that investigates.
    ZETTEL_TEST_ALL_LOGGED=1 ZETTEL_TEST_RUN_LOG="$RUN_LOG" bash "${BASH_SOURCE[0]}" "$@" 2>&1 | tee -a "$RUN_LOG"
    RUN_RC=${PIPESTATUS[0]}
    set -e
    printf "[zettel-tests] exit %d; this run's full log: %s\n" "$RUN_RC" "$RUN_LOG" | tee -a "$RUN_LOG"
    exit "$RUN_RC"
fi
unset ZETTEL_TEST_ALL_LOGGED

THIS_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
MODULE_ROOT="$(cd "$THIS_DIR/../.." && pwd)"
REPO_ROOT="$MODULE_ROOT"
RUN_TMP="$(mktemp -d "${TMPDIR:-/tmp}/zettel-test-all.XXXXXX")"
trap 'rm -rf "$RUN_TMP"' EXIT

build_runner "$RUN_TMP"

if [ "${1:-}" = "--redundancy" ]; then
    if [ "$#" -ne 2 ]; then
        err "--redundancy takes exactly one request file"
        exit 2
    fi
    set +e
    (cd "$MODULE_ROOT" && "$REPO_ROOT/.claude/safe-test-run.sh" -- \
        "$TESTRUN" redundancy --request "$2" --repo "$REPO_ROOT")
    RUN_RC=$?
    set -e
    exit "$RUN_RC"
fi

# A record is staged, not committed, inside the net: see the header comment.
# Every run is offered the staging path, because the daemon's selection file
# (--selection) can ask for a record as well as --record can; a run that does
# not record never writes it.
RECORD_OUT="$RUN_TMP/pending-record.json"

# ZETTEL_TEST_EVENTS_FILE WRITES THE RUN'S EVENTS TO A FILE (the merge
# gate): the gate's run is relayed by the test service as lines alone, so the
# typed testrun.v1.TestRunEvent stream, with every unit's per-test results and
# inputs digest, is read from this file once the run ends. It is the runner's
# --events-fd, opened on a descriptor here. It rides the environment, never
# the argument list, so a gate running a script from before it runs as it
# always did; and it is unset before the runner starts, so a test that runs
# this script itself never writes the gate's file.
RUN_ARGS=("$@")
if [ -n "${ZETTEL_TEST_EVENTS_FILE:-}" ]; then
    exec 9>"$ZETTEL_TEST_EVENTS_FILE"
    RUN_ARGS+=(--events-fd 9)
fi
unset ZETTEL_TEST_EVENTS_FILE

set +e
"$REPO_ROOT/.claude/safe-test-run.sh" -- \
    "$TESTRUN" run --module "$MODULE_ROOT" ${RUN_ARGS[@]+"${RUN_ARGS[@]}"} --record-out "$RECORD_OUT"
RUN_RC=$?
set -e

# The net has already taken its clean post-run snapshot by the time this
# runs, so committing the staged rows here can never look like drift the
# run itself caused. A failed run (RUN_RC != 0, whether from a suite or
# from real git-state drift the net caught) never reaches this: nothing is
# recorded, exactly as before the net existed.
if [ -f "$RECORD_OUT" ] && [ "$RUN_RC" -eq 0 ]; then
    "$TESTRUN" finish-record --module "$MODULE_ROOT" --record-out "$RECORD_OUT"
    RUN_RC=$?
fi

exit "$RUN_RC"
