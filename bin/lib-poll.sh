#!/usr/bin/env bash

# lib-poll.sh — the ONE way a script waits for something no event tells it of:
# a process that is not its child leaving, a service manager letting go of a
# label, a socket appearing. Sourced, never run.
#
# It looks every tenth of a second, so the wait ends when the thing happens and
# not at the next whole second, which a person sits through as well as a test.
# The bound is measured on the clock and not by counting looks, so a slow look
# (an emacsclient against a busy Emacs) does not stretch it.

# poll_until SECONDS CMD...: run CMD until it succeeds. Returns 1, with CMD
# still failing, once SECONDS have passed in full (within the second after), and
# at the first failure when SECONDS is 0. CMD runs in the calling shell, so it
# can leave what it found in a variable, or end the script.
poll_until() {
    local seconds="$1" began="$SECONDS"
    shift
    until "$@"; do
        [ "$seconds" -gt 0 ] && [ "$((SECONDS - began))" -le "$seconds" ] || return 1
        sleep 0.1
    done
}
