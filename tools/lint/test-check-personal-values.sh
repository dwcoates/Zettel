#!/usr/bin/env bash
# Hermetic fixture tests for tools/lint/check-personal-values.mjs.
#
# Every case builds its own tree in a mktemp directory, runs the check against
# it with HOME pointed at a fake home of its own (so the "personal values" are
# the fixture's, never the developer's), and asserts the exit status and the
# file:line it names. No git is run. The check is run over the module's own
# files by src/daemon/reposcans/checkoutscans (TestNoSourceCarriesAPersonalValue),
# which is the gate that keeps every personal value out of Zettel.

# Tests run only at background priority: re-exec once through tools/test/background.sh.
[[ -n ${ZETTEL_BACKGROUND_PRIORITY:-} ]] || exec "$(dirname "${BASH_SOURCE[0]}")/../test/background.sh" bash "${BASH_SOURCE[0]}" "$@"

set -euo pipefail

THIS_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)"
CHECK="$THIS_DIR/check-personal-values.mjs"
TMP="$(mktemp -d "${TMPDIR:-/tmp}/zettel-check-personal-values-test.XXXXXX")"
TMP="$(cd "$TMP" && pwd -P)"
trap 'rm -rf "$TMP"' EXIT
FAKE_HOME="$TMP/home-ann"
mkdir -p "$FAKE_HOME"
# Fake account and organization UUIDs: no real account's.
FAKE_ACCOUNT_ID=11111111-2222-4333-8444-555555555555
FAKE_ORG_ID=aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee
printf '{"oauthAccount":{"emailAddress":"ann@host.test","accountUuid":"%s","organizationUuid":"%s"}}' \
    "$FAKE_ACCOUNT_ID" "$FAKE_ORG_ID" >"$FAKE_HOME/.claude.json"
# shellcheck source=../lib/lib-harness-report.sh
. "$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)/../lib/lib-harness-report.sh"


# file writes one fixture file under a case's tree. Its body is the third
# argument.
file() { # CASE-NAME REL-PATH BODY
    local p="$TMP/$1/$2"
    mkdir -p "$(dirname "$p")"
    printf '%s\n' "$3" >"$p"
}

# act runs the check against one case's tree under the fake home, with any
# extra environment given, capturing its exit status and both output streams.
act() { # CASE-NAME [VAR=VALUE...]
    local c=$1
    shift
    act_with "$c" "$@" -- "$TMP/$c"
}

# act_with is act with the check's own arguments, all of them, after "--".
act_with() { # CASE-NAME [VAR=VALUE...] -- ARG...
    local c=$1 vars=()
    shift
    while [ "$1" != -- ]; do vars+=("$1"); shift; done
    shift
    set +e
    env -u CAPTURE_PERSONAL_NAMES -u CAPTURE_PERSONAL_EMAILS HOME="$FAKE_HOME" ${vars[@]+"${vars[@]}"} \
        node "$CHECK" "$@" >"$TMP/$c.stdout" 2>"$TMP/$c.stderr"
    RUN_RC=$?
    set -e
}

report() { # DESCRIPTION CASE-NAME OK
    if [ "$3" = 1 ]; then
        pass "$1"
    else
        fail "$1"
        printf '  exit: %s\n  stdout:\n%s\n  stderr:\n%s\n' "$RUN_RC" \
            "$(cat "$TMP/$2.stdout")" "$(cat "$TMP/$2.stderr")" >&2
    fi
}

test_clean_tree_passes() {
    local c=clean ok=0
    file $c src/a.go 'package a // no one is named here'
    act $c
    [ "$RUN_RC" -eq 0 ] && grep -q 'files clean' "$TMP/$c.stdout" && ok=1
    report "a tree naming no one passes" $c $ok
}

test_home_path_fails_naming_the_line() {
    local c=home ok=0
    file $c src/a.go "package a
const p = \"$FAKE_HOME/.config\""
    act $c
    [ "$RUN_RC" -eq 1 ] && grep -q 'src/a.go:2' "$TMP/$c.stderr" && ok=1
    report "the home directory fails, naming file:line" $c $ok
}

test_home_slug_in_a_path_fails() {
    local c=slug ok=0 slug
    slug="$(printf '%s' "$FAKE_HOME" | sed 's/[^A-Za-z0-9]/-/g')"
    file $c "projects/$slug-proj/s.jsonl" '{}'
    act $c
    [ "$RUN_RC" -eq 1 ] && grep -q 'the path names a personal value' "$TMP/$c.stderr" && ok=1
    report "a path holding the home's slug fails" $c $ok
}

