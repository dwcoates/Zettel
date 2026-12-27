#!/usr/bin/env bash
# TEMPORARY forwarder for the reorganization that moved the scripts into tools/
# (a daemon already running looks for it beside the test script). Removed by one later landing
# (docs/developer/checkout-layout.md, "Forwarders").
exec "${BASH:-bash}" "$(dirname "${BASH_SOURCE[0]}")/../tools/test/with-cpu-load.sh" "$@"
