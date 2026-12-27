#!/usr/bin/env bash
# Hermetic tests for tools/lib/lib-home.sh, asserted against src/proto/vocab/home.json,
# the contract every runtime's resolver shares. The scan that keeps every
# default path in those resolvers reads the whole checkout, so it is a
# repository scan (src/daemon/reposcans/checkoutscans, homepaths_test.go).

# shellcheck disable=SC2329
# SC2329: the tests are found and run by name (declare -F), so shellcheck sees
# no caller for them or their helpers.

# Tests run only at background priority: re-exec once through tools/test/background.sh.
[[ -n ${ZETTEL_BACKGROUND_PRIORITY:-} ]] || exec "$(dirname "${BASH_SOURCE[0]}")/../test/background.sh" bash "${BASH_SOURCE[0]}" "$@"

set -euo pipefail

THIS_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)"
MODULE_DIR="$(cd "$THIS_DIR/../.." && pwd -P)"
CONTRACT="$MODULE_DIR/src/proto/vocab/home.json"

# shellcheck source=lib-home.sh
. "$THIS_DIR/lib-home.sh"
# shellcheck source=lib-harness-report.sh
. "$THIS_DIR/lib-harness-report.sh"

# as_case CASE FUNCTION: FUNCTION's answer in the world the contract's CASE
# (its JSON) names.
as_case() {
    (
        ZETTEL_SERVICE_PLATFORM="$(jq -r .platform <<<"$1")"
        HOME="$(jq -r .user_home <<<"$1")"
        ZETTEL_HOME="$(jq -r .env <<<"$1")"
        unset ZETTEL_STATE_DIR
        "${@:2}"
    )
}

test_every_case_of_the_contract_resolves_or_is_refused() {
    local item name got rc want
    while IFS= read -r item; do
        name="$(jq -r .name <<<"$item")"
        rc=0
        got="$(as_case "$item" zettel_home 2>/dev/null)" || rc=$?
        if [ "$(jq -r '.refused // false' <<<"$item")" = true ]; then
            if [ "$rc" -ne 0 ] && [ -z "$got" ]; then pass "home: $name"; else fail "home: $name" "exit $rc: $got"; fi
            continue
        fi
        want="$(jq -r .home <<<"$item")"
        if [ "$rc" -eq 0 ] && [ "$got" = "$want" ]; then pass "home: $name"; else fail "home: $name" "exit $rc: $got" "want $want"; fi
        got="$(as_case "$item" zettel_label_suffix)"
        want="$(jq -r .label_suffix <<<"$item")"
        [ "$(as_case "$item" zettel_app /Applications/E.app)" = "$(jq -r .app <<<"$item")" ] || got="app $(as_case "$item" zettel_app /Applications/E.app)"
        [ "$(as_case "$item" zettel_metrics_port)" = "$(jq -r .metrics_port <<<"$item")" ] || got="port $(as_case "$item" zettel_metrics_port)"
        if [ "$got" = "$want" ]; then pass "label suffix: $name"; else fail "label suffix: $name" "$got" "want $want"; fi
        got="$(as_case "$item" zettel_state_dir)"
        want="$(jq -r .home <<<"$item")/$(jq -r .state_dir "$CONTRACT")"
        if [ "$got" = "$want" ]; then pass "state: $name"; else fail "state: $name" "$got" "want $want"; fi
    done < <(jq -c '.cases[]' "$CONTRACT")
}

test_the_state_directory_follows_its_own_variable() {
    local got
    got="$(ZETTEL_HOME=/h ZETTEL_STATE_DIR=/s zettel_state_dir)"
    if [ "$got" = /s ]; then pass "ZETTEL_STATE_DIR names the state directory"; else fail "state override" "$got"; fi
}

test_a_relative_state_directory_is_refused() {
    local got rc=0
    got="$(ZETTEL_HOME=/h ZETTEL_STATE_DIR=s zettel_state_dir 2>&1)" || rc=$?
    if [ "$rc" -ne 0 ] && grep -q "not an absolute path" <<<"$got"; then
        pass "a relative ZETTEL_STATE_DIR is refused"
    else
        fail "relative state" "exit $rc: $got"
    fi
}

# facts: zettel_home_facts' five answers, one a line.
facts() {
    zettel_home_facts || return
    printf '%s\n' "$ZETTEL_FACT_HOME" "$ZETTEL_FACT_NAMED_HOME" "$ZETTEL_FACT_STATE_DIR" "$ZETTEL_FACT_LABEL_SUFFIX" "$ZETTEL_FACT_METRICS_PORT"
}

# asked: the same five from the functions that answer one each.
asked() {
    local home default
    home="$(zettel_home)"
    default="$(zettel_home_default)"
    [ "$home" != "$default" ] || home=""
    printf '%s\n' "$(zettel_home)" "$home" "$(zettel_state_dir)" "$(zettel_label_suffix)" "$(zettel_metrics_port)"
}

test_the_facts_are_the_functions_own_answers() {
    local item name got want rc
    while IFS= read -r item; do
        name="$(jq -r .name <<<"$item")"
        rc=0
        got="$(as_case "$item" facts 2>/dev/null)" || rc=$?
        if [ "$(jq -r '.refused // false' <<<"$item")" = true ]; then
            if [ "$rc" -ne 0 ] && [ -z "$got" ]; then pass "facts: $name"; else fail "facts: $name" "exit $rc: $got"; fi
            continue
        fi
        want="$(as_case "$item" asked)"
        if [ "$rc" -eq 0 ] && [ "$got" = "$want" ]; then pass "facts: $name"; else fail "facts: $name" "exit $rc: $got" "want $want"; fi
    done < <(jq -c '.cases[]' "$CONTRACT")
}

