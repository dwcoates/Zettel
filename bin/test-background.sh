#!/usr/bin/env bash

# shellcheck disable=SC2250,SC2292,SC2312,SC2310
# Opt-in (`-o all`) style checks, declined for the same reasons spelled out at
# the top of the frontend build script.
# shellcheck disable=SC2016
# SC2016 is declined because this harness quotes shell TEXT on purpose: `"$@"`
# is the literal string case 1n looks for, and child `bash -c` bodies must
# expand in the child, not here.
#
# test-background.sh -- tests for bin/background.sh, the helper every test run
# goes through so it runs at background priority. The SOURCE SCAN that fails
# when any test entry point does not route through it reads the whole checkout,
# so it is a repository scan (daemon/reposcans/checkoutscans, background_test.go).
#
# Two parts:
#   1. The helper, HERMETICALLY: uname, perl and nice are stubs, so every
#      platform branch (wrap, pass-through, unreadable niceness, refusal) is
#      exercised on any host.
#   2. The helper on THIS host, for real: the harness runs at niceness 19 or
#      above, a wrapped command's grandchild reads the harness's own niceness,
#      and a nested wrap does not push it further.
#
# Run with:   bash bin/test-background.sh

# Tests run only at background priority: re-exec once through bin/background.sh.
[[ -n ${ZETTEL_BACKGROUND_PRIORITY:-} ]] || exec "$(dirname "${BASH_SOURCE[0]}")/background.sh" bash "${BASH_SOURCE[0]}" "$@"

set -euo pipefail
# shellcheck source=/dev/null
. "$(dirname "${BASH_SOURCE[0]}")/lib-grep-in.sh"

THIS_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)"
HELPER="$THIS_DIR/background.sh"

# shellcheck source=lib-harness-report.sh
. "$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)/lib-harness-report.sh"

TMP="$(mktemp -d "${TMPDIR:-/tmp}/bg.XXXXXX")"
trap 'rm -rf "$TMP"' EXIT

# ============================================================================
# 1. The helper, hermetically.
# ============================================================================

STUBS="$TMP/stubs"
mkdir -p "$STUBS"

cat >"$STUBS/uname" <<'STUB'
#!/bin/bash
printf '%s\n' "${STUB_UNAME:?}"
STUB
cat >"$STUBS/perl" <<'STUB'
#!/bin/bash
[ "${STUB_NICE_FAIL:-0}" = 1 ] && exit 1
printf '%s' "${STUB_NICENESS:?}"
STUB
cat >"$STUBS/nice" <<'STUB'
#!/bin/bash
if [ "$#" -eq 0 ]; then
    [ "${STUB_NICE_FAIL:-0}" = 1 ] && exit 1
    printf '%s\n' "${STUB_NICENESS:?}"
    exit 0
fi
printf 'nice %s\n' "$*" >>"$STUB_LOG"
shift 2
exec "$@"
STUB
cat >"$STUBS/taskpolicy" <<'STUB'
#!/bin/bash
printf 'taskpolicy %s\n' "$*" >>"$STUB_LOG"
while [ "$#" -gt 0 ] && [ "${1#-}" != "$1" ]; do shift 2; done
exec "$@"
STUB
chmod +x "$STUBS/uname" "$STUBS/perl" "$STUBS/nice" "$STUBS/taskpolicy"

# run_helper DIR [ENV=VALUE...] -- <command...>
# Runs the helper (or SUBJECT, when set) under the stubs with a CLEAN marker,
# as a run the daemon started, the way a fresh entry point would. Sets RC; the
# subject's stdout/stderr land in DIR.
run_helper() {
    local dir="$1"; shift
    local env_args=()
    while [ "$1" != "--" ]; do env_args+=("$1"); shift; done
    shift
    mkdir -p "$dir"
    : >"$dir/log"
    set +e
    env -u ZETTEL_BACKGROUND_PRIORITY -u ZETTEL_PROFILE_ROOT -u ZETTEL_TEST_NICENESS \
        PATH="$STUBS:/usr/bin:/bin" \
        STUB_LOG="$dir/log" \
        ZETTEL_TEST_RUN_BY_DAEMON=1 \
        "${env_args[@]}" \
        bash "${SUBJECT:-$HELPER}" "$@" >"$dir/out" 2>"$dir/err"
    RC=$?
    set -e
}

