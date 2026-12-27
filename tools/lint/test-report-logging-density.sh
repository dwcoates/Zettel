#!/usr/bin/env bash
# Tests for report-logging-density.sh, in two parts, each a suite of its own.
#
#   tools/lint/test-report-logging-density.sh              the report's cases, on source
#                                                   fixtures (logging-density-harness)
#   tools/lint/test-report-logging-density.sh repository   the report over the repository's
#                                                   own sources: no system that must
#                                                   log makes no call (logging-density)
#
# THE CASES READ NO SOURCE OF THE REPOSITORY, so a change to one runs the
# report alone. With both in one suite every landing that touched a source ran
# every case again: 226 of 254 landings in the week to 2026-12-26, where 14
# touched what the cases read.

# Tests run only at background priority: re-exec once through tools/test/background.sh.
[[ -n ${ZETTEL_BACKGROUND_PRIORITY:-} ]] || exec "$(dirname "${BASH_SOURCE[0]}")/../test/background.sh" bash "${BASH_SOURCE[0]}" "$@"

set -euo pipefail

THIS_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
SCRIPT_SRC="$THIS_DIR/report-logging-density.sh"
# The report resolves its root, so the paths it names are only found in its output
# when this one is resolved too (macOS's TMPDIR ends in a slash).
TMP="$(cd "$(mktemp -d "${TMPDIR:-/tmp}/zettel-logging-density-test.XXXXXX")" && pwd -P)"
trap 'rm -rf "$TMP"' EXIT

# shellcheck source=../lib/lib-harness-report.sh
. "$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)/../lib/lib-harness-report.sh"

make_tree() {
    local tree="$1" tools="$1/tools"
    mkdir -p \
        "$tools/lint" \
        "$tree/src/daemon" \
        "$tree/src/sidecar/claude" \
        "$tree/src/store" \
        "$tree/src/logging/go" \
        "$tree/src/shim/claude/src" \
        "$tree/src/webapp/src" \
        "$tree/src/emacs/lisp"
    cp "$SCRIPT_SRC" "$tools/lint/report-logging-density.sh"
    chmod +x "$tools/lint/report-logging-density.sh"

    printf '%s\n' \
        'package daemon' \
        'func run() {' \
        '  logger.Debug("op", "detail", nil)' \
        '  logger.Info("op", "start", nil)' \
        '  logger.Warn("op", "decision", nil)' \
        '  logger.Error("op", "failed", nil)' \
        '}' >"$tree/src/daemon/main.go"
    printf '%s\n' \
        'package daemon' \
        'func TestIgnored() { logger.Error("op", "test", nil) }' \
        >"$tree/src/daemon/main_test.go"
    printf '%s\n' \
        'package sidecar' \
        'func run() {' \
        '  logger.Log("start")' \
        '  logger.With(logging.Context{Level: "warn"}).Log("decision")' \
        '  logger.With(logging.Context{Level: "error"}).Log("failed")' \
        '  logger.LogVerbose("detail")' \
        '}' >"$tree/src/sidecar/claude/main.go"
    printf '%s\n' \
        'package store' \
        'func run() {' \
        '  logger.Log(logging.Fields{}, "start")' \
        '  logger.Log(logging.Fields{Level: "warn"}, "decision")' \
        '  logger.Log(logging.Fields{Level: "error"}, "failed")' \
        '  logger.LogVerbose(logging.Fields{}, "detail")' \
        '}' >"$tree/src/store/main.go"
    printf '%s\n' \
        'package logging' \
        'func Timestamp() string { return "" }' \
        >"$tree/src/logging/go/timestamp.go"
    printf '%s\n' \
        'log.debug({}, "detail");' \
        'log.info({}, "start");' \
        'log.warn({}, "decision");' \
        'log.error({}, "failed");' \
        'log.logVerbose({}, "trace");' \
        >"$tree/src/shim/claude/src/main.ts"
    printf '%s\n' \
        'log.debug("detail", { verbosity: "verbose" });' \
        'log.info("start", options);' \
        'log.warn("decision", options);' \
        'log.error("failed", options);' \
        >"$tree/src/webapp/src/main.ts"
    printf '%s\n' \
        '(zettel-workspace--log ws "detail")' \
        '(zettel-workspace--log-verbose ws "trace")' \
        '(zettel-workspace--info ws "start")' \
        '(zettel-workspace--warn ws "decision")' \
        '(zettel-workspace--warn-once ws "fingerprint" "decision")' \
        '(zettel-workspace--error ws "failed")' \
        '(zettel-workspace--fatal ws "failed loudly")' \
        >"$tree/src/emacs/lisp/main.el"
    printf '%s\n' \
        '(zettel-workspace--error ws "test")' \
        >"$tree/src/emacs/lisp/test-main.el"
}

