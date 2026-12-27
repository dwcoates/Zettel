#!/usr/bin/env bash
# Hermetic tests for bin/zettel-emacs, bin/zettel-emacs-refresh, the order
# src/emacs/init/init.el loads in, and the app's starter (src/launcher/EmacsStarter/starter.c).
#
# NO WINDOW OPENS AND NO DAEMON STARTS: a case that starts one starts a stand-in
# that says how it was started and ends. Each case has a checkout and a home of
# its own, both in paths holding a space, and an Emacs that prints what it was
# started with. The load order alone runs the real Emacs, in batch, over
# stand-ins for every package and for Zettel itself.

# shellcheck disable=SC2329
# SC2329: the tests are found and run by name (declare -F), so shellcheck sees
# no caller for them or their helpers.

[[ -n ${ZETTEL_BACKGROUND_PRIORITY:-} ]] || exec "$(dirname "${BASH_SOURCE[0]}")/../test/background.sh" bash "${BASH_SOURCE[0]}" "$@"
set -euo pipefail

THIS_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)"
TMP="$(cd "$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")" && pwd -P)"
trap 'rm -rf "$TMP"' EXIT
# shellcheck source=../lib/lib-harness-report.sh
. "$THIS_DIR/../lib/lib-harness-report.sh"

# new_case: CHECKOUT and HOME_DIR (Zettel's home), with what the installer
# leaves in it, and FAKE_EMACS, which prints its argv and the home it was given.
new_case() {
  local case_dir; case_dir="$(mktemp -d "$TMP/case.XXXXXX")"
  CHECKOUT="$case_dir/the checkout"; HOME_DIR="$case_dir/the home"; FAKE_EMACS="$case_dir/an emacs"
  mkdir -p "$CHECKOUT/bin" "$CHECKOUT/tools/lib" "$CHECKOUT/tools/install" "$CHECKOUT/src/emacs/init" "$HOME_DIR/emacs/packages" "$HOME_DIR/state"
  cp "$THIS_DIR"/../../bin/{zettel-emacs,zettel-emacs-refresh} "$CHECKOUT/bin/"
  cp "$THIS_DIR"/../lib/{lib-home.sh,lib-emacs.sh,lib-layout.sh} "$CHECKOUT/tools/lib/"
  mkdir -p "$CHECKOUT/.zettel" "$CHECKOUT/src/daemon/bin"
  cp "$THIS_DIR/../../.zettel/layout.json" "$CHECKOUT/.zettel/"
  echo '("PATH=/bin")' >"$HOME_DIR/state/env"
  cat >"$FAKE_EMACS" <<'EOF'
#!/bin/bash
for a in "$@"; do printf 'arg:%s\n' "$a"; done >&"${FAKE_OUT:-1}"
printf 'ZETTEL_HOME=%s\n' "${ZETTEL_HOME-unset}" >&"${FAKE_OUT:-1}"
printf 'early daemon:%s\n' "${ZETTEL_EARLY_DAEMON_PID-none}" >&"${FAKE_OUT:-1}"
exit "${FAKE_EXIT:-0}"
EOF
  chmod +x "$FAKE_EMACS"
}

# run NAME=VALUE... COMMAND ARGS...: the command in the case's environment.
# Sets RC and OUT.
run() {
  RC=0
  OUT="$(env -i HOME="$TMP/user" PATH=/usr/bin:/bin ZETTEL_STARTER_NO_ALERT=1 ZETTEL_HOME="$HOME_DIR" \
    ZETTEL_EMACS_PROGRAM="$FAKE_EMACS" "$@" 2>&1 <<<"an answer")" || RC=$?
}
has() { grep -qxF -- "$1" <<<"$OUT"; }
args() { grep '^arg:' <<<"$OUT"; }

test_emacs_starts_on_the_checkouts_init_directory_with_the_arguments_given() {
  new_case
  run "$CHECKOUT/bin/zettel-emacs" --eval "(a b)"
  if [ "$RC" -eq 0 ] && has "ZETTEL_HOME=$HOME_DIR" \
    && [ "$(args)" = "$(printf 'arg:%s\n' --init-directory "$CHECKOUT/src/emacs/init" --eval "(a b)")" ]; then
    pass "Emacs starts on the init directory of its checkout, with the arguments given"
  else fail "zettel-emacs" "rc=$RC" "$OUT"; fi
}

