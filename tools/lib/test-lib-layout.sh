#!/usr/bin/env bash
# Hermetic tests for tools/lib/lib-layout.sh, asserted against src/proto/vocab/layout.json,
# the contract every runtime's resolver shares.

# shellcheck disable=SC2329
# SC2329: the tests are found and run by name (declare -F), so shellcheck sees
# no caller for them or their helpers.

# Tests run only at background priority: re-exec once through tools/test/background.sh.
[[ -n ${ZETTEL_BACKGROUND_PRIORITY:-} ]] || exec "$(dirname "${BASH_SOURCE[0]}")/../test/background.sh" bash "${BASH_SOURCE[0]}" "$@"

set -euo pipefail

THIS_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)"
MODULE_DIR="$(cd "$THIS_DIR/../.." && pwd -P)"
CONTRACT="$MODULE_DIR/src/proto/vocab/layout.json"

# shellcheck source=lib-layout.sh
. "$THIS_DIR/lib-layout.sh"
# shellcheck source=lib-harness-report.sh
. "$THIS_DIR/lib-harness-report.sh"

TMP="$(mktemp -d "${TMPDIR:-/tmp}/test-lib-layout.XXXXXX")"
trap 'rm -rf "$TMP"' EXIT

# checkout LAYOUT: a fresh checkout whose layout file holds LAYOUT, in ROOT.
checkout() {
    ROOT="$(mktemp -d "$TMP/root.XXXXXX")"
    mkdir "$ROOT/.zettel"
    printf '%s' "$1" >"$ROOT/$ZETTEL_LAYOUT_FILE"
}

TWO_ENTRIES='{"sources": {"vocab": "v"}, "artifacts": {"daemon": "d/zettel", "shim": "s/main.js", "webapp": "w/dist"}}'

test_every_case_of_the_contract_resolves_or_is_refused() {
    local item name got rc want
    while IFS= read -r item; do
        name="$(jq -r .name <<<"$item")"
        checkout "$(jq -r .layout <<<"$item")"
        rc=0
        got="$(zettel_layout_path "$ROOT" "$(jq -r .group <<<"$item")" "$(jq -r .entry <<<"$item")" 2>"$TMP/err")" || rc=$?
        if [ "$(jq -r '.refused // false' <<<"$item")" = true ]; then
            if [ "$rc" -ne 0 ] && [ -z "$got" ] && grep -qF "$ROOT/$ZETTEL_LAYOUT_FILE" "$TMP/err"; then
                pass "$name"
            else
                fail "$name" "exit $rc: $got" "$(cat "$TMP/err")"
            fi
            continue
        fi
        want="$ROOT/$(jq -r .path <<<"$item")"
        if [ "$rc" -eq 0 ] && [ "$got" = "$want" ]; then pass "$name"; else fail "$name" "exit $rc: $got" "want $want"; fi
    done < <(jq -c '.cases[]' "$CONTRACT")
}

test_every_installed_case_of_the_contract_resolves_or_is_refused() {
    local item name got rc want
    while IFS= read -r item; do
        name="$(jq -r .name <<<"$item")"
        checkout "$TWO_ENTRIES"
        if [ "$(jq -r '.record == null' <<<"$item")" = false ]; then
            jq -j .record <<<"$item" >"$ROOT/$ZETTEL_INSTALLED_FILE"
        fi
        rc=0
        got="$(zettel_installed "$ROOT" daemon 2>"$TMP/err")" || rc=$?
        if [ "$(jq -r '.refused // false' <<<"$item")" = true ]; then
            if [ "$rc" -ne 0 ] && [ -z "$got" ] && grep -qF "$ROOT/$ZETTEL_INSTALLED_FILE" "$TMP/err"; then
                pass "$name"
            else
                fail "$name" "exit $rc: $got" "$(cat "$TMP/err")"
            fi
            continue
        fi
        want="$ROOT/$(jq -r .daemon <<<"$item")"
        if [ "$rc" -eq 0 ] && [ "$got" = "$want" ]; then pass "$name"; else fail "$name" "exit $rc: $got" "want $want"; fi
    done < <(jq -c '.installed_cases[]' "$CONTRACT")
}

test_a_missing_layout_file_is_refused_by_name() {
    local got rc=0
    got="$(zettel_source "$TMP/nowhere" vocab 2>"$TMP/err")" || rc=$?
    if [ "$rc" -ne 0 ] && [ -z "$got" ] && grep -qF "$TMP/nowhere/$ZETTEL_LAYOUT_FILE" "$TMP/err"; then
        pass "a missing layout file is refused"
    else
        fail "a missing layout file is refused" "exit $rc: $got" "$(cat "$TMP/err")"
    fi
}

test_every_entry_of_the_checkouts_own_layout_resolves_to_a_tracked_place() {
    local group name got
    while read -r group name; do
        got="$(zettel_layout_path "$MODULE_DIR" "$group" "$name")" || got=""
        if [ -n "$got" ]; then pass "resolves $group $name"; else fail "resolves $group $name" "no answer"; fi
    done < <(jq -r '.entries | to_entries[] | .key as $g | .value[] | "\($g) \(.)"' "$CONTRACT")
}

test_recording_a_build_moves_only_what_was_built() {
    checkout "$TWO_ENTRIES"
    printf '{"daemon": "old/zettel", "shim": "old/main.js", "webapp": "old/dist"}' >"$ROOT/$ZETTEL_INSTALLED_FILE"
    zettel_record_installed "$ROOT" daemon
    local got want
    got="$(jq -cS . "$ROOT/$ZETTEL_INSTALLED_FILE")"
    want='{"daemon":"d/zettel","shim":"old/main.js","webapp":"old/dist"}'
    if [ "$got" = "$want" ]; then pass "a build records only what it built"; else fail "a build records only what it built" "$got" "want $want"; fi
}

test_recording_a_build_with_no_record_writes_the_layouts_places() {
    checkout "$TWO_ENTRIES"
    zettel_record_installed "$ROOT" daemon shim webapp
    local got want
    got="$(jq -cS . "$ROOT/$ZETTEL_INSTALLED_FILE")"
    want='{"daemon":"d/zettel","shim":"s/main.js","webapp":"w/dist"}'
    if [ "$got" = "$want" ]; then pass "a first record names the layout's places"; else fail "a first record names the layout's places" "$got" "want $want"; fi
}

test_recording_over_a_bad_record_is_refused_and_leaves_it() {
    checkout "$TWO_ENTRIES"
    printf '{' >"$ROOT/$ZETTEL_INSTALLED_FILE"
    local rc=0
    zettel_record_installed "$ROOT" daemon 2>"$TMP/err" || rc=$?
    if [ "$rc" -ne 0 ] && [ "$(cat "$ROOT/$ZETTEL_INSTALLED_FILE")" = "{" ]; then
        pass "a bad record is refused and left"
    else
        fail "a bad record is refused and left" "exit $rc" "$(cat "$TMP/err")"
    fi
}

for t in $(declare -F | awk '$3 ~ /^test_/ {print $3}'); do "$t"; done
harness_finish