field() {
    local report="$1" component="$2" column="$3"
    awk -F, -v component="$component" -v column="$column" \
        '$1 == component { print $column }' <<<"$report"
}

unexpected_zero_components() {
    awk -F, '
        NR > 1 && $4 > 0 && $5 == 0 && $13 != "allowed-no-own-calls" {
            print $1
        }
    ' <<<"$1"
}

run_report() {
    local tree="$1"
    shift
    "$tree/tools/lint/report-logging-density.sh" "$@"
}

test_default_report_counts_every_canonical_api() {
    local tree="$TMP/default" report expected row component violations

    # Arrange
    make_tree "$tree"
    expected='daemon;go;1;7;4;1;1;1;1;0;571.43;required
sidecar;go;1;7;4;1;1;1;1;1;571.43;required
store;go;1;7;4;1;1;1;1;1;571.43;required
logging;go;1;2;0;0;0;0;0;0;0.00;allowed-no-own-calls
shim;typescript;1;5;5;2;1;1;1;1;1000.00;required
webapp;typescript;1;4;4;1;1;1;1;1;1000.00;required
emacs;elisp;1;7;7;2;1;2;2;1;1000.00;required'

    # Act
    report="$(run_report "$tree")"
    violations="$(unexpected_zero_components "$report")"

    # Assert
    if [ "$(printf '%s\n' "$report" | wc -l | tr -d ' ')" -ne 8 ]; then
        fail "default report emits one header and seven systems"
        return
    fi
    if [ -n "$violations" ]; then
        fail "every system with source lines has canonical calls"
        return
    fi
    while IFS=';' read -r component _; do
        row="$(awk -F, -v component="$component" \
            '$1 == component { print $1 ";" $2 ";" $3 ";" $4 ";" $5 ";" $6 ";" $7 ";" $8 ";" $9 ";" $10 ";" $11 ";" $13 }' \
            <<<"$report")"
        if ! grep -Fqx "$row" <<<"$expected"; then
            fail "default report counts $component canonical calls by level"
            return
        fi
    done <<<"$expected"
    pass "default report counts every canonical API by level"
}