test_emacs_starts_through_a_link() {
  new_case
  ln -s "$CHECKOUT/bin/zettel-emacs" "$TMP/link-emacs"
  run "$TMP/link-emacs"
  if [ "$RC" -eq 0 ] && has "arg:$CHECKOUT/src/emacs/init"; then pass "a link to zettel-emacs starts its own checkout"; else fail "through a link" "rc=$RC" "$OUT"; fi
}

test_an_install_that_is_not_whole_is_refused() {
  local gone want bad=""
  while IFS='|' read -r gone want; do
    new_case; rm -r "${HOME_DIR:?}/$gone"
    run "$CHECKOUT/bin/zettel-emacs"
    [ "$RC" -eq 1 ] && grep -qF "$want" <<<"$OUT" && [ -z "$(args)" ] || bad="$bad [$gone: rc=$RC $OUT]"
  done <<'CASES'
emacs/packages|the home/emacs/packages; run
state/env|the home/state/env; run
CASES
  if [ -z "$bad" ]; then pass "a home with no packages or no environment file is refused, naming the command to run"; else fail "not whole" "$bad"; fi
}

# own_init TEXT: the person's file naming their own init directory.
own_init() { mkdir -p "$HOME_DIR/config"; printf "$1" >"$HOME_DIR/config/init-directory"; }

test_a_persons_own_init_directory_is_started_with_nothing_of_zettels() {
  local text want bad=""
  mkdir -p "$TMP/person/own emacs" "$TMP/elsewhere"
  while IFS='|' read -r text want; do
    new_case; rm -r "$HOME_DIR/emacs" "$HOME_DIR/state"; own_init "$text"
    run HOME="$TMP/person" "$CHECKOUT/bin/zettel-emacs" -nw
    [ "$RC" -eq 0 ] && has "ZETTEL_HOME=$HOME_DIR" \
      && [ "$(args)" = "$(printf 'arg:%s\n' --init-directory "$want" -nw)" ] || bad="$bad [$text: rc=$RC $OUT]"
  done <<CASES
~/own emacs\\n|$TMP/person/own emacs
$TMP/elsewhere|$TMP/elsewhere
CASES
  if [ -z "$bad" ]; then pass "a person's own init directory is started, though nothing of Zettel's own is installed"; else fail "own init directory" "$bad"; fi
}

test_an_own_init_directory_that_cannot_be_used_is_refused() {
  local text want bad=""
  while IFS='|' read -r text want; do
    new_case; own_init "$text"
    run "$CHECKOUT/bin/zettel-emacs"
    [ "$RC" -eq 1 ] && grep -qF "$want" <<<"$OUT" && [ -z "$(args)" ] || bad="$bad [$text: rc=$RC $OUT]"
  done <<'CASES'
|init-directory is empty
emacs.d|names emacs.d, which is not an absolute path
/no/such/dir|names /no/such/dir, which is no directory
CASES
  if [ -z "$bad" ]; then pass "an init directory that is not named, not absolute or not there is refused"; else fail "unusable init directory" "$bad"; fi
}

test_no_emacs_is_refused_by_both_commands() {
  local command bad=""
  for command in zettel-emacs zettel-emacs-refresh; do
    new_case; rm "$FAKE_EMACS"
    run "$CHECKOUT/bin/$command"
    [ "$RC" -eq 1 ] && grep -qF "($FAKE_EMACS)" <<<"$OUT" || bad="$bad [$command: rc=$RC $OUT]"
  done
  if [ -z "$bad" ]; then pass "an Emacs that is not there is refused by name"; else fail "no emacs" "$bad"; fi
}

# ---- the daemon started beside Emacs ----

# fake_daemon: the checkout's daemon, a stand-in that writes one line to
# DAEMON_SAYS: its process, its process group, the home it was given and its
# arguments.
fake_daemon() {
  mkdir -p "$CHECKOUT/src/daemon/bin"
  DAEMON_SAYS="$HOME_DIR/daemon says"; mkfifo "$DAEMON_SAYS"
  # shellcheck disable=SC2016 # the stand-in's own words
  printf '#!/bin/bash\necho "$$ $(ps -o pgid= -p $$ | tr -d " ") $ZETTEL_HOME $*" >"$ZETTEL_HOME/daemon says"\n' >"$CHECKOUT/src/daemon/bin/zettel"
  chmod +x "$CHECKOUT/src/daemon/bin/zettel"
}

