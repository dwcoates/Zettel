#!/usr/bin/env bash
# Hermetic tests for bin/zettel-emacs, bin/zettel-doom, bin/lib-doom.sh and the
# app's starter (launcher/EmacsStarter/starter.c).
#
# NO EMACS AND NO DOOM RUN. Each case has a checkout and a home of its own, both
# in paths holding a space, and an Emacs that prints what it was started with.

# shellcheck disable=SC2329
# SC2329: the tests are found and run by name (declare -F), so shellcheck sees
# no caller for them or their helpers.

[[ -n ${ZETTEL_BACKGROUND_PRIORITY:-} ]] || exec "$(dirname "${BASH_SOURCE[0]}")/background.sh" bash "${BASH_SOURCE[0]}" "$@"
set -euo pipefail

THIS_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)"
TMP="$(cd "$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")" && pwd -P)"
trap 'rm -rf "$TMP"' EXIT
# shellcheck source=lib-harness-report.sh
. "$THIS_DIR/lib-harness-report.sh"

# new_case: CHECKOUT and HOME_DIR (Zettel's home), with a Doom installed in it
# and FAKE_EMACS, which prints its argv and the variables Doom reads.
new_case() {
  local case_dir; case_dir="$(mktemp -d "$TMP/case.XXXXXX")"
  CHECKOUT="$case_dir/the checkout"; HOME_DIR="$case_dir/the home"; FAKE_EMACS="$case_dir/an emacs"
  mkdir -p "$CHECKOUT/bin" "$CHECKOUT/doom" "$HOME_DIR/doom/bin"
  cp "$THIS_DIR"/{zettel-emacs,zettel-doom,lib-home.sh,lib-doom.sh} "$CHECKOUT/bin/"
  touch "$HOME_DIR/doom/early-init.el" "$HOME_DIR/doom/bin/doom"
  cat >"$FAKE_EMACS" <<'EOF'
#!/bin/bash
for a in "$@"; do printf 'arg:%s\n' "$a"; done
for v in ZETTEL_HOME EMACSDIR DOOMDIR DOOMLOCALDIR DOOMPROFILE; do printf '%s=%s\n' "$v" "${!v-unset}"; done
if IFS= read -r -t 1 line; then printf 'stdin:%s\n' "$line"; fi
exit "${FAKE_EXIT:-0}"
EOF
  chmod +x "$FAKE_EMACS"
}

# run NAME=VALUE... COMMAND ARGS...: the command in the case's environment, with
# what a Doom of the user's own would leave there. Sets RC and OUT.
run() {
  RC=0
  OUT="$(env -i HOME="$TMP/user" PATH=/usr/bin:/bin ZETTEL_STARTER_NO_ALERT=1 ZETTEL_HOME="$HOME_DIR" \
    ZETTEL_EMACS_PROGRAM="$FAKE_EMACS" DOOMDIR=/theirs DOOMLOCALDIR=/theirs/local DOOMPROFILE=theirs EMACSDIR=/theirs/emacs \
    "$@" 2>&1 <<<"an answer")" || RC=$?
}
has() { grep -qxF -- "$1" <<<"$OUT"; }

zettels_doom_and_no_other() {
  has "ZETTEL_HOME=$HOME_DIR" && has "EMACSDIR=$HOME_DIR/doom/" && has "DOOMDIR=$CHECKOUT/doom/" \
    && has "DOOMLOCALDIR=unset" && has "DOOMPROFILE=unset"
}

test_emacs_starts_on_zettels_doom_with_the_arguments_given() {
  new_case
  run "$CHECKOUT/bin/zettel-emacs" --eval "(a b)"
  if [ "$RC" -eq 0 ] && zettels_doom_and_no_other \
    && [ "$(grep '^arg:' <<<"$OUT")" = "$(printf 'arg:%s\n' --init-directory "$HOME_DIR/doom" --eval "(a b)")" ]; then
    pass "Emacs starts on Zettel's Doom, whatever Doom the environment named, with the arguments given"
  else fail "zettel-emacs" "rc=$RC" "$OUT"; fi
}

test_emacs_starts_through_a_link() {
  new_case
  ln -s "$CHECKOUT/bin/zettel-emacs" "$TMP/link-emacs"
  run "$TMP/link-emacs"
  if [ "$RC" -eq 0 ] && has "DOOMDIR=$CHECKOUT/doom/"; then pass "a link to zettel-emacs starts its own checkout"; else fail "through a link" "rc=$RC" "$OUT"; fi
}

test_no_doom_is_refused_by_both_commands() {
  local command bad=""
  for command in zettel-emacs "zettel-doom sync"; do
    new_case; rm -r "$HOME_DIR/doom"
    # shellcheck disable=SC2086 # the command and its argument
    run bash -c 'cd "$1"; shift; "$@"' _ "$CHECKOUT/bin" ./${command}
    [ "$RC" -eq 1 ] && grep -qF "no Doom is installed in $HOME_DIR/doom; run $CHECKOUT/bin/requirements.sh install" <<<"$OUT" || bad="$bad [$command: rc=$RC $OUT]"
  done
  if [ -z "$bad" ]; then pass "a home with no Doom is refused, naming the install to run"; else fail "no doom" "$bad"; fi
}

test_no_emacs_is_refused_by_both_commands() {
  local command bad=""
  for command in zettel-emacs "zettel-doom sync"; do
    new_case; rm "$FAKE_EMACS"
    # shellcheck disable=SC2086 # the command and its argument
    run bash -c 'cd "$1"; shift; "$@"' _ "$CHECKOUT/bin" ./${command}
    [ "$RC" -eq 1 ] && grep -qF "($FAKE_EMACS)" <<<"$OUT" || bad="$bad [$command: rc=$RC $OUT]"
  done
  if [ -z "$bad" ]; then pass "an Emacs that is not there is refused by name"; else fail "no emacs" "$bad"; fi
}