test_account_email_fails() {
    local c=email ok=0
    file $c a.md 'mail ANN@host.test about it'
    act $c
    [ "$RUN_RC" -eq 1 ] && grep -q 'a.md:1' "$TMP/$c.stderr" && ok=1
    report "an account email signed in under the home fails, in any case" $c $ok
}

test_account_uuid_fails() {
    local c=account-uuid ok=0
    file $c a.json "{\"accountUuid\":\"$FAKE_ACCOUNT_ID\"}"
    act $c
    [ "$RUN_RC" -eq 1 ] && grep -q 'a.json:1' "$TMP/$c.stderr" && ok=1
    report "an account UUID signed in under the home fails" $c $ok
}

test_organization_uuid_fails() {
    local c=org-uuid ok=0
    file $c a.json "{\"organizationUuid\":\"$FAKE_ORG_ID\"}"
    act $c
    [ "$RUN_RC" -eq 1 ] && grep -q 'a.json:1' "$TMP/$c.stderr" && ok=1
    report "an organization UUID signed in under the home fails" $c $ok
}

# base64_at prints base64 of the organization UUID's bytes, ALIGN bytes past a
# 3-byte group's start, between other bytes: how a thinking signature holds it.
base64_at() { # ALIGN
    printf 'xxx%s%s-tail' "$(printf '%*s' "$1" '' | tr ' ' y)" "$FAKE_ORG_ID" | base64 | tr -d '\n'
}

test_base64_organization_uuid_fails_at_every_alignment() {
    local align
    for align in 0 1 2; do
        local c=org-b64-$align ok=0
        file $c s.jsonl "{\"signature\":\"$(base64_at "$align")\"}"
        act $c
        [ "$RUN_RC" -eq 1 ] && grep -q 's.jsonl:1' "$TMP/$c.stderr" && ok=1
        report "an organization UUID base64-encoded at byte alignment $align fails" $c $ok
    done
}

test_names_are_opt_in() {
    local c=names ok=0 unset_rc
    file $c a.md 'Annabel asked Ann'
    act $c
    unset_rc=$RUN_RC
    act $c CAPTURE_PERSONAL_NAMES=Ann
    [ "$unset_rc" -eq 0 ] && [ "$RUN_RC" -eq 1 ] && grep -q 'a.md:1' "$TMP/$c.stderr" && ok=1
    report "a name fails only once \$CAPTURE_PERSONAL_NAMES lists it" $c $ok
}

test_docs_are_checked() {
    local c=docs ok=0
    file $c docs/reports/old.md "$FAKE_HOME"
    act $c
    [ "$RUN_RC" -eq 1 ] && grep -q 'docs/reports/old.md:1' "$TMP/$c.stderr" && ok=1
    report "a dated report under docs/ is checked like any other file" $c $ok
}

# The values of a stranger, which this machine's accounts say nothing about.
# They are put together here, so this file holds none itself.
test_anyones_values_fail_on_every_machine() {
    local row name value at=@ u=/Users/ h=/home/ s=.slack.com
    for row in "home-macos ${u}jsmith/code" "home-linux ${h}jsmith" "mail jane.smith${at}corp.io" "slack bigcorp${s}/archives/C1"; do
        name="${row%% *}"; value="${row#* }"
        local c=public-$name ok=0
        file "$c" src/a.go "package a
// see $value"
        act "$c"
        [ "$RUN_RC" -eq 1 ] && grep -q "src/a.go:2: .* is no fixture's" "$TMP/$c.stderr" && ok=1
        report "a stranger's value fails on every machine: $name" "$c" $ok
    done
}

test_made_up_values_pass() {
    local c=fixtures ok=0
    file $c a.md 'see /Users/ada/code, /home/dev., x/home/page, ~/home/page
write work@example.com, a@b.test, git@github.com:acme/x, noreply@anthropic.com, a_test@b.go
open https://acme.slack.com/archives/C1'
    file $c web/package-lock.json "{\"deprecated\": \"write jane.smith""@corp.io\"}"
    act $c
    [ "$RUN_RC" -eq 0 ] && ok=1
    report "the made-up people, addresses and workspaces of fixtures pass, and a lockfile's notices do" $c $ok
}

test_build_caches_are_skipped() {
    local c=caches ok=0
    file $c src/webapp/.vite-cache/vitest-modules/abc "$FAKE_HOME/src/webapp/src/a.ts"
    file $c src/webapp/.typecheck-cache/tsbuildinfo "$FAKE_HOME"
    file $c src/webapp/.lint-cache/state.json "$FAKE_HOME"
    act $c
    [ "$RUN_RC" -eq 0 ] && ok=1
    report "vite's caches and the typecheck's and lint's state are skipped" $c $ok
}