# daemon_said: the stand-in's line, or a failure when none came. Ten seconds is
# the bound of a wait that ends as soon as the stand-in has started.
daemon_said() { local line; read -r -t 10 line <>"$DAEMON_SAYS" && printf '%s' "$line"; }

test_a_daemon_starts_beside_emacs_which_is_told_its_process() {
  local own said pid bad=""
  mkdir -p "$TMP/own emacs"
  for own in "" "$TMP/own emacs"; do
    new_case; fake_daemon; [ -z "$own" ] || own_init "$own"
    run ZETTEL_EARLY_DAEMON_PID=1 "$CHECKOUT/bin/zettel-emacs"
    said="$(daemon_said)" || said="nothing"
    pid="${said%% *}"
    # A group of its own is one named by its own process.
    [ "$RC" -eq 0 ] && [ "$said" = "$pid $pid $HOME_DIR -start-as-recorded" ] && has "early daemon:$pid" \
      || bad="$bad [${own:-the checkout}: rc=$RC said=$said $OUT]"
  done
  if [ -z "$bad" ]; then pass "a daemon starts beside Emacs in a process group of its own, and Emacs is told its process"; else fail "early daemon" "$bad"; fi
}

# Between a landing that moves the daemon under src/ and the end of its deploy,
# the record names the binary at the old place and the layout the new one.
test_the_daemon_started_beside_emacs_is_the_installed_one_across_the_move() {
  local place said pid bad=""
  for place in daemon src/daemon; do
    new_case; fake_daemon
    mkdir -p "$CHECKOUT/daemon/bin"
    [ "$place" = src/daemon ] || mv "$CHECKOUT/src/daemon/bin/zettel" "$CHECKOUT/daemon/bin/zettel"
    printf '{"daemon":"%s/bin/zettel","shim":"s/main.js","webapp":"w/dist"}\n' "$place" >"$CHECKOUT/.zettel/installed.json"
    run "$CHECKOUT/bin/zettel-emacs"
    said="$(daemon_said)" || said="nothing"
    pid="${said%% *}"
    [ "$RC" -eq 0 ] && [ "$said" = "$pid $pid $HOME_DIR -start-as-recorded" ] && has "early daemon:$pid" \
      || bad="$bad [installed under $place: rc=$RC said=$said $OUT]"
  done
  if [ -z "$bad" ]; then pass "Emacs is started beside the daemon where it is installed, at the old place and at the new"; else fail "early daemon across the move" "$bad"; fi
}

test_no_daemon_starts_beside_an_emacs_that_may_have_none() {
  local bad=""
  new_case; fake_daemon
  run ZETTEL_EARLY_DAEMON_PID=1 "$CHECKOUT/bin/zettel-emacs" --batch
  [ "$RC" -eq 0 ] && has "early daemon:none" || bad="$bad [with arguments: rc=$RC $OUT]"
  new_case
  run "$CHECKOUT/bin/zettel-emacs"
  [ "$RC" -eq 0 ] && has "early daemon:none" || bad="$bad [no daemon built: rc=$RC $OUT]"
  if [ -z "$bad" ]; then pass "no daemon starts beside an Emacs given arguments, or without a built daemon"; else fail "no early daemon" "$bad"; fi
}

# A start that is refused is read off bash's own trace of the script, since a
# daemon started before the refusal would say so only some time after it.
test_no_daemon_starts_for_an_emacs_that_is_refused() {
  local bad="" init rc
  for init in "$TMP" /no/such/dir; do
    new_case; fake_daemon; own_init "$init"
    run bash -x "$CHECKOUT/bin/zettel-emacs"
    rc=0; grep -q '^+* *start_daemon_beside 0$' <<<"$OUT" || rc=$?
    case "$init" in
      "$TMP") [ "$RC" -eq 0 ] && [ "$rc" -eq 0 ] && daemon_said >/dev/null || bad="$bad [started: rc=$RC $OUT]" ;;
      *) [ "$RC" -eq 1 ] && [ "$rc" -eq 1 ] || bad="$bad [refused: rc=$RC $OUT]" ;;
    esac
  done
  if [ -z "$bad" ]; then pass "a daemon starts only once Emacs is sure to"; else fail "early daemon of a refused Emacs" "$bad"; fi
}