test_the_facts_follow_the_state_directorys_own_variable() {
    local got rc=0
    got="$(ZETTEL_HOME=/h ZETTEL_STATE_DIR=/s facts | sed -n 3p)"
    if [ "$got" = /s ]; then pass "facts: ZETTEL_STATE_DIR names the state directory"; else fail "facts: state override" "$got"; fi
    got="$(ZETTEL_HOME=/h ZETTEL_STATE_DIR=s facts 2>&1)" || rc=$?
    if [ "$rc" -ne 0 ] && grep -q "not an absolute path" <<<"$got"; then
        pass "facts: a relative ZETTEL_STATE_DIR is refused"
    else
        fail "facts: relative state" "exit $rc: $got"
    fi
}

test_the_applications_folder_follows_the_app() {
    local item name got want
    while IFS= read -r item; do
        name="$(jq -r .name <<<"$item")"
        # Zettel.app is a user's own app, so the default home's stands in ~/Applications.
        want="$(jq -r 'if .app == "/Applications/E.app" then .user_home + "/Applications" else .app | rtrimstr("/E.app") end' <<<"$item")"
        got="$(as_case "$item" zettel_applications)"
        if [ "$got" = "$want" ]; then pass "applications: $name"; else fail "applications: $name" "$got" "want $want"; fi
    done < <(jq -c '.cases[] | select(.refused | not)' "$CONTRACT")
}

# with_uname ANSWER FUNCTION: FUNCTION's answer where nothing names the platform
# and uname answers ANSWER.
with_uname() {
    (
        unset ZETTEL_SERVICE_PLATFORM ZETTEL_HOME ZETTEL_STATE_DIR
        HOME=/u
        eval "uname() { echo '$1'; }"
        "${@:2}"
    )
}

test_a_platform_nothing_names_is_the_machines_own() {
    local uname want got
    while IFS='|' read -r uname want; do
        got="$(with_uname "$uname" zettel_home)"
        if [ "$got" = "$want" ]; then pass "platform: $uname"; else fail "platform: $uname" "$got" "want $want"; fi
    done <<'E'
Darwin|/u/Library/Application Support/Zettel
Linux|/u/.local/share/zettel
E
}

test_a_machine_zettel_does_not_run_on_is_named_in_the_refusal() {
    local got rc=0
    got="$(with_uname FreeBSD zettel_home 2>&1)" || rc=$?
    if [ "$rc" -ne 0 ] && [ "$got" = "lib-home: Zettel has no default home on freebsd; set ZETTEL_HOME" ]; then
        pass "platform: a machine Zettel does not run on is refused by name"
    else
        fail "platform: a machine Zettel does not run on is refused by name" "exit $rc: $got"
    fi
}

test_a_named_home_needs_no_home_of_the_platforms_own() {
    local got rc=0
    got="$(ZETTEL_SERVICE_PLATFORM=windows HOME="" ZETTEL_HOME=/srv/z2 zettel_label_suffix 2>&1)" || rc=$?
    if [ "$rc" -eq 0 ] && [ "$got" = .f825f0a6 ]; then
        pass "a named home answers, without complaint, where the platform has none of its own"
    else
        fail "a named home answers, without complaint, where the platform has none of its own" "exit $rc: $got"
    fi
}

test_a_default_homes_facts_start_no_program() {
    local got rc=0
    got="$(PATH=/nonexistent ZETTEL_SERVICE_PLATFORM=linux HOME=/u ZETTEL_HOME="" ZETTEL_STATE_DIR="" facts 2>&1)" || rc=$?
    if [ "$rc" -eq 0 ] && [ "$got" = "/u/.local/share/zettel

/u/.local/share/zettel/state

8428" ]; then
        pass "facts: a default home's start no program"
    else
        fail "facts: a default home's start no program" "exit $rc: $got"
    fi
}

# digest: load_sha256's answer for the text abc.
digest() { load_sha256 < <(printf 'abc') && printf '%s\n' "$ZETTEL_SHA256"; }
ABC_SHA256=ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad

test_the_digest_is_the_sha256_with_or_without_the_systems_own_program() {
    local with without
    with="$(digest)"
    without="$(ZETTEL_SYSTEM_SHA256SUM=/nonexistent; digest)"
    if [ "$with" = "$ABC_SHA256" ] && [ "$without" = "$ABC_SHA256" ]; then
        pass "digest: the sha256, with or without the system's own program"
    else
        fail "digest: the sha256, with or without the system's own program" "with: $with" "without: $without"
    fi
}

test_a_digest_that_fails_leaves_no_name() {
    local fn got rc
    for fn in digest zettel_label_suffix zettel_metrics_port facts; do
        rc=0
        got="$(ZETTEL_SYSTEM_SHA256SUM=/usr/bin/false; ZETTEL_HOME=/srv/z2 "$fn")" || rc=$?
        if [ "$rc" -ne 0 ] && [ -z "$got" ]; then
            pass "digest: $fn has no answer when the digest program fails"
        else
            fail "digest: $fn has no answer when the digest program fails" "exit $rc: $got"
        fi
    done
}

for t in $(declare -F | awk '{print $3}' | grep '^test_'); do
  "$t"
done

harness_finish
