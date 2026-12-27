#!/usr/bin/env bash
# lib-owning-repository.sh — which repository a managed hook checks.
#
# An absolute core.hooksPath can be inherited by another repository (a nested
# fixture, a global setting), so a hook that judges this repository's rules asks
# first whose git runs it. The SHARED GIT DIRECTORY answers that, never the
# checkout: core.hooksPath names the main checkout's .githooks, and every agent
# session commits and pushes from a linked worktree, whose top is another
# directory. Comparing tops skipped every one of them.
#
# Sourced by .githooks/pre-commit and .githooks/pre-push from their own
# directory, so it is installed beside them wherever they are copied
# (requirements.json owning-repository-hook-lib). Git runs no hook of this name.
# .githooks/reference-transaction needs none of it: its switch and its run
# registry are both read from the repository whose git runs it.
# ZETTEL_MANAGED_HOOK: zettel-owning-repository

# common_git_dir DIR prints the absolute common git directory of the repository
# holding DIR, whatever repository git bound this hook's environment to.
common_git_dir() {
  local common
  common="$(env -u GIT_DIR -u GIT_WORK_TREE -u GIT_COMMON_DIR git -C "$1" rev-parse --git-common-dir)" || return
  [[ "$common" == /* ]] || common="$1/$common"
  (cd "$common" && pwd -P)
}

# exit_unless_owning_repository HOOK ends the hook, letting git go on, when the
# git running HOOK (its BASH_SOURCE) works in a repository other than the one
# HOOK belongs to: the one holding its .githooks directory, or the one whose
# hooks directory it was copied to. Every worktree of that repository is it. A
# repository that cannot be named refuses instead, since a skipped check looks
# like a passed one.
exit_unless_owning_repository() {
  local hook="${1##*/}" dir running owner
  dir="$(cd "$(dirname "$1")" && pwd -P)" || refuse_unnamed "$hook" "its own directory"
  running="$(git rev-parse --git-common-dir)" || refuse_unnamed "$hook" "the repository it runs in"
  running="$(cd "$running" && pwd -P)" || refuse_unnamed "$hook" "the repository it runs in"
  case "${dir##*/}" in
    .githooks) owner="$(common_git_dir "${dir%/*}")" || refuse_unnamed "$hook" "the repository holding $dir" ;;
    hooks) owner="${dir%/*}" ;;
    *) return 0 ;;
  esac
  [ "$running" = "$owner" ] || exit 0
}

# refuse_unnamed HOOK WHAT refuses, naming WHAT git could not find.
refuse_unnamed() {
  echo "[$1] REFUSED: could not find $2, so whether this hook checks it is unknown." >&2
  exit 1
}