# The subject every wrap case runs: it reports the marker it was handed.
MARKER_CMD=(bash -c 'printf "marker=%s\n" "${ZETTEL_BACKGROUND_PRIORITY:-}"')

# Both supported platforms demote the same way; only how the niceness is read
# differs (perl's getpriority on macOS, nice(1) on Linux), and the stubs
# answer both from STUB_NICENESS.
for platform in Darwin Linux; do
    # --- 1a. a normal-priority run: wrapped in nice -n 19 with the marker ------
    d="$TMP/h1a-$platform"
    run_helper "$d" STUB_UNAME="$platform" STUB_NICENESS=0 -- "${MARKER_CMD[@]}"
    if [ "$RC" -eq 0 ] && grep -q '^nice -n 19 bash -c' "$d/log" && [ "$(cat "$d/out")" = "marker=nice-19" ]; then
        pass "$platform: a normal-priority run is executed under nice -n 19 with the nice-19 marker"
    else
        fail "$platform: a normal-priority run is executed under nice -n 19 with the nice-19 marker" "rc=$RC log: $(cat "$d/log") out: $(cat "$d/out") err: $(cat "$d/err")"
    fi
    # --- 1a'. neither the CPU nor the disk is demoted ------------------------
    if grep -q '^taskpolicy' "$d/log"; then
        fail "$platform: neither the run's CPU nor its disk is demoted (no taskpolicy)" "log: $(cat "$d/log")"
    else
        pass "$platform: neither the run's CPU nor its disk is demoted (no taskpolicy)"
    fi

    # --- 1b. already at niceness 19: passes through --------------------------
    d="$TMP/h1b-$platform"
    run_helper "$d" STUB_UNAME="$platform" STUB_NICENESS=19 -- "${MARKER_CMD[@]}"
    if [ "$RC" -eq 0 ] && [ ! -s "$d/log" ] && [ "$(cat "$d/out")" = "marker=nice-19" ]; then
        pass "$platform: a run already at niceness 19 passes through without re-wrapping"
    else
        fail "$platform: a run already at niceness 19 passes through without re-wrapping" "rc=$RC log: $(cat "$d/log") out: $(cat "$d/out")"
    fi

    # --- 1c. a niceness above 19 (macOS reaches 20): passes through ----------
    d="$TMP/h1c-$platform"
    run_helper "$d" STUB_UNAME="$platform" STUB_NICENESS=20 -- "${MARKER_CMD[@]}"
    if [ "$RC" -eq 0 ] && [ ! -s "$d/log" ]; then
        pass "$platform: a run already above niceness 19 passes through without re-wrapping"
    else
        fail "$platform: a run already above niceness 19 passes through without re-wrapping" "rc=$RC log: $(cat "$d/log")"
    fi

    # --- 1d. a niceness below 19 but not 0: demoted to exactly 19 -----------
    # nice(1)'s increment is relative, so from 10 it is 9: `nice -n 19` would
    # land at 20 on macOS.
    d="$TMP/h1d-$platform"
    run_helper "$d" STUB_UNAME="$platform" STUB_NICENESS=10 -- "${MARKER_CMD[@]}"
    if [ "$RC" -eq 0 ] && grep -q '^nice -n 9 bash -c' "$d/log"; then
        pass "$platform: a run at niceness 10 is demoted to exactly 19"
    else
        fail "$platform: a run at niceness 10 is demoted to exactly 19" "rc=$RC log: $(cat "$d/log")"
    fi

    # --- 1f. a named target: the head's gate runs at 10 --------------------
    d="$TMP/h1f-$platform"
    run_helper "$d" STUB_UNAME="$platform" STUB_NICENESS=0 ZETTEL_TEST_NICENESS=10 -- "${MARKER_CMD[@]}"
    if [ "$RC" -eq 0 ] && grep -q '^nice -n 10 bash -c' "$d/log" && [ "$(cat "$d/out")" = "marker=nice-10" ]; then
        pass "$platform: a run naming niceness 10 is demoted to exactly 10, with the nice-10 marker"
    else
        fail "$platform: a run naming niceness 10 is demoted to exactly 10, with the nice-10 marker" "rc=$RC log: $(cat "$d/log") out: $(cat "$d/out") err: $(cat "$d/err")"
    fi

    # --- 1g. a run already past its named target runs as it is -------------
    d="$TMP/h1g-$platform"
    run_helper "$d" STUB_UNAME="$platform" STUB_NICENESS=19 ZETTEL_TEST_NICENESS=10 -- "${MARKER_CMD[@]}"
    if [ "$RC" -eq 0 ] && [ ! -s "$d/log" ] && [ "$(cat "$d/out")" = "marker=nice-19" ]; then
        pass "$platform: a run already past its named niceness is never raised, and its marker says where it stands"
    else
        fail "$platform: a run already past its named niceness is never raised, and its marker says where it stands" "rc=$RC log: $(cat "$d/log") out: $(cat "$d/out")"
    fi

    # --- 1h. a target outside 1..19 is refused, command not run -------------
    for bad in 0 20 high; do
        d="$TMP/h1h-$platform-$bad"
        run_helper "$d" STUB_UNAME="$platform" STUB_NICENESS=0 ZETTEL_TEST_NICENESS="$bad" -- \
            bash -c 'echo ran >"$0"' "$d/ran"
        if [ "$RC" -eq 78 ] && [ ! -e "$d/ran" ] && grep -q "ZETTEL_TEST_NICENESS='$bad' is not a niceness from 1 to 19" "$d/err"; then
            pass "$platform: ZETTEL_TEST_NICENESS=$bad refuses the run loudly (exit 78) and never runs it"
        else
            fail "$platform: ZETTEL_TEST_NICENESS=$bad refuses the run loudly (exit 78) and never runs it" "rc=$RC err: $(cat "$d/err")"
        fi
    done

    # --- 1e. the niceness cannot be read: refused, command not run -----------
    d="$TMP/h1e-$platform"
    run_helper "$d" STUB_UNAME="$platform" STUB_NICE_FAIL=1 STUB_NICENESS=0 -- \
        bash -c 'echo ran >"$0"' "$d/ran"
    if [ "$RC" -eq 78 ] && [ ! -e "$d/ran" ] && grep -q 'REFUSING TO RUN' "$d/err"; then
        pass "$platform: an unreadable niceness refuses the run loudly (exit 78) and never runs it"
    else
        fail "$platform: an unreadable niceness refuses the run loudly (exit 78) and never runs it" "rc=$RC err: $(cat "$d/err")"
    fi

    # --- 1f. the niceness is not a number: refused ---------------------------
    d="$TMP/h1f-$platform"
    run_helper "$d" STUB_UNAME="$platform" STUB_NICENESS=high -- bash -c 'echo ran >"$0"' "$d/ran"
    if [ "$RC" -eq 78 ] && [ ! -e "$d/ran" ] && grep -q "not a number: 'high'" "$d/err"; then
        pass "$platform: a niceness that is not a number refuses the run loudly"
    else
        fail "$platform: a niceness that is not a number refuses the run loudly" "rc=$RC err: $(cat "$d/err")"
    fi
