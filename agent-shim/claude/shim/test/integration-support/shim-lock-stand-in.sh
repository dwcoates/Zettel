#!/bin/sh
# A stand-in for agent-shim/shim-lock, speaking its protocol
# (`--inherited PATH`, the shim's open lock file as descriptor 3): it answers
# the one `locked` line and exits, leaving the lock with the shim.
#
# IT TAKES NO KERNEL LOCK. The suite's cases that are about the lock itself,
# its contention and who owns it, run the REAL holder (SHIM_LOCK_BINARY); every
# other case only needs a session to start, and the real holder there would be
# a second Zettel system inside the shim's integration suite (AGENTS.md,
# "A system's integration tests run that system alone").
set -e
[ "$1" = --inherited ]
echo locked
