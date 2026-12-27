#!/usr/bin/env bash
# run.sh — driver for the zettel-install skill.
#
# Usage:
#   run.sh --check     report every requirement's status; changes nothing
#   run.sh --install   install every requirement that is missing or outdated
#   run.sh --verify    run the requirements test suites (after a manifest or runner fix)
#   run.sh --finish    read the shell's environment and the added packages (bin/zettel-emacs-refresh), then check again
#
# Exit codes:
#   --check, --install: 0 every required requirement is met
#                       1 at least one required requirement is unmet (the report says which and why)
#                       2 the requirements could not be read (the report says why)
#   --verify:           0 every suite passed, 1 a suite failed
#   --finish:           0 refreshed and every requirement is met, 1 a requirement is unmet,
#                       2 zettel-emacs-refresh failed
#   any verb:           2 usage error

set -uo pipefail

SKILL_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)"
MODULE_DIR="$(cd "$SKILL_DIR/../.." && pwd -P)"
RUNNER="$MODULE_DIR/tools/install/requirements.sh"

die() { echo "▶ ERROR: $*" >&2; exit 2; }
log() { echo "▶ $*"; }

usage() { sed -n '4,8p' "${BASH_SOURCE[0]}" | sed 's/^# \{0,1\}//' >&2; }

case "${1:-}" in
  --check)
    log "checking every requirement"
    "$RUNNER" check
    ;;
  --install)
    log "installing every missing or outdated requirement"
    "$RUNNER" install
    ;;
  --verify)
    log "running the requirements test suites"
    status=0
    bash "$MODULE_DIR/tools/install/test-requirements.sh" || status=1
    bash "$MODULE_DIR/tools/install/test-requirements-manifests.sh" || status=1
    bash "$MODULE_DIR/tools/install/test-zettel-install.sh" || status=1
    exit "$status"
    ;;
  --finish)
    log "refreshing Zettel Emacs"
    "$MODULE_DIR/bin/zettel-emacs-refresh" || die "zettel-emacs-refresh failed"
    log "checking every requirement"
    "$RUNNER" check
    ;;
  *)
    usage
    exit 2
    ;;
esac