done

# --- 1g. any other platform: refused, never run at normal priority -----------
d="$TMP/h1g"
run_helper "$d" STUB_UNAME=FreeBSD -- bash -c 'echo ran >"$0"' "$d/ran"
if [ "$RC" -eq 78 ] && [ ! -e "$d/ran" ] && grep -q "platform 'FreeBSD'" "$d/err"; then
    pass "an unknown platform refuses the run loudly, naming the platform"
else
    fail "an unknown platform refuses the run loudly, naming the platform" "rc=$RC err: $(cat "$d/err")"
fi

# --- 1j. a test's runtimes profile into the test's own tree -----------------
d="$TMP/h1j"
run_helper "$d" STUB_UNAME=Darwin STUB_NICENESS=19 TMPDIR="$d/tmp" -- bash -c 'printf "root=%s\n" "$ZETTEL_PROFILE_ROOT"'
if [ "$RC" -eq 0 ] && [ "$(cat "$d/out")" = "root=$d/tmp/zettel-test-profiles" ]; then
    pass "an unset profiles root points under the run's TMPDIR"
else
    fail "an unset profiles root points under the run's TMPDIR" "rc=$RC out: $(cat "$d/out")"
fi

# --- 1k. an explicit profiles root is kept ------------------------------------
d="$TMP/h1k"
run_helper "$d" STUB_UNAME=Darwin STUB_NICENESS=19 ZETTEL_PROFILE_ROOT=/explicit -- bash -c 'printf "root=%s\n" "$ZETTEL_PROFILE_ROOT"'
if [ "$RC" -eq 0 ] && [ "$(cat "$d/out")" = "root=/explicit" ]; then
    pass "an explicit profiles root is kept"
