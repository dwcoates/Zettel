#!/usr/bin/env bash

# Tests run only at background priority: re-exec once through tools/test/background.sh.
[[ -n ${ZETTEL_BACKGROUND_PRIORITY:-} ]] || exec "$(dirname "${BASH_SOURCE[0]}")/../test/background.sh" bash "${BASH_SOURCE[0]}" "$@"

# test-bounce-zettel-forcefully.sh -- hermetic tests of
# bounce-zettel-forcefully.sh.
#
# NOTHING LIVE IS EVER TOUCHED. Each case copies the script into its own
# temporary checkout, so every process it matches is matched by a path under
# that checkout or under the case's own ZETTEL_HOME; the "backends" are
# perl stand-ins started here; a `launchctl` first on PATH only records that
# it was called (the bounce must never call it); the build is a stand-in
# executable.

set -uo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
SCRIPT="$HERE/bounce-zettel-forcefully.sh"
# shellcheck source=../lib/lib-harness-report.sh
. "$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)/../lib/lib-harness-report.sh"
STARTED=()
WORLDS=()

cleanup() {
    local pid w
    for pid in "${STARTED[@]:-}"; do
        [ -n "$pid" ] && kill -KILL "$pid" 2>/dev/null
    done
    for w in "${WORLDS[@]:-}"; do
        [ -n "$w" ] && rm -rf "$w"
    done
    return 0
}
trap cleanup EXIT


# world -- a temporary checkout, cache home and state root, left in W.
W=""
world() {
    local w
    w="$(mktemp -d /tmp/bounce-test.XXXXXX)"
    WORLDS+=("$w")
    mkdir -p "$w/checkout/tools/deploy" "$w/checkout/src/daemon/bin" "$w/checkout/src/shim/claude/dist" \
        "$w/cache/zettel/bin" "$w/state/sock" "$w/pathbin"
    cp "$SCRIPT" "$w/checkout/tools/deploy/"
    mkdir -p "$w/checkout/tools/lib"
    cp "$HERE/../lib/lib-home.sh" "$HERE/../lib/lib-poll.sh" "$HERE/../lib/lib-layout.sh" "$w/checkout/tools/lib/"
    mkdir -p "$w/checkout/.zettel"
    cp "$HERE/../../.zettel/layout.json" "$w/checkout/.zettel/"
    # THE SERVICES ARE THE NEXT DAEMON'S TO RESTART, so any launchctl call at
    # all is a failure: this one only records that it happened.
    printf '#!/bin/sh\necho "$*" >>"%s/launchctl-calls"\n' "$w" >"$w/pathbin/launchctl"
    chmod +x "$w/pathbin/launchctl"
    printf '#!/bin/sh\nexit 0\n' >"$w/builder"
    chmod +x "$w/builder"
    W="$w"
}

# backend PATH TRAPS [ARG...] -- start a stand-in process whose command line
# names PATH (and ARGs), holding $HOLD open when that is set, its pid left in
# PID; TRAPS "obeys" leaves PATH.sigterm behind and exits on SIGTERM, "ignores"
# outlives it.
#
# IT IS READY WHEN backend RETURNS: the stand-in closes the output that reads
# its pid only once its answer to SIGTERM is in place, and then sleeps in the
# kernel until a signal comes. It has no child process, whose command line would
# name PATH too until its exec, and no turn of a loop a signal has to wait out.
#
# RUN AS `PATH call ...` it is the daemon binary's `call` verb instead: the
# call is recorded in $ZETTEL_TEST_WORLD/daemon-calls and answered by
# $ZETTEL_TEST_WORLD/on-call when that exists (a stand-in for the
# daemon's ordered stand-down), and refused with no daemon serving otherwise.
PID=""
backend() {
    local path="$1" mode="$2" answer
    shift 2
    mkdir -p "$(dirname "$path")"
    if [ "$mode" = ignores ]; then
        answer="'IGNORE'"
    else
        answer='sub { open(my $f, ">", "$0.sigterm") or die "sigterm: $!"; close($f); exit 0 }'
    fi
    cat >"$path" <<EOF
#!/usr/bin/perl
use strict;
use warnings;
use POSIX ();
if (@ARGV && \$ARGV[0] eq 'call') {
    my \$world = \$ENV{ZETTEL_TEST_WORLD};
    open(my \$calls, '>>', "\$world/daemon-calls") or die "daemon-calls: \$!";
    print {\$calls} "@ARGV\n";
    close(\$calls) or die "daemon-calls: \$!";
    if (-x "\$world/on-call") { exec("\$world/on-call") or die "on-call: \$!" }
    print STDERR "no daemon is serving\n";
    exit 1;
}
# SIGTERM is held back except inside sigsuspend, so one that comes just before
# the sleep ends the sleep and is never missed.
POSIX::sigprocmask(POSIX::SIG_BLOCK(), POSIX::SigSet->new(POSIX::SIGTERM())) or die "sigprocmask: \$!";
\$SIG{TERM} = $answer;
close(STDOUT);
POSIX::sigsuspend(POSIX::SigSet->new()) while 1;
EOF
    chmod +x "$path"
    # AN ORPHAN, so a stopped stand-in is reaped at once rather than lingering
    # as this shell's zombie, which `kill -0` would still call alive.
    # With HOLD set, the stand-in holds that file open, as a daemon holds its
    # state root's database and lock.
    PID="$(HOLD="${HOLD:-}" bash -c '[ -z "$HOLD" ] || exec 3>>"$HOLD"; "$0" "$@" </dev/null 2>/dev/null & echo $!' "$path" "$@")"
    STARTED+=("$PID")
}