# The subshell that starts the daemon fails through a printf of BASH_ENV's, as
# it would when it could start no process.
test_emacs_starts_when_no_daemon_could_be() {
  new_case; fake_daemon
  # shellcheck disable=SC2016 # the function's own words
  echo 'printf() { [ "${FUNCNAME[1]:-}" != start_daemon_beside ] || [ "$1" != "%s" ] || return 1; builtin printf "$@"; }' >"$HOME_DIR/fails"
  run BASH_ENV="$HOME_DIR/fails" "$CHECKOUT/bin/zettel-emacs"
  if [ "$RC" -eq 0 ] && has "early daemon:none" && has "zettel-emacs: no daemon was started beside Emacs, which starts one itself" \
    && daemon_said >/dev/null; then
    pass "Emacs starts, and is told of no daemon, when none could be started beside it"
  else fail "no process for the early daemon" "rc=$RC" "$OUT"; fi
}

# installer_stub: the checkout's installer, which prints what it was asked for.
installer_stub() {
  # shellcheck disable=SC2016 # the stub's own words
  printf '#!/bin/bash\necho "installer: $*"\nexit 7\n' >"$CHECKOUT/tools/install/requirements.sh"; chmod +x "$CHECKOUT/tools/install/requirements.sh"
}

test_refresh_writes_the_environment_then_installs_the_packages() {
  new_case; installer_stub
  run FAKE_OUT=2 "$CHECKOUT/bin/zettel-emacs-refresh"
  if [ "$RC" -eq 7 ] && has "zettel-emacs-refresh: wrote $HOME_DIR/state/env" && has "installer: install --only emacs-packages" \
    && [ "$(args)" = "$(printf 'arg:%s\n' --init-directory "$HOME_DIR/emacs" -Q --batch --load "$CHECKOUT/src/emacs/init/zettel-env.el" --eval "(zettel-env-write-command)" "$HOME_DIR/state/env")" ]; then
    pass "refresh writes the environment file, then installs the packages and answers as the installer does"
  else fail "refresh" "rc=$RC" "$OUT"; fi
}

test_refresh_stops_when_the_environment_was_not_read() {
  new_case; installer_stub
  run FAKE_EXIT=255 "$CHECKOUT/bin/zettel-emacs-refresh"
  if [ "$RC" -eq 1 ] && grep -qF "your shell's environment was not read" <<<"$OUT" && ! grep -q "^installer" <<<"$OUT"; then
    pass "refresh stops, saying so, when the environment was not read"
  else fail "refresh failure" "rc=$RC" "$OUT"; fi
}

test_refresh_takes_no_argument() {
  new_case; installer_stub
  run "$CHECKOUT/bin/zettel-emacs-refresh" env
  if [ "$RC" -eq 2 ] && grep -q "^Usage: zettel-emacs-refresh" <<<"$OUT" && [ -z "$(args)" ]; then pass "refresh given an argument prints its usage"; else fail "usage" "rc=$RC" "$OUT"; fi
}

# ---- the order src/emacs/init/init.el loads in ----

