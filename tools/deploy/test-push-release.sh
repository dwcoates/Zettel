#!/usr/bin/env bash
# test-push-release.sh — hermetic tests for tools/deploy/push-release.sh.
#
# Each fixture is a throwaway repository whose master carries commits and
# version labels, with the checked-in pre-push hook installed, so every push
# the script makes passes through the same hook a real push does. The remote is
# the fake's ref store, read back with `git ls-remote origin`.
#
# NO REAL GIT (owner rule: no test of any form runs real git). The fixtures are
# tools/test/fake-git.sh repositories, and the fake is the only `git` on PATH.

# Tests run only at background priority: re-exec once through tools/test/background.sh.
[[ -n ${ZETTEL_BACKGROUND_PRIORITY:-} ]] || exec "$(dirname "${BASH_SOURCE[0]}")/../test/background.sh" bash "${BASH_SOURCE[0]}" "$@"

set -euo pipefail
# shellcheck source=/dev/null
. "$(dirname "${BASH_SOURCE[0]}")/../lib/lib-grep-in.sh"
# shellcheck source=/dev/null
. "$(dirname "${BASH_SOURCE[0]}")/../lib/lib-fake-git-fixture.sh"
clear_live_git_bindings
# The harness may itself run in an agent session: each case states its own.
unset ZETTEL_WORKSPACE_DIR ZETTEL_OWNED ZETTEL_PUSH_ASKED_FOR

THIS_DIR="$(cd "$(dirname "$0")" && pwd)"
SCRIPT="$THIS_DIR/push-release.sh"
# shellcheck source=../lib/lib-harness-report.sh
. "$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)/../lib/lib-harness-report.sh"

TMP="$(mktemp -d "${TMPDIR:-/tmp}/zettel-push-release-test.XXXXXX")"
trap 'rm -rf "$TMP"' EXIT

# The only `git` any fixture, the script or the hook can reach.
FAKE_BIN="$TMP/bin"
mkdir -p "$FAKE_BIN"
"$THIS_DIR/../test/fake-git.sh" --install "$FAKE_BIN/git"
export PATH="$FAKE_BIN:$PATH"

# mkrepo — a fake repository with two commits on master and the pre-push hook
# installed. FIRST and SECOND hold the commits' ids; SECOND is master's tip.
mkrepo() {
  two_commit_repo "$TMP" pre-push
  REPO="$FIXTURE_REPO" FIRST="$FIXTURE_FIRST" SECOND="$FIXTURE_SECOND"
}

label() { git -C "$REPO" tag "$1" "$2"; }

# at_a_terminal CMD... — run CMD with a new pseudo-terminal on stdin, as the
# user's own terminal gives it.
at_a_terminal() {
  python3 -c 'import os, subprocess, sys
_, terminal = os.openpty()
sys.exit(subprocess.run(sys.argv[1:], stdin=terminal).returncode)' "$@"
}

# run_release CMD... — run CMD from the fixture. RUN_RC and RUN_OUT hold its
# outcome.
run_release() {
  set +e
  RUN_OUT="$(cd "$REPO" && "$@" 2>&1)"
  RUN_RC=$?
  set -e
}

# release — the user running the script at their terminal.
release() { run_release at_a_terminal "$SCRIPT"; }

# tagged_repo — a fixture whose master tip carries one version label.
tagged_repo() {
  mkrepo
  label 0.2.0 "$SECOND"
}

# expect_pushed NAME — the script succeeded and origin holds master and its tag.
expect_pushed() {
  local name="$1" want
  want="$(printf '%s\trefs/heads/master\n%s\trefs/tags/release-0.2.0' "$SECOND" "$SECOND")"
  if [ "$RUN_RC" -eq 0 ] && [ "$(remote)" = "$want" ]; then
    pass "$name"
  else
    fail "$name" "exit=$RUN_RC" "$RUN_OUT" "origin holds: $(remote)"
  fi
}

# expect_untouched NAME WHY — refused as above, and no release tag was made.
expect_untouched() {
  expect_refused "$1" "$2"
  if [ -z "$(local_tag release-0.2.0)" ]; then
    pass "$1: no release tag is made"
  else
    fail "$1: no release tag is made"
  fi
}

remote() { git -C "$REPO" ls-remote origin; }
local_tag() { git -C "$REPO" rev-parse --verify --quiet "refs/tags/$1" || true; }

# expect_refused NAME WHY — the script failed naming WHY, and origin holds nothing.
expect_refused() {
  local name="$1" why="$2" held
  held="$(remote)"
  if [ "$RUN_RC" -eq 1 ] && grep_in "$RUN_OUT" -qF "[push-release] $why" && [ -z "$held" ]; then
    pass "$name"
  else
    fail "$name" "exit=$RUN_RC" "$RUN_OUT" "origin holds: $held"
  fi
}

