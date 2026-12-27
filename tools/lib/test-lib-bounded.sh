#!/usr/bin/env bash
# test-lib-bounded.sh: a command run under a bound (lib-bounded.sh).
#
# WHAT IS LEFT RUNNING IS READ FROM A PIPE. A bounded command and what it starts
# hold a pipe's one writing end, so its end of file proves that every one of
# them is gone.

# Tests run only at background priority: re-exec once through tools/test/background.sh.
[[ -n ${ZETTEL_BACKGROUND_PRIORITY:-} ]] || exec "$(dirname "${BASH_SOURCE[0]}")/../test/background.sh" bash "${BASH_SOURCE[0]}" "$@"

set -uo pipefail

BIN="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)"
# shellcheck source=lib-harness-report.sh
. "$BIN/lib-harness-report.sh"
# shellcheck source=lib-harness-stub.sh
. "$BIN/lib-harness-stub.sh"
# shellcheck source=lib-bounded.sh
. "$BIN/lib-bounded.sh"
TMP="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
trap 'rm -rf "$TMP"' EXIT
mkfifo "$TMP/never"

# expect_status WHAT WANT GOT
expect_status() {
  if [ "$2" = "$3" ]; then pass "$1"; else fail "$1" "wanted status $2, got $3" "$(cat "$TMP/err" 2>/dev/null)"; fi
}

# --- a command that ends by itself ---
bounded 10 bash -c 'exit 7'
expect_status "a bounded command's status is its own" 7 $?
bounded 10 bash -c 'kill -KILL $$'
expect_status "a command a signal killed answers 128 and the signal" 137 $?
OUT="$(bounded 10 printf '%s|' "two words" '$x')"
if [ "$OUT" = "two words|\$x|" ]; then pass "arguments reach the command as they are"; else fail "arguments reach the command as they are" "$OUT"; fi
bounded 10 "$TMP/no-such-command" 2>"$TMP/err"
expect_status "a command that cannot be run answers 127" 127 $?
if grep -q "cannot run $TMP/no-such-command: " "$TMP/err"; then pass "a command that cannot be run is named"; else fail "a command that cannot be run is named" "$(cat "$TMP/err")"; fi

# --- a bound that fires ---
bounded 0.2 bash -c 'read -r _ <"$0"' "$TMP/never"
expect_status "a bound of a fraction of a second fires and answers 124" 124 $?

# ended_by SIGNAL...: a command that starts another, both holding the pipe
# `alive`, and its watcher sent each SIGNAL once both are up. STATUS is what the
# watcher answered, and LEFT is `none` once nothing holds the pipe. The bound is
# itself a SIGALRM, so ALRM is it firing at a moment the case chooses. The run may
# itself have been started with HUP ignored, as the daemon is, and a shell cannot
# undo that, so perl gives the watcher each of DEFAULTS as it is by default. A
# signal spelled caller:SIGNAL goes to the script that waits for the watcher, whose
# own status is CALLER.
ended_by() {
  local said job signal ended=0
  rm -f "$TMP/alive"
  mkfifo "$TMP/alive"
  # The watcher's status is always the last line, so a command that never came
  # up ends the first read too.
  perl -e '$SIG{$_} = "DEFAULT" for split " ", shift; exec @ARGV or die "exec $ARGV[0]: $!\n"' "${DEFAULTS:-HUP}" \
    bash -c '. "$0"; bounded 10 bash -c "$1" "$2"; echo "over $?"' "$BIN/lib-bounded.sh" \
    '(echo "under $PPID"; read -r _ <"$0") & wait' "$TMP/never" >"$TMP/alive" 2>"$TMP/err" &
  job=$!
  exec 5<"$TMP/alive"
  read -r said <&5
  if [[ $said == under* ]]; then
    for signal in "$@"; do
      case "$signal" in
        caller:*) kill -s "${signal#caller:}" "$job" ;;
        *) kill -s "$signal" "${said#under }" ;;
      esac
    done
    read -r -t 5 said <&5 || ended=$?
  fi
  STATUS="${said#over }"
  # The end of file comes with the kill, and is read once: macOS never reports it
  # to a second timed read. A process left behind would hold it off for ever, so a
  # read gives up on one after 5s.
  if [ "$ended" -eq 0 ]; then read -r -t 5 _ <&5 || ended=$?; fi
  if [ "$ended" -gt 128 ]; then LEFT="a process"; else LEFT=none; fi
  CALLER=0
  wait "$job" || CALLER=$?
  exec 5<&-
}

ended_by ALRM
expect_status "a bound that fires answers 124" 124 "$STATUS"
expect_status "a bound that fires leaves nothing its command started" none "$LEFT"
ended_by TERM
expect_status "a watcher told to end answers 128 and the signal" 143 "$STATUS"
expect_status "a watcher told to end leaves nothing its command started" none "$LEFT"
ended_by HUP
expect_status "a watcher hung up on answers 128 and the signal" 129 "$STATUS"
expect_status "a watcher hung up on leaves nothing its command started" none "$LEFT"
# A shell starts its background jobs with INT ignored.
ended_by INT TERM
expect_status "a signal the caller ignores is ignored" 143 "$STATUS"

# Ctrl-C reaches the script and the watcher both. The script gets it first, as
# bash decides whether to stop only once the command it waits for has ended.
DEFAULTS="HUP INT" ended_by caller:INT INT
expect_status "a script interrupted with its bounded command ends of the interrupt" 130 "$CALLER"
expect_status "an interrupted script runs nothing after its bounded command" "" "$STATUS"
expect_status "an interrupted bounded command leaves nothing it started" none "$LEFT"

# --- a tree that cannot be listed ---
CASE="$TMP/blind"
mkdir -p "$CASE/stubs"
write_stub pgrep 'exit 3'
STUB_DIR="$CASE/stubs" PATH="$CASE/stubs:$PATH" bounded 0.2 bash -c 'read -r _ <"$0"' "$TMP/never" 2>"$TMP/err"
expect_status "a bound fires though pgrep fails" 124 $?
if grep -q "pgrep could not list what [0-9]* started" "$TMP/err"; then
  pass "a failing pgrep is said, never taken for no children"
else fail "a failing pgrep is said, never taken for no children" "$(cat "$TMP/err")"; fi

harness_finish