# init_case: a checkout with the real init directory and stand-ins for Zettel's
# loader and every package. Each stand-in says when it is loaded.
init_case() {
  new_case
  local dir="$HOME_DIR/emacs/packages"
  mkdir -p "$CHECKOUT/src/emacs/lisp" "$CHECKOUT/.zettel" "$HOME_DIR/config"
  cp "$THIS_DIR"/../../.zettel/layout.json "$CHECKOUT/.zettel/"
  cp "$THIS_DIR"/../../src/emacs/init/*.el "$CHECKOUT/src/emacs/init/"
  cp "$THIS_DIR"/../../src/emacs/lisp/{checkout-layout,home,log-site,warning-route,user-config,keys}.el "$CHECKOUT/src/emacs/lisp/"
  # shellcheck disable=SC2016 # Lisp's own quotes
  echo '(message "AT zettel, leader %s %s" zettel-keys-leader-key zettel-keys-leader-state-key) (provide (quote zettel))' >"$CHECKOUT/src/emacs/lisp/zettel.el"
  echo '{"packages": [{"name": "stand-in"}]}' >"$CHECKOUT/src/emacs/init/packages.json"
  mkdir -p "$dir/stand-in" "$dir/mine"
  cat >"$dir/stand-in/stand-in-autoloads.el" <<'EOF'
(message "AT packages, SHELL_SAYS=%s" (getenv "SHELL_SAYS"))
(add-to-list 'custom-theme-load-path (file-name-directory load-file-name))
(defvar evil-window-map (make-sparse-keymap))
(dolist (f '(evil-mode evil-select-search-module evil-collection-init ivy-mode counsel-mode global-company-mode))
  (defalias f #'ignore))
(dolist (f '(counsel-recentf counsel-git-grep swiper magit-status)) (defalias f (lambda () (interactive))))
EOF
  echo "(deftheme doom-tomorrow-night) (provide-theme 'doom-tomorrow-night)" >"$dir/stand-in/doom-tomorrow-night-theme.el"
  echo '(message "AT a package of mine")' >"$dir/mine/mine-autoloads.el"
  echo '{"packages": [{"name": "mine"}]}' >"$HOME_DIR/config/packages.json"
  echo '("PATH=/usr/bin:/bin" "SHELL_SAYS=hi")' >"$HOME_DIR/state/env"
  echo '(message "AT config.el, theme %s" custom-enabled-themes)' >"$HOME_DIR/config/config.el"
  echo '(message "AT custom.el")' >"$HOME_DIR/config/custom.el"
}

# run_init [LOAD]: the real Emacs over the case's init directory, in batch. LOAD
# is what loads init.el, `(load init)' when it is not given.
run_init() {
  local emacs; emacs="$(command -v emacs)" || { fail "no emacs on PATH ($PATH)"; return 1; }
  run ZETTEL_STATE_DIR="$HOME_DIR/state" "$emacs" --batch --init-directory "$CHECKOUT/src/emacs/init" \
    --load "$CHECKOUT/src/emacs/init/early-init.el" --eval "(defconst init \"$CHECKOUT/src/emacs/init/init.el\")" --eval "${1:-(load init)}" \
    --eval '(message "WROTE %s %s" user-emacs-directory custom-file)'
}

test_init_loads_the_user_after_the_defaults_and_zettel_last() {
  init_case; run_init
  if [ "$RC" -eq 0 ] && [ "$(grep '^AT' <<<"$OUT")" = "AT packages, SHELL_SAYS=hi
AT a package of mine
AT config.el, theme (doom-tomorrow-night)
AT custom.el
AT zettel, leader M-SPC SPC" ]; then pass "init.el loads the environment, the packages, the defaults, the user's files, then Zettel"; else fail "load order" "rc=$RC" "$OUT"; fi
}

test_init_writes_under_the_home_alone() {
  init_case; run_init
  if [ "$RC" -eq 0 ] && has "WROTE $HOME_DIR/emacs/ $HOME_DIR/config/custom.el" && [ ! -e "$TMP/user" ] \
    && [ "$(ls "$CHECKOUT/src/emacs/init")" = "$(cd "$THIS_DIR/../../src/emacs/init" && ls)" ]; then
    pass "Emacs keeps its files under Zettel's home, never in the checkout or the user's home"
  else fail "where Emacs writes" "rc=$RC" "$OUT" "$(ls -A "$TMP/user" "$CHECKOUT/src/emacs/init" 2>&1)"; fi
}

test_an_editor_with_a_broken_user_file_still_loads_zettel() {
  init_case; echo '(error "mine is broken")' >"$HOME_DIR/config/config.el"; rm -r "$HOME_DIR/emacs/packages/mine"
  # As an interactive Emacs, which starts a server too, and holds its warnings
  # until it is up.
  run_init "(progn (require 'server) (defalias 'server-running-p #'ignore) (defalias 'server-start (lambda () (message \"AT the server\"))) (let ((noninteractive nil)) (load init)))"
  local log="$HOME_DIR/state/logs/emacs.central.warn.log"
  if [ "$RC" -eq 0 ] && [ "$(grep '^AT' <<<"$OUT" | tail -3)" = "AT the server
AT custom.el
AT zettel, leader M-SPC SPC" ] && grep -q "config/config.el did not load: .*mine is broken" "$log" \
    && grep -q "packages.json did not load.*the package mine, named by" "$log" && ! grep -q "did not load" <<<"$OUT"; then
    pass "a broken file of the user's is logged, not shown, and the rest and Zettel load"
  else fail "broken user file" "rc=$RC" "$OUT" "$(cat "$log" 2>&1)"; fi
}

test_init_stops_when_a_package_of_zettels_is_not_installed() {
  init_case; rm -r "$HOME_DIR/emacs/packages/stand-in"; run_init
  if [ "$RC" -ne 0 ] && grep -q "the package stand-in, named by .* is not installed" <<<"$OUT" && ! grep -q "^AT zettel" <<<"$OUT"; then
    pass "a package of Zettel's that is not installed stops the start, by name"
  else fail "package missing" "rc=$RC" "$OUT"; fi
}

test_a_start_that_stops_still_says_the_index_could_not_be_read() {
  init_case; rm -r "$HOME_DIR/emacs/packages/stand-in"
  mkdir -p "$HOME_DIR/emacs/prepared"; echo "(:directory" >"$HOME_DIR/emacs/prepared/index.el"
  run_init
  if [ "$RC" -ne 0 ] && grep -q "the package stand-in, named by .* is not installed" <<<"$OUT" \
    && grep -q "what was prepared for this start could not be read: .*prepared/index.el: End of file during parsing" <<<"$OUT"; then
    pass "a start that stops partway still says that its index could not be read"
  else fail "stopped start's index" "rc=$RC" "$OUT"; fi
}

test_init_puts_back_when_emacs_collects_its_garbage() {
  local config want bad=""
  while IFS='|' read -r config want; do
    init_case; echo "$config" >"$HOME_DIR/config/config.el"
    run_init "(progn (setq gc-cons-threshold 900001) (load init) (message \"LIMIT %s\" gc-cons-threshold))"
    [ "$RC" -eq 0 ] && has "LIMIT $want" || bad="$bad [$config: rc=$RC $OUT]"
  done <<'CASES'
|900001
(setq gc-cons-threshold 700002)|700002
(setq gc-cons-threshold (* 256 1024 1024))|268435456
(defvar found gc-cons-threshold) (setq gc-cons-threshold most-positive-fixnum) (add-hook 'after-load-functions (lambda (_) (setq gc-cons-threshold found)))|900001
CASES
  if [ -z "$bad" ]; then pass "the start puts back when Emacs collects garbage, or leaves what the user set"; else fail "collect limit" "$bad"; fi
}

# prepared_case: an init_case with a library to load, which advises a primitive,
# and a theme with a macro to expand, prepared as the installer does. Sets
# PREPARE_RC and PREPARE_OUT.
prepared_case() {
  init_case
  local dir="$HOME_DIR/emacs/packages" emacs; emacs="$(command -v emacs)" || { fail "no emacs on PATH ($PATH)"; return 1; }
  mkdir -p "$dir/doom-themes/themes"
  echo '{"packages": [{"name": "stand-in"}, {"name": "doom-themes"}]}' >"$CHECKOUT/src/emacs/init/packages.json"
  rm "$dir/stand-in/doom-tomorrow-night-theme.el"
  echo "(add-to-list 'custom-theme-load-path (expand-file-name \"themes/\" (file-name-directory load-file-name)))" >"$dir/doom-themes/doom-themes-autoloads.el"
  echo ";;; -*- lexical-binding: t -*-" >"$dir/doom-themes/doom-themes-base.el"
  # shellcheck disable=SC2016 # Lisp's own quotes
  echo ';;; -*- lexical-binding: t -*-
(defvar doom-themes--faces nil)
(defun doom-ref (_face))
(defmacro def-doom-theme (name) `(progn (deftheme ,name) (provide-theme (quote ,name))))
(provide (quote doom-themes))' >"$dir/doom-themes/doom-themes.el"
  echo ";;; -*- lexical-binding: t -*-
(require 'doom-themes)
(message \"AT the theme as %s\" (file-name-extension load-file-name))
(def-doom-theme doom-tomorrow-night)" >"$dir/doom-themes/themes/doom-tomorrow-night-theme.el"
  cat >>"$dir/stand-in/stand-in-autoloads.el" <<'EOF'
(fmakunbound 'evil-mode)
(autoload 'evil-mode "zt-evil")
EOF
  echo ";;; -*- lexical-binding: t -*-
(defun evil-mode (&rest _))
(advice-add 'select-window :before #'ignore)
(provide 'zt-evil)" >"$dir/stand-in/zt-evil.el"
  # Compiling the stub takes the compiler on the harness's own PATH.
  printf '("PATH=%s" "SHELL_SAYS=hi")\n' "$PATH" >"$HOME_DIR/state/env"
  run "$emacs" -Q --batch -f batch-byte-compile "$dir/stand-in/zt-evil.el" "$dir/doom-themes/doom-themes.el"
  # shellcheck source=../lib/lib-emacs.sh disable=SC2016 # the inner shell's own variables
  run bash -c '. "$1/tools/lib/lib-home.sh"; . "$1/tools/lib/lib-layout.sh"; . "$1/tools/lib/lib-emacs.sh"; emacs_start "$2" "$1" zettel-prepare-command' - "$CHECKOUT" "$emacs"
  PREPARE_RC="$RC"; PREPARE_OUT="$OUT"
}

# PREPARED_INIT: init.el, then whether the start was prepared, whether it loaded
# the library ahead, and whether the primitive the library advises has its stub,
# which an Emacs without native code never needs.
PREPARED_INIT='(progn (load init)
  (message "PREPARED %s, ahead %s, stub %s" (and zettel-prepared--index t)
           (and (seq-some (lambda (library) (string-suffix-p "/zt-evil.elc" (car library))) zettel-prepared--bytecode) t)
           (or (not (native-comp-available-p)) (and (gethash (quote select-window) comp-installed-trampolines-h) t))))'

test_a_prepared_start_loads_the_same_in_the_same_order() {
  prepared_case; run_init "$PREPARED_INIT"
  if [ "$PREPARE_RC" -eq 0 ] && [ "$RC" -eq 0 ] && has "PREPARED t, ahead t, stub t" && [ "$(grep '^AT' <<<"$OUT")" = "AT packages, SHELL_SAYS=hi
AT a package of mine
AT the theme as elc
AT config.el, theme (doom-tomorrow-night)
AT custom.el
AT zettel, leader M-SPC SPC" ]; then pass "a prepared start runs what was prepared, in the order init.el gives"; else fail "prepared start" "prepare rc=$PREPARE_RC" "$PREPARE_OUT" "rc=$RC" "$OUT"; fi
}

# Each change is one a prepared start would otherwise run without.
test_a_start_never_runs_what_was_prepared_from_other_files() {
  local change want bad="" kept
  prepared_case; [ "$PREPARE_RC" -eq 0 ] || { fail "stale start" "prepare rc=$PREPARE_RC" "$PREPARE_OUT"; return; }
  kept="$TMP/kept"; cp -R "$CHECKOUT/.." "$kept"
  while IFS='|' read -r change want; do
    (cd "$CHECKOUT/.." && eval "$change")
    # From its sources, Emacs would compile the stub itself, which is not at stake.
    run_init "(let ((native-comp-enable-subr-trampolines nil)) $PREPARED_INIT)"
    { [ "$RC" -eq 0 ] && grep -q "^PREPARED nil, ahead nil" <<<"$OUT" && has "$want"; } || bad="$bad [$change: rc=$RC $OUT]"
    rm -r "$CHECKOUT" "$HOME_DIR"; cp -R "$kept/the checkout" "$CHECKOUT"; cp -R "$kept/the home" "$HOME_DIR"
  done <<'CASES'
echo '(message "AT new defaults")' >>"the checkout/src/emacs/init/zettel-defaults.el"|AT new defaults
echo '(message "AT new keys")' >>"the checkout/src/emacs/lisp/keys.el"|AT new keys
echo '(message "AT new autoloads")' >>"the home/emacs/packages/stand-in/stand-in-autoloads.el"|AT new autoloads
echo '(message "AT new theme")' >>"the home/emacs/packages/doom-themes/themes/doom-tomorrow-night-theme.el"|AT new theme
mkdir "the home/emacs/packages/stand-in/.git"; echo another >"the home/emacs/packages/stand-in/.git/zettel-built"|AT the theme as el
rm "the home/emacs/prepared/"*/keys.elc|AT the theme as el
rm "the home/config/packages.json"|AT the theme as el
CASES
  if [ -z "$bad" ]; then pass "a start whose files changed runs the files, never what was prepared from others"; else fail "stale start" "$bad"; fi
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
  cc -O2 -Wall -Wextra -Werror -o "$TMP/starter" "$THIS_DIR/../../src/launcher/EmacsStarter/starter.c"

  starter_app
  run env -u ZETTEL_HOME -u ZETTEL_EMACS_PROGRAM "$STARTER" --eval "(a b)"
  if [ "$RC" -eq 0 ] && has "the app's own" && has "ZETTEL_HOME=$HOME_DIR" \
    && [ "$(args)" = "$(printf 'arg:%s\n' --init-directory "$CHECKOUT/src/emacs/init" --eval "(a b)")" ]; then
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