test_build_output_is_skipped() {
    local c=build ok=0
    file $c src/launcher/.build/debug/output-file-map.json "$FAKE_HOME"
    act $c
    [ "$RUN_RC" -eq 0 ] && ok=1
    report "SwiftPM's .build output is skipped" $c $ok
}

test_session_state_is_skipped() {
    local c=session ok=0
    file $c .claude/emacs/daemon.log "$FAKE_HOME"
    file $c .claude/worktrees/w/a.md "$FAKE_HOME"
    act $c
    [ "$RUN_RC" -eq 0 ] && ok=1
    report "a session's state under .claude is skipped" $c $ok
}

test_the_merge_queues_failing_tests_file_is_skipped() {
    local c=mergefile ok=0
    file $c .zettel-merge-failing-tests "run all: zettel test run -harness '$FAKE_HOME/bin/test-x.sh'"
    act $c
    [ "$RUN_RC" -eq 0 ] && ok=1
    report "the merge queue's list of failing tests is skipped" $c $ok
}

test_a_failing_tests_file_below_the_root_is_checked() {
    local c=mergefile-nested ok=0
    file $c docs/.zettel-merge-failing-tests "$FAKE_HOME"
    act $c
    [ "$RUN_RC" -eq 1 ] && grep -q 'docs/.zettel-merge-failing-tests:1' "$TMP/$c.stderr" && ok=1
    report "a file of that name below the root is checked" $c $ok
}

test_a_worktrees_git_file_is_skipped() {
    local c=gitfile ok=0
    file $c .git "gitdir: $FAKE_HOME/repo/.git/worktrees/w"
    act $c
    [ "$RUN_RC" -eq 0 ] && ok=1
    report "the .git file of a linked worktree is skipped" $c $ok
}

test_claude_settings_are_checked() {
    local c=settings ok=0
    file $c .claude/settings.json "$FAKE_HOME"
    act $c
    [ "$RUN_RC" -eq 1 ] && ok=1
    report "a tracked file under .claude is checked" $c $ok
}

test_lineage_root_line_is_skipped() {
    local c=lineage ok=0
    file $c skills/x/SKILL.md '---
lineage_root: user.ann.skills.x
---'
    act $c CAPTURE_PERSONAL_NAMES=ann
    [ "$RUN_RC" -eq 0 ] && ok=1
    report "a skill's lineage_root line is skipped" $c $ok
}

# The repository scan's way in: the files git holds, one a line.

test_a_list_is_read_and_nothing_else() {
    local c=listed ok=0
    file $c src/listed.md "$FAKE_HOME"
    file $c src/unlisted.md "$FAKE_HOME"
    printf 'src/listed.md\n' >"$TMP/$c.list"
    act_with $c -- --files-from "$TMP/$c.list" "$TMP/$c"
    [ "$RUN_RC" -eq 1 ] && grep -q 'src/listed.md:1' "$TMP/$c.stderr" && ! grep -q unlisted "$TMP/$c.stderr" && ok=1
    report "a list's files are read, and no other" $c $ok
}

test_a_listed_file_that_is_skipped_stays_skipped() {
    local c=listed-skip ok=0
    file $c src/webapp/dist/a.js "$FAKE_HOME"
    file $c .claude/emacs/daemon.log "$FAKE_HOME"
    file $c a.md 'no one'
    printf 'src/webapp/dist/a.js\n.claude/emacs/daemon.log\na.md\n' >"$TMP/$c.list"
    act_with $c -- --files-from "$TMP/$c.list" "$TMP/$c"
    [ "$RUN_RC" -eq 0 ] && grep -q '1 files clean' "$TMP/$c.stdout" && ok=1
    report "a list naming skipped paths reads none of them" $c $ok
}

test_a_list_naming_nothing_is_a_usage_error() {
    local c=listed-empty ok=0
    file $c a.md 'no one'
    printf '\n' >"$TMP/$c.list"
    act_with $c -- --files-from "$TMP/$c.list" "$TMP/$c"
    [ "$RUN_RC" -eq 2 ] && grep -q 'names no file to read' "$TMP/$c.stderr" && ok=1
    report "a list naming nothing never reads as a clean tree" $c $ok
}

test_a_listed_file_that_is_gone_fails() {
    local c=listed-gone ok=0
    file $c a.md 'no one'
    printf 'a.md\ngone.md\n' >"$TMP/$c.list"
    act_with $c -- --files-from "$TMP/$c.list" "$TMP/$c"
    [ "$RUN_RC" -ne 0 ] && grep -q 'gone.md' "$TMP/$c.stderr" && ok=1
    report "a listed file that is gone fails the check" $c $ok
}

