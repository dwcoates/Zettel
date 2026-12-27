#!/usr/bin/env bash
# push-release.sh — push master to origin as a release.
#
# Every push of master publishes the version the merge queue landed there, and
# origin records it as the lightweight tag release-<version> on the pushed
# commit. This tags master's tip release-<its version label> (the label is the
# queue's annotated version tag, e.g. 0.97.5) and pushes master and that tag in
# ONE atomic push, so origin takes both or neither.
#
# The pre-push hook (.githooks/pre-push) refuses any master push that lacks its
# release tag, and supplies version_label, the one label lookup both share.
#
#   push-release.sh [--user-asked]     run from any worktree of the repository
#
# A RELEASE IS PUSHED ONLY WHEN THE USER ASKS (AGENTS.md, "A release is pushed
# only when the user asks for it"), and nothing runs this script on its own. It
# pushes when the user runs it at their terminal, or with --user-asked, the
# caller's statement that the user asked for this push (the Emacs command
# `zettel-workspace-push-release' states it). Refused without the flag:
#   - a Zettel agent session, at a terminal or not;
#   - a caller with no terminal on stdin: a daemon, a hook or a schedule. A
#     daemon built before 2026-12-27 still runs this script when its merge
#     queue drains, and is refused here.
#
# Exit status: 0 pushed; 1 refused (as above, master's tip has no single version
# label, release-<version> already names another commit, or the push failed).
set -euo pipefail

HOOK="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)/.githooks/pre-push"
# shellcheck source=/dev/null
. "$HOOK"

readonly REMOTE="origin"

die() {
  echo "[push-release] $*" >&2
  exit 1
}

asked=""
case "$#:${1:-}" in
  0:) ;;
  1:--user-asked) asked=1 ;;
  *) die "usage: push-release.sh [--user-asked]" ;;
esac

# The statement is this run's alone: one inherited from a caller's environment
# states nothing.
unset ZETTEL_PUSH_ASKED_FOR
if [ -z "$asked" ]; then
  if agent_session; then
    die "REFUSED: this is a Zettel agent session. $RELEASE_RULE Only when the user asked for this push in the current conversation, run: tools/deploy/push-release.sh --user-asked"
  fi
  [ -t 0 ] || die "REFUSED: no one is at a terminal and no --user-asked was given. $RELEASE_RULE"
fi

sha="$(git rev-parse --verify --quiet refs/heads/master)" || die "this repository has no master branch"
version="$(version_label "$sha")" || die "master's tip $sha has no single version label; land it through the merge queue"
tag="release-$version"

if existing="$(git rev-parse --verify --quiet "refs/tags/$tag")"; then
  [ "$existing" = "$sha" ] || die "$tag already names $existing, not master's tip $sha"
else
  git tag "$tag" "$sha"
fi

ZETTEL_PUSH_ASKED_FOR="${asked:+$sha}" git push --atomic "$REMOTE" "refs/heads/master:refs/heads/master" "refs/tags/$tag:refs/tags/$tag" ||
  die "pushing master and $tag to $REMOTE failed; $REMOTE took neither"
echo "[push-release] pushed master at $version ($sha) to $REMOTE as $tag"
