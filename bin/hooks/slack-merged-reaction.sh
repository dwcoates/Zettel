#!/usr/bin/env bash
# TEMPORARY forwarder for the reorganization that moved the scripts into tools/
# (the default hook a daemon already running compiled in). Removed by one later landing
# (docs/developer/checkout-layout.md, "Forwarders").
exec "${BASH:-bash}" "$(dirname "${BASH_SOURCE[0]}")/../../tools/deploy/hooks/slack-merged-reaction.sh" "$@"
