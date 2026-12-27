#!/usr/bin/env bash
# test-wifi-helper.sh: the Wi-Fi helper's decisions (src/services/wifi/helper/standing.swift),
# its Location Services seats (src/services/wifi/helper/seats.swift), its command line
# (src/services/wifi/helper/args.swift), its hotspot join (src/services/wifi/helper/hotspot.swift) and its sharingd
# session (src/services/wifi/helper/sharing.swift), each compiled with
# its tests (src/services/wifi/helper/test-<source>.swift) and run here, each of their cases
# reported through lib-harness-report.sh.
#
# Run with:   bash tools/test/test-wifi-helper.sh

# Tests run only at background priority: re-exec once through tools/test/background.sh.
[[ -n ${ZETTEL_BACKGROUND_PRIORITY:-} ]] || exec "$(dirname "${BASH_SOURCE[0]}")/background.sh" bash "${BASH_SOURCE[0]}" "$@"

set -euo pipefail

HELPER_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../src/services/wifi/helper" && pwd)"

# shellcheck source=../lib/lib-harness-report.sh
. "$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)/../lib/lib-harness-report.sh"
TMP="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
trap 'rm -rf "$TMP"' EXIT

# run_tests SOURCE FRAMEWORK [WITH...]: SOURCE.swift compiled with
# test-SOURCE.swift and each source it builds on (WITH, by name) against
# FRAMEWORK, and its cases reported.
run_tests() {
  local source="$1" framework="$2" build_out out rc with=()
  shift 2
  for dep in "$@"; do with+=("$HELPER_DIR/$dep.swift"); done
  if ! build_out="$(swiftc -parse-as-library -swift-version 5 -module-cache-path "$TMP/cache" -o "$TMP/$source-tests" \
    "$HELPER_DIR/$source.swift" ${with[@]+"${with[@]}"} "$HELPER_DIR/test-$source.swift" -framework "$framework" 2>&1)"; then
    fail "the helper's $source compiles with its tests" "$build_out"
    return
  fi
  out="$("$TMP/$source-tests" 2>&1)" && rc=0 || rc=$?
  local failed=0
  while IFS= read -r line; do
    case "$line" in
      "ok - "*) pass "${line#ok - }" ;;
      "not ok - "*) fail "${line#not ok - }"; failed=$((failed + 1)) ;;
      *) fail "the $source tests printed an unknown line" "$line" ;;
    esac
  done <<<"$out"
  [ "$rc" -eq $((failed > 0)) ] || fail "the $source tests' exit matches their cases" "exit $rc with $failed failing"
}

# THE DEPLOY'S OLDER DAEMON RUNS THIS BUILD, so how it is run and where the app
# carries its sources' hash are read from src/proto/vocab/staged-build.json, which
# the daemon is held to as well (src/daemon/internal/deploy).
CHECKOUT="$(cd "$HELPER_DIR/../../../.." && pwd)"
VOCAB="$CHECKOUT/src/proto/vocab/staged-build.json"
HELPER_COMMAND="$(jq -er '.wifi_helper_command' "$VOCAB")"
# What a daemon built before the layout file still runs.
RETIRED_COMMAND="$(jq -er '.wifi_helper_retired_commands[0]' "$VOCAB")"
SOURCE_HASH_FILE="$(jq -er '.wifi_helper_source_hash' "$VOCAB")"

# deploy_build MODULE OUT INSTALLED: MODULE's helper built into OUT as the
# deploy builds it. Its home is the harness's own, since a build told no OUT
# writes the app in use.
deploy_build() {
  local words argv=() word
  read -ra words <<<"${DEPLOY_COMMAND:-$HELPER_COMMAND}"
  for word in "${words[@]:1}"; do
    case "$word" in
      "{out}") argv+=("$2") ;;
      "{installed}") argv+=("$3") ;;
      *) argv+=("$word") ;;
    esac
  done
  ZETTEL_HOME="$TMP/home" bash "$1/${words[0]}" "${argv[@]}"
}

# A BUILD OF UNCHANGED SOURCES REUSES THE INSTALLED APP (build.sh --reuse):
# signing uses the local identity's key, which can prompt for the keychain's
# password, so only a change of sources may sign. The stubs fail any compile
# or signing, so a case that reaches them fails.
reuse_case() {
  local hash="$1"
  rm -rf "$TMP/reuse" "$TMP/out.app" "$TMP/stubs"
  mkdir -p "$TMP/reuse/${SOURCE_HASH_FILE%/*}" "$TMP/stubs"
  printf '%s\n' "$hash" >"$TMP/reuse/$SOURCE_HASH_FILE"
  printf 'kept\n' >"$TMP/reuse/Contents/marker"
  for tool in swiftc codesign; do
    printf '#!/bin/sh\necho "%s ran" >&2\nexit 1\n' "$tool" >"$TMP/stubs/$tool"
    chmod +x "$TMP/stubs/$tool"
  done
  PATH="$TMP/stubs:$PATH" deploy_build "$CHECKOUT" "$TMP/out.app" "$TMP/reuse" 2>&1
}