else
    fail "an explicit profiles root is kept" "rc=$RC out: $(cat "$d/out")"
fi

# --- 1h. no command: refused -------------------------------------------------
d="$TMP/h1h"
run_helper "$d" STUB_UNAME=Darwin STUB_NICENESS=0 --
if [ "$RC" -eq 78 ] && grep -q 'no command given' "$d/err"; then
    pass "no command is a loud refusal"
else
    fail "no command is a loud refusal" "rc=$RC err: $(cat "$d/err")"
fi

# --- 1i. the command's exit status is the helper's ---------------------------
d="$TMP/h1i"
run_helper "$d" STUB_UNAME=Darwin STUB_NICENESS=0 -- bash -c 'exit 7'
if [ "$RC" -eq 7 ]; then
    pass "a failing command's exit status passes through the helper"
else
    fail "a failing command's exit status passes through the helper" "rc=$RC"
fi

# --- 1j. the prologue re-execs an unmarked script through the helper ---------
d="$TMP/h1j"
mkdir -p "$d/bin"
cp "$HELPER" "$d/bin/background.sh"
cat >"$d/bin/test-subject.sh" <<'SUBJECT'
#!/usr/bin/env bash
[[ -n ${ZETTEL_BACKGROUND_PRIORITY:-} ]] || exec "$(dirname "${BASH_SOURCE[0]}")/background.sh" bash "${BASH_SOURCE[0]}" "$@"
printf 'marker=%s args=%s\n' "$ZETTEL_BACKGROUND_PRIORITY" "$*"
SUBJECT
: >"$d/log"
set +e
env -u ZETTEL_BACKGROUND_PRIORITY -u ZETTEL_TEST_NICENESS PATH="$STUBS:/usr/bin:/bin" STUB_LOG="$d/log" \
    STUB_UNAME=Darwin STUB_NICENESS=0 ZETTEL_TEST_RUN_BY_DAEMON=1 \
    bash "$d/bin/test-subject.sh" one two >"$d/out" 2>"$d/err"
RC=$?
set -e
if [ "$RC" -eq 0 ] && [ "$(cat "$d/out")" = "marker=nice-19 args=one two" ] &&
    [ "$(grep -c '^nice -n 19 bash ' "$d/log")" -eq 1 ]; then
    pass "the prologue re-execs an unmarked script through the helper exactly once, arguments intact"
else
    fail "the prologue re-execs an unmarked script through the helper exactly once, arguments intact" "rc=$RC out: $(cat "$d/out") log: $(cat "$d/log") err: $(cat "$d/err")"
fi

# --- 1k. the prologue leaves an already-marked script alone ------------------
d="$TMP/h1k"
mkdir -p "$d"
: >"$d/log"
set +e
env -u ZETTEL_TEST_NICENESS PATH="$STUBS:/usr/bin:/bin" STUB_LOG="$d/log" ZETTEL_BACKGROUND_PRIORITY=nice-19 \
    bash "$TMP/h1j/bin/test-subject.sh" >"$d/out" 2>"$d/err"
RC=$?
set -e
if [ "$RC" -eq 0 ] && [ ! -s "$d/log" ] && [ "$(cat "$d/out")" = "marker=nice-19 args=" ]; then
    pass "the prologue runs an already-marked script directly"
