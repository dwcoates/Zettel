#!/usr/bin/env bash
# TEMPORARY forwarder for the reorganization that moved the scripts into tools/
# (an install older than the checkout layout runs it). Removed by one later landing
# (docs/developer/checkout-layout.md, "Forwarders").
exec "${BASH:-bash}" "$(dirname "${BASH_SOURCE[0]}")/../tools/build/build-frontend.sh" "$@"