test_report_prints_each_canonical_pattern() {
    local tree="$TMP/patterns" report expected component pattern

    # Arrange
    make_tree "$tree"
    expected='daemon;\.(Debug|Info|Warn|Error)\(
sidecar;\.(Log|LogVerbose)\(
store;\.(Log|LogVerbose)\(
logging;\.(Log|LogVerbose)\(
shim;\.(debug|info|warn|error|logVerbose)\(
webapp;(^|[^.[:alnum:]_])log\.(debug|info|warn|error)\(
emacs;\(zettel-workspace--(log|log-verbose|info|warn|warn-once|error|fatal)[[:space:]]'

    # Act
    report="$(run_report "$tree")"

    # Assert
    while IFS=';' read -r component pattern; do
        if [ "$(field "$report" "$component" 12)" != "$pattern" ]; then
            fail "report prints the $component canonical pattern"
            return
        fi
    done <<<"$expected"
    pass "report prints every canonical pattern"
}

test_component_selection_isolated_to_requested_system() {
    local tree="$TMP/selection" report

    # Arrange
    make_tree "$tree"

    # Act
    report="$(run_report "$tree" store)"

    # Assert
    if [ "$(printf '%s\n' "$report" | wc -l | tr -d ' ')" -eq 2 ] &&
        [ "$(field "$report" store 5)" = 4 ]; then
        pass "component selection isolates the requested system"
    else
        fail "component selection isolates the requested system"
    fi
}

test_unknown_component_fails() {
    local tree="$TMP/unknown"

    # Arrange
    make_tree "$tree"

    # Act / Assert
    if run_report "$tree" mystery >/dev/null 2>&1; then
        fail "unknown component fails"
    else
        pass "unknown component fails"
    fi
}

test_zero_call_guard_rejects_a_sourced_system() {
    local tree="$TMP/zero-required" report violations

    # Arrange
    make_tree "$tree"
    printf '%s\n' \
        'package daemon' \
        'func run() {}' \
        >"$tree/src/daemon/main.go"

    # Act
    report="$(run_report "$tree")"
    violations="$(unexpected_zero_components "$report")"

    # Assert
    if [ "$violations" = daemon ]; then
        pass "zero-call guard rejects a sourced system"
    else
        fail "zero-call guard rejects a sourced system"
    fi
}

test_zero_call_guard_allows_the_shared_package() {
    local tree="$TMP/zero-allowed" report violations

    # Arrange
    make_tree "$tree"

    # Act
    report="$(run_report "$tree")"
    violations="$(unexpected_zero_components "$report")"

    # Assert
    if [ -z "$violations" ] &&
        [ "$(field "$report" logging 13)" = allowed-no-own-calls ]; then
        pass "zero-call guard allows the shared package explicitly"
    else
        fail "zero-call guard allows the shared package explicitly"
    fi
}

test_binary_marked_source_is_counted_as_authored_text() {
    local tree="$TMP/binary-source" report source

    # Arrange
    make_tree "$tree"
    source="$tree/src/shim/claude/src/main.ts"
    printf 'const nul = "\0";\n' >"$source"
    printf '%s\n' 'log.error({}, "failed");' >>"$source"

    # Act
    report="$(run_report "$tree" shim)"

    # Assert
    if [ "$(field "$report" shim 5)" = 1 ] &&
        [ "$(field "$report" shim 9)" = 1 ]; then
        pass "binary-marked authored source is counted as text"
    else
        fail "binary-marked authored source is counted as text"
    fi
}

test_source_lines_are_summed_over_every_file() {
    local tree="$TMP/many-files" report

    # Arrange: 7 lines in main.go, 3 in the first file, and 1 in the second,
    # whose last line has no line break and so is not counted.
    make_tree "$tree"
    printf 'package daemon\n\nvar a = 1\n' >"$tree/src/daemon/a file.go"
    printf 'package daemon\nvar b = 2' >"$tree/src/daemon/b.go"

    # Act
    report="$(run_report "$tree" daemon)"

    # Assert
    if [ "$(field "$report" daemon 3)" = 3 ] &&
        [ "$(field "$report" daemon 4)" = 11 ]; then
        pass "source lines are summed over every file"
    else
        fail "source lines are summed over every file" "$report"
    fi
}

test_an_unreadable_source_fails_the_report() {
    local tree="$TMP/unreadable" output rc=0

    # Root reads a file whatever its mode, so it cannot provoke this failure.
    if [ "$EUID" -eq 0 ]; then
        pass "an unreadable source fails the report: skipped as root"
        return
    fi

    # Arrange
    make_tree "$tree"
    printf 'package daemon\n' >"$tree/src/daemon/locked.go"
    chmod 000 "$tree/src/daemon/locked.go"

    # Act
    output="$(run_report "$tree" daemon 2>&1)" || rc=$?

    # Assert
    if [ "$rc" -eq 1 ] &&
        grep -Fq "$tree/src/daemon/locked.go" <<<"$output" &&
        grep -Fq '[zettel-logging-density] ERROR: daemon source lines could not be counted' <<<"$output"; then
        pass "an unreadable source fails the report and is named as the cause"
    else
        fail "an unreadable source fails the report and is named as the cause" "rc=$rc" "$output"
    fi
}

test_repository_sources_have_no_unexpected_zero_calls() {
    local report rc=0 violations

    # Act
    report="$("$SCRIPT_SRC" 2>&1)" || rc=$?
    violations="$(unexpected_zero_components "$report")"

    # Assert
    if [ "$rc" -ne 0 ]; then
        fail "repository sources have no unexpected zero-call systems: the report failed" "rc=$rc" "$report"
    elif [ -z "$violations" ]; then
        pass "repository sources have no unexpected zero-call systems"
    else
        fail "repository sources have no unexpected zero-call systems: $violations"
    fi
}

case "${1:-}" in
    "") ;;
    repository)
        test_repository_sources_have_no_unexpected_zero_calls
        harness_finish
        ;;
    *)
        printf 'usage: %s [repository]\n' "$0" >&2
        exit 2
        ;;
esac

test_default_report_counts_every_canonical_api
test_report_prints_each_canonical_pattern
test_component_selection_isolated_to_requested_system
test_unknown_component_fails
test_zero_call_guard_rejects_a_sourced_system
test_zero_call_guard_allows_the_shared_package
test_binary_marked_source_is_counted_as_authored_text
test_source_lines_are_summed_over_every_file
test_an_unreadable_source_fails_the_report

harness_finish