else
    fail "the prologue runs an already-marked script directly" "rc=$RC out: $(cat "$d/out") log: $(cat "$d/log")"
fi

# --- 1m. low-priority.sh demotes the same way, but marks no test run --------
d="$TMP/h1m"
SUBJECT="$THIS_DIR/low-priority.sh" run_helper "$d" STUB_UNAME=Darwin STUB_NICENESS=0 ZETTEL_TEST_RUN_BY_DAEMON= -- "${MARKER_CMD[@]}"
if [ "$RC" -eq 0 ] && grep -q '^nice -n 19 bash -c' "$d/log" && ! grep -q '^taskpolicy' "$d/log" && [ "$(cat "$d/out")" = "marker=" ]; then
    pass "low-priority.sh demotes as the helper does, unmarked, and needs no daemon"
else
    fail "low-priority.sh demotes as the helper does, unmarked, and needs no daemon" "rc=$RC log: $(cat "$d/log") out: $(cat "$d/out") err: $(cat "$d/err")"
fi

# --- 1n. the helper and low-priority.sh share one demotion -----------------
if grep -Fqx 'priority_exec marker "$@"' "$HELPER" && grep -Fqx 'priority_exec unmarked "$@"' "$THIS_DIR/low-priority.sh" &&
    grep -Fqx '. "$(dirname "${BASH_SOURCE[0]}")/background.sh"' "$THIS_DIR/low-priority.sh" &&
    ! grep_in "$(grep -v '^[[:space:]]*#' "$THIS_DIR/low-priority.sh")" -Eq 'nice -n|taskpolicy'; then
    pass "low-priority.sh demotes only through background.sh's own priority_exec, sourced"
else
    fail "low-priority.sh demotes only through background.sh's own priority_exec, sourced"
fi

# ============================================================================
# 2. The helper on this host, for real.
# ============================================================================
#
# This harness itself runs at its target niceness or above: 19, or the one
# ZETTEL_TEST_NICENESS names (a merge gate's 10). Its prologue saw
# to that: below the target it was demoted to it, at or above it passed
# straight through, as when the whole run was started at macOS's 20, and an unprivileged process
# can never lower its niceness again, so the wrap from normal priority is
# pinned hermetically above. Here the real kernel answers what inheritance and
# idempotency depend on, measured against the harness's OWN niceness: a
# wrapped or nested command must run at exactly that, never lower and never
# demoted further.

HOST_OS="$(uname -s)"
# The niceness query every case reads back, the same one the helper uses.
case $HOST_OS in
    Darwin) QUERY='perl -e "print getpriority(0, 0)"' ;;
    Linux) QUERY='nice' ;;
    *) QUERY='' ;;
esac

