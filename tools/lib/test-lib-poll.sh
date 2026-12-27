#!/usr/bin/env bash
# Hermetic tests for tools/lib/lib-poll.sh, the one wait for what no event tells of.
# The clock is the cases' own: SECONDS is a plain variable that `sleep`, a
# function here, moves on, so no case waits.

# shellcheck disable=SC2329
# SC2329: the tests are found and run by name (declare -F), so shellcheck sees
# no caller for them or their helpers.

# Tests run only at background priority: re-exec once through tools/test/background.sh.
[[ -n ${ZETTEL_BACKGROUND_PRIORITY:-} ]] || exec "$(dirname "${BASH_SOURCE[0]}")/../test/background.sh" bash "${BASH_SOURCE[0]}" "$@"

set -euo pipefail

THIS_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)"
# shellcheck source=lib-poll.sh
. "$THIS_DIR/lib-poll.sh"
# shellcheck source=lib-harness-report.sh
. "$THIS_DIR/lib-harness-report.sh"

SLEEPS=0
SLEPT=""
LOOKS=0
# Unset, SECONDS stops being bash's running clock and is a plain variable.
unset SECONDS
SECONDS=0
# Ten sleeps are a second on the clock.
sleep() {
  SLEPT="$1"
  SLEEPS=$((SLEEPS + 1))
  [ $((SLEEPS % 10)) -ne 0 ] || SECONDS=$((SECONDS + 1))
}

# succeeds_at N: a look that succeeds the Nth time it is asked.
succeeds_at() {
  LOOKS=$((LOOKS + 1))
  [ "$LOOKS" -ge "$1" ]
}

reset() { SLEEPS=0 SLEPT="" LOOKS=0 SECONDS=0; }

test_what_holds_already_is_not_waited_for() {
  reset
  if poll_until 5 succeeds_at 1 && [ "$SLEEPS" -eq 0 ]; then pass "what holds already is not waited for"
  else fail "what holds already is not waited for" "slept $SLEEPS times"; fi
}

test_the_wait_ends_at_the_first_look_that_succeeds() {
  reset
  if poll_until 5 succeeds_at 4 && [ "$LOOKS" -eq 4 ] && [ "$SLEEPS" -eq 3 ] && [ "$SLEPT" = 0.1 ]; then
    pass "the wait ends at the first look that succeeds, a tenth of a second apart"
  else fail "the wait ends at the first look that succeeds" "looks=$LOOKS sleeps=$SLEEPS of ${SLEPT}s"; fi
}

test_the_bound_is_given_in_full() {
  reset
  if poll_until 3 false; then fail "a wait past its bound fails" "it succeeded"
  elif [ "$SECONDS" -eq 4 ]; then pass "a wait fails once its whole bound has passed"
  else fail "a wait fails once its whole bound has passed" "at ${SECONDS}s on the clock, from 0"; fi
}

test_the_bound_is_the_clocks_not_a_count_of_looks() {
  reset
  # Each look takes two seconds.
  slow_look() { LOOKS=$((LOOKS + 1)); SECONDS=$((SECONDS + 2)); return 1; }
  if ! poll_until 5 slow_look && [ "$LOOKS" -eq 3 ]; then pass "a slow look does not stretch the bound"
  else fail "a slow look does not stretch the bound" "looked $LOOKS times"; fi
}

test_a_bound_of_nothing_looks_once() {
  reset
  if ! poll_until 0 succeeds_at 2 && [ "$LOOKS" -eq 1 ] && [ "$SLEEPS" -eq 0 ]; then
    pass "a bound of 0 looks once and never sleeps"
  else fail "a bound of 0 looks once and never sleeps" "looks=$LOOKS sleeps=$SLEEPS"; fi
}

test_the_look_runs_in_the_calling_shell_with_its_arguments() {
  reset
  FOUND=""
  leaves() { FOUND="$*"; }
  poll_until 1 leaves "one two" three
  if [ "$FOUND" = "one two three" ]; then pass "a look can leave what it found in a variable"
  else fail "a look can leave what it found in a variable" "found: $FOUND"; fi
}

for t in $(declare -F | awk '{print $3}' | grep '^test_'); do
  "$t"
done

harness_finish
