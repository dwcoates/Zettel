#!/usr/bin/env bash
# TEMPORARY forwarder for the reorganization that moved the scripts into tools/
# (the merge gate of a daemon already running names bin/test-all.sh). Removed by one later landing
# (docs/developer/checkout-layout.md, "Forwarders").

# Named as a test script, so it takes the background prologue as one.
[[ -n ${ZETTEL_BACKGROUND_PRIORITY:-} ]] || exec "$(dirname "${BASH_SOURCE[0]}")/../tools/test/background.sh" bash "${BASH_SOURCE[0]}" "$@"

exec "${BASH:-bash}" "$(dirname "${BASH_SOURCE[0]}")/../tools/test/test-all.sh" "$@"