if [ -n "$QUERY" ]; then
    # --- 2a. this harness runs at its target niceness or above ---------------
    BASE="$(bash -c "$QUERY" 2>&1)" || true
    TARGET="${ZETTEL_TEST_NICENESS:-19}"
    if [[ $BASE =~ ^[0-9]+$ ]] && [ "$BASE" -ge "$TARGET" ]; then
        pass "$HOST_OS (real): a test entry point runs at its target niceness ($TARGET) or above"
    else
        fail "$HOST_OS (real): a test entry point runs at its target niceness ($TARGET) or above" "niceness=$BASE"
    fi

    # --- 2b. a wrapped command's grandchild inherits the harness's niceness ---
    out="$(env -u ZETTEL_BACKGROUND_PRIORITY bash "$HELPER" bash -c "bash -c '$QUERY'" 2>&1)" || true
    if [ "$out" = "$BASE" ]; then
        pass "$HOST_OS (real): a grandchild of a wrapped command runs at the harness's niceness"
    else
        fail "$HOST_OS (real): a grandchild of a wrapped command runs at the harness's niceness" "niceness=$out want=$BASE"
    fi

    # --- 2c. a nested wrap does not demote further ----------------------------
    # macOS lets niceness climb to 20, so a second `nice -n 19` would show here.
    out="$(env -u ZETTEL_BACKGROUND_PRIORITY bash "$HELPER" \
        env -u ZETTEL_BACKGROUND_PRIORITY bash "$HELPER" bash -c "$QUERY" 2>&1)" || true
    if [ "$out" = "$BASE" ]; then
        pass "$HOST_OS (real): a helper nested in a helper leaves the niceness where it was"
    else
        fail "$HOST_OS (real): a helper nested in a helper leaves the niceness where it was" "niceness=$out want=$BASE"
    fi

    # --- 2c'. on macOS a test process keeps the CPU priority of normal work -
    # No CPU clamp is set (owner ruling 2026-11-13: a test process runs above
    # utility's 20). The scheduler's live `ps pri` is not the check: macOS
    # decays it with the process's recent CPU use, so a busy gate host read
    # 20 or below from an unclamped process (2026-11-17). What decides it is
    # whether the helper reaches for `taskpolicy`, the only call that clamps,
    # so a stub `taskpolicy` ahead on PATH records any call.
    if [ "$HOST_OS" = Darwin ]; then
        STUB_DIR="$(mktemp -d "${TMPDIR:-/tmp}/taskpolicy-stub.XXXXXX")"
        printf '#!/bin/sh\necho called > "%s/called"\nexec "$@"\n' "$STUB_DIR" >"$STUB_DIR/taskpolicy"
        chmod +x "$STUB_DIR/taskpolicy"
        PATH="$STUB_DIR:$PATH" env -u ZETTEL_BACKGROUND_PRIORITY bash "$HELPER" bash -c true >/dev/null 2>&1 || true
        if [ ! -e "$STUB_DIR/called" ]; then
            pass "Darwin (real): a test process keeps the CPU priority of normal work, the helper never calling taskpolicy"
        else
            fail "Darwin (real): a test process keeps the CPU priority of normal work, the helper never calling taskpolicy" "taskpolicy was called"
        fi
        rm -rf "$STUB_DIR"
    fi

    # --- 2c''. on macOS no clamp reaches a test process from outside --------
    # Case 2c' proves the helper sets no clamp; this proves none reaches the
    # process from anywhere else, such as the launchd service that runs the
    # merge gate (owner ruling 2026-11-13): a test process runs above
    # utility's 20 (a process at nice alone runs at 31, measured 2026-11-13).
    #
    # bin/cpu-clamp.py reads it off this process's own threads, and says how
    # and why. The answer is the host's, so testrun keys this harness on it
    # (testrun/roster, HostFacts).
    out="$(python3 "$THIS_DIR/cpu-clamp.py" --pid "$$" 2>&1)" || true
    if [ "$out" = unclamped ]; then
        pass "$HOST_OS (real): no clamp reaches a test process from outside, every thread's base and max priority above utility's 20"
    else
        fail "$HOST_OS (real): no clamp reaches a test process from outside, every thread's base and max priority above utility's 20" "$out"
    fi

    # The answer above is a real reading: under a clamp it says so.
    if [ "$HOST_OS" = Darwin ]; then
        out="$(/usr/sbin/taskpolicy -c utility python3 "$THIS_DIR/cpu-clamp.py" 2>&1)" || true
        case "$out" in
            "clamped: base 20 max 20"*) pass "Darwin (real): a process under a utility clamp reads as clamped" ;;
            *) fail "Darwin (real): a process under a utility clamp reads as clamped" "$out" ;;
        esac
    fi

    # --- 2d. the wrap EXECs: the caller's pid is the command's ----------------
    out="$(env -u ZETTEL_BACKGROUND_PRIORITY \
        bash -c 'echo "$$"; exec bash "$0" bash -c "echo \$\$"' "$HELPER" 2>&1)" || true
    if [ "$(printf '%s\n' "$out" | wc -l | tr -d ' ')" = 2 ] &&
        [ "$(printf '%s\n' "$out" | sort -u | wc -l | tr -d ' ')" = 1 ]; then
        pass "$HOST_OS (real): the wrap execs, so a caller's pid (and process group) is the command's"
    else
        fail "$HOST_OS (real): the wrap execs, so a caller's pid (and process group) is the command's" "pids: $out"
    fi
else
    fail "this platform ($HOST_OS) has no background-priority mechanism; the helper should have refused this harness"
fi

harness_finish