test_wrong_arguments_are_refused() {
    local c=args ok row
    mkdir -p "$TMP/$c"
    while IFS='|' read -r row want; do
        ok=0
        # shellcheck disable=SC2086 # the row's words are the arguments
        act_with $c -- $row
        [ "$RUN_RC" -eq 2 ] && grep -qF -- "$want" "$TMP/$c.stderr" && ok=1
        report "refused: $row" $c $ok
    done <<'ROWS'
--files-from|--files-from names no list
--no-such-option|unknown option --no-such-option
--host-digest x|--host-digest takes no other argument
a b|at most one argument
ROWS
}

# The digest testrun keys the repository scan on.

test_the_host_digest_moves_with_each_value() {
    local c=digest ok=0 first second name email
    mkdir -p "$TMP/$c"
    act_with $c -- --host-digest; first="$(cat "$TMP/$c.stdout")"
    act_with $c -- --host-digest; second="$(cat "$TMP/$c.stdout")"
    act_with $c CAPTURE_PERSONAL_NAMES=Ann -- --host-digest; name="$(cat "$TMP/$c.stdout")"
    act_with $c CAPTURE_PERSONAL_EMAILS=bo@host.test -- --host-digest; email="$(cat "$TMP/$c.stdout")"
    [ "$RUN_RC" -eq 0 ] && [ "${#first}" -eq 64 ] && [ "$first" = "$second" ] \
        && [ "$name" != "$first" ] && [ "$email" != "$first" ] && [ "$email" != "$name" ] && ok=1
    report "the host digest stands while the values do, and moves with a name or an email" $c $ok
}

test_the_host_digest_moves_with_the_account() {
    local c=digest-account ok=0 other first
    mkdir -p "$TMP/$c"
    other="$TMP/home-bo"
    mkdir -p "$other"
    sed 's/11111111/22222222/' "$FAKE_HOME/.claude.json" >"$other/.claude.json"
    act_with $c HOME="$other" -- --host-digest; first="$(cat "$TMP/$c.stdout")"
    cp "$FAKE_HOME/.claude.json" "$other/.claude.json"
    act_with $c HOME="$other" -- --host-digest
    [ "$RUN_RC" -eq 0 ] && [ "$(cat "$TMP/$c.stdout")" != "$first" ] && ok=1
    report "the host digest moves when another account is signed in" $c $ok
}

# The shapes are looked for only on lines holding one of their literals.

test_a_fault_on_a_last_line_without_a_newline_fails() {
    local c=last-line ok=0
    mkdir -p "$TMP/$c"
    printf 'first\n%s/jsmith/code' /Users >"$TMP/$c/a.md"
    act $c
    [ "$RUN_RC" -eq 1 ] && grep -q 'a.md:2' "$TMP/$c.stderr" && ok=1
    report "a value on a last line with no newline fails" $c $ok
}

test_a_fault_after_a_made_up_value_fails() {
    local c=second-hit ok=0
    mkdir -p "$TMP/$c"
    printf '%s/ada\n%s/jsmith\n' /Users /Users >"$TMP/$c/a.md"
    act $c
    [ "$RUN_RC" -eq 1 ] && grep -q 'a.md:2' "$TMP/$c.stderr" && ok=1
    report "a value after a made-up one of the same shape fails" $c $ok
}

test_an_upper_case_slack_host_fails() {
    local c=slack-case ok=0
    file $c a.md "see BigCorp"".Slack.COM/archives"
    act $c
    [ "$RUN_RC" -eq 1 ] && grep -q 'a.md:1' "$TMP/$c.stderr" && ok=1
    report "a Slack host fails in any case" $c $ok
}

test_clean_tree_passes
test_a_list_is_read_and_nothing_else
test_a_listed_file_that_is_skipped_stays_skipped
test_a_list_naming_nothing_is_a_usage_error
test_a_listed_file_that_is_gone_fails
test_wrong_arguments_are_refused
test_the_host_digest_moves_with_each_value
test_the_host_digest_moves_with_the_account
test_a_fault_on_a_last_line_without_a_newline_fails
test_a_fault_after_a_made_up_value_fails
test_an_upper_case_slack_host_fails
test_home_path_fails_naming_the_line
test_home_slug_in_a_path_fails
test_account_email_fails
test_account_uuid_fails
test_organization_uuid_fails
test_base64_organization_uuid_fails_at_every_alignment
test_names_are_opt_in
test_docs_are_checked
test_anyones_values_fail_on_every_machine
test_made_up_values_pass
test_build_caches_are_skipped
test_session_state_is_skipped
test_the_merge_queues_failing_tests_file_is_skipped
test_a_failing_tests_file_below_the_root_is_checked
test_a_worktrees_git_file_is_skipped
test_claude_settings_are_checked
test_lineage_root_line_is_skipped
test_build_output_is_skipped

harness_finish