# run WORLD -- run the copied script against the world, output to WORLD/out.
#
# GRACE=0 is for the cases whose backend ignores SIGTERM: they are about what
# follows the grace, so there is nothing to wait for. A stop that is obeyed ends
# on the exit it waits for, so it is given production's own bounds, which only a
# hang would reach. KILL_GRACE= (empty) leaves the bound after SIGKILL to the
# script's default.
run() {
    local w="$1"
    ZETTEL_TEST_WORLD="$w" ZETTEL_STATE_DIR="$w/state" PATH="$w/pathbin:$PATH" \
        ZETTEL_HOME="$w/cache/zettel" ZETTEL_BOUNCE_BUILDER="${BUILDER:-$w/builder}" \
        ZETTEL_BOUNCE_GRACE="${GRACE:-20}" ZETTEL_BOUNCE_KILL_GRACE="${KILL_GRACE-20}" \
        bash "$w/checkout/tools/deploy/bounce-zettel-forcefully.sh" >"$w/out" 2>&1
}

gone() { ! kill -0 "$1" 2>/dev/null; }

# asked_to_leave PATH PID -- whether the stand-in at PATH got a SIGTERM and has
# exited, which one ended by SIGKILL alone has not.
asked_to_leave() { [ -e "$1.sigterm" ] && gone "$2"; }

# ---- a whole bounce --------------------------------------------------------

world; w="$W"
backend "$w/checkout/src/daemon/bin/zettel" obeys; daemon="$PID"
backend "$w/checkout/src/shim/claude/dist/main.js" obeys; shim="$PID"
backend "$w/cache/zettel/bin/shim-lock" obeys; lock="$PID"
run "$w"; status=$?
[ "$status" -eq 0 ] && pass "a bounce exits 0" || fail "a bounce exited $status: $(cat "$w/out")"
asked_to_leave "$w/checkout/src/daemon/bin/zettel" "$daemon" && pass "the daemon is stopped by its SIGTERM" || fail "the daemon got no SIGTERM or outlived it: $(cat "$w/out")"
asked_to_leave "$w/checkout/src/shim/claude/dist/main.js" "$shim" && pass "the shims are stopped by their SIGTERM" || fail "a shim got no SIGTERM or outlived it: $(cat "$w/out")"
asked_to_leave "$w/cache/zettel/bin/shim-lock" "$lock" && pass "the shim locks are stopped by their SIGTERM" || fail "a shim lock got no SIGTERM or outlived it: $(cat "$w/out")"
grep -q "killing" "$w/out" && fail "a backend that leaves within the grace was killed: $(cat "$w/out")" ||
    pass "nothing that leaves within the grace is killed"

world; w="$W"
backend "$w/checkout/src/daemon/bin/zettel" obeys; daemon="$PID"
backend "$w/checkout/src/shim/claude/dist/main.js" ignores; shim="$PID"
backend "$w/cache/zettel/bin/shim-lock" obeys; lock="$PID"
GRACE=0 run "$w"; status=$?
[ "$status" -eq 0 ] && gone "$daemon" && gone "$shim" && gone "$lock" &&
    pass "a shim that ignores SIGTERM is killed after the grace" ||
    fail "a backend survived (exit $status): $(cat "$w/out")"
