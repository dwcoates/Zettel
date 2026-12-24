#!/usr/bin/env bash
# Hermetic tests for bin/lib-home.sh, asserted against proto/vocab/home.json,
# the contract every runtime's resolver shares. The scan that keeps every
# default path in those resolvers reads the whole checkout, so it is a
# repository scan (daemon/reposcans/checkoutscans, homepaths_test.go).

# shellcheck disable=SC2329
# SC2329: the tests are found and run by name (declare -F), so shellcheck sees
# no caller for them or their helpers.

# Tests run only at background priority: re-exec once through bin/background.sh.
[[ -n ${ZETTEL_BACKGROUND_PRIORITY:-} ]] || exec "$(dirname "${BASH_SOURCE[0]}")/background.sh" bash "${BASH_SOURCE[0]}" "$@"

set -euo pipefail

THIS_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)"
MODULE_DIR="$(cd "$THIS_DIR/.." && pwd -P)"
CONTRACT="$MODULE_DIR/proto/vocab/home.json"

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

for t in $(declare -F | awk '{print $3}' | grep '^test_'); do
  "$t"
done

harness_finish