current="$(bash "$HELPER_DIR/build.sh" --source-hash)"
if out="$(reuse_case "$current")" && [ "$(cat "$TMP/out.app/Contents/marker" 2>/dev/null)" = kept ] \
  && [[ $out == *"nothing was signed"* ]] && [[ $out != *"ran"* ]]; then
  pass "a build of unchanged sources copies the installed app and signs nothing"
else
  fail "a build of unchanged sources copies the installed app and signs nothing" "$out"
fi
if out="$(reuse_case "stale")"; then
  fail "a build of changed sources compiles anew rather than reusing the installed app" "$out"
elif [[ $out == *"swiftc ran"* ]]; then
  pass "a build of changed sources compiles anew rather than reusing the installed app"
else
  fail "a build of changed sources compiles anew rather than reusing the installed app" "$out"
fi

# A BUILD WRITES ITS SOURCES' HASH WHERE THE DAEMON READS IT. The build runs in
# a module of its own, whose manifest names an identity that only the stubbed
# keychain holds; the stubs stand in for the compiler and codesign, so nothing
# is compiled or signed.
module="$TMP/module"
rm -rf "$TMP/stubs" "$TMP/out.app"
mkdir -p "$module/tools/lib" "$TMP/stubs"
mkdir -p "$module/src/services/wifi"
cp -R "$HELPER_DIR" "$module/src/services/wifi/helper"
# An older daemon's command names wifi-helper/build.sh, which forwards to the helper.
mkdir -p "$module/wifi-helper"
cp "$CHECKOUT/wifi-helper/build.sh" "$module/wifi-helper/build.sh"
cp "$CHECKOUT/tools/lib/lib-home.sh" "$CHECKOUT/tools/lib/lib-signing.sh" "$module/tools/lib/"
printf '{"requirements": [{"id": "local-signing", "name": "case signing"}]}\n' >"$module/requirements.json"
# shellcheck disable=SC2016 # the stub's own variables, expanded when it runs
printf '#!/bin/sh\nwhile [ $# -gt 2 ] && [ "$1" != -o ]; do shift; done\n[ "$1" = -o ] && echo built >"$2"\n' >"$TMP/stubs/swiftc"
printf '#!/bin/sh\nexit 0\n' >"$TMP/stubs/codesign"
printf '#!/bin/sh\necho "  1) ABC \\"case signing\\""\n' >"$TMP/stubs/security"
chmod +x "$TMP/stubs/"*
if out="$(ZETTEL_SIGNING_IDENTITY="" PATH="$TMP/stubs:$PATH" deploy_build "$module" "$TMP/out.app" "$TMP/not-installed.app" 2>&1)" \
  && [ "$(cat "$TMP/out.app/$SOURCE_HASH_FILE" 2>&1)" = "$current" ]; then
  pass "a build writes the hash of its sources where the daemon reads it"
else
  fail "a build writes the hash of its sources where the daemon reads it" "$out" "$(find "$TMP/out.app" -type f 2>&1)"
fi

if out="$(DEPLOY_COMMAND="$RETIRED_COMMAND" ZETTEL_SIGNING_IDENTITY="" PATH="$TMP/stubs:$PATH" deploy_build "$module" "$TMP/retired.app" "$TMP/not-installed.app" 2>&1)" \
  && [ "$(cat "$TMP/retired.app/$SOURCE_HASH_FILE" 2>&1)" = "$current" ]; then
  pass "an older daemon's command still builds the helper"
else
  fail "an older daemon's command still builds the helper" "$out" "$(find "$TMP/retired.app" -type f 2>&1)"
fi

# THE WHOLE APP COMPILES AS THE DEPLOY BUILDS IT (build.sh --compile-only, the
# build's own compile_app): main.swift is the app's entry and has no unit
# tests, so only this compile covers it (2026-12-01: a closure there without
# explicit self passed every per-source compile above and failed the deploy).
if out="$(bash "$HELPER_DIR/build.sh" --compile-only "$TMP/zettel-wifi" 2>&1)" && [ -x "$TMP/zettel-wifi" ]; then
  pass "the helper's app compiles from every source as the deploy builds it"
else
  fail "the helper's app compiles from every source as the deploy builds it" "$out"
fi
# --compile-only runs the compiler alone: the stubs record swiftc and fail
# codesign, so signing in this mode fails the case.
rm -rf "$TMP/stubs"; mkdir -p "$TMP/stubs"
printf '#!/bin/sh\necho "swiftc ran" >&2\nexit 0\n' >"$TMP/stubs/swiftc"
printf '#!/bin/sh\necho "codesign ran" >&2\nexit 1\n' >"$TMP/stubs/codesign"
chmod +x "$TMP/stubs/swiftc" "$TMP/stubs/codesign"
if out="$(PATH="$TMP/stubs:$PATH" bash "$HELPER_DIR/build.sh" --compile-only "$TMP/compile-only-bin" 2>&1)" \
  && [[ $out == *"swiftc ran"* ]] && [[ $out != *"codesign ran"* ]]; then
  pass "a compile-only build runs the compiler and signs nothing"
else
  fail "a compile-only build runs the compiler and signs nothing" "$out"
fi

run_tests standing CoreLocation
run_tests seats Foundation
run_tests args Foundation
run_tests hotspot Foundation
run_tests sharing CoreWLAN hotspot
harness_finish