grep -qF "shims: pid(s) $shim outlived the 0s grace; killing" "$w/out" &&
    pass "the shim that is killed is named" || fail "the kill left no record: $(cat "$w/out")"

# THE GRACE RUNS OUT ON CUE HERE, not on the clock: this world's poll writes
# down each bound it is given, ends the first wait as run out after one look, and
# waits for real after that.
world; w="$W"
cat >>"$w/checkout/tools/lib/lib-poll.sh" <<'EOF'
eval "real_$(declare -f poll_until)"
poll_until() {
    echo "$1" >>"$ZETTEL_TEST_WORLD/bounds"
    if [ -z "${RAN_OUT:-}" ]; then
        RAN_OUT=1
        shift
        "$@"
        return
    fi
    shift
    real_poll_until 20 "$@"
}
EOF
backend "$w/checkout/src/shim/claude/dist/main.js" ignores; shim="$PID"
GRACE=7 KILL_GRACE='' run "$w"; status=$?
[ "$status" -eq 0 ] && gone "$shim" && grep -qF "shims: pid(s) $shim outlived the 7s grace; killing" "$w/out" &&
    pass "a grace that runs out ends in a kill that names it" ||
    fail "a shim that outlived a 7s grace was not killed (exit $status): $(cat "$w/out")"
[ "$(tr '\n' ' ' <"$w/bounds")" = "7 7 " ] && pass "the wait after a kill is given the grace too by default" ||
    fail "the waits were given these bounds: $(cat "$w/bounds")"

# ---- the processes are found without a whole-table ps ----------------------

# One process wedged in execve blocks every ps that lists all processes, in the
# kernel and unkillably (2026-10-23); a bounce must still find its backends.
# The ps first on PATH refuses any listing and records that it was asked.
world; w="$W"
printf '#!/bin/sh\necho "$*" >>"%s/ps-calls"\nexit 1\n' "$w" >"$w/pathbin/ps"
chmod +x "$w/pathbin/ps"
backend "$w/checkout/src/daemon/bin/zettel" obeys; daemon="$PID"
backend "$w/cache/zettel/bin/shim-lock" obeys; lock="$PID"
run "$w"; status=$?
[ "$status" -eq 0 ] && gone "$daemon" && gone "$lock" &&
    pass "a bounce finds and stops its backends with no ps at all" ||
    fail "a bounce without ps left a backend or failed (exit $status): $(cat "$w/out")"
[ ! -e "$w/ps-calls" ] && pass "a bounce never lists the process table with ps" ||
    fail "ps was asked: $(cat "$w/ps-calls")"

# ---- the services are the next daemon's to restart, never the bounce's -------

world; w="$W"
backend "$w/checkout/src/daemon/bin/zettel" obeys; daemon="$PID"
backend "$w/cache/zettel/bin/shim-store" ignores; store="$PID"
backend "$w/cache/zettel/bin/shim-claude-sidecar" ignores; sidecar="$PID"
run "$w"; status=$?
[ "$status" -eq 0 ] && kill -0 "$store" 2>/dev/null && kill -0 "$sidecar" 2>/dev/null &&
    pass "the store and the sidecar keep running through a bounce" ||
    fail "a service was stopped (exit $status): $(cat "$w/out")"
[ ! -e "$w/launchctl-calls" ] && pass "a bounce never calls launchctl" ||
    fail "launchctl was called: $(cat "$w/launchctl-calls")"

# on_call WORLD BODY -- the daemon's answer to the stand-down: a script that
# runs BODY (a stand-in for the daemon standing its shims down and exiting)
# and accepts the call. BODY may call `kill_and_await PID...`, which returns once
# every pid it killed has exited.
on_call() {
    cat >"$1/on-call" <<EOF
#!/usr/bin/env bash
. "$1/checkout/tools/lib/lib-poll.sh"
all_gone() { ! kill -0 "\$@" 2>/dev/null; }
kill_and_await() { kill -KILL "\$@"; poll_until 20 all_gone "\$@"; }
$2
exit 0
EOF
    chmod +x "$1/on-call"
}

# line_of WORLD PATTERN -- the first output line matching PATTERN, or empty.
line_of() { grep -nE -- "$2" "$1/out" | sed -n 1p | cut -d: -f1; }

# ---- the daemon stands itself and its shims down first ----------------------