test_master_and_its_release_tag_go_together() {
  mkrepo
  label 0.1.0 "$FIRST"
  label 0.2.0 "$SECOND"
  release
  local want
  want="$(printf '%s\trefs/heads/master\n%s\trefs/tags/release-0.2.0' "$SECOND" "$SECOND")"
  if [ "$RUN_RC" -eq 0 ] && [ "$(remote)" = "$want" ] &&
    [ "$(local_tag release-0.2.0)" = "$SECOND" ] &&
    grep_in "$RUN_OUT" -qF "pushed master at 0.2.0 ($SECOND) to origin as release-0.2.0"; then
    pass "master's tip is tagged release-<its version> and both reach origin"
  else
    fail "master's tip is tagged release-<its version> and both reach origin" "exit=$RUN_RC" "$RUN_OUT" "origin holds: $(remote)"
  fi
}

test_an_existing_release_tag_at_the_tip_is_reused() {
  mkrepo
  label 0.2.0 "$SECOND"
  label release-0.2.0 "$SECOND"
  release
  if [ "$RUN_RC" -eq 0 ] && grep_in "$(remote)" -qF "$SECOND	refs/tags/release-0.2.0"; then
    pass "a release tag already at master's tip is pushed as it is"
  else
    fail "a release tag already at master's tip is pushed as it is" "exit=$RUN_RC" "$RUN_OUT"
  fi
}

test_an_unlabelled_tip_is_refused_and_tags_nothing() {
  mkrepo
  label 0.1.0 "$FIRST"
  release
  expect_refused "master's tip without a version label is refused" "master's tip $SECOND has no single version label"
  if [ -z "$(local_tag release-0.1.0)" ]; then
    pass "a refused tip leaves no release tag behind"
  else
    fail "a refused tip leaves no release tag behind"
  fi
}

test_a_tip_with_two_labels_is_refused() {
  mkrepo
  label 0.2.0 "$SECOND"
  label 0.3.0 "$SECOND"
  release
  expect_refused "master's tip with two version labels is refused" "master's tip $SECOND has no single version label"
}

test_a_release_tag_at_another_commit_is_refused() {
  mkrepo
  label 0.2.0 "$SECOND"
  label release-0.2.0 "$FIRST"
  release
  expect_refused "a release tag already naming another commit is refused" "release-0.2.0 already names $FIRST, not master's tip $SECOND"
}

test_a_repository_without_master_is_refused() {
  mkrepo
  echo feature >"$REPO/.fakegit/branch"
  release
  expect_refused "a repository without a master branch is refused" "this repository has no master branch"
}

test_a_refused_push_reaches_origin_with_neither() {
  mkrepo
  label 0.2.0 "$SECOND"
  printf '#!/usr/bin/env bash\necho "[pre-push] REFUSED by the fixture" >&2\nexit 1\n' >"$REPO/.fakegit/hooks/pre-push"
  release
  expect_refused "a push the remote side refuses is reported, with origin taking neither ref" "pushing master and release-0.2.0 to origin failed; origin took neither"
}

test_an_agent_session_without_the_statement_is_refused() {
  local marker
  for marker in ZETTEL_WORKSPACE_DIR ZETTEL_OWNED; do
    tagged_repo
    run_release at_a_terminal env "$marker=x" "$SCRIPT"
    expect_untouched "an agent session ($marker) is refused without --user-asked, terminal or not" "REFUSED: this is a Zettel agent session."
    if grep_in "$RUN_OUT" -qF "only when the user explicitly requests it in the current conversation"; then
      pass "the refusal to $marker quotes the rule"
    else
      fail "the refusal to $marker quotes the rule" "$RUN_OUT"
    fi
  done
}

test_an_agent_session_with_the_statement_pushes() {
  tagged_repo
  run_release env ZETTEL_OWNED=1 ZETTEL_WORKSPACE_DIR="$REPO" "$SCRIPT" --user-asked </dev/null
  expect_pushed "an agent session that states the user asked pushes, past the pre-push hook"
}

test_an_inherited_statement_states_nothing() {
  tagged_repo
  run_release env ZETTEL_OWNED=1 ZETTEL_PUSH_ASKED_FOR="$SECOND" "$SCRIPT" </dev/null
  expect_untouched "a statement in the environment is no flag" "REFUSED: this is a Zettel agent session."
}

test_a_run_with_no_terminal_and_no_statement_is_refused() {
  tagged_repo
  run_release bash "$SCRIPT" </dev/null
  expect_untouched "a daemon's drain, a hook or a schedule pushes nothing" "REFUSED: no one is at a terminal"
}

test_the_emacs_command_pushes() {
  tagged_repo
  run_release "$SCRIPT" --user-asked </dev/null
  expect_pushed "the Emacs command, which states the user asked and has no terminal, pushes"
}

test_an_unknown_argument_is_refused() {
  tagged_repo
  run_release at_a_terminal "$SCRIPT" --user-ask
  expect_untouched "an unknown argument is refused" "usage: push-release.sh [--user-asked]"
}

echo "test-push-release.sh"
for t in $(declare -F | awk '{print $3}' | grep '^test_'); do
  "$t"
done
harness_finish