test_a_doom_command_runs_zettels_doom_with_no_stdin_and_its_own_exit() {
  new_case
  run FAKE_EXIT=254 "$CHECKOUT/bin/zettel-doom" doctor --pager x
  if [ "$RC" -eq 254 ] && zettels_doom_and_no_other && ! grep -q '^stdin:' <<<"$OUT" \
    && [ "$(grep '^arg:' <<<"$OUT" | tail -6)" = "$(printf 'arg:%s\n' --load "$HOME_DIR/doom/bin/doom" -- doctor --pager x)" ]; then
    pass "a Doom command runs Zettel's Doom, asks nothing of stdin, and answers its exit status"
  else fail "zettel-doom" "rc=$RC" "$OUT"; fi
}

test_doom_env_leaves_out_what_names_one_program() {
  new_case
  run "$CHECKOUT/bin/zettel-doom" env
  # Doom matches each rule as an Emacs regexp, which grep's basic syntax is.
  local rules name bad=""
  rules="$(grep -A1 '^arg:-d$' <<<"$OUT" | sed -n 's/^arg:\(\^.*\)/\1/p')"
  for name in ZETTEL_HOME ZETTEL_STATE_DIR ZETTEL_EMACS_PROGRAM CLAUDECODE CLAUDE_CODE_ENTRYPOINT; do
    grep -qf <(printf '%s\n' "$rules") <<<"$name" || bad="$bad [$name kept]"
  done
  for name in ZETTEL_CHESSCOM CLAUDE_CONFIG_DIR PATH ZETTEL_HOMES; do
    ! grep -qf <(printf '%s\n' "$rules") <<<"$name" || bad="$bad [$name left out]"
  done
  if [ "$RC" -eq 0 ] && [ -z "$bad" ]; then pass "doom env leaves out what names one program, and keeps the user's settings"; else fail "doom env" "rc=$RC" "$bad" "$OUT"; fi
}

test_doom_sync_leaves_the_env_file_alone() {
  new_case
  run "$CHECKOUT/bin/zettel-doom" sync -u
  if [ "$(grep '^arg:' <<<"$OUT" | tail -3)" = "$(printf 'arg:%s\n' sync -e -u)" ]; then pass "sync never rewrites the env file"; else fail "sync" "rc=$RC" "$OUT"; fi
}

test_zettel_doom_with_no_command_prints_its_usage() {
  new_case
  run "$CHECKOUT/bin/zettel-doom"
  if [ "$RC" -eq 2 ] && grep -q "^Usage: zettel-doom COMMAND" <<<"$OUT"; then pass "zettel-doom with no command prints its usage"; else fail "usage" "rc=$RC" "$OUT"; fi
}

# ---- the app's starter, which only macOS compiles ----

# starter_app: the case's app, opened by STARTER, with its own Emacs.
starter_app() {
  new_case
  local contents="$CHECKOUT/../An App.app/Contents"
  mkdir -p "$contents/MacOS" "$contents/Resources"
  contents="$(cd "$contents" && pwd -P)"
  STARTER="$contents/MacOS/zettel-starter"; APP_EMACS="$contents/MacOS/Emacs"; HOME_FILE="$contents/Resources/zettel-home"
  cp "$TMP/starter" "$STARTER"
  sed '2i\
echo "the app'"'"'s own"
' "$FAKE_EMACS" >"$APP_EMACS"; chmod +x "$APP_EMACS"
  printf '%s\n' "$HOME_DIR" >"$HOME_FILE"
  ln -s "$CHECKOUT" "$HOME_DIR/checkout"
}

starter_tests() {
  cc -O2 -Wall -Wextra -Werror -o "$TMP/starter" "$THIS_DIR/../launcher/EmacsStarter/starter.c"

  starter_app
  run env -u ZETTEL_HOME -u ZETTEL_EMACS_PROGRAM "$STARTER" --eval "(a b)"
  if [ "$RC" -eq 0 ] && has "the app's own" && zettels_doom_and_no_other \
    && [ "$(grep '^arg:' <<<"$OUT")" = "$(printf 'arg:%s\n' --init-directory "$HOME_DIR/doom" --eval "(a b)")" ]; then
    pass "the app opens its own Emacs on the home it records"
  else fail "starter" "rc=$RC" "$OUT"; fi

  starter_app
  run ZETTEL_HOME=/another "$STARTER"
  if has "ZETTEL_HOME=$HOME_DIR"; then pass "the app's recorded home wins over one in the environment"; else fail "starter home" "rc=$RC" "$OUT"; fi

  starter_app; rm "$HOME_FILE"
  run "$STARTER"
  if [ "$RC" -eq 1 ] && grep -qF "does not name Zettel's home; install Zettel again" <<<"$OUT"; then pass "an app that records no home says so"; else fail "no home" "rc=$RC" "$OUT"; fi

  starter_app; mv "$CHECKOUT" "$CHECKOUT moved"
  run "$STARTER"
  if [ "$RC" -eq 1 ] && grep -qF "$HOME_DIR/checkout/bin/zettel-emacs is not there, so the checkout Zettel was installed from has moved" <<<"$OUT"; then
    pass "a checkout that moved is said by name"
  else fail "moved checkout" "rc=$RC" "$OUT"; fi
}

for t in $(declare -F | awk '{print $3}' | grep '^test_'); do "$t"; done
if [ "$(uname -s)" = Darwin ]; then starter_tests; fi

harness_finish