world; w="$W"
backend "$w/checkout/src/daemon/bin/zettel" ignores; daemon="$PID"
backend "$w/checkout/src/shim/claude/dist/main.js" ignores; shim="$PID"
backend "$w/cache/zettel/bin/shim-lock" ignores; lock="$PID"
on_call "$w" "kill_and_await $shim $lock; kill -KILL $daemon"
run "$w"; status=$?
[ "$status" -eq 0 ] && pass "an ordered stand-down bounces" || fail "an ordered stand-down exited $status: $(cat "$w/out")"
grep -qF "call -state-dir $w/state UpdateShutdownSchedule {\"now\":{\"reason\":{\"operator\":" "$w/daemon-calls" 2>/dev/null &&
    pass "the daemon is asked to stand down now" || fail "the daemon was not asked: $(cat "$w/daemon-calls" 2>/dev/null)"
gone "$daemon" && gone "$shim" && gone "$lock" &&
    pass "the daemon's own stand-down takes its shims with it" || fail "a backend survived the ordered stand-down"
grep -qE "(daemon|shims|shim locks): asking pid.* to shut down" "$w/out" &&
    fail "a backend the daemon stood down was signalled too: $(cat "$w/out")" ||
    pass "nothing the daemon stood down is signalled"

world; w="$W"
backend "$w/checkout/src/daemon/bin/zettel" obeys; daemon="$PID"
backend "$w/checkout/src/shim/claude/dist/main.js" ignores; shim="$PID"
on_call "$w" "kill -KILL $shim; kill -KILL $daemon"
run "$w"
daemon_done="$(line_of "$w" "^\[bounce\] daemon: stopped")"
shims_done="$(line_of "$w" "^\[bounce\] shims: ")"
[ -n "$daemon_done" ] && [ -n "$shims_done" ] && [ "$daemon_done" -lt "$shims_done" ] &&
    pass "stragglers are looked for only after the daemon has gone" ||
    fail "the stops ran out of order:
$(cat "$w/out")"

# ---- the fresh runtime Emacs starts meanwhile is left alone ----------------

world; w="$W"
backend "$w/checkout/src/daemon/bin/zettel" ignores; daemon="$PID"
backend "$w/checkout/src/shim/claude/dist/main.js" ignores; shim="$PID"
# The stand-down's answer also starts what Emacs's relaunched daemon would:
# a fresh daemon and a fresh shim on the same paths.
on_call "$w" "kill -KILL $shim $daemon
bash -c '\"\$0\" </dev/null >/dev/null 2>&1 & echo \$! >\"\$1\"' $w/checkout/src/daemon/bin/zettel $w/fresh-daemon
bash -c '\"\$0\" </dev/null >/dev/null 2>&1 & echo \$! >\"\$1\"' $w/checkout/src/shim/claude/dist/main.js $w/fresh-shim"
run "$w"; status=$?
fresh_daemon="$(cat "$w/fresh-daemon" 2>/dev/null)"; STARTED+=("$fresh_daemon")
fresh_shim="$(cat "$w/fresh-shim" 2>/dev/null)"; STARTED+=("$fresh_shim")
[ "$status" -eq 0 ] && [ -n "$fresh_daemon" ] && kill -0 "$fresh_daemon" 2>/dev/null &&
    pass "a daemon started after the stand-down keeps running" || fail "the fresh daemon was stopped (exit $status): $(cat "$w/out")"
[ -n "$fresh_shim" ] && kill -0 "$fresh_shim" 2>/dev/null &&
    pass "a shim started after the stand-down keeps running" || fail "the fresh shim was stopped: $(cat "$w/out")"

# ---- a stand-down the daemon refuses falls back to its signal --------------

world; w="$W"
backend "$w/checkout/src/daemon/bin/zettel" obeys; daemon="$PID"
run "$w"; status=$?
[ "$status" -eq 0 ] && gone "$daemon" &&
    pass "a daemon that refuses the stand-down is stopped by its SIGTERM" || fail "a refusing daemon survived (exit $status): $(cat "$w/out")"
grep -q "the stand-down was not accepted" "$w/out" &&
    pass "the refused stand-down is recorded" || fail "the refused stand-down left no record: $(cat "$w/out")"

# ---- a stand-down accepted and never carried out is enforced ---------------

world; w="$W"
backend "$w/checkout/src/daemon/bin/zettel" ignores; daemon="$PID"
on_call "$w" ":"
GRACE=0 run "$w"; status=$?
[ "$status" -eq 0 ] && gone "$daemon" &&
    pass "a daemon that outlives its accepted stand-down is killed after the grace" ||
    fail "a daemon that never left survived (exit $status): $(cat "$w/out")"

# ---- another checkout's processes are left alone ---------------------------

world; w="$W"
backend "$w/elsewhere/daemon/bin/zettel" obeys; other="$PID"
run "$w"
kill -0 "$other" 2>/dev/null && pass "a daemon from another checkout keeps running" || fail "another checkout's daemon was stopped"

# ---- every shim of the state root goes, whichever build it runs ------------

world; w="$W"
# A shim a deploy started from ANOTHER checkout, serving this state root.
backend "$w/deployed/src/shim/claude/dist/main.js" ignores --listen "$w/state/sock/ws1.sock"; deployed_shim="$PID"
GRACE=0 run "$w"; status=$?
[ "$status" -eq 0 ] && gone "$deployed_shim" &&
    pass "a shim serving the state root from another build path is stopped" ||
    fail "a shim from the installed path survived (exit $status): $(cat "$w/out")"

world; w="$W"
backend "$w/elsewhere/src/shim/claude/dist/main.js" obeys --listen "$w/other-state/sock/ws1.sock"; other_shim="$PID"
run "$w"
kill -0 "$other_shim" 2>/dev/null && pass "a shim of another checkout serving another state root keeps running" ||
    fail "another state root's shim was stopped"

# ---- the daemon the state root advertises goes, whichever build it runs ----

world; w="$W"
backend "$w/deployed/daemon/bin/zettel" obeys; advertised="$PID"
printf '127.0.0.1:9\npid=%s\n' "$advertised" >"$w/state/daemon.addr"
run "$w"; status=$?
[ "$status" -eq 0 ] && gone "$advertised" &&
    pass "the daemon daemon.addr names is stopped from any build path" ||
    fail "the advertised daemon survived (exit $status): $(cat "$w/out")"

# ---- every daemon of the state root goes, advertised or not ---------------

world; w="$W"
backend "$w/checkout/src/daemon/bin/zettel" ignores; advertised="$PID"
printf '127.0.0.1:9\npid=%s\n' "$advertised" >"$w/state/daemon.addr"
# A second daemon of this state root from another build path, which no
# advertisement names: a handover's leftover.
HOLD="$w/state/daemon.lock" backend "$w/deployed/daemon/bin/zettel" obeys; extra="$PID"
on_call "$w" "kill -KILL $advertised"
run "$w"; status=$?
[ "$status" -eq 0 ] && gone "$extra" &&
    pass "a daemon holding the state root's lock is stopped from any build path" ||
    fail "a second daemon of the state root survived (exit $status): $(cat "$w/out")"

world; w="$W"
HOLD="$w/state/wsm.db" backend "$w/deployed/daemon/bin/zettel" obeys; extra="$PID"
run "$w"; status=$?
[ "$status" -eq 0 ] && gone "$extra" &&
    pass "a daemon holding the state root's database is stopped from any build path" ||
    fail "a daemon holding the database survived (exit $status): $(cat "$w/out")"

world; w="$W"
mkdir -p "$w/other-state"
HOLD="$w/other-state/daemon.lock" backend "$w/elsewhere/daemon/bin/zettel" obeys; other="$PID"
run "$w"
kill -0 "$other" 2>/dev/null && pass "a daemon holding another state root's lock keeps running" ||
    fail "another state root's daemon was stopped"

world; w="$W"
HOLD="$w/state/daemon.lock" backend "$w/elsewhere/bin/not-a-daemon" obeys; other="$PID"
run "$w"
kill -0 "$other" 2>/dev/null && pass "a process that is no daemon keeps running though it holds the lock" ||
    fail "a process that is no daemon was stopped"

# ---- a failed build stops nothing ------------------------------------------

world; w="$W"
backend "$w/checkout/src/daemon/bin/zettel" obeys; daemon="$PID"
printf '#!/bin/sh\nexit 3\n' >"$w/failing-builder"; chmod +x "$w/failing-builder"
BUILDER="$w/failing-builder" run "$w"; status=$?
[ "$status" -eq 1 ] && pass "a failed build exits 1" || fail "a failed build exited $status"
kill -0 "$daemon" 2>/dev/null && pass "a failed build leaves the daemon running" || fail "a failed build stopped the daemon"
grep -q "NOTHING WAS STOPPED" "$w/out" && pass "a failed build says nothing was stopped" || fail "output: $(cat "$w/out")"

harness_finish
