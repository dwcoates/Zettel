#!/usr/bin/env bash
# Hermetic tests for tools/install/requirements.sh.
#
# NOTHING REAL IS INSTALLED, LOADED OR READ. Each case builds its own module
# dir (ZETTEL_REQUIREMENTS_ROOT) holding a manifest written for the case, a
# fake HOME, and a stub dir that is the only non-system dir on PATH: brew, go,
# launchctl, emacs, terminal-notifier and the build script are stubs that
# record their argv in a transcript. The skill_link and git_hook kinds and the
# legacy-hook purge are covered by install-harness, which drives this runner
# through install.sh against a fake-git repository. The module's own manifests
# are requirements-manifests-harness's.

# shellcheck disable=SC2016,SC2329
# SC2016: every stub body is single-quoted on purpose, so it expands when the
# stub runs, not when the case writes it. SC2329: the groups are run by name
# (test_split_run), so shellcheck sees no caller for them or their cases.

# Tests run only at background priority: re-exec once through tools/test/background.sh.
[[ -n ${ZETTEL_BACKGROUND_PRIORITY:-} ]] || exec "$(dirname "${BASH_SOURCE[0]}")/../test/background.sh" bash "${BASH_SOURCE[0]}" "$@"

set -euo pipefail

# shellcheck source=../lib/lib-test-split.sh
. "$(dirname "${BASH_SOURCE[0]}")/../lib/lib-test-split.sh"
test_split_init "${BASH_SOURCE[0]}" "$@"

THIS_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)"
RUNNER="$THIS_DIR/requirements.sh"
MODULE="$(cd "$THIS_DIR/../.." && pwd -P)"
TMP="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
trap 'rm -rf "$TMP"' EXIT
# shellcheck source=../lib/lib-home.sh
. "$(dirname "${BASH_SOURCE[0]}")/../lib/lib-home.sh"
# shellcheck source=../lib/lib-harness-report.sh
. "$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)/../lib/lib-harness-report.sh"
# shellcheck source=../lib/lib-harness-stub.sh
. "$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)/../lib/lib-harness-stub.sh"
# shellcheck source=../lib/lib-grep-in.sh
. "$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)/../lib/lib-grep-in.sh"


# ---------------------------------------------------------------------------
# Fixture.
# ---------------------------------------------------------------------------

# new_case: a fresh module dir, HOME and stub dir under CASE, copied from the
# one template build_template makes. Writing the stubs anew for each of the
# suite's 230 cases took 24 ms of CPU a case, a sixth of what the suite cost
# (measured 2026-12-23).
CASE=""
CASES=0
new_case() {
  CASES=$((CASES + 1))
  CASE="$TMP/case.$CASES"
  [ ! -e "$CASE" ] || { echo "new_case: $CASE is already a case's (new_case ran in a subshell?)" >&2; exit 1; }
  cp -Rp "$TEMPLATE" "$CASE"
  # The case's Zettel home on macOS and on Linux.
  Z="$CASE${TEMPLATE_Z#"$TEMPLATE"}"
  ZL="$CASE${TEMPLATE_ZL#"$TEMPLATE"}"
}

# build_template: the world every case starts from, in TEMPLATE.
build_template() {
  TEMPLATE="$TMP/template"
  TEMPLATE_Z="$(HOME="$TEMPLATE/home" ZETTEL_HOME="" ZETTEL_SERVICE_PLATFORM=darwin zettel_home)"
  TEMPLATE_ZL="$(HOME="$TEMPLATE/home" ZETTEL_HOME="" ZETTEL_SERVICE_PLATFORM=linux zettel_home)"
  local CASE="$TEMPLATE"
  mkdir -p "$CASE/module/tools/build" "$CASE/module/tools/install" "$CASE/module/tools/lib" "$CASE/module/.zettel" "$CASE/home" "$CASE/stubs" "$CASE/tmp"
  cp "$THIS_DIR/../../.zettel/layout.json" "$CASE/module/.zettel/layout.json"
  : >"$CASE/transcript"
  write_stub brew '
case "$1" in
  list) [ -f "$STUB_DIR/.brew-has-$3" ] ;;
  --prefix) printf "/brew%s\n" "${2:+/opt/$2}" ;;
  tap) ;;
  install|upgrade)
    shift
    [ "$1" = --cask ] && shift
    : >"$STUB_DIR/.brew-has-$1"
    if [ -n "${STUB_BREW_PROVIDES:-}" ]; then
      printf "#!/bin/sh\necho \"%s\"\n" "${STUB_BREW_VERSION:-tool 9.9.9}" >"$STUB_DIR/$STUB_BREW_PROVIDES"
      chmod +x "$STUB_DIR/$STUB_BREW_PROVIDES"
    fi ;;
esac'
  write_stub go ''
  write_stub build ''
  # NO REAL GIT RUNS HERE (owner rule). A run that asks about worktrees reads
  # the list once (resolve_worktrees); this git answers the case's module as
  # the main worktree, and refuses every other question, so a case whose code
  # asks git anything else stubs git itself.
  write_stub git '
if [ "$1" = -C ] && [ "$3" = worktree ] && [ "$4" = list ]; then
  printf "worktree %s\nHEAD 0\nbranch refs/heads/master\n" "${STUB_DIR%/stubs}/module"
  exit 0
fi
echo "stub git: unexpected git $*" >&2
exit 1'
  write_stub launchctl '
case "$1" in
  print) [ -f "$STUB_DIR/.loaded-${2##*/}" ] ;;
  bootstrap) label="$(basename "$3" .plist)"; : >"$STUB_DIR/.loaded-$label" ;;
  bootout) rm -f "$STUB_DIR/.loaded-$(basename "$3" .plist)" ;;
esac'
  # systemctl --user VERB ...: a unit is active once restarted, until disabled;
  # STUB_SYSTEMCTL_FAIL names one verb that fails.
  write_stub systemctl '
shift
[ "$1" = "${STUB_SYSTEMCTL_FAIL:-}" ] && exit 1
case "$1" in
  is-active) [ -f "$STUB_DIR/.active-$3" ] ;;
  restart) : >"$STUB_DIR/.active-$2" ;;
  disable) rm -f "$STUB_DIR/.active-$3" ;;
esac'
}
build_template


# tool NAME OUTPUT [EXIT]: a stub program that prints OUTPUT and exits EXIT.
tool() {
  printf '#!/bin/sh\nprintf "%%s\\n" "%s"\nexit %s\n' "$2" "${3:-0}" >"$CASE/stubs/$1"
  chmod +x "$CASE/stubs/$1"
}

# manifest JSON-ARRAY [INCLUDES-JSON]: the case's root manifest.
manifest() {
  printf '{"system": "root", "includes": %s, "requirements": %s}\n' "${2:-[]}" "$1" >"$CASE/module/requirements.json"
}

# run VERB ARGS...: the runner in the case's world. Sets RC and OUT.
RC=0
OUT=""
run() {
  local extra=()
  read -r -a extra <<<"${EXTRA_ENV:-}"
  set +e
  # Z is the case's Zettel home, for the stubs.
  local z="$Z"
  [ "${PLATFORM:-darwin}" = darwin ] || z="$ZL"
  OUT="$(env -i HOME="$CASE/home" TMPDIR="$CASE/tmp" Z="$z" PATH="$CASE/stubs:/usr/bin:/bin" STUB_DIR="$CASE/stubs" \
    ZETTEL_REQUIREMENTS_ROOT="$CASE/module" ZETTEL_REQUIREMENTS_PLATFORM="${PLATFORM:-darwin}" \
    ZETTEL_REQUIREMENTS_BUILD="$CASE/stubs/build" ZETTEL_LAUNCHCTL="$CASE/stubs/launchctl" \
    ZETTEL_SYSTEMCTL="$CASE/stubs/systemctl" ZETTEL_REQUIREMENTS_OPENSSL="$CASE/stubs/openssl" \
    ZETTEL_BACKGROUND_PRIORITY=1 ${extra[@]+"${extra[@]}"} \
    /bin/bash "$RUNNER" "$@" 2>&1)"
  RC=$?
  set -e
}

# build_dir: the directory the runner built Emacs in, as its git calls name it.
build_dir() { sed -n 's/^git -C \(.*\) checkout .*/\1/p' "$CASE/transcript" | sed -n 1p; }

has() { grep -qF -- "$1" <<<"$OUT"; }

PROGRAM='{"id": "tool", "kind": "program", "why": "the case needs it", "profile": "run", "platforms": ["darwin"], "command": "tool", "install": {"brew": "tool"}}'
VERSIONED='{"id": "tool", "kind": "program", "why": "the case needs it", "profile": "run", "platforms": ["darwin"], "command": "tool", "version": {"args": ["--version"], "min": "3.0"}, "install": {"brew": "tool"}}'

# ---------------------------------------------------------------------------
# The manifest contract.
# ---------------------------------------------------------------------------

test_an_unknown_kind_is_refused() {
  new_case
  manifest '[{"id": "x", "kind": "magic", "why": "w", "profile": "run"}]'
  run list
  if [ "$RC" -eq 2 ] && has "x: unknown kind magic"; then pass "an unknown kind is refused"; else fail "unknown kind" "rc=$RC" "$OUT"; fi
}

test_a_missing_field_is_refused() {
  new_case
  manifest '[{"id": "x", "kind": "program", "why": "w", "profile": "run", "platforms": ["darwin"], "install": {"brew": "x"}}]'
  run list
  if [ "$RC" -eq 2 ] && has 'x: program needs "command"'; then pass "a missing field is refused"; else fail "missing field" "rc=$RC" "$OUT"; fi
}

test_a_command_link_with_no_name_is_refused() {
  new_case
  manifest '[{"id": "x", "kind": "command_link", "why": "w", "profile": "run", "source": {"repo": "bin/x"}}]'
  run list
  if [ "$RC" -eq 2 ] && has 'x: command_link needs "name"'; then pass "a command link with no name is refused"; else fail "command link name" "rc=$RC" "$OUT"; fi
}

test_a_command_link_sourced_outside_the_repository_is_refused() {
  new_case
  manifest '[{"id": "x", "kind": "command_link", "why": "w", "profile": "run", "name": "x", "source": {"env": "X_ROOT", "path": "x"}}]'
  run list
  if [ "$RC" -eq 2 ] && has 'x: a command_link source is a path in the repository ("repo")'; then
    pass "a command link sourced outside the repository is refused"
  else
    fail "command link source" "rc=$RC" "$OUT"
  fi
}

# The broken manifest stands between two good ones, whose entries alone must not
# pass for the whole.
test_a_broken_manifest_fails_the_load_naming_it() {
  local name body
  while IFS='|' read -r name body; do
    new_case
    mkdir -p "$CASE/module/broken" "$CASE/module/good"
    printf '%s' "$body" >"$CASE/module/broken/requirements.json"
    printf '{"system": "good", "requirements": []}\n' >"$CASE/module/good/requirements.json"
    manifest '[]' '["broken/requirements.json", "good/requirements.json"]'
    run list
    if [ "$RC" -eq 2 ] && has "load: $CASE/module/broken/requirements.json is no manifest" && ! has "good/requirements.json is no manifest"; then
      pass "a manifest that is $name fails the load, named"
    else fail "manifest that is $name" "rc=$RC" "$OUT"; fi
  done <<'ROWS'
cut short|{"system":
empty|
without requirements|{"system": "broken"}
no object|[]
ROWS
}

test_a_bad_profile_is_refused() {
  new_case
  manifest '[{"id": "x", "kind": "env", "why": "w", "profile": "sometimes", "name": "X", "doc": "d"}]'
  run list
  if [ "$RC" -eq 2 ] && has "profile must be run or dev, not sometimes"; then pass "a bad profile is refused"; else fail "bad profile" "rc=$RC" "$OUT"; fi
}

test_a_missing_include_is_refused() {
  new_case
  manifest '[]' '["nowhere/requirements.json"]'
  run list
  if [ "$RC" -eq 2 ] && has "includes nowhere/requirements.json, which does not exist"; then pass "a missing include is refused"; else fail "missing include" "rc=$RC" "$OUT"; fi
}

test_a_shared_id_declared_differently_is_refused() {
  new_case
  mkdir -p "$CASE/module/sub"
  printf '{"system": "sub", "requirements": [%s]}\n' "${PROGRAM/brew\": \"tool/brew\": \"other}" >"$CASE/module/sub/requirements.json"
  manifest "[$PROGRAM]" '["sub/requirements.json"]'
  run list
  if [ "$RC" -eq 2 ] && has "tool: declared differently by"; then pass "a shared id declared differently is refused"; else fail "differing shared id" "rc=$RC" "$OUT"; fi
}

test_a_shared_id_declared_identically_loads_once() {
  new_case
  mkdir -p "$CASE/module/sub"
  printf '{"system": "sub", "requirements": [%s]}\n' "$PROGRAM" >"$CASE/module/sub/requirements.json"
  manifest "[$PROGRAM]" '["sub/requirements.json"]'
  run list
  if [ "$RC" -eq 0 ] && [ "$(printf '%s\n' "$OUT" | grep -c '^tool	')" -eq 1 ]; then pass "a shared id declared identically loads once"; else fail "identical shared id" "rc=$RC" "$OUT"; fi
}

# ---------------------------------------------------------------------------
# Selection.
# ---------------------------------------------------------------------------

test_the_run_profile_leaves_dev_entries_out() {
  new_case
  manifest "[$PROGRAM, ${PROGRAM/\"id\": \"tool\"/\"id\": \"devtool\"}]"
  sed -i '' 's/"id": "devtool", "kind": "program", "why": "the case needs it", "profile": "run"/"id": "devtool", "kind": "program", "why": "the case needs it", "profile": "dev"/' "$CASE/module/requirements.json"
  run list --profile run
  if [ "$RC" -eq 0 ] && has "tool	" && ! has "devtool"; then pass "--profile run leaves dev entries out"; else fail "profile selection" "rc=$RC" "$OUT"; fi
}

# mixed_entries: an entry of each profile, and one of another platform, none met.
mixed_entries() {
  local of_run="${PROGRAM/\"id\": \"tool\"/\"id\": \"of-run\"}"
  local of_dev="${of_run/of-run/of-dev}" of_linux="${of_run/of-run/of-linux}"
  manifest "[$of_run, ${of_dev/\"profile\": \"run\"/\"profile\": \"dev\"}, ${of_linux/darwin/linux}]"
}

test_check_and_install_act_on_the_profiles_entries_of_this_platform() {
  local bad="" profile want verb
  while read -r profile want; do
    for verb in check install; do
      new_case; mixed_entries
      run "$verb" --profile "$profile"
      [ "$(grep -oE '^\[requirements\] (missing|ok) +of-[a-z]+' <<<"$OUT" | grep -oE 'of-[a-z]+$' | paste -sd, -)" = "$want" ] || bad="$bad [$verb $profile: rc=$RC $OUT]"
    done
  done <<'EOF'
run of-run
dev of-dev
all of-run,of-dev
EOF
  if [ -z "$bad" ]; then pass "check and install act on the profile's entries of this platform alone"; else fail "entries acted on:$bad"; fi
}

test_uninstall_acts_on_every_profiles_entries_of_this_platform() {
  local out
  out="$(REQUIREMENTS_SH_LIB=1 ZETTEL_REQUIREMENTS_PLATFORM=darwin bash -c '
    . "$1"
    uninstall_entry() { field "$1" .id; }
    purge_legacy_hook_entries() { :; }
    entry() { printf "{\"id\":\"%s\",\"kind\":\"%s\",\"profile\":\"%s\",\"platforms\":[\"%s\"]}\n" "$@"; }
    ENTRIES="$(entry holder socket_holder run darwin; entry a program run darwin; entry b program dev darwin; entry c program run linux)"
    index_fields; cmd_uninstall' _ "$RUNNER" 2>&1 | grep -v "^\[requirements\]")"
  if [ "$out" = $'a\nb\nholder' ]; then
    pass "uninstall acts on every profile's entries of this platform, the socket holders last"
  else fail "uninstall's entries" "$out"; fi
}

test_another_platforms_entry_is_left_out() {
  new_case
  manifest "[$PROGRAM]"
  PLATFORM=linux run list
  if [ "$RC" -eq 0 ] && [ -z "$OUT" ]; then pass "a darwin-only entry is left out on linux"; else fail "platform selection" "rc=$RC" "$OUT"; fi
}

# ---------------------------------------------------------------------------
# program.
# ---------------------------------------------------------------------------

test_a_present_program_is_ok() {
  new_case; manifest "[$PROGRAM]"; tool tool "hi"
  run check
  if [ "$RC" -eq 0 ] && has "ok          tool: $CASE/stubs/tool"; then pass "a present program is ok"; else fail "present program" "rc=$RC" "$OUT"; fi
}

test_a_missing_program_fails_the_check_with_its_fix() {
  new_case; manifest "[$PROGRAM]"
  run check
  if [ "$RC" -eq 1 ] && has "missing     tool: tool is not on PATH" && has "Fix: brew install tool" && [ ! -s "$CASE/transcript" ]; then
    pass "a missing program fails the check, names its fix, and installs nothing"
  else fail "missing program" "rc=$RC" "$OUT"; fi
}

test_a_program_at_its_minimum_is_ok() {
  new_case; manifest "[$VERSIONED]"; tool tool "tool 3.0"
  run check
  if [ "$RC" -eq 0 ] && has "ok          tool: $CASE/stubs/tool 3.0"; then pass "a program at its minimum version is ok"; else fail "minimum version" "rc=$RC" "$OUT"; fi
}

test_a_program_below_its_minimum_is_outdated() {
  new_case; manifest "[$VERSIONED]"; tool tool "tool 2.0.0"
  run check
  if [ "$RC" -eq 1 ] && has "outdated    tool: $CASE/stubs/tool is 2.0.0, older than 3.0"; then pass "a program below its minimum is outdated"; else fail "outdated program" "rc=$RC" "$OUT"; fi
}

test_a_failing_version_query_is_failed() {
  new_case; manifest "[$VERSIONED]"; tool tool "boom" 3
  run check
  if [ "$RC" -eq 1 ] && has "failed      tool: $CASE/stubs/tool --version failed: boom"; then pass "a failing version query is failed"; else fail "failing version query" "rc=$RC" "$OUT"; fi
}

test_a_version_answer_with_no_number_is_failed() {
  new_case; manifest "[$VERSIONED]"; tool tool "usage: tool"
  run check
  if [ "$RC" -eq 1 ] && has "answered no version: usage: tool"; then pass "a version answer with no number is failed"; else fail "no version number" "rc=$RC" "$OUT"; fi
}

test_install_brews_a_missing_program() {
  new_case; manifest "[$PROGRAM]"
  EXTRA_ENV="STUB_BREW_PROVIDES=tool" run install
  if [ "$RC" -eq 0 ] && ran "brew install tool" && has "install: tool is missing" && has "ok          tool:"; then
    pass "install brews a missing program and re-checks it"
  else fail "brew install" "rc=$RC" "$OUT" "$(cat "$CASE/transcript")"; fi
}

test_install_upgrades_an_outdated_program() {
  new_case; manifest "[$VERSIONED]"; tool tool "tool 2.0"; : >"$CASE/stubs/.brew-has-tool"
  EXTRA_ENV="STUB_BREW_PROVIDES=tool STUB_BREW_VERSION=tool-3.1" run install
  if [ "$RC" -eq 0 ] && ran "brew upgrade tool" && ! ran "brew install"; then pass "install upgrades an outdated program"; else fail "brew upgrade" "rc=$RC" "$OUT" "$(cat "$CASE/transcript")"; fi
}

test_install_taps_and_passes_options() {
  new_case
  manifest '[{"id": "tool", "kind": "program", "why": "w", "profile": "run", "platforms": ["darwin"], "command": "tool", "install": {"brew": "tool@3", "tap": "some/tap", "options": ["--with-x"]}}]'
  EXTRA_ENV="STUB_BREW_PROVIDES=tool" run install
  if [ "$RC" -eq 0 ] && ran "brew tap some/tap" && ran "brew install tool@3 --with-x"; then pass "install taps and passes the formula's options"; else fail "tap and options" "rc=$RC" "$(cat "$CASE/transcript")"; fi
}

test_install_brews_a_cask() {
  new_case
  manifest '[{"id": "tool", "kind": "program", "why": "w", "profile": "run", "platforms": ["darwin"], "command": "tool", "install": {"brew_cask": "toolapp"}}]'
  EXTRA_ENV="STUB_BREW_PROVIDES=tool" run install
  if ran "brew install --cask toolapp"; then pass "install brews a cask"; else fail "cask" "rc=$RC" "$(cat "$CASE/transcript")"; fi
}

test_install_go_installs() {
  new_case
  manifest '[{"id": "tool", "kind": "program", "why": "w", "profile": "run", "platforms": ["darwin"], "command": "tool", "install": {"go_install": "example.com/tool@v1"}}]'
  run install
  if ran "go install example.com/tool@v1"; then pass "install go-installs"; else fail "go install" "rc=$RC" "$(cat "$CASE/transcript")"; fi
}

test_a_manual_program_needs_the_user() {
  new_case
  manifest '[{"id": "tool", "kind": "program", "why": "w", "profile": "run", "platforms": ["darwin"], "command": "tool", "install": {"manual": "Download it from example.com."}}]'
  run install
  if [ "$RC" -eq 1 ] && has "tool was not installed; it needs you: Download it from example.com." && [ ! -s "$CASE/transcript" ]; then
    pass "a manual program needs the user and fails the install"
  else fail "manual program" "rc=$RC" "$OUT"; fi
}

LINUX_PROGRAM='{"id": "tool", "kind": "program", "why": "the case needs it", "profile": "run", "platforms": ["linux"], "command": "tool", "install": {"apt": "tool-deb", "dnf": "tool-rpm", "pacman": ["tool-arch", "tool-extra"], "zypper": "tool-suse"}}'

# fake_linux_package_managers: sudo, apt-get, dnf, pacman and zypper stubs. sudo
# drops its -n and runs the rest, failing instead when STUB_SUDO_EXIT is set;
# an install puts `tool` on PATH.
fake_linux_package_managers() {
  write_stub sudo '[ -n "${STUB_SUDO_EXIT:-}" ] && exit "$STUB_SUDO_EXIT"; [ "$1" = -n ] && shift; exec "$@"'
  local pm
  for pm in apt-get dnf pacman zypper; do
    write_stub "$pm" 'case " $* " in *" install "*|*" -S "*) printf "#!/bin/sh\necho tool\n" >"$STUB_DIR/tool"; chmod +x "$STUB_DIR/tool" ;; esac'
  done
}

test_install_apt_installs_a_missing_linux_program_after_refreshing_its_lists() {
  new_case; manifest "[$LINUX_PROGRAM]"; fake_linux_package_managers
  PLATFORM=linux run install
  if [ "$RC" -eq 0 ] && ran "sudo -n apt-get update -q" && ran "sudo -n apt-get -o DPkg::Lock::Timeout=600 install -y tool-deb" \
     && ! ran "dnf " && has "ok          tool:"; then
    pass "install refreshes apt's lists, apt-installs a missing linux program without prompting, and re-checks it"
  else fail "apt install" "rc=$RC" "$OUT" "$(cat "$CASE/transcript")"; fi
}

test_install_runs_each_linux_package_managers_own_install() {
  local pm want
  while IFS='|' read -r pm want; do
    new_case; manifest "[$LINUX_PROGRAM]"; fake_linux_package_managers
    EXTRA_ENV="ZETTEL_REQUIREMENTS_PACKAGE_MANAGER=$pm" PLATFORM=linux run install
    if [ "$RC" -eq 0 ] && ran "sudo -n $want" && ! ran "apt-get update"; then
      pass "install through $pm runs: $want"
    else fail "$pm install" "rc=$RC" "$OUT" "$(cat "$CASE/transcript")"; fi
  done <<'CASES'
dnf|dnf install -y tool-rpm
pacman|pacman -S --needed --noconfirm tool-arch tool-extra
zypper|zypper --non-interactive install tool-suse
CASES
}

test_the_linux_package_manager_is_apt_before_dnf() {
  new_case; manifest "[$LINUX_PROGRAM]"; fake_linux_package_managers
  PLATFORM=linux run check
  if [ "$RC" -eq 1 ] && has "Fix: sudo apt-get -o DPkg::Lock::Timeout=600 install -y tool-deb"; then pass "with apt and dnf both on PATH, apt is the package manager"; else fail "manager order" "rc=$RC" "$OUT"; fi
}

test_a_failed_linux_install_names_the_command_to_run() {
  new_case; manifest "[$LINUX_PROGRAM]"; fake_linux_package_managers
  EXTRA_ENV="STUB_SUDO_EXIT=1 ZETTEL_REQUIREMENTS_PACKAGE_MANAGER=dnf" PLATFORM=linux run install
  if [ "$RC" -eq 1 ] && has "ERROR: install: sudo dnf install -y tool-rpm failed" \
     && has "install: tool was not installed; it needs you: sudo dnf install -y tool-rpm" && has "missing     tool:"; then
    pass "a linux install sudo cannot run fails and names the command for the user"
  else fail "sudo failure" "rc=$RC" "$OUT"; fi
}

test_a_linux_entry_without_this_managers_package_says_to_add_it() {
  new_case; manifest "[$(jq -c 'del(.install.dnf)' <<<"$LINUX_PROGRAM")]"; fake_linux_package_managers
  EXTRA_ENV="ZETTEL_REQUIREMENTS_PACKAGE_MANAGER=dnf" PLATFORM=linux run install
  if [ "$RC" -eq 1 ] && has "Fix: no dnf package is declared for it; add install.dnf to its manifest entry" && ! ran "sudo"; then
    pass "a linux entry with no package for the machine's manager installs nothing and says to add one"
  else fail "no package" "rc=$RC" "$OUT" "$(cat "$CASE/transcript")"; fi
}

test_a_go_installed_program_is_found_in_the_user_bin_dir() {
  new_case
  manifest '[{"id": "tool", "kind": "program", "why": "w", "profile": "run", "platforms": ["linux"], "command": "tool", "install": {"go_install": "example.com/tool@v1"}}]'
  fake_linux_package_managers
  # go installs into GOBIN, as the real one does, and nowhere when it is unset.
  write_stub go '[ -n "${GOBIN:-}" ] || exit 0; printf "#!/bin/sh\n" >"$GOBIN/tool"; chmod +x "$GOBIN/tool"'
  PLATFORM=linux run install
  if [ "$RC" -eq 0 ] && [ -x "$CASE/home/.local/bin/tool" ]; then
    pass "a go-installed program lands in the user's bin dir and reads installed"
  else fail "go install bin dir" "rc=$RC" "$OUT" "$(cat "$CASE/transcript")"; fi
}

test_a_linux_entry_go_installs_without_a_package() {
  new_case
  manifest '[{"id": "tool", "kind": "program", "why": "w", "profile": "run", "platforms": ["linux"], "command": "tool", "install": {"go_install": "example.com/tool@v1"}}]'
  fake_linux_package_managers
  PLATFORM=linux run install
  if ran "go install example.com/tool@v1" && ! ran "sudo"; then pass "a linux entry with no package go-installs"; else fail "linux go install" "rc=$RC" "$(cat "$CASE/transcript")"; fi
}

test_an_unknown_package_manager_override_is_refused() {
  new_case; manifest "[$LINUX_PROGRAM]"
  EXTRA_ENV="ZETTEL_REQUIREMENTS_PACKAGE_MANAGER=yum" PLATFORM=linux run check
  if [ "$RC" -eq 2 ] && has "ZETTEL_REQUIREMENTS_PACKAGE_MANAGER=yum is not one of: apt dnf pacman zypper"; then
    pass "an unknown package manager override is refused"
  else fail "pm override" "rc=$RC" "$OUT"; fi
}

# release_case [PIN [FILE]]: a linux program installed from a pinned release: a
# tar.gz holding `tool-prod`, pinned to PIN (the archive's real sha256 when
# absent), its entry naming FILE (tool-prod when absent) as the program, served
# by a curl stub that copies the fixture to its -o path.
release_case() {
  new_case
  mkdir -p "$CASE/rel"
  printf '#!/bin/sh\necho tool 1.2.3\n' >"$CASE/rel/tool-prod"
  (cd "$CASE/rel" && /usr/bin/tar -czf fixture.tar.gz tool-prod)
  local pin="${1:-$(shasum -a 256 "$CASE/rel/fixture.tar.gz" | cut -d' ' -f1)}"
  manifest "[{\"id\": \"tool\", \"kind\": \"program\", \"why\": \"w\", \"profile\": \"run\", \"platforms\": [\"linux\"], \"command\": \"tool\", \"install\": {\"release\": {\"file\": \"${2:-tool-prod}\", \"linux-arm64\": {\"url\": \"https://example.test/tool-arm64.tar.gz\", \"sha256\": \"$pin\"}}}}]"
  write_stub curl 'while [ "$#" -gt 0 ]; do [ "$1" = -o ] && { cp "$STUB_DIR/../rel/fixture.tar.gz" "$2"; exit 0; }; shift; done; exit 7'
}

# script_case BODY: a program its publisher's installer installs, the installer
# being BODY, served by a curl stub that writes it to its -o path.
script_case() {
  new_case
  printf '%s\n' "$1" >"$CASE/installer"
  manifest '[{"id": "tool", "kind": "program", "why": "w", "profile": "run", "platforms": ["darwin", "linux"], "command": "tool", "install": {"script": "https://example.test/install.sh", "then": "sign in once"}}]'
  write_stub curl 'while [ "$#" -gt 0 ]; do [ "$1" = -o ] && { cp "$STUB_DIR/../installer" "$2"; exit 0; }; shift; done; exit 7'
}

test_install_runs_a_publishers_own_installer() {
  local plat
  for plat in darwin linux; do
    script_case 'mkdir -p "$HOME/.local/bin"; printf "#!/bin/sh\n" >"$HOME/.local/bin/tool"; chmod +x "$HOME/.local/bin/tool"'
    PLATFORM="$plat" run install
    if [ "$RC" -eq 0 ] && ran "https://example.test/install.sh" && has "ok          tool: $(RELEASED)" \
       && has "install: tool: one step is yours: sign in once"; then
      pass "install runs a publisher's own installer, then names the step left to the user ($plat)"
    else fail "installer script on $plat" "rc=$RC" "$OUT"; fi
  done
}

test_a_publishers_installer_that_fails_fails_the_install() {
  script_case 'exit 3'
  run install
  if [ "$RC" -eq 1 ] && has "ERROR: install: tool: the installer https://example.test/install.sh failed (exit 3)" && ! has "one step is yours"; then
    pass "a publisher's installer that fails is named, and fails the install"
  else fail "failing installer script" "rc=$RC" "$OUT"; fi
}

test_a_publishers_installer_that_does_not_download_runs_nothing() {
  script_case 'touch "$HOME/ran"'
  write_stub curl 'exit 22'
  run install
  if [ "$RC" -eq 1 ] && has "ERROR: install: tool: downloading https://example.test/install.sh failed" && [ ! -e "$CASE/home/ran" ]; then
    pass "a publisher's installer that does not download is named, and nothing runs"
  else fail "undownloaded installer script" "rc=$RC" "$OUT"; fi
}

test_a_missing_script_program_names_the_installer_as_its_fix() {
  script_case 'exit 0'
  run check
  if [ "$RC" -eq 1 ] && has "Fix: download https://example.test/install.sh and run it with bash, then sign in once" && ! ran "curl"; then
    pass "a missing program with a publisher's installer names it as the fix, and check downloads nothing"
  else fail "installer script fix" "rc=$RC" "$OUT"; fi
}

RELEASED() { printf '%s\n' "$CASE/home/.local/bin/tool"; }

test_install_installs_a_pinned_release_into_the_bin_dir() {
  release_case
  EXTRA_ENV="ZETTEL_REQUIREMENTS_ARCH=aarch64" PLATFORM=linux run install
  if [ "$RC" -eq 0 ] && [ -x "$(RELEASED)" ] && [ "$("$(RELEASED)")" = "tool 1.2.3" ] && ran "curl -fsSL --retry 2 -o" \
     && has "install: tool: installed $(RELEASED) from https://example.test/tool-arm64.tar.gz" && has "ok          tool: $(RELEASED)" \
     && [ ! -e "$CASE/home/.local/bin/.tool.new" ]; then
    pass "install downloads the release pinned for this machine, checks it, and installs its program into the bin dir, where check finds it"
  else fail "release install" "rc=$RC" "$OUT" "$(cat "$CASE/transcript")"; fi
}

test_a_missing_release_program_names_the_download_as_its_fix() {
  release_case
  EXTRA_ENV="ZETTEL_REQUIREMENTS_ARCH=arm64" PLATFORM=linux run check
  if [ "$RC" -eq 1 ] && has "Fix: download the pinned https://example.test/tool-arm64.tar.gz and install its tool-prod as $(RELEASED)" && [ ! -s "$CASE/transcript" ]; then
    pass "a missing release program's fix names the pinned download, and check downloads nothing"
  else fail "release fix" "rc=$RC" "$OUT"; fi
}

test_a_release_unlike_its_pin_installs_nothing() {
  release_case 0000000000000000000000000000000000000000000000000000000000000000
  EXTRA_ENV="ZETTEL_REQUIREMENTS_ARCH=arm64" PLATFORM=linux run install
  if [ "$RC" -eq 1 ] && has "ERROR: install: tool: https://example.test/tool-arm64.tar.gz has sha256" \
     && has "not the pinned 0000000000000000000000000000000000000000000000000000000000000000; the upstream copy changed, so re-pin the entry" \
     && [ ! -e "$(RELEASED)" ]; then
    pass "a release whose archive is not the pinned one is refused and installs nothing"
  else fail "release pin" "rc=$RC" "$OUT"; fi
}

test_a_machine_with_no_pinned_release_installs_nothing_and_says_to_pin_one() {
  release_case
  EXTRA_ENV="ZETTEL_REQUIREMENTS_ARCH=x86_64" PLATFORM=linux run install
  if [ "$RC" -eq 1 ] && has "ERROR: install: tool: no release is pinned for linux-amd64; add install.release.linux-amd64 to its manifest entry" \
     && has "Fix: no release is pinned for linux-amd64" && ! ran "curl" && [ ! -e "$(RELEASED)" ]; then
    pass "a machine the entry pins no release for downloads nothing and says which pin to add"
  else fail "release machine" "rc=$RC" "$OUT" "$(cat "$CASE/transcript")"; fi
}

test_a_release_lacking_its_program_installs_nothing() {
  release_case "" other-name
  EXTRA_ENV="ZETTEL_REQUIREMENTS_ARCH=arm64" PLATFORM=linux run install
  if [ "$RC" -eq 1 ] && has "ERROR: install: tool: https://example.test/tool-arm64.tar.gz holds no other-name; fix the entry's install.release.file" && [ ! -e "$(RELEASED)" ]; then
    pass "a release archive lacking the entry's program is refused and installs nothing"
  else fail "release file" "rc=$RC" "$OUT"; fi
}

test_a_failed_release_download_installs_nothing() {
  release_case
  write_stub curl 'exit 22'
  EXTRA_ENV="ZETTEL_REQUIREMENTS_ARCH=arm64" PLATFORM=linux run install
  if [ "$RC" -eq 1 ] && has "ERROR: install: tool: downloading https://example.test/tool-arm64.tar.gz failed" && [ ! -e "$(RELEASED)" ]; then
    pass "a failed release download is reported and installs nothing"
  else fail "release download" "rc=$RC" "$OUT"; fi
}

test_a_release_that_is_not_an_archive_installs_nothing() {
  release_case
  printf 'not an archive\n' >"$CASE/rel/fixture.tar.gz"
  manifest "$(jq -c --arg pin "$(shasum -a 256 "$CASE/rel/fixture.tar.gz" | cut -d' ' -f1)" '.requirements | .[0].install.release["linux-arm64"].sha256 = $pin' "$CASE/module/requirements.json")"
  EXTRA_ENV="ZETTEL_REQUIREMENTS_ARCH=arm64" PLATFORM=linux run install
  if [ "$RC" -eq 1 ] && has "ERROR: install: tool: https://example.test/tool-arm64.tar.gz is not a tar.gz tar can unpack" && [ ! -e "$(RELEASED)" ]; then
    pass "a release that is not a tar.gz is reported and installs nothing"
  else fail "release archive" "rc=$RC" "$OUT"; fi
}

test_a_release_lacking_a_field_is_refused() {
  local path want
  while IFS='|' read -r path want; do
    release_case
    manifest "$(jq -c "del($path) | .requirements" "$CASE/module/requirements.json")"
    PLATFORM=linux run check
    if [ "$RC" -eq 2 ] && has "$want"; then pass "a release lacking $path is refused, naming it"; else fail "release field $path" "rc=$RC" "$OUT"; fi
  done <<'CASES'
.requirements[0].install.release.file|tool: an install.release needs "file"
.requirements[0].install.release["linux-arm64"].sha256|tool: install.release.linux-arm64 needs "sha256"
.requirements[0].install.release["linux-arm64"].url|tool: install.release.linux-arm64 needs "url"
CASES
}

test_a_program_in_the_bin_dir_is_found_when_the_dir_is_not_on_path() {
  new_case; manifest "[$PROGRAM]"
  mkdir -p "$CASE/home/.local/bin" && printf '#!/bin/sh\n' >"$CASE/home/.local/bin/tool" && chmod +x "$CASE/home/.local/bin/tool"
  run check
  if [ "$RC" -eq 0 ] && has "ok          tool: $CASE/home/.local/bin/tool"; then
    pass "a program in the user's bin dir is found even when that dir is not on PATH"
  else fail "bin dir lookup" "rc=$RC" "$OUT"; fi
}

test_machine_names_the_platform_and_the_publishers_arch() {
  local bad="" arch want got
  # shellcheck source=/dev/null
  REQUIREMENTS_SH_LIB=1 source "$RUNNER"
  while read -r arch want; do
    got="$(ZETTEL_REQUIREMENTS_PLATFORM=linux ZETTEL_REQUIREMENTS_ARCH="$arch" machine)"
    [ "$got" = "$want" ] || bad="$bad [$arch -> $got, want $want]"
  done <<'CASES'
aarch64 linux-arm64
arm64 linux-arm64
x86_64 linux-amd64
riscv64 linux-riscv64
CASES
  if [ -z "$bad" ]; then pass "machine names the platform and the arch as publishers spell it"; else fail "machine:$bad"; fi
}

test_an_unmet_optional_entry_does_not_fail_the_run() {
  new_case
  manifest '[{"id": "tool", "kind": "program", "why": "nice to have", "profile": "run", "optional": true, "platforms": ["darwin"], "command": "tool", "install": {"brew": "tool"}}]'
  run check
  if [ "$RC" -eq 0 ] && has "optional    tool (missing): tool is not on PATH; nice to have"; then pass "an unmet optional entry is reported and does not fail the run"; else fail "optional entry" "rc=$RC" "$OUT"; fi
}

# ---------------------------------------------------------------------------
# env.
# ---------------------------------------------------------------------------

ENV_ENTRY='{"id": "var", "kind": "env", "why": "w", "profile": "run", "name": "SOME_VAR", "doc": "docs/X.md"}'

test_a_set_variable_is_ok() {
  new_case; manifest "[$ENV_ENTRY]"
  EXTRA_ENV="SOME_VAR=yes" run check
  if [ "$RC" -eq 0 ] && has "ok          var: SOME_VAR is set"; then pass "a set variable is ok"; else fail "set variable" "rc=$RC" "$OUT"; fi
}

test_an_unset_variable_needs_the_user() {
  new_case; manifest "[$ENV_ENTRY]"
  run install
  if [ "$RC" -eq 1 ] && has "needs-user  var: SOME_VAR is not set" && has "set SOME_VAR in your shell profile, then run \`bin/zettel-emacs-refresh\` (see docs/X.md)" && ! has "installing"; then
    pass "an unset variable needs the user and is never installed"
  else fail "unset variable" "rc=$RC" "$OUT"; fi
}

# ---------------------------------------------------------------------------
# freeze_apps.
# ---------------------------------------------------------------------------

FREEZE_ENTRY='{"id": "freeze", "kind": "freeze_apps", "why": "w", "profile": "run", "optional": true, "platforms": ["darwin"], "name": "FREEZE_VAR", "binary": "freezer", "doc": "docs/X.md"}'

# freeze_binary BODY: the built program in the case's cache bin dir.
freeze_binary() {
  mkdir -p "$Z/bin"
  printf '#!/bin/sh\n%s\n' "$1" >"$Z/bin/freezer"
  chmod +x "$Z/bin/freezer"
}

test_a_freeze_list_is_ok_and_reported() {
  new_case; manifest "[$FREEZE_ENTRY]"
  freeze_binary 'echo "FREEZE_VAR freezes: Slack"; exit 0'
  run check
  if [ "$RC" -eq 0 ] && has "ok          freeze: FREEZE_VAR freezes: Slack"; then pass "a freeze list is ok and reported"; else fail "freeze list" "rc=$RC" "$OUT"; fi
}

test_a_freeze_value_of_none_is_flagged_as_freezing_nothing() {
  new_case; manifest "[$FREEZE_ENTRY]"
  freeze_binary 'echo "FREEZE_VAR=none: no application is frozen while the lid is closed"; exit 3'
  run check
  if [ "$RC" -eq 0 ] && has "optional    freeze (needs-user): FREEZE_VAR=none: no application is frozen" && has "freeze-survey"; then pass "none is flagged as freezing nothing"; else fail "freeze none" "rc=$RC" "$OUT"; fi
}

test_a_refused_freeze_value_is_reported() {
  new_case; manifest "[$FREEZE_ENTRY]"
  freeze_binary 'echo "FREEZE_VAR entry Emacs is never frozen" >&2; exit 1'
  run check
  if has "freeze (needs-user): FREEZE_VAR entry Emacs is never frozen"; then pass "a refused freeze value is reported"; else fail "freeze refused" "rc=$RC" "$OUT"; fi
}

test_an_unbuilt_freeze_program_is_reported_not_guessed() {
  new_case; manifest "[$FREEZE_ENTRY]"
  run check
  if has "freeze (needs-user): FREEZE_VAR cannot be read until" && has "run install so"; then pass "an unbuilt freeze program is reported"; else fail "freeze unbuilt" "rc=$RC" "$OUT"; fi
}

test_install_never_installs_a_freeze_value() {
  new_case; manifest "[$FREEZE_ENTRY]"
  freeze_binary 'echo "FREEZE_VAR=none: no application is frozen"; exit 3'
  run install
  if ! has "installing"; then pass "install never installs a freeze value"; else fail "freeze install" "rc=$RC" "$OUT"; fi
}

# ---------------------------------------------------------------------------
# hotspot_low_data.
# ---------------------------------------------------------------------------

HOTSPOT_ENTRY='{"id": "hotspot", "kind": "hotspot_low_data", "why": "w", "profile": "run", "optional": true, "platforms": ["darwin"], "name": "HOTSPOT_VAR", "binary": "freezer", "doc": "docs/X.md"}'

test_a_marked_hotspot_is_ok() {
  new_case; manifest "[$HOTSPOT_ENTRY]"
  freeze_binary 'echo "connection Phone is marked metered"; exit 0'
  run check
  if [ "$RC" -eq 0 ] && has "ok          hotspot: connection Phone is marked metered"; then pass "a marked hotspot is ok"; else fail "hotspot ok" "rc=$RC" "$OUT"; fi
}

test_an_unmarked_hotspot_is_installed_with_set() {
  new_case; manifest "[$HOTSPOT_ENTRY]"
  freeze_binary 'if [ "$2" = set ]; then touch "$(dirname "$0")/set-ran"; echo marked; exit 0; fi; if [ -e "$(dirname "$0")/set-ran" ]; then echo marked; exit 0; fi; echo "not marked"; exit 4'
  run install
  if [ -e "$Z/bin/set-ran" ] && has "ok          hotspot: marked"; then pass "an unmarked hotspot is installed with set"; else fail "hotspot set" "rc=$RC" "$OUT"; fi
}

test_a_hotspot_only_the_owner_can_mark_needs_the_user() {
  new_case; manifest "[$HOTSPOT_ENTRY]"
  freeze_binary 'echo "Low Data Mode cannot be read without administrator rights"; exit 3'
  run install
  if [ "$RC" -eq 0 ] && has "optional    hotspot (needs-user): Low Data Mode cannot be read" && has "hotspot-data confirm" && ! has "installing"; then pass "an owner-only hotspot needs the user and is never installed"; else fail "hotspot owner" "rc=$RC" "$OUT"; fi
}

test_a_failed_hotspot_check_is_reported() {
  new_case; manifest "[$HOTSPOT_ENTRY]"
  freeze_binary 'echo "nmcli: no such connection" >&2; exit 1'
  run check
  if has "hotspot (needs-user): nmcli: no such connection"; then pass "a failed hotspot check is reported"; else fail "hotspot failed" "rc=$RC" "$OUT"; fi
}

test_an_unbuilt_hotspot_program_is_reported_not_guessed() {
  new_case; manifest "[$HOTSPOT_ENTRY]"
  run check
  if has "hotspot (needs-user): the hotspot's low-data setting cannot be read until" && has "run install so"; then pass "an unbuilt hotspot program is reported"; else fail "hotspot unbuilt" "rc=$RC" "$OUT"; fi
}

# ---------------------------------------------------------------------------
# group.
# ---------------------------------------------------------------------------

GROUP_ENTRY='{"id": "lid", "kind": "group", "why": "w", "profile": "run", "platforms": ["linux"], "name": "input"}'

test_a_user_in_the_group_is_ok() {
  new_case; manifest "[$GROUP_ENTRY]"
  write_stub id 'echo "users input wheel"'
  PLATFORM=linux run check
  if [ "$RC" -eq 0 ] && has "ok          lid: " && has "is in the input group"; then pass "a user in the group is ok"; else fail "in group" "rc=$RC" "$OUT"; fi
}

test_a_user_outside_the_group_needs_an_administrator() {
  new_case; manifest "[$GROUP_ENTRY]"
  write_stub id 'echo "users inputs wheel"'
  PLATFORM=linux run install
  if [ "$RC" -eq 1 ] && has "needs-user  lid: " && has "is not in the input group" && has "sudo usermod -aG input" && ! has "installing"; then
    pass "a user outside the group needs an administrator and is never installed"
  else fail "outside group" "rc=$RC" "$OUT"; fi
}

test_a_group_entry_needs_its_name() {
  new_case; manifest '[{"id": "lid", "kind": "group", "why": "w", "profile": "run", "platforms": ["linux"]}]'
  PLATFORM=linux run check
  if [ "$RC" -ne 0 ] && has 'lid: group needs "name"'; then pass "a group entry without its name is refused"; else fail "group validation" "rc=$RC" "$OUT"; fi
}

# ---------------------------------------------------------------------------
# emacs.
# ---------------------------------------------------------------------------

EMACS_ENTRY='{"id": "emacs", "kind": "emacs", "why": "w", "profile": "run", "platforms": ["darwin"], "command": "emacs", "min": "30.1", "features": ["xwidget-internal"], "install": {"brew": "emacs-plus@30"}}'

# fake_emacs VERSION LACKING [REVISION [CONFIGURED]]: an emacs stub answering
# --batch's questions: its version, the features it lacks, the commit it was
# built from (the one a source install's `make install` records in
# .emacs-revision, once there is one), and its configuration features.
fake_emacs() {
  cat >"$CASE/stubs/emacs" <<EOF
#!/bin/sh
case "\$3" in
  *emacs-version*) printf '%s' "$1" ;;
  *featurep*) printf '%s' "$2" ;;
  *emacs-repository-version*)
    if [ -f "\$STUB_DIR/.emacs-revision" ]; then cat "\$STUB_DIR/.emacs-revision"; else printf '%s' "${3:-}"; fi ;;
  *system-configuration-features*) printf '%s' "${4:-}" ;;
esac
EOF
  chmod +x "$CASE/stubs/emacs"
  # A source install's app holds the same stub: on macOS the configured app is
  # the one Emacs the check reads (check_emacs).
  mkdir -p "$CASE/Applications/Zettel Emacs.app/Contents/MacOS"
  cp "$CASE/stubs/emacs" "$CASE/Applications/Zettel Emacs.app/Contents/MacOS/emacs"
  # The app opens with this checkout's starter, for the case's home.
  mkdir -p "$CASE/Applications/Zettel Emacs.app/Contents/Resources"
  printf '%s\n' "$Z" >"$CASE/Applications/Zettel Emacs.app/Contents/Resources/zettel-home"
  starter_source_hash >"$CASE/Applications/Zettel Emacs.app/Contents/Resources/zettel-starter-source"
}

# starter_source_hash: the sha256 of the starter's source, as the app records it.
starter_source_hash() { shasum -a 256 "$MODULE/src/launcher/EmacsStarter/starter.c" | cut -d' ' -f1; }

test_an_emacs_with_its_features_is_ok() {
  new_case; manifest "[$EMACS_ENTRY]"; fake_emacs 30.2 ""
  run check
  if [ "$RC" -eq 0 ] && has "ok          emacs: $CASE/stubs/emacs Emacs 30.2"; then pass "an emacs at its version with its features is ok"; else fail "emacs ok" "rc=$RC" "$OUT"; fi
}

test_an_emacs_lacking_a_feature_is_outdated() {
  new_case; manifest "[$EMACS_ENTRY]"; fake_emacs 30.2 "xwidget-internal"
  run check
  if [ "$RC" -eq 1 ] && has "outdated    emacs: $CASE/stubs/emacs (Emacs 30.2) lacks: xwidget-internal"; then pass "an emacs lacking a feature is outdated, naming it"; else fail "emacs feature" "rc=$RC" "$OUT"; fi
}

test_an_old_emacs_is_outdated() {
  new_case; manifest "[$EMACS_ENTRY]"; fake_emacs 29.4 ""
  run check
  if [ "$RC" -eq 1 ] && has "is Emacs 29.4, older than 30.1"; then pass "an old emacs is outdated"; else fail "old emacs" "rc=$RC" "$OUT"; fi
}

PINNED=cc023ace88da219c9e77740b9e180ea648fc4759

# source_emacs_entry: an emacs entry built from a source repository at PINNED,
# for macOS and Linux: its macOS app under the case's own Applications dir, its
# Linux build installed under the case's home.
source_emacs_entry() {
  printf '%s' '{"id": "emacs", "kind": "emacs", "why": "w", "profile": "run", "platforms": ["darwin", "linux"], "command": "emacs", "min": "30.2", "features": ["xwidget-internal"], "revision": "'"$PINNED"'", "configuration_features": ["XWIDGETS", "NATIVE_COMP"], "install": {"source": {"repo": "https://example.test/fork/zettel-emacs.git", "darwin": {"configuration_features": ["NS"], "deps": {"brew": ["autoconf", "tree-sitter"]}, "configure": ["--with-xwidgets", "LIBS={brew:tree-sitter}/lib/x.a", "CPPFLAGS=-I{brew}/include"], "app": "'"$CASE"'/Applications/Zettel Emacs.app"}, "linux": {"configuration_features": ["GTK3"], "deps": {"apt": ["autoconf", "libgccjit-{gcc-major}-dev", "libgtk-3-dev"], "dnf": ["autoconf", "libgccjit-devel"]}, "configure": ["--with-x-toolkit=gtk3", "--prefix={home}/.local"]}}}}'
}

# source_manifest: the case's manifest holding the source emacs entry and the
# local signing identity its macOS install signs the app with.
source_manifest() {
  manifest "[$(source_emacs_entry), {\"id\": \"local-signing\", \"kind\": \"signing_identity\", \"why\": \"w\", \"profile\": \"run\", \"name\": \"case signing\", \"platforms\": [\"darwin\"]}]"
}

# fake_source_build: git, make and the checkout's own autogen.sh and configure
# as stubs. The checkout writes autogen.sh and configure into the work tree;
# configure exits STUB_CONFIGURE_EXIT; `make install` makes the app (unless
# STUB_MAKE_NO_APP) and records the checked-out revision as the one the fake
# emacs was built from.
fake_source_build() {
  write_stub git '
dir="$2"; shift 2
case "$1" in
  checkout)
    printf "%s" "$4" >"$dir/.checked-out"
    for s in autogen.sh configure; do
      printf "#!/bin/bash\nprintf \"%%s %%s\\\\n\" \"%s\" \"\$*\" >>\"\$STUB_DIR/../transcript\"\n" "$s" >"$dir/$s"
      chmod +x "$dir/$s"
    done
    printf "exit \${STUB_CONFIGURE_EXIT:-0}\n" >>"$dir/configure" ;;
esac'
  write_stub make '
if [ "$1" = install ] && [ -z "${STUB_MAKE_NO_APP:-}" ]; then
  mkdir -p nextstep/Emacs.app/Contents/MacOS && echo new >nextstep/Emacs.app/marker
  cp "$STUB_DIR/emacs" nextstep/Emacs.app/Contents/MacOS/emacs
  cp .checked-out "$STUB_DIR/.emacs-revision"
fi'
  # The signing identity's keychain and the tools that brand and sign the app:
  # STUB_PLUTIL_EXIT and STUB_CODESIGN_EXIT fail them, STUB_NO_IDENTITY empties
  # the keychain.
  write_stub security '[ -n "${STUB_NO_IDENTITY:-}" ] || printf "  1) 0123456789ABCDEF0123456789ABCDEF01234567 \"case signing\"\n"'
  write_stub plutil 'exit "${STUB_PLUTIL_EXIT:-0}"'
  write_stub codesign 'exit "${STUB_CODESIGN_EXIT:-0}"'
  # cc ... -o OUT SOURCE: the starter, unless STUB_CC_EXIT fails it.
  write_stub cc '
[ "${STUB_CC_EXIT:-0}" -eq 0 ] || exit "$STUB_CC_EXIT"
while [ "$1" != -o ]; do shift; done
echo starter >"$2"'
  mkdir -p "$CASE/Applications/Zettel Emacs.app" && echo old >"$CASE/Applications/Zettel Emacs.app/marker"
}

# no_backup: whether the case's Applications dir holds no moved-aside app.
no_backup() { ! ls -d "$CASE/Applications/Emacs-"*.app >/dev/null 2>&1; }

test_an_emacs_at_its_pinned_revision_is_ok() {
  new_case; manifest "[$(source_emacs_entry)]"; fake_emacs 30.2 "" "$PINNED" "NS XWIDGETS NATIVE_COMP"
  run check
  if [ "$RC" -eq 0 ] && has "ok          emacs: $CASE/Applications/Zettel Emacs.app/Contents/MacOS/emacs Emacs 30.2 at $PINNED"; then pass "an emacs built from its pinned revision with its configuration is ok"; else fail "pinned emacs ok" "rc=$RC" "$OUT"; fi
}

test_an_emacs_app_without_this_checkouts_starter_is_outdated() {
  local what bad=""
  for what in "zettel-home /another/home" "zettel-starter-source 0"; do
    new_case; manifest "[$(source_emacs_entry)]"; fake_emacs 30.2 "" "$PINNED" "NS XWIDGETS NATIVE_COMP"
    printf '%s\n' "${what#* }" >"$CASE/Applications/Zettel Emacs.app/Contents/Resources/${what%% *}"
    run check
    if [ "$RC" -ne 1 ] || ! has "outdated    emacs: $CASE/Applications/Zettel Emacs.app does not open with this checkout's starter for $Z"; then bad="$bad [$what: rc=$RC $OUT]"; fi
  done
  if [ -z "$bad" ]; then pass "an app whose starter names another home, or is another source's, is outdated"; else fail "starter check" "$bad"; fi
}

test_an_emacs_app_wanting_only_its_starter_is_branded_and_not_built() {
  new_case; source_manifest; fake_emacs 30.2 "" "$PINNED" "NS XWIDGETS NATIVE_COMP"; fake_source_build
  local app="$CASE/Applications/Zettel Emacs.app"
  rm "$app/Contents/Resources/zettel-home"
  run install
  if [ "$RC" -eq 0 ] && ! ran "git -C .* fetch" && ! grep -q '^make' "$CASE/transcript" \
     && [ "$(cat "$app/Contents/MacOS/zettel-starter")" = starter ] && [ "$(cat "$app/marker")" = old ] \
     && [ "$(cat "$app/Contents/Resources/zettel-home")" = "$Z" ] \
     && [ "$(cat "$app/Contents/Resources/zettel-starter-source")" = "$(starter_source_hash)" ] \
     && ran "plutil -replace CFBundleExecutable -string zettel-starter $app.new/Contents/Info.plist" \
     && ran "codesign --force --sign 0123456789ABCDEF0123456789ABCDEF01234567 --identifier app.zettel.emacs $app.new/Contents/MacOS/Emacs"; then
    pass "an app right in all but its starter gets it, and its signature, without a build"
  else fail "starter alone" "rc=$RC" "$OUT" "$(cat "$CASE/transcript")"; fi
}

# listed_ids: the ids `list` prints, in the order install takes them.
listed_ids() { printf '%s\n' "$OUT" | cut -f1 | paste -sd' ' -; }

test_entries_install_after_what_makes_them() {
  new_case
  manifest '[{"id": "link", "kind": "skill_link", "why": "w", "profile": "run", "name": "n", "source": {"module": "s"}},
    {"id": "plugin", "kind": "program", "why": "w", "profile": "dev", "platforms": ["darwin"], "command": "plugin", "install": {"go_install": "x@v1"}},
    {"id": "signing", "kind": "signing_identity", "why": "w", "profile": "run", "platforms": ["darwin"], "name": "case signing"},
    {"id": "first", "kind": "program", "why": "w", "profile": "run", "platforms": ["darwin"], "command": "first", "install": {"brew": "first"}}]' '["sub/requirements.json"]'
  mkdir -p "$CASE/module/sub"
  printf '{"system": "sub", "requirements": [{"id": "go", "kind": "program", "why": "w", "profile": "run", "platforms": ["darwin"], "command": "go", "install": {"brew": "go"}}]}\n' >"$CASE/module/sub/requirements.json"
  run list
  if [ "$(listed_ids)" = "first go plugin signing link" ]; then
    pass "package programs come first, then what they make, then the rest, whichever manifest declares them"
  else fail "install order" "$OUT"; fi
}

test_an_installer_that_reads_its_input_takes_no_later_entry_or_dependency() {
  new_case; source_manifest; fake_emacs 30.2 "" "" "NS XWIDGETS NATIVE_COMP"; fake_source_build
  rm -rf "$CASE/Applications/Zettel Emacs.app"
  # brew as Homebrew is: it reads whatever its standard input holds.
  mv "$CASE/stubs/brew" "$CASE/stubs/brew.real"
  # shellcheck disable=SC2016 # the stub's own words
  printf '#!/bin/bash\n[ "$1" != install ] || cat >/dev/null\nexec "$STUB_DIR/brew.real" "$@"\n' >"$CASE/stubs/brew"; chmod +x "$CASE/stubs/brew"
  run install </dev/null
  if [ "$RC" -eq 0 ] && ran "brew install autoconf" && ran "brew install tree-sitter"; then
    pass "a brew that reads its input leaves every later dependency to be installed"
  else fail "stdin of installers" "rc=$RC" "$OUT" "$(cat "$CASE/transcript")"; fi
}

test_a_starter_that_does_not_compile_leaves_the_installed_app() {
  new_case; source_manifest; fake_emacs 30.2 "" 636f166cfc86 "NS XWIDGETS NATIVE_COMP"; fake_source_build
  EXTRA_ENV="STUB_CC_EXIT=1" run install
  if [ "$RC" -eq 1 ] && has "/launcher/EmacsStarter/starter.c into $CASE/Applications/Zettel Emacs.app.new failed" \
     && [ "$(cat "$CASE/Applications/Zettel Emacs.app/marker")" = old ] && [ ! -e "$CASE/Applications/Zettel Emacs.app.new" ] && ! ran "codesign --force"; then
    pass "a starter that does not compile leaves the installed app and signs nothing"
  else fail "starter compile" "rc=$RC" "$OUT"; fi
}

test_an_emacs_outside_the_configured_app_is_missing() {
  new_case; manifest "[$(source_emacs_entry)]"; fake_emacs 30.2 "" "$PINNED" "NS XWIDGETS NATIVE_COMP"
  rm -rf "$CASE/Applications/Zettel Emacs.app"
  run check
  if [ "$RC" -eq 1 ] && has "missing     emacs: $CASE/Applications/Zettel Emacs.app is not installed"; then pass "an emacs at the pinned revision but outside the configured app leaves the requirement missing, naming the app"; else fail "app path" "rc=$RC" "$OUT"; fi
}

test_an_emacs_built_from_another_revision_is_outdated() {
  new_case; manifest "[$(source_emacs_entry)]"; fake_emacs 30.2 "" 636f166cfc86 "NS XWIDGETS NATIVE_COMP"
  run check
  if [ "$RC" -eq 1 ] && has "outdated    emacs: $CASE/Applications/Zettel Emacs.app/Contents/MacOS/emacs (Emacs 30.2) was built from 636f166cfc86, not the pinned $PINNED"; then pass "an emacs built from another revision is outdated, naming both"; else fail "other revision" "rc=$RC" "$OUT"; fi
}

test_an_emacs_with_no_recorded_revision_is_outdated() {
  new_case; manifest "[$(source_emacs_entry)]"; fake_emacs 30.2 "" "" "NS XWIDGETS NATIVE_COMP"
  run check
  if [ "$RC" -eq 1 ] && has "was built from no recorded commit, not the pinned $PINNED"; then pass "an emacs with no recorded commit is outdated"; else fail "no revision" "rc=$RC" "$OUT"; fi
}

test_an_emacs_configured_without_a_feature_is_outdated() {
  new_case; manifest "[$(source_emacs_entry)]"; fake_emacs 30.2 "" "$PINNED" "NS XWIDGETS NATIVE_COMP_X"
  run check
  if [ "$RC" -eq 1 ] && has "outdated    emacs: $CASE/Applications/Zettel Emacs.app/Contents/MacOS/emacs (Emacs 30.2) was configured without: NATIVE_COMP"; then pass "an emacs configured without a feature is outdated, naming it"; else fail "configuration feature" "rc=$RC" "$OUT"; fi
}

test_an_emacs_source_fix_names_the_build() {
  new_case; manifest "[$(source_emacs_entry)]"; fake_emacs 30.2 "" 636f166cfc86 "NS XWIDGETS NATIVE_COMP"
  run check
  if has "Fix: build https://example.test/fork/zettel-emacs.git at the pinned revision and install it as $CASE/Applications/Zettel Emacs.app"; then pass "a source emacs's fix names the build"; else fail "source fix" "$OUT"; fi
}

test_an_emacs_source_without_a_revision_is_refused() {
  new_case; manifest "[$(source_emacs_entry | jq -c 'del(.revision)')]"
  run check
  if [ "$RC" -eq 2 ] && has 'emacs: emacs needs "revision"'; then pass "an emacs source without a revision is refused"; else fail "source no revision" "rc=$RC" "$OUT"; fi
}

test_an_emacs_source_lacking_a_field_is_refused() {
  local path want
  while IFS='|' read -r path want; do
    new_case; manifest "[$(source_emacs_entry | jq -c "del($path)")]"
    run check
    if [ "$RC" -eq 2 ] && has "$want"; then pass "an emacs source lacking $path is refused, naming it"; else fail "source field $path" "rc=$RC" "$OUT"; fi
  done <<'CASES'
.install.source.repo|emacs: an emacs install.source needs "repo"
.install.source.darwin.app|emacs: an emacs install.source.darwin needs "app"
.install.source.linux.configure|emacs: an emacs install.source.linux needs "configure"
.install.source.linux|emacs: an emacs install.source needs a "linux" build block
CASES
}

test_an_emacs_without_its_platform_blocks_configuration_feature_is_outdated() {
  new_case; manifest "[$(source_emacs_entry)]"; fake_emacs 30.2 "" "$PINNED" "XWIDGETS NATIVE_COMP NS"
  PLATFORM=linux run check
  if [ "$RC" -eq 1 ] && has "was configured without: GTK3"; then pass "a linux emacs lacking the linux block's configuration feature is outdated"; else fail "platform configuration feature" "rc=$RC" "$OUT"; fi
}

# fake_linux_source_build: fake_source_build, the linux package managers, and a
# gcc whose major version is 14.
fake_linux_source_build() {
  fake_source_build
  fake_linux_package_managers
  write_stub gcc 'echo 14.2.0'
}

test_installing_a_linux_emacs_source_installs_deps_then_builds_into_the_prefix() {
  new_case; source_manifest; fake_emacs 30.2 "" 636f166cfc86 "GTK3 XWIDGETS NATIVE_COMP"; fake_linux_source_build
  PLATFORM=linux run install
  local src deps gccjit
  src="$(build_dir)"
  deps="$(grep -n "apt-get -o DPkg::Lock::Timeout=600 install -y autoconf libgtk-3-dev" "$CASE/transcript" | sed -n 1p | cut -d: -f1)"
  gccjit="$(grep -n "apt-get -o DPkg::Lock::Timeout=600 install -y libgccjit-14-dev" "$CASE/transcript" | sed -n 1p | cut -d: -f1)"
  if [ "$RC" -eq 0 ] && ran "sudo -n apt-get update -q" && [ -n "$deps" ] && [ -n "$gccjit" ] && [ "$deps" -lt "$gccjit" ] \
     && ran "git -C $src checkout -q --force $PINNED" \
     && ran "configure --with-x-toolkit=gtk3 --prefix=$CASE/home/.local" && ran "make install" \
     && ! ran "brew " && [ "$(cat "$CASE/Applications/Zettel Emacs.app/marker")" = old ] \
     && has "installed Emacs built from $PINNED into its configure prefix" && has "ok          emacs:"; then
    pass "installing a linux source emacs installs its deps (gccjit after gcc), then builds into the prefix"
  else fail "linux source install" "rc=$RC" "$OUT" "$(cat "$CASE/transcript")"; fi
}

test_a_linux_emacs_source_without_this_managers_deps_builds_nothing() {
  new_case; source_manifest; fake_emacs 30.2 "" 636f166cfc86 "GTK3 XWIDGETS NATIVE_COMP"; fake_linux_source_build
  EXTRA_ENV="ZETTEL_REQUIREMENTS_PACKAGE_MANAGER=pacman" PLATFORM=linux run install
  if [ "$RC" -eq 1 ] && has "ERROR: install: emacs: no pacman build dependencies are declared for it; add install.source.linux.deps.pacman to its manifest entry" \
     && ! ran "sudo" && ! ran "configure " && ! ran "make "; then
    pass "a linux emacs source with no deps for the machine's manager builds nothing and says to add them"
  else fail "linux source no deps" "rc=$RC" "$OUT" "$(cat "$CASE/transcript")"; fi
}

test_a_failed_linux_emacs_dependency_install_builds_nothing() {
  new_case; source_manifest; fake_emacs 30.2 "" 636f166cfc86 "GTK3 XWIDGETS NATIVE_COMP"; fake_linux_source_build
  EXTRA_ENV="STUB_SUDO_EXIT=1 ZETTEL_REQUIREMENTS_PACKAGE_MANAGER=dnf" PLATFORM=linux run install
  if [ "$RC" -eq 1 ] && has "ERROR: install: sudo dnf install -y autoconf libgccjit-devel failed" && ! ran "configure " && ! ran "make "; then
    pass "a failed linux dependency install builds nothing"
  else fail "linux deps failure" "rc=$RC" "$OUT" "$(cat "$CASE/transcript")"; fi
}

test_installing_an_emacs_source_builds_and_replaces_the_app() {
  new_case; source_manifest; fake_emacs 30.2 "" 636f166cfc86 "NS XWIDGETS NATIVE_COMP"; fake_source_build
  : >"$CASE/stubs/.brew-has-autoconf"
  run install
  local src
  src="$(build_dir)"
  if [ "$RC" -eq 0 ] && ran "brew install tree-sitter" && ! ran "brew install autoconf" \
     && ran "git -C $src fetch -q --depth 1 https://example.test/fork/zettel-emacs.git $PINNED" \
     && ran "git -C $src checkout -q --force $PINNED" && ran "autogen.sh " \
     && ran "configure --with-xwidgets LIBS=/brew/opt/tree-sitter/lib/x.a CPPFLAGS=-I/brew/include" \
     && ran "make install" && [ "$(cat "$CASE/Applications/Zettel Emacs.app/marker")" = new ] \
     && no_backup && [ ! -e "$CASE/Applications/Zettel Emacs.app.new" ] \
     && has "restart Emacs to run it" && has "ok          emacs: $CASE/Applications/Zettel Emacs.app/Contents/MacOS/emacs Emacs 30.2 at $PINNED"; then
    if [ ! -e "$src" ]; then pass "a build that is installed leaves no build directory"; else fail "a build directory was left" "$src"; fi
    pass "installing a source emacs builds the pinned revision and replaces the app in place, leaving no backup"
  else fail "source install" "rc=$RC" "$OUT" "$(cat "$CASE/transcript")"; fi
}

# Emacs finds the native libraries it ships only when it was built at a path that
# holds no link.
test_an_emacs_source_is_built_at_its_directorys_real_path() {
  local real
  new_case; source_manifest; fake_emacs 30.2 "" 636f166cfc86 "NS XWIDGETS NATIVE_COMP"; fake_source_build
  real="$(cd "$CASE/tmp" && pwd -P)"
  ln -s "$real" "$CASE/linked-tmp"
  EXTRA_ENV="TMPDIR=$CASE/linked-tmp" run install
  case "$(build_dir)" in
    "$real"/zettel-emacs.*) pass "a temporary directory reached through a link is built in at its real path" ;;
    *) fail "real build path" "built in $(build_dir), not under $real" "rc=$RC" "$OUT" ;;
  esac
}

test_a_build_directory_whose_path_holds_a_space_is_refused() {
  local dir="$TMP/a space" rc=0 out
  mkdir -p "$dir"
  # shellcheck source=/dev/null
  REQUIREMENTS_SH_LIB=1 source "$RUNNER"
  out="$(TMPDIR="$dir" new_build_dir thing Thing zettel-thing 2>&1)" || rc=$?
  if [ "$rc" -eq 1 ] && [ -z "$(ls -A "$dir")" ] && [[ "$out" == *"ERROR: install: thing: Thing does not build in a path holding a space"* ]]; then
    pass "a build directory whose path holds a space is refused, and none is left"
  else fail "space in the build path" "rc=$rc" "$out" "$(ls -A "$dir")"; fi
}

test_a_build_directory_that_cannot_be_made_is_said() {
  local rc=0 out
  # shellcheck source=/dev/null
  REQUIREMENTS_SH_LIB=1 source "$RUNNER"
  out="$(TMPDIR="$TMP/nowhere" new_build_dir thing Thing zettel-thing 2>&1)" || rc=$?
  if [ "$rc" -eq 1 ] && [[ "$out" == *"ERROR: install: thing: no build directory could be made under $TMP/nowhere"* ]]; then
    pass "a build directory that cannot be made is said"
  else fail "no build directory" "rc=$rc" "$out"; fi
}

test_installing_an_emacs_source_names_and_signs_the_app_as_zettel_emacs() {
  new_case; source_manifest; fake_emacs 30.2 "" 636f166cfc86 "NS XWIDGETS NATIVE_COMP"; fake_source_build
  run install
  local plist="$CASE/Applications/Zettel Emacs.app.new/Contents/Info.plist" sign
  sign="$(grep -n "codesign --force --deep --sign 0123456789ABCDEF0123456789ABCDEF01234567 $CASE/Applications/Zettel Emacs.app.new" "$CASE/transcript" | cut -d: -f1)"
  if [ "$RC" -eq 0 ] && ran "plutil -replace CFBundleName -string Zettel Emacs $plist" \
     && ran "plutil -replace CFBundleDisplayName -string Zettel Emacs $plist" \
     && ran "plutil -replace CFBundleIdentifier -string app.zettel.emacs $plist" && [ -n "$sign" ]; then
    pass "the built app is named Zettel Emacs, given app.zettel.emacs and signed with the local identity"
  else fail "brand and sign" "rc=$RC" "$OUT" "$(cat "$CASE/transcript")"; fi
}

test_installing_an_emacs_source_prunes_only_the_dated_zettel_emacs_backups() {
  new_case; source_manifest; fake_emacs 30.2 "" 636f166cfc86 "NS XWIDGETS NATIVE_COMP"; fake_source_build
  local apps="$CASE/Applications" name kept="" gone=""
  for name in Emacs-20261215-104543 Emacs-20261101-000001; do mkdir -p "$apps/$name.app"; done
  for name in Emacs.app Emacs-29.3.app Emacs-30.2-noxwidgets.app Emacs-2026-05-21.app Emacs-20261215-10454.app Emacs-202612150-104543.app Emacs-20261215-104543.app.old Emacs-20261215-104543.txt Emacs-20261215-104543-x.app "Emacs-20261215-104543 copy.app" Other-20261215-104543.app; do mkdir -p "$apps/$name"; done
  run install
  for name in Emacs-20261215-104543.app Emacs-20261101-000001.app; do [ ! -e "$apps/$name" ] || gone="$gone $name"; done
  for name in Emacs.app Emacs-29.3.app Emacs-30.2-noxwidgets.app Emacs-2026-05-21.app Emacs-20261215-10454.app Emacs-202612150-104543.app Emacs-20261215-104543.app.old Emacs-20261215-104543.txt Emacs-20261215-104543-x.app "Emacs-20261215-104543 copy.app" Other-20261215-104543.app; do [ -e "$apps/$name" ] || kept="$kept $name"; done
  if [ "$RC" -eq 0 ] && [ -z "$gone" ] && [ -z "$kept" ] \
     && has "removed the dated backup $apps/Emacs-20261215-104543.app" && has "removed the dated backup $apps/Emacs-20261101-000001.app" \
     && ! has "removed the dated backup $apps/Emacs-29.3.app"; then
    pass "install removes only Emacs-<8 digits>-<6 digits>.app backups and leaves every other Emacs"
  else fail "prune rule" "rc=$RC still-there:$gone removed-wrongly:$kept" "$OUT"; fi
}

test_installing_an_emacs_source_leaves_and_logs_the_old_emacs_app() {
  new_case; source_manifest; fake_emacs 30.2 "" 636f166cfc86 "NS XWIDGETS NATIVE_COMP"; fake_source_build
  mkdir -p "$CASE/Applications/Emacs.app"; echo stock >"$CASE/Applications/Emacs.app/marker"
  run install
  if [ "$RC" -eq 0 ] && [ "$(cat "$CASE/Applications/Emacs.app/marker")" = stock ] \
     && has "left $CASE/Applications/Emacs.app alone: it is not verifiably a previous zettel-emacs build"; then
    pass "install leaves the old Emacs.app and says so"
  else fail "old Emacs.app" "rc=$RC" "$OUT"; fi
}

test_a_dated_backup_that_cannot_be_removed_is_an_error_naming_it() {
  new_case; source_manifest; fake_emacs 30.2 "" 636f166cfc86 "NS XWIDGETS NATIVE_COMP"; fake_source_build
  local backup="$CASE/Applications/Emacs-20261215-104543.app"
  mkdir -p "$backup/inner"; echo x >"$backup/inner/f"; chmod 555 "$backup/inner"
  run install
  chmod 755 "$backup/inner"
  if [ "$RC" -eq 1 ] && has "ERROR: install: emacs: removing the dated backup $backup failed"; then
    pass "a dated backup that cannot be removed is an error naming it"
  else fail "prune failure" "rc=$RC" "$OUT"; fi
}

test_a_failed_emacs_app_rename_leaves_the_installed_app() {
  new_case; source_manifest; fake_emacs 30.2 "" 636f166cfc86 "NS XWIDGETS NATIVE_COMP"; fake_source_build
  EXTRA_ENV="STUB_PLUTIL_EXIT=1" run install
  if [ "$RC" -eq 1 ] && has "ERROR: install: emacs: setting CFBundleName to Zettel Emacs in $CASE/Applications/Zettel Emacs.app.new/Contents/Info.plist failed" \
     && [ "$(cat "$CASE/Applications/Zettel Emacs.app/marker")" = old ] && [ ! -e "$CASE/Applications/Zettel Emacs.app.new" ] && ! ran "codesign --force"; then
    pass "a failed bundle rename leaves the installed app, removes the staged copy and signs nothing"
  else fail "plutil failure" "rc=$RC" "$OUT"; fi
}

test_a_failed_emacs_app_signature_leaves_the_installed_app() {
  new_case; source_manifest; fake_emacs 30.2 "" 636f166cfc86 "NS XWIDGETS NATIVE_COMP"; fake_source_build
  mkdir -p "$CASE/Applications/Emacs-20261215-104543.app"
  EXTRA_ENV="STUB_CODESIGN_EXIT=1" run install
  if [ "$RC" -eq 1 ] && has "ERROR: install: emacs: signing $CASE/Applications/Zettel Emacs.app.new with the local identity failed" \
     && [ "$(cat "$CASE/Applications/Zettel Emacs.app/marker")" = old ] && [ ! -e "$CASE/Applications/Zettel Emacs.app.new" ] \
     && [ -d "$CASE/Applications/Emacs-20261215-104543.app" ]; then
    pass "a failed signature leaves the installed app and the backups, and removes the staged copy"
  else fail "codesign failure" "rc=$RC" "$OUT"; fi
}

test_an_emacs_install_without_a_signing_identity_signs_nothing() {
  new_case; source_manifest; fake_emacs 30.2 "" 636f166cfc86 "NS XWIDGETS NATIVE_COMP"; fake_source_build
  EXTRA_ENV="STUB_NO_IDENTITY=1" run install
  if [ "$RC" -eq 1 ] && has "ERROR: install: emacs: no local signing identity to sign $CASE/Applications/Zettel Emacs.app.new with" \
     && [ "$(cat "$CASE/Applications/Zettel Emacs.app/marker")" = old ] && [ ! -e "$CASE/Applications/Zettel Emacs.app.new" ] && ! ran "codesign --force"; then
    pass "an install with no local signing identity signs nothing and leaves the installed app"
  else fail "no identity" "rc=$RC" "$OUT"; fi
}

test_a_failed_emacs_source_configure_leaves_the_app() {
  new_case; source_manifest; fake_emacs 30.2 "" 636f166cfc86 "NS XWIDGETS NATIVE_COMP"; fake_source_build
  EXTRA_ENV="STUB_CONFIGURE_EXIT=1" run install
  if [ "$RC" -eq 1 ] && has "ERROR: install: emacs: configure in $(build_dir) failed; config.log there says why" \
     && ! ran "make " && [ "$(cat "$CASE/Applications/Zettel Emacs.app/marker")" = old ] && no_backup; then
    pass "a failed configure stops the build and leaves the installed app"
  else fail "configure failure" "rc=$RC" "$OUT"; fi
}

test_a_source_build_that_makes_no_app_leaves_the_app() {
  new_case; source_manifest; fake_emacs 30.2 "" 636f166cfc86 "NS XWIDGETS NATIVE_COMP"; fake_source_build
  EXTRA_ENV="STUB_MAKE_NO_APP=1" run install
  if [ "$RC" -eq 1 ] && has "ERROR: install: emacs: the build made no $(build_dir)/nextstep/Emacs.app" \
     && [ "$(cat "$CASE/Applications/Zettel Emacs.app/marker")" = old ] && no_backup; then
    pass "a build that makes no app leaves the installed app"
  else fail "no app" "rc=$RC" "$OUT"; fi
}

test_a_failed_emacs_source_fetch_stops_the_build() {
  new_case; source_manifest; fake_emacs 30.2 "" 636f166cfc86 "NS XWIDGETS NATIVE_COMP"; fake_source_build
  write_stub git '[ "$3" = fetch ] && exit 1; exit 0'
  run install
  if [ "$RC" -eq 1 ] && has "ERROR: install: emacs: fetching $PINNED from https://example.test/fork/zettel-emacs.git failed" \
     && ! ran "make " && [ "$(cat "$CASE/Applications/Zettel Emacs.app/marker")" = old ] && no_backup; then
    pass "a failed fetch stops the build and leaves the installed app"
  else fail "fetch failure" "rc=$RC" "$OUT"; fi
}

# ---------------------------------------------------------------------------
# emacs_packages.
# ---------------------------------------------------------------------------

PACKAGES_ENTRY='{"id": "emacs-packages", "kind": "emacs_packages", "why": "w", "profile": "run", "platforms": ["darwin"], "manifest": "emacs/packages.json"}'
C1=1111111111111111111111111111111111111111 C2=2222222222222222222222222222222222222222 C3=3333333333333333333333333333333333333333

# package NAME COMMIT [MORE-FIELDS]: one package of a manifest.
package() { printf '{"name": "%s", "repo": "https://example.test/%s.git", "commit": "%s"%s}' "$1" "$1" "$2" "${3:-}"; }

# users_packages PACKAGES: the user's own manifest.
users_packages() { mkdir -p "$Z/config"; printf '{"packages": [%s]}\n' "$1" >"$Z/config/packages.json"; }

# packages_case: a case whose own manifest names `top`, which needs `base`, and
# `base`, which has a native module. Its Emacs is on PATH, and its git, cmake
# and make are stubs. The emacs stub records a compile with its arguments and
# writes what it compiled (STUB_COMPILE_EXIT fails it), and records and does the
# same for the start it prepares (STUB_PREPARE_EXIT, and STUB_CHECK_EXIT the check).
packages_case() {
  new_case; manifest "[$PACKAGES_ENTRY]"
  mkdir -p "$CASE/module/emacs"
  printf '{"packages": [%s, %s]}\n' "$(package top "$C1" ', "lisp": "lisp", "files": ["a.el", "m/*.el"], "needs": ["base"]')" \
    "$(package base "$C2" ', "cmake_module": "base-module"')" >"$CASE/module/emacs/packages.json"
  write_stub git '
if [ "$3" = worktree ]; then
  printf "worktree %s\nHEAD 0\nbranch refs/heads/master\n" "$(cd "${STUB_DIR%/stubs}/module" && pwd -P)"
  exit 0
fi
if [ "$1" = init ]; then mkdir -p "$3/.git"; exit 0; fi
dir="$2"; shift 2
case "$1" in
  fetch) [ "$GIT_TERMINAL_PROMPT" = 0 ] || exit 9; cat; exit "${STUB_FETCH_EXIT:-0}" ;;
  checkout) printf "%s\n" "${STUB_CHECKED_OUT:-$4}" >"$dir/.git/HEAD"; : >"$dir/source.el" ;;
  rev-parse) cat "$dir/.git/HEAD" 2>/dev/null ;;
  clean) rm -f "$dir"/*.elc "$dir"/*.so ;;
esac'
  cat >"$CASE/stubs/emacs" <<'EOF'
#!/bin/bash
[ "$1" = --init-directory ] && [ "$2" = "$Z/emacs" ] || { echo "stub emacs: $*" >&2; exit 9; }
if [ "$3" = --batch ]; then
  module="$(cd "$STUB_DIR/../module" && pwd -P)"
  [ "$4 $5 $6 $7 $8" = "--load $module/src/emacs/init/early-init.el --load $module/src/emacs/init/zettel-prepare.el --eval" ] || { echo "stub emacs: $*" >&2; exit 9; }
  case "$9" in
    "(zettel-prepare-check-command)")
      [ -z "${STUB_CHECK_EXIT:-}" ] || { echo "the start is unreadable"; exit "$STUB_CHECK_EXIT"; }
      echo "a word of the site's"; [ -e "$Z/emacs/prepared" ] && printf prepared || printf 'not prepared' ;;
    "(zettel-prepare-command)")
      echo prepare >>"$STUB_DIR/../transcript"
      [ -z "${STUB_PREPARE_EXIT:-}" ] || { echo "the start is broken"; exit "$STUB_PREPARE_EXIT"; }
      : >"$Z/emacs/prepared" ;;
    *) echo "stub emacs: $*" >&2; exit 9 ;;
  esac
  exit 0
fi
[ "$3 $4" = "-Q --batch" ] || { echo "stub emacs: $*" >&2; exit 9; }
shift 4
if [ "$1" = --eval ]; then printf '30.2 %s' "${STUB_EMACS_BUILD:-abc}"; exit 0; fi
printf 'compile' >>"$STUB_DIR/../transcript"
while [ "$1" != "(zettel-packages-build-command)" ]; do shift; done
shift
printf ' [%s]' "$@" >>"$STUB_DIR/../transcript"; echo >>"$STUB_DIR/../transcript"
cat
[ -z "${STUB_COMPILE_EXIT:-}" ] || { echo "source.el:1:2: broken"; exit "$STUB_COMPILE_EXIT"; }
: >"$Z/emacs/packages/$1/source.elc"
EOF
  chmod +x "$CASE/stubs/emacs"
  write_stub cmake ''
  write_stub make '[ -n "${STUB_MAKE_NO_MODULE:-}" ] || echo module >../base-module.so'
}

test_install_clones_and_compiles_each_package_after_what_it_needs() {
  packages_case
  run install
  local p="$Z/emacs/packages" module; module="$(cd "$CASE/module" && pwd -P)"
  if [ "$RC" -eq 0 ] && ran "git -C $p/base fetch -q --depth 1 https://example.test/base.git $C2" \
     && [ "$(grep '^compile' "$CASE/transcript")" = "compile [base] [$p/base] [*.el]
compile [top] [$p/top/lisp] [a.el m/*.el] [$p/base]" ] \
     && [ "$(grep -E '^(compile|prepare)' "$CASE/transcript" | tail -1)" = prepare ] \
     && [ -f "$p/base/base-module.so" ] && [ "$(readlink "$Z/checkout")" = "$module" ]; then
    : >"$CASE/transcript"
    run install
    if [ "$RC" -eq 0 ] && has "ok          emacs-packages: 2 packages in $p" && ! grep -qE '^compile|^prepare|fetch|make' "$CASE/transcript"; then
      pass "install clones, builds and compiles each package after what it needs, prepares Emacs's start from them, and does none of it twice"
    else fail "second packages install" "rc=$RC" "$OUT" "$(cat "$CASE/transcript")"; fi
  else fail "packages install" "rc=$RC" "$OUT" "$(cat "$CASE/transcript")"; fi
}

# Each thing the check reads, taken away or changed after an install, is what
# the next check names, and the next install puts right. THE ROWS SHARE ONE
# INSTALLED WORLD: each starts from what the last one's install put right, which
# costs a third of installing afresh for each.
test_the_packages_check_names_what_is_not_as_installed() {
  local change want bad=""
  packages_case; run install
  [ "$RC" -eq 0 ] || bad=" [install: $OUT]"
  while IFS='|' read -r change want; do
    (cd "$CASE" && P="$Z/emacs/packages" && Z="$Z" P="$P" eval "$change")
    run check
    if [ "$RC" -ne 1 ] || ! has "$want"; then bad="$bad [$change: rc=$RC $OUT]"; fi
    run install
    [ "$RC" -eq 0 ] || bad="$bad [$change, then install: rc=$RC $OUT]"
  done <<'CASES'
rm -rf "$P/top"|top is not installed
echo 111 >"$P/top/.git/HEAD"|top is at 111, not the pinned 1111111111
rm "$P/top/.git/HEAD"|top has no commit checked out
rm "$P/base/.git/zettel-built"|base was not built for this Emacs
rm "$P/base/base-module.so"|base has no built base-module
rm "$Z/checkout"|checkout does not link
rm "$Z/emacs/prepared"|Emacs's start is not prepared for the files it is made from now
mkdir "$P/gone"|gone is installed and no manifest names it
rm -rf "$P/top" "$P/base"|base is not installed, and 1 more
sed -i.bak 's/m\/\*\.el/n.el/' module/emacs/packages.json|top was not built for this Emacs
CASES
  if [ -z "$bad" ]; then pass "the packages check names each thing that is not as installed, and install puts it right"; else fail "packages check" "$bad"; fi
}

test_a_new_commit_builds_the_package_and_what_needs_it_again() {
  packages_case; run install; : >"$CASE/transcript"
  sed -i.bak "s/$C2/$C3/" "$CASE/module/emacs/packages.json"
  run install
  if [ "$RC" -eq 0 ] && ran "base.git $C3" && ! ran "top.git" && [ "$(grep -c '^compile' "$CASE/transcript")" -eq 2 ]; then
    pass "a package at a new commit is fetched, and it and what needs it are compiled again"
  else fail "new commit" "rc=$RC" "$OUT" "$(cat "$CASE/transcript")"; fi
}

test_another_build_of_emacs_compiles_the_packages_again() {
  packages_case; run install; : >"$CASE/transcript"
  EXTRA_ENV="STUB_EMACS_BUILD=def" run install
  if [ "$RC" -eq 0 ] && [ "$(grep -c '^compile' "$CASE/transcript")" -eq 2 ] && ! ran fetch; then
    pass "packages another Emacs compiled are compiled again, and not fetched again"
  else fail "emacs build" "rc=$RC" "$OUT" "$(cat "$CASE/transcript")"; fi
}

# The failure is what names the build's directory.
test_a_native_module_is_built_at_its_directorys_real_path() {
  local real
  packages_case
  real="$(cd "$CASE/tmp" && pwd -P)"
  ln -s "$real" "$CASE/linked-tmp"
  EXTRA_ENV="TMPDIR=$CASE/linked-tmp STUB_MAKE_NO_MODULE=1" run install
  if [ "$RC" -eq 1 ] && has "the build made no base-module in $real/zettel-module."; then
    pass "a native module is built at its directory's real path"
  else fail "module's real build path" "want $real" "rc=$RC" "$OUT"; fi
}

test_a_failed_packages_install_says_which_step_and_leaves_no_stamp() {
  local env want bad=""
  while IFS='|' read -r env want; do
    packages_case
    EXTRA_ENV="$env" run install
    if [ "$RC" -ne 1 ] || ! has "$want" || [ -e "$Z/emacs/packages/base/.git/zettel-built" ] || [ -e "$Z/emacs/packages/top" ]; then bad="$bad [$env: rc=$RC $OUT]"; fi
  done <<'CASES'
STUB_FETCH_EXIT=1|fetching base at 2222222222222222222222222222222222222222 from https://example.test/base.git failed
STUB_CHECKED_OUT=444|packages/base is at 444, not the pinned 2222222222222222222222222222222222222222
STUB_MAKE_NO_MODULE=1|the build made no base-module
STUB_COMPILE_EXIT=255|source.el:1:2: broken
STUB_COMPILE_EXIT=255|compiling base in
CASES
  if [ -z "$bad" ]; then pass "a failed packages install names its step, builds nothing after it and leaves no stamp"; else fail "packages failures" "$bad"; fi
}

test_a_start_that_cannot_be_prepared_fails_the_install_and_says_why() {
  packages_case
  EXTRA_ENV="STUB_PREPARE_EXIT=255" run install
  if [ "$RC" -eq 1 ] && has "the start is broken" && has "preparing Emacs's start in $Z/emacs/prepared failed" && [ -f "$Z/emacs/packages/top/.git/zettel-built" ]; then
    : >"$CASE/transcript"
    run install
    if [ "$RC" -eq 0 ] && ran prepare && ! ran compile; then pass "a start that cannot be prepared fails the install, which says why and prepares it alone the next time"
    else fail "start prepared again" "rc=$RC" "$OUT" "$(cat "$CASE/transcript")"; fi
  else fail "start not prepared" "rc=$RC" "$OUT" "$(cat "$CASE/transcript")"; fi
}

test_a_start_that_cannot_be_checked_is_not_ok() {
  packages_case; run install
  EXTRA_ENV="STUB_CHECK_EXIT=255" run check
  if [ "$RC" -eq 1 ] && has "whether Emacs's start is prepared could not be read: the start is unreadable"; then
    pass "a start that cannot be checked is not ok, and says why"
  else fail "start check" "rc=$RC" "$OUT"; fi
}

test_the_packages_wait_for_the_emacs_that_compiles_them() {
  packages_case; rm "$CASE/stubs/emacs"
  run check
  if [ "$RC" -eq 1 ] && has "missing     emacs-packages: the packages are compiled by the Emacs Zettel runs on, which is not installed"; then
    pass "the packages without their Emacs are missing, and say so"
  else fail "no emacs" "rc=$RC" "$OUT"; fi
}

test_the_users_packages_are_installed_beside_zettels_and_removed_with_their_name() {
  packages_case; users_packages "$(package mine "$C3" ', "needs": ["top"]')"
  run install
  local p="$Z/emacs/packages"
  if [ "$RC" -eq 0 ] && ran "compile [mine] [$p/mine] [*.el] [$p/base] [$p/top/lisp]" && has "3 packages in"; then
    users_packages ""
    run install
    if [ "$RC" -eq 0 ] && [ ! -e "$p/mine" ] && [ -d "$p/top" ] && has "removed mine, which no manifest names"; then
      pass "a package the user names is installed with what it needs, and removed once it is not named"
    else fail "user package removed" "rc=$RC" "$OUT"; fi
  else fail "user package" "rc=$RC" "$OUT" "$(cat "$CASE/transcript")"; fi
}

test_a_users_manifest_that_breaks_the_shape_is_theirs_to_correct() {
  local packages want bad=""
  while IFS='|' read -r packages want; do
    packages_case; users_packages "$packages"
    run check
    if [ "$RC" -ne 1 ] || ! has "needs-user" || ! has "$want" || ! has "correct $Z/config/packages.json"; then bad="$bad [$packages: rc=$RC $OUT]"; fi
  done <<CASES
{"name": "x"|is not a list of packages
{"repo": "https://x"}|every package needs a "name"
$(package ../x "$C3")|../x: a name is lower-case letters
$(package top "$C3")|top: Zettel installs it already
$(package x "$C3"), $(package x "$C3")|x: named twice
$(package x master)|x: "commit" is a full commit hash of 40 digits
{"name": "x", "commit": "$C3", "repo": "git@example.test:x"}|x: "repo" is the https address
$(package x "$C3" ', "lisp": "../y"')|x: "lisp" is a directory in the repository
$(package x "$C3" ', "files": ["/etc/*"]')|x: "files" is a list of wildcards
$(package x "$C3" ', "files": "a.el"')|x: "files" is a list of wildcards
$(package x "$C3" ', "needs": ["y"]')|x: needs y, which no manifest names
$(package x "$C3" ', "needs": ["y"]'), $(package y "$C3" ', "needs": ["x"]')|x, y: each needs another of these first
$(package x "$C3" ', "cmake_module": 1')|x: "cmake_module" is the name
$(package x "$C3" ', "branch": "main"')|x: "branch" means nothing here
CASES
  if [ -z "$bad" ]; then pass "each way a user's manifest breaks the shape is named, and left to them"; else fail "user manifest" "$bad"; fi
}

test_zettels_own_broken_manifest_fails() {
  packages_case; echo '{"packages": 1}' >"$CASE/module/emacs/packages.json"
  run check
  local first="$OUT"
  rm "$CASE/module/emacs/packages.json"; run check
  if grep -q 'failed .*packages.json is not a list of packages: it holds no "packages" list' <<<"$first" && has "packages.json, which names Emacs's packages, is not there"; then
    pass "a broken or missing manifest of Zettel's own fails"
  else fail "own manifest" "$first" "$OUT"; fi
}

test_a_file_of_the_users_at_the_checkout_link_is_never_replaced() {
  packages_case; mkdir -p "$Z/checkout"; echo mine >"$Z/checkout/f"
  run install
  if [ "$RC" -eq 1 ] && has "$Z/checkout is not a link of Zettel's" && [ "$(cat "$Z/checkout/f")" = mine ]; then
    pass "a directory where the checkout link goes is refused, never replaced"
  else fail "checkout in the way" "rc=$RC" "$OUT"; fi
}

test_uninstall_removes_the_packages_and_keeps_the_users_configuration() {
  packages_case; run install
  mkdir -p "$Z/config"; echo mine >"$Z/config/config.el"
  run uninstall
  if [ ! -e "$Z/emacs" ] && [ ! -L "$Z/checkout" ] && [ "$(cat "$Z/config/config.el")" = mine ]; then
    pass "uninstall removes the packages and the checkout link, and keeps the user's configuration"
  else fail "packages uninstall" "rc=$RC" "$OUT"; fi
}

# ---------------------------------------------------------------------------
# env_file.
# ---------------------------------------------------------------------------

# env_case: a case whose emacs stub writes the file it is given, unless
# STUB_ENV_EXIT fails it.
env_case() {
  new_case; manifest '[{"id": "shell", "kind": "env_file", "why": "w", "profile": "run", "platforms": ["darwin"]}]'
  cat >"$CASE/stubs/emacs" <<'EOF'
#!/bin/bash
printf 'emacs' >>"$STUB_DIR/../transcript"; printf ' [%s]' "$@" >>"$STUB_DIR/../transcript"; echo >>"$STUB_DIR/../transcript"
[ -z "${STUB_ENV_EXIT:-}" ] || { echo "SHELL is nil" >&2; exit "$STUB_ENV_EXIT"; }
for file; do :; done
mkdir -p "$(dirname "$file")"; echo '("A=1")' >"$file"
EOF
  chmod +x "$CASE/stubs/emacs"
}

test_install_writes_the_shells_environment_once() {
  env_case; run install
  local module; module="$(cd "$CASE/module" && pwd -P)"
  if [ "$RC" -eq 0 ] && ran "[--load] [$module/src/emacs/init/zettel-env.el] [--eval] [(zettel-env-write-command)] [$Z/state/env]" && [ -s "$Z/state/env" ]; then
    : >"$CASE/transcript"; run install
    if [ "$RC" -eq 0 ] && ! grep -q '^emacs' "$CASE/transcript"; then
      run uninstall
      if [ ! -e "$Z/state/env" ]; then pass "install writes the shell's environment once, and uninstall removes it"; else fail "env uninstall" "$OUT"; fi
    else fail "second env install" "rc=$RC" "$OUT"; fi
  else fail "env install" "rc=$RC" "$OUT" "$(cat "$CASE/transcript")"; fi
}

test_an_environment_that_cannot_be_read_fails_with_why() {
  env_case
  EXTRA_ENV="STUB_ENV_EXIT=255" run install
  local first="$OUT" rc="$RC"
  rm "$CASE/stubs/emacs"; run install
  if [ "$rc" -eq 1 ] && grep -qF "SHELL is nil" <<<"$first" && grep -qF "writing $Z/state/env failed" <<<"$first" \
     && [ "$RC" -eq 1 ] && has "your environment is read by the Emacs Zettel runs on, which is not installed"; then
    pass "an environment that cannot be read fails, saying why"
  else fail "env failure" "rc=$rc $RC" "$first" "$OUT"; fi
}

# A linked worktree goes once its work lands, so the default home's Emacs always
# runs the main checkout's module; a home of its own runs what installed it.
test_the_installed_module_is_the_main_checkouts_unless_the_home_is_named() {
  local bad="" got home from want
  # shellcheck source=/dev/null
  REQUIREMENTS_SH_LIB=1 source "$RUNNER"
  local t; t="$(cd "$TMP" && pwd -P)/roots"
  mkdir -p "$t/main/mod" "$t/linked/mod"
  # shellcheck disable=SC2034 # read by the functions under test
  WORKTREES_READ=1 WORKTREE_ROOTS="$t/main"$'\n'"$t/linked"
  while read -r home from want; do
    got="$(NAMED_HOME="${home#-}" MODULE_DIR="$t/$from/mod" installed_module)"
    [ "$got" = "$t/$want/mod" ] || bad="$bad [home $home from $from: $got]"
  done <<'CASES'
- main main
- linked main
/h2 linked linked
CASES
  if [ -z "$bad" ]; then pass "the installed module is the main checkout's, or a named home's own"; else fail "installed_module:$bad"; fi
}

# ---------------------------------------------------------------------------
# --only.
# ---------------------------------------------------------------------------

test_only_acts_on_the_one_entry_named() {
  new_case; tool other ok
  manifest "[$PROGRAM, ${PROGRAM//tool/other}]"
  run check --only other
  if [ "$RC" -eq 0 ] && has "other:" && ! has "tool:"; then pass "--only checks the one entry named"; else fail "--only" "rc=$RC" "$OUT"; fi
}

test_only_refuses_an_id_no_entry_has() {
  new_case; manifest "[$PROGRAM]"
  run install --only tol
  if [ "$RC" -eq 2 ] && has "--only names tol, which is no entry"; then pass "--only refuses an id no entry has"; else fail "--only unknown" "rc=$RC" "$OUT"; fi
}

test_only_is_refused_by_every_other_verb() {
  new_case; manifest "[$PROGRAM]"
  run uninstall --only tool
  if [ "$RC" -eq 2 ] && has "--only is for check and install"; then pass "--only is refused by uninstall"; else fail "--only uninstall" "rc=$RC" "$OUT"; fi
}

test_expand_placeholders() {
  local bad="" in want got
  # shellcheck source=/dev/null
  REQUIREMENTS_SH_LIB=1 source "$RUNNER"
  brew() { if [ -n "${2:-}" ]; then echo "/hb/opt/$2"; else echo /hb; fi; }
  gcc() { echo 15.1.0; }
  while IFS='|' read -r in want; do
    got="$(HOME=/h MODULE_DIR=/m expand_placeholders "$in")"
    [ "$got" = "$want" ] || bad="$bad [$in -> $got, want $want]"
  done <<'CASES'
--with-ns|--with-ns
CPPFLAGS=-I{brew}/include|CPPFLAGS=-I/hb/include
X={brew:tree-sitter}/lib/a.a|X=/hb/opt/tree-sitter/lib/a.a
{brew}:{brew:gmp}|/hb:/hb/opt/gmp
--prefix={home}/.local|--prefix=/h/.local
libgccjit-{gcc-major}-dev|libgccjit-15-dev
{module}/harness/prompts|/m/harness/prompts
CASES
  unset -f brew gcc
  if [ -z "$bad" ]; then pass "expand_placeholders replaces every placeholder"; else fail "expand_placeholders:$bad"; fi
}

test_expand_placeholders_reads_a_layout_entry() {
  local got rc=0
  # shellcheck source=/dev/null
  REQUIREMENTS_SH_LIB=1 source "$RUNNER"
  new_case
  mkdir -p "$CASE/module/.zettel"
  printf '{"sources": {"prompts": "moved/prompts"}}' >"$CASE/module/.zettel/layout.json"
  got="$(MODULE_DIR="$CASE/module" expand_placeholders "--a={layout:prompts}:{layout:prompts}/sub")"
  if [ "$got" = "--a=$CASE/module/moved/prompts:$CASE/module/moved/prompts/sub" ]; then pass "expand_placeholders reads a layout entry"; else fail "a layout placeholder" "$got"; fi
  MODULE_DIR="$CASE/module" expand_placeholders "{layout:images}" >/dev/null 2>&1 || rc=$?
  if [ "$rc" -ne 0 ]; then pass "expand_placeholders refuses an entry the layout has not"; else fail "an unknown layout entry was expanded"; fi
}

# Bash 5.2 reads an `&` in a replacement as the text it replaces.
test_expand_placeholders_keeps_an_ampersand_in_a_path() {
  local got
  # shellcheck source=/dev/null
  REQUIREMENTS_SH_LIB=1 source "$RUNNER"
  got="$(HOME='/r&d' expand_placeholders "--prefix={home}/.local")"
  if [ "$got" = '--prefix=/r&d/.local' ]; then pass "expand_placeholders keeps an ampersand in a path"; else fail "ampersand in a path" "$got"; fi
}

test_expand_placeholders_fails_when_gcc_cannot_say_its_version() {
  local rc=0
  # shellcheck source=/dev/null
  REQUIREMENTS_SH_LIB=1 source "$RUNNER"
  gcc() { return 1; }
  expand_placeholders "libgccjit-{gcc-major}-dev" >/dev/null 2>&1 || rc=$?
  unset -f gcc
  if [ "$rc" -ne 0 ]; then pass "expand_placeholders fails when gcc cannot say its version"; else fail "gcc-major failure was expanded"; fi
}

test_claude_config_roots_adds_the_work_accounts_root_only_when_named() {
  local bad="" got
  # shellcheck source=/dev/null
  REQUIREMENTS_SH_LIB=1 source "$RUNNER"
  # shellcheck disable=SC2034 # read by skills_dirs through claude_config_roots
  DEFAULT_CONFIG_ROOT=/h/.claude
  got="$(MULTI_REPO_CONFIG_DIR=/h/.claude-work expand_placeholders "--roots={claude-config-roots}")"
  [ "$got" = "--roots=/h/.claude,/h/.claude-work" ] || bad="$bad [named: $got]"
  got="$(MULTI_REPO_CONFIG_DIR='' expand_placeholders "--roots={claude-config-roots}")"
  [ "$got" = "--roots=/h/.claude" ] || bad="$bad [unnamed: $got]"
  if [ -z "$bad" ]; then pass "{claude-config-roots} names the work account's root only when MULTI_REPO_CONFIG_DIR does"; else fail "claude-config-roots:$bad"; fi
}

# The skills directories are the config roots' own, so the skills a session
# has and the roots the sidecar watches can never name different accounts.
test_skills_dirs_are_the_config_roots_skills_dirs() {
  local want got
  # shellcheck source=/dev/null
  REQUIREMENTS_SH_LIB=1 source "$RUNNER"
  # shellcheck disable=SC2034 # read by skills_dirs through claude_config_roots
  DEFAULT_CONFIG_ROOT=/h/.claude
  got="$(MULTI_REPO_CONFIG_DIR=/h/.claude-work skills_dirs)"
  want="$(printf '/h/.claude/skills\n/h/.claude-work/skills')"
  if [ "$got" = "$want" ]; then pass "skills_dirs answers each config root's skills directory"; else fail "skills_dirs" "$got"; fi
}

# ---------------------------------------------------------------------------
# app_permission.
# ---------------------------------------------------------------------------

PERMISSION='{"id": "notify", "kind": "app_permission", "why": "w", "profile": "run", "platforms": ["darwin"], "command": "zettel", "permission": "notifications"}'

test_an_authorized_notifier_is_ok() {
  new_case; manifest "[$PERMISSION]"
  write_stub zettel 'case "$1" in --check-notifications) echo "Zettel may notify" ;; esac'
  run check
  if [ "$RC" -eq 0 ] && has "ok          notify: Zettel may notify"; then pass "an authorized notifier is ok"; else fail "authorized notifier" "rc=$RC" "$OUT"; fi
}

test_install_asks_for_an_unauthorized_notifiers_permission() {
  new_case; manifest "[$PERMISSION]"
  write_stub zettel 'case "$1" in --check-notifications) echo "Zettel may not notify: not asked yet"; exit 1 ;; esac'
  run install
  if [ "$RC" -eq 1 ] && ran "zettel --request-notifications" && has "Zettel may not notify: not asked yet"; then
    pass "install asks macOS, and reports the still-missing permission"
  else fail "unauthorized notifier" "rc=$RC" "$OUT" "$(cat "$CASE/transcript")"; fi
}

test_a_notifier_at_a_home_path_is_found() {
  new_case
  manifest '[{"id": "notify", "kind": "app_permission", "why": "w", "profile": "run", "platforms": ["darwin"], "command": "~/Applications/Zettel.app/Contents/MacOS/Zettel", "permission": "notifications"}]'
  mkdir -p "$CASE/home/Applications/Zettel.app/Contents/MacOS"
  printf '#!/bin/sh\necho "Zettel may notify"\n' >"$CASE/home/Applications/Zettel.app/Contents/MacOS/Zettel"
  chmod +x "$CASE/home/Applications/Zettel.app/Contents/MacOS/Zettel"
  run check
  if [ "$RC" -eq 0 ] && has "ok          notify: Zettel may notify"; then pass "a ~/ command is the user's home"; else fail "home-path notifier" "rc=$RC" "$OUT"; fi
}

test_an_accessibility_permission_is_checked_and_asked_by_its_own_flags() {
  new_case
  manifest '[{"id": "ax", "kind": "app_permission", "why": "w", "profile": "run", "platforms": ["darwin"], "command": "zettel", "permission": "accessibility"}]'
  write_stub zettel 'case "$1" in --check-accessibility) echo "Zettel may not use Accessibility"; exit 1 ;; esac'
  run install
  if [ "$RC" -eq 1 ] && ran "zettel --request-accessibility" && has "Zettel may not use Accessibility" && has "Privacy & Security → Accessibility"; then
    pass "an accessibility permission is checked and asked by its own flags, and names where the user allows it"
  else fail "accessibility permission" "rc=$RC" "$OUT" "$(cat "$CASE/transcript")"; fi
}

test_an_app_permission_with_no_permission_is_refused() {
  new_case; manifest '[{"id": "notify", "kind": "app_permission", "why": "w", "profile": "run", "platforms": ["darwin"], "command": "zettel"}]'
  run check
  if [ "$RC" -eq 2 ] && has 'notify: app_permission needs "permission"'; then pass "an app_permission with no permission is refused"; else fail "permission missing" "rc=$RC" "$OUT"; fi
}

test_an_app_permission_naming_an_unknown_permission_is_refused() {
  new_case; manifest '[{"id": "notify", "kind": "app_permission", "why": "w", "profile": "run", "platforms": ["darwin"], "command": "zettel", "permission": "camera"}]'
  run check
  if [ "$RC" -eq 2 ] && has "notify: an app_permission permission is notifications or accessibility, not camera"; then pass "an app_permission naming an unknown permission is refused"; else fail "unknown permission" "rc=$RC" "$OUT"; fi
}

# ---------------------------------------------------------------------------
# app_build and location_permission.
# ---------------------------------------------------------------------------

APP_BUILD='{"id": "helper", "kind": "app_build", "why": "w", "profile": "run", "platforms": ["darwin"], "app": "Helper.app", "build": {"module": "helper/build.sh"}}'
LOCATION='{"id": "helper-location", "kind": "location_permission", "why": "w", "profile": "run", "platforms": ["darwin"], "app": "Helper.app"}'

# The file in the helper's app that holds its sources' hash, which the helper's
# real build writes (tools/test/test-wifi-helper.sh) and the runner reads.
SOURCE_HASH_FILE="$(jq -er '.wifi_helper_source_hash' "$MODULE/src/proto/vocab/staged-build.json")"

# helper_build HASH: the case's helper build script, answering HASH under
# --source-hash and otherwise building the app stamped with it.
helper_build() {
  mkdir -p "$CASE/module/helper"
  printf '#!/bin/bash
printf "%%s %%s\n" helper-build "$*" >>"%s/transcript"
if [ "$1" = --source-hash ]; then echo %s; exit 0; fi
mkdir -p "$1/%s"
echo %s >"$1/%s"
' \
    "$CASE" "$1" "${SOURCE_HASH_FILE%/*}" "$1" "$SOURCE_HASH_FILE" >"$CASE/module/helper/build.sh"
  chmod +x "$CASE/module/helper/build.sh"
}

# built_helper HASH: the helper already built in the cache, stamped HASH.
built_helper() {
  mkdir -p "$Z/Helper.app/${SOURCE_HASH_FILE%/*}"
  echo "$1" >"$Z/Helper.app/$SOURCE_HASH_FILE"
}

# helper_open STANDING: an `open` that answers a scan with STANDING in the
# file --out names, and records an authorize.
helper_open() {
  write_stub open '
out=""; verb=""
while [ $# -gt 0 ]; do
  case "$1" in --args) verb="$2" ;; --out) out="$2" ;; esac
  shift
done
[ -n "$out" ] && printf "{\"verb\":\"%s\",\"authorization\":\"'"$1"'\",\"visible\":[]}" "$verb" >"$out"
exit 0'
}

test_an_app_built_from_the_checkouts_sources_is_ok() {
  new_case; manifest "[$APP_BUILD]"; helper_build abc; built_helper abc
  run check
  if [ "$RC" -eq 0 ] && has "ok          helper:"; then pass "an app built from the checkout's sources is ok"; else fail "app built from the sources" "rc=$RC" "$OUT"; fi
}

test_an_app_not_built_is_missing_and_install_builds_it() {
  new_case; manifest "[$APP_BUILD]"; helper_build abc
  run install
  if [ "$RC" -eq 0 ] && has "helper is missing" && ran "helper-build $Z/Helper.app" && has "ok          helper:"; then
    pass "install builds an app that is not built"
  else fail "app not built" "rc=$RC" "$OUT" "$(cat "$CASE/transcript")"; fi
}

test_an_app_built_from_other_sources_is_outdated_and_rebuilt() {
  new_case; manifest "[$APP_BUILD]"; helper_build new; built_helper old
  run install
  if [ "$RC" -eq 0 ] && has "helper is outdated" && ran "helper-build $Z/Helper.app"; then
    pass "install rebuilds an app built from other sources"
  else fail "app from other sources" "rc=$RC" "$OUT" "$(cat "$CASE/transcript")"; fi
}

test_an_app_built_from_the_same_sources_is_never_rebuilt() {
  new_case; manifest "[$APP_BUILD]"; helper_build abc; built_helper abc
  run install
  if [ "$RC" -eq 0 ] && ! ran "helper-build $CASE/home"; then
    pass "install leaves an app built from the same sources alone, so macOS keeps its permission"
  else fail "same sources rebuilt" "rc=$RC" "$OUT" "$(cat "$CASE/transcript")"; fi
}

test_an_app_build_with_no_module_path_is_refused() {
  new_case; manifest '[{"id": "helper", "kind": "app_build", "why": "w", "profile": "run", "platforms": ["darwin"], "app": "Helper.app", "build": {"repo": "x"}}]'
  run check
  if [ "$RC" -eq 2 ] && has 'an app_build build is a path in the module'; then pass "an app build with no module path is refused"; else fail "app build path" "rc=$RC" "$OUT"; fi
}

test_an_authorized_helper_is_ok() {
  new_case; manifest "[$LOCATION]"; built_helper abc; helper_open authorized
  run check
  if [ "$RC" -eq 0 ] && has "ok          helper-location:" && has "may name Wi-Fi networks"; then pass "an authorized helper is ok"; else fail "authorized helper" "rc=$RC" "$OUT"; fi
}

test_install_asks_for_an_unauthorized_helpers_location_services() {
  new_case; manifest "[$LOCATION]"; built_helper abc; helper_open not_determined
  run install
  if [ "$RC" -eq 1 ] && ran "--args authorize" && has "may not name Wi-Fi networks: not_determined"; then
    pass "install asks once, and reports the still-missing permission"
  else fail "unauthorized helper" "rc=$RC" "$OUT" "$(cat "$CASE/transcript")"; fi
}

test_a_location_permission_for_an_app_not_built_is_missing() {
  new_case; manifest "[$LOCATION]"; helper_open authorized
  run check
  if [ "$RC" -eq 1 ] && has "Helper.app is not built"; then pass "a permission for an app not built is missing"; else fail "permission without app" "rc=$RC" "$OUT"; fi
}

# ---------------------------------------------------------------------------
# signing_identity.
# ---------------------------------------------------------------------------

SIGNING='{"id": "signing", "kind": "signing_identity", "why": "w", "profile": "run", "platforms": ["darwin"], "name": "case signing"}'

# signing_security LISTED: a `security` that lists the identity when LISTED is
# yes, records every call, and answers the login keychain's path.
signing_security() {
  write_stub security '
case "$1" in
  find-identity) [ -f "$STUB_DIR/.identity" ] && printf "  1) ABC \"case signing\" (CSSMERR_TP_NOT_TRUSTED)\n" ; exit 0 ;;
  login-keychain) printf "    \"/k/login.keychain-db\"\n" ;;
  import) touch "$STUB_DIR/.identity" ;;
  set-key-partition-list) [ -f "$STUB_DIR/.partition-refused" ] && exit 1 ;;
esac
exit 0'
  [ "$1" = yes ] && touch "$CASE/stubs/.identity"
  write_stub openssl 'for a; do case "$a" in -out) next=1 ;; *) [ "${next:-}" = 1 ] && : >"$a"; next= ;; esac; done; exit 0'
}

test_a_listed_signing_identity_is_ok() {
  new_case; manifest "[$SIGNING]"; signing_security yes
  run check
  if [ "$RC" -eq 0 ] && has 'ok          signing: the login keychain signs code as "case signing"'; then
    pass "a signing identity the login keychain lists is ok"
  else fail "listed identity" "rc=$RC" "$OUT"; fi
}

test_a_missing_signing_identity_the_user_names_is_theirs_to_fix() {
  new_case; manifest "[$SIGNING]"; signing_security no
  EXTRA_ENV="ZETTEL_SIGNING_IDENTITY=mine" run install
  if [ "$RC" -eq 1 ] && has 'no code-signing identity named "mine", which ZETTEL_SIGNING_IDENTITY names' && ! ran "security import"; then
    pass "a missing signing identity the user names needs the user, and install makes none"
  else fail "the user's missing identity" "rc=$RC" "$OUT"; fi
}

test_install_makes_a_missing_signing_identity_in_the_login_keychain() {
  new_case; manifest "[$SIGNING]"; signing_security no
  run install
  if [ "$RC" -eq 0 ] && has "signing is missing" && ran "security import" && ran "-k /k/login.keychain-db" && ran "-T /usr/bin/codesign" \
    && has 'ok          signing: the login keychain signs code as "case signing"'; then
    pass "install makes a missing signing identity in the login keychain, usable by codesign"
  else fail "missing identity" "rc=$RC" "$OUT" "$(cat "$CASE/transcript")"; fi
}

test_install_lets_codesign_use_the_new_key_unprompted() {
  new_case; manifest "[$SIGNING]"; signing_security no
  run install
  if [ "$RC" -eq 0 ] && ran "set-key-partition-list -S apple-tool:,apple:,codesign: -s -l case signing" && ran "-name case signing"; then
    pass "install sets the new key's partition list, so codesign uses it without a password prompt"
  else fail "partition list" "rc=$RC" "$OUT" "$(cat "$CASE/transcript")"; fi
}

test_install_reports_a_partition_list_it_could_not_set() {
  new_case; manifest "[$SIGNING]"; signing_security no
  touch "$CASE/stubs/.partition-refused"
  run install
  if [ "$RC" -eq 1 ] && has 'install: the signing identity "case signing" was made, but codesign could not be allowed to use its key unprompted'; then
    pass "install reports a partition list it could not set"
  else fail "partition list refused" "rc=$RC" "$OUT" "$(cat "$CASE/transcript")"; fi
}

test_install_reports_a_signing_identity_it_could_not_make() {
  new_case; manifest "[$SIGNING]"; signing_security no
  write_stub openssl 'echo "unknown option -legacy" >&2; exit 1'
  run install
  if [ "$RC" -eq 1 ] && has 'install: the signing identity "case signing" could not be made: unknown option -legacy' && ! ran "security import"; then
    pass "install reports a signing identity it could not make, importing nothing"
  else fail "identity not made" "rc=$RC" "$OUT" "$(cat "$CASE/transcript")"; fi
}

test_install_unlocks_the_new_keys_partition_list_with_the_named_password() {
  new_case; manifest "[$SIGNING]"; signing_security no
  EXTRA_ENV="ZETTEL_KEYCHAIN_PASSWORD=pw" run install
  if [ "$RC" -eq 0 ] && ran "-s -l case signing -k pw /k/login.keychain-db"; then
    pass "on a machine nobody sits at, the partition list is set with the password the environment names"
  else fail "keychain password" "rc=$RC" "$OUT" "$(cat "$CASE/transcript")"; fi
}

test_the_signing_identity_is_made_as_macos_own_openssl_makes_it() {
  if [ "$(uname)" != Darwin ]; then pass "macOS's openssl: skipped off macOS"; return; fi
  new_case; manifest "[$SIGNING]"; signing_security no
  write_stub openssl 'exec /usr/bin/openssl "$@"'
  # The import keeps the identity it is handed, for the case to read back.
  sed -i.bak 's|import) |import) cp "$2" "$STUB_DIR/identity.p12"; |' "$CASE/stubs/security"
  run install
  if [ "$RC" -eq 0 ] && grep_in "$(/usr/bin/openssl pkcs12 -in "$CASE/stubs/identity.p12" -passin pass:zettel -nokeys 2>/dev/null)" -q 'CN *= *case signing'; then
    pass "macOS's own openssl makes the identity the keychain is handed"
  else fail "macOS openssl" "rc=$RC" "$OUT"; fi
}

test_a_signing_identity_with_no_name_is_refused() {
  new_case; manifest '[{"id": "signing", "kind": "signing_identity", "why": "w", "profile": "run", "platforms": ["darwin"]}]'
  run check
  if [ "$RC" -eq 2 ] && has 'signing: signing_identity needs "name"'; then pass "a signing identity with no name is refused"; else fail "identity name" "rc=$RC" "$OUT"; fi
}

# ---------------------------------------------------------------------------
# sudo_grant.
# ---------------------------------------------------------------------------

GRANT='{"id": "grant", "kind": "sudo_grant", "why": "w", "profile": "run", "platforms": ["darwin"], "command": "/usr/bin/pm", "invocations": ["-a x 1", "-a x 0", "-a y 1"], "file": "zettel-pm"}'

# fake_sudo_listing LISTING: `sudo -n -l` prints the listing's grants under
# sudo's own header; every other sudo call is recorded and refused.
fake_sudo_listing() {
  printf '%s\n' "User me may run the following commands on host:" "$1" >"$CASE/stubs/.sudo-listing"
  write_stub sudo '[ "$1 $2" = "-n -l" ] || exit 1; cat "$STUB_DIR/.sudo-listing"'
}

test_a_sudo_grant_listing_every_invocation_is_ok() {
  new_case; manifest "[$GRANT]"
  fake_sudo_listing "    (ALL) ALL
    (root) NOPASSWD: /usr/bin/pm -a x 1
    (root) NOPASSWD: /usr/bin/pm -a x 0
    (root) NOPASSWD: /usr/bin/pm -a y 1"
  run check
  if [ "$RC" -eq 0 ] && has "ok          grant: sudo runs every invocation of /usr/bin/pm without a password"; then
    pass "a sudo grant listing every invocation without a password is ok"
  else fail "full sudo grant" "rc=$RC" "$OUT"; fi
}

test_a_sudo_grant_lacking_invocations_needs_the_user_naming_exactly_those() {
  new_case; manifest "[$GRANT]"
  fake_sudo_listing "    (root) NOPASSWD: /usr/bin/pm -a x 1"
  run check
  if [ "$RC" -eq 1 ] && has "needs-user  grant: sudo asks for a password for /usr/bin/pm -a x 0, /usr/bin/pm -a y 1. w. Fix: run this in a terminal; it asks for your password: "; then
    pass "a sudo grant lacking invocations needs the user, naming exactly the missing ones"
  else fail "partial sudo grant" "rc=$RC" "$OUT"; fi
}

test_a_sudo_grant_that_asks_for_a_password_is_not_granted() {
  new_case; manifest "[$GRANT]"
  fake_sudo_listing "    (ALL) ALL
    (root) /usr/bin/pm -a x 1, /usr/bin/pm -a x 0, /usr/bin/pm -a y 1"
  run check
  if [ "$RC" -eq 1 ] && has "sudo asks for a password for /usr/bin/pm -a x 1, /usr/bin/pm -a x 0, /usr/bin/pm -a y 1."; then
    pass "a grant that asks for a password does not count"
  else fail "password grant" "rc=$RC" "$OUT"; fi
}

test_a_sudo_grant_tag_holds_until_another_tag_on_its_line() {
  new_case; manifest "[$GRANT]"
  fake_sudo_listing "    (root) NOPASSWD: /usr/bin/pm -a x 1, /usr/bin/pm -a x 0, PASSWD: /usr/bin/pm -a y 1"
  run check
  if [ "$RC" -eq 1 ] && has "sudo asks for a password for /usr/bin/pm -a y 1."; then
    pass "a NOPASSWD tag holds for the commands after it until PASSWD resets it"
  else fail "tag carry-over" "rc=$RC" "$OUT"; fi
}

test_a_sudo_grant_running_as_another_user_is_not_granted() {
  new_case; manifest "[$GRANT]"
  fake_sudo_listing "    (nobody) NOPASSWD: /usr/bin/pm -a x 1, /usr/bin/pm -a x 0, /usr/bin/pm -a y 1"
  run check
  if [ "$RC" -eq 1 ] && has "sudo asks for a password for /usr/bin/pm -a x 1, /usr/bin/pm -a x 0, /usr/bin/pm -a y 1."; then
    pass "a grant to run as another user is not a grant to run as root"
  else fail "other runas" "rc=$RC" "$OUT"; fi
}

test_a_nopasswd_grant_of_the_bare_command_covers_every_invocation() {
  new_case; manifest "[$GRANT]"
  fake_sudo_listing "    (ALL : ALL) NOPASSWD: /usr/bin/pm"
  run check
  if [ "$RC" -eq 0 ] && has "ok          grant:"; then pass "a NOPASSWD grant of the bare command covers every invocation"
  else fail "bare command grant" "rc=$RC" "$OUT"; fi
}

test_a_nopasswd_grant_of_all_covers_every_invocation() {
  new_case; manifest "[$GRANT]"
  fake_sudo_listing "    (ALL) NOPASSWD: ALL"
  run check
  if [ "$RC" -eq 0 ] && has "ok          grant:"; then pass "a NOPASSWD grant of ALL covers every invocation"
  else fail "ALL grant" "rc=$RC" "$OUT"; fi
}

test_a_sudo_that_cannot_list_grants_none() {
  new_case; manifest "[$GRANT]"
  write_stub sudo 'echo "sudo: a password is required" >&2; exit 1'
  run check
  if [ "$RC" -eq 1 ] && has "needs-user  grant: sudo -n -l could not list your grants (sudo: a password is required), so none of /usr/bin/pm -a x 1, /usr/bin/pm -a x 0, /usr/bin/pm -a y 1 is granted."; then
    pass "a sudo that cannot list without a password grants none of the invocations"
  else fail "unlistable sudo" "rc=$RC" "$OUT"; fi
}

test_install_never_runs_sudo_beyond_listing_a_sudo_grant() {
  new_case; manifest "[$GRANT]"
  fake_sudo_listing ""
  run install
  if [ "$RC" -eq 1 ] && ! grep -q -e '^sudo' <<<"$(grep -v '^sudo -n -l$' "$CASE/transcript")" && has "needs-user  grant:"; then
    pass "install leaves a sudo grant to the user and runs sudo only to list"
  else fail "sudo grant install" "rc=$RC" "$OUT" "$(cat "$CASE/transcript")"; fi
}

# grant_fix: the sudo_grant fix the check printed, as the one command it is.
grant_fix() { sed -n 's/.*it asks for your password: //p' <<<"$OUT"; }

# fake_sudo_installer: sudo records its argv and runs visudo and install as
# stubs: visudo keeps the file it checked, install copies the file into the
# stub dir. STUB_VISUDO_FAIL makes visudo refuse the file.
fake_sudo_installer() {
  write_stub sudo '"$@"'
  write_stub visudo '[ -z "${STUB_VISUDO_FAIL:-}" ] || exit 1; cp "$3" "$STUB_DIR/.checked"'
  write_stub install 'cp "$7" "$STUB_DIR/.installed"'
  write_stub id 'echo me'
}

# run_grant_fix: run the printed fix the way the user would. Sets RC.
run_grant_fix() {
  local fix
  fix="$(grant_fix)"
  set +e
  env -i HOME="$CASE/home" PATH="$CASE/stubs:/usr/bin:/bin" STUB_DIR="$CASE/stubs" STUB_VISUDO_FAIL="${STUB_VISUDO_FAIL:-}" /bin/bash -c "$fix" >/dev/null 2>&1
  RC=$?
  set -e
}

test_a_sudo_grant_fix_checks_then_installs_every_invocation() {
  new_case; manifest "[$GRANT]"
  fake_sudo_listing "    (root) NOPASSWD: /usr/bin/pm -a x 1"
  run check
  fake_sudo_installer
  run_grant_fix
  local want
  want="$(printf '%s\n' "me ALL=(root) NOPASSWD: /usr/bin/pm -a x 1" "me ALL=(root) NOPASSWD: /usr/bin/pm -a x 0" "me ALL=(root) NOPASSWD: /usr/bin/pm -a y 1")"
  if [ "$RC" -eq 0 ] && [ "$(cat "$CASE/stubs/.installed")" = "$want" ] && [ "$(cat "$CASE/stubs/.checked")" = "$want" ] \
    && grep -q '^install -m 0440 -o root -g wheel .* /etc/sudoers.d/zettel-pm$' "$CASE/transcript"; then
    pass "a sudo grant's fix checks with visudo, then installs every invocation as root's 0440 file"
  else fail "sudo grant fix" "rc=$RC" "$(cat "$CASE/stubs/.installed" 2>/dev/null)" "$(cat "$CASE/transcript")"; fi
}

test_a_sudo_grant_fix_that_visudo_refuses_installs_nothing() {
  new_case; manifest "[$GRANT]"
  fake_sudo_listing ""
  run check
  fake_sudo_installer
  STUB_VISUDO_FAIL=1 run_grant_fix
  if [ "$RC" -ne 0 ] && [ ! -e "$CASE/stubs/.installed" ] && ! grep -q '^install ' "$CASE/transcript"; then
    pass "a sudo grant's fix that visudo refuses installs nothing and fails"
  else fail "visudo refusal" "rc=$RC" "$(cat "$CASE/transcript")"; fi
}

test_uninstall_names_the_command_that_removes_a_sudo_grant() {
  new_case; manifest "[$GRANT]"
  local sudoers
  sudoers="$(mktemp -d "$CASE/sudoers.XXXXXX")"
  : >"$sudoers/zettel-pm"
  set +e
  OUT="$(SUDOERS="$sudoers" REQUIREMENTS_SH_LIB=1 bash -c '. "$1"; SUDOERS_DIR="$SUDOERS"; uninstall_entry "$2"' _ "$RUNNER" "$GRANT" 2>&1)"
  RC=$?
  set -e
  if [ "$RC" -eq 0 ] && has "uninstall: $sudoers/zettel-pm is root's; remove it with \`sudo rm $sudoers/zettel-pm\`" && [ -e "$sudoers/zettel-pm" ]; then
    pass "uninstall leaves a sudo grant's file and names the command that removes it"
  else fail "sudo grant uninstall" "rc=$RC" "$OUT"; fi
}

test_a_sudo_grant_lacking_a_field_is_refused() {
  new_case; manifest "[$(jq -c 'del(.file)' <<<"$GRANT")]"
  run check
  if [ "$RC" -eq 2 ] && has 'grant: sudo_grant needs "file"'; then pass "a sudo grant lacking a field is refused"
  else fail "sudo grant field" "rc=$RC" "$OUT"; fi
}

test_a_sudo_grant_with_a_relative_command_is_refused() {
  new_case; manifest "[$(jq -c '.command = "pm"' <<<"$GRANT")]"
  run check
  if [ "$RC" -eq 2 ] && has "a sudo_grant command is an absolute path of plain characters, not pm"; then pass "a sudo grant with a relative command is refused"
  else fail "relative sudo grant command" "rc=$RC" "$OUT"; fi
}

test_a_sudo_grant_invocation_sudoers_would_misread_is_refused() {
  new_case; manifest "[$(jq -c '.invocations = ["-a x 1, ALL"]' <<<"$GRANT")]"
  run check
  if [ "$RC" -eq 2 ] && has "a sudo_grant invocation is plain words, not -a x 1, ALL"; then pass "a sudo grant invocation sudoers would misread is refused"
  else fail "unsafe sudo grant invocation" "rc=$RC" "$OUT"; fi
}

test_a_sudo_grant_file_sudo_would_skip_is_refused() {
  new_case; manifest "[$(jq -c '.file = "zettel.pm"' <<<"$GRANT")]"
  run check
  if [ "$RC" -eq 2 ] && has "a sudo_grant file is a plain name sudo reads from /etc/sudoers.d, not zettel.pm"; then pass "a sudo grant file sudo would skip is refused"
  else fail "skipped sudo grant file" "rc=$RC" "$OUT"; fi
}

# ---------------------------------------------------------------------------
# service.
# ---------------------------------------------------------------------------

SVC_ENTRY='{"id": "svc", "kind": "service", "why": "w", "profile": "run", "platforms": ["darwin", "linux"], "label": "com.example.svc", "args": ["--socket", "{zettel}/sock/svc.sock", "--roots", "~/a,~/b", "--say", "5% of $HOME & <more>"], "log": {"stdout": "svc.out.log", "stderr": "svc.err.log"}, "build_target": "svc", "binary": "svc"}'

service_case() {
  new_case
  manifest "[$SVC_ENTRY]"
  write_stub build 'mkdir -p "$Z/bin" && printf "#!/bin/sh\n" >"$Z/bin/svc" && chmod +x "$Z/bin/svc"'
}

test_install_builds_renders_and_loads_a_launchd_service() {
  service_case
  run install
  local plist="$CASE/home/Library/LaunchAgents/com.example.svc.plist" h="$CASE/home"
  if [ "$RC" -eq 0 ] && ran "build svc" \
     && ran "launchctl bootstrap gui/$(id -u) $plist" && ! ran "launchctl kickstart" \
     && ! ran "launchctl bootout" && ! ran "systemctl" && has "ok          svc: com.example.svc running from $plist"; then
    pass "install builds the service, renders its plist, and loads it"
  else fail "service install" "rc=$RC" "$OUT" "$(cat "$CASE/transcript")"; fi
  # The rendering: env first, then the built program and its arguments with
  # every ~/ expanded and XML's own characters escaped; kept alive at
  # Interactive priority; its logs under the cache.
  local want bad=""
  while IFS= read -r want; do
    grep -qF -- "$want" "$plist" || bad="$bad [$want]"
  done <<EOF
<string>com.example.svc</string>
        <string>/usr/bin/env</string>
        <string>$Z/bin/svc</string>
        <string>$Z/sock/svc.sock</string>
        <string>$h/a,$h/b</string>
        <string>5% of \$HOME &amp; &lt;more&gt;</string>
    <key>RunAtLoad</key>
    <key>KeepAlive</key>
    <integer>10</integer>
    <integer>20</integer>
    <string>Interactive</string>
    <string>$Z/log/svc.out.log</string>
    <string>$Z/log/svc.err.log</string>
EOF
  # The one ProcessType is Interactive: Standard clamps a service and its
  # test runs to utility's priority 20 (measured 2026-11-17).
  if [ -z "$bad" ] && ! grep -q "EnvironmentVariables" "$plist" \
     && [ "$(grep -n '<string>' "$plist" | sed -n 2p | grep -c '/usr/bin/env')" -eq 1 ] \
     && [ "$(grep -A1 '<key>ProcessType</key>' "$plist" | tr -d ' \n')" = "<key>ProcessType</key><string>Interactive</string>" ]; then
    pass "a rendered plist launches through /usr/bin/env at Interactive priority with ~/ expanded and XML escaped"
  else fail "rendered plist lacks:$bad" "$(cat "$plist")"; fi
}

# ---------------------------------------------------------------------------
# socket_holder.
# ---------------------------------------------------------------------------

HOLDER_ENTRY='{"id": "holder", "kind": "socket_holder", "why": "w", "profile": "run", "platforms": ["darwin", "linux"], "label": "com.example.hold", "control": "{zettel}/sock/hold.sock", "sockets": [{"name": "store", "unix": "{zettel}/sock/s.sock"}, {"name": "daemon", "tcp": "127.0.0.1"}], "log": "hold.log"}'

holder_case() {
  new_case
  manifest "[$HOLDER_ENTRY]"
  write_stub build 'mkdir -p "$Z/bin" && printf "#!/bin/sh\n" >"$Z/bin/sockethold" && chmod +x "$Z/bin/sockethold"'
}

# The holder's plist, with the case's home spelled HOME, as the golden holds it.
holder_plist_of_case() { sed "s#$CASE/home#HOME#g" "$CASE/home/Library/LaunchAgents/com.example.hold.plist"; }

test_install_renders_the_holders_plist_exactly_and_loads_it() {
  holder_case
  run install
  if [ "$RC" -eq 0 ] && ran "build sockethold" && ran "launchctl bootstrap gui/$(id -u)" \
     && has "ok          holder: com.example.hold holds its sockets" \
     && diff <(holder_plist_of_case) "$THIS_DIR/testdata/socket-holder.plist" >/dev/null; then
    pass "install renders the holder's plist byte for byte as pinned, and loads it"
  else fail "holder install" "rc=$RC" "$OUT" "$(cat "$CASE/transcript")" "$(diff <(holder_plist_of_case) "$THIS_DIR/testdata/socket-holder.plist")"; fi
}

test_a_loaded_holder_matching_its_rendering_is_never_reloaded() {
  holder_case
  run install
  : >"$CASE/transcript"
  run install
  if [ "$RC" -eq 0 ] && ! ran "launchctl bootout" && ! ran "launchctl bootstrap" && has "ok          holder:"; then
    pass "install leaves a loaded holder whose plist matches its rendering alone, so its sockets never close"
  else fail "holder reloaded" "rc=$RC" "$OUT" "$(cat "$CASE/transcript")"; fi
}

test_a_holder_whose_plist_differs_is_outdated_and_reloaded() {
  holder_case
  run install
  printf '<!-- edited -->\n' >>"$CASE/home/Library/LaunchAgents/com.example.hold.plist"
  : >"$CASE/transcript"
  run install
  if [ "$RC" -eq 0 ] && has "holder is outdated" && ran "launchctl bootout" && ran "launchctl bootstrap"; then
    pass "a holder plist that differs from its rendering is outdated, and install reloads it"
  else fail "holder outdated" "rc=$RC" "$OUT" "$(cat "$CASE/transcript")"; fi
}

test_the_holders_service_settings_never_follow_the_services() {
  holder_case
  run install
  local plist="$CASE/home/Library/LaunchAgents/com.example.hold.plist"
  if ! grep -qE "ProcessType|ThrottleInterval|ExitTimeOut|StandardOutPath" "$plist"; then
    pass "the holder's plist carries none of the settings every service shares"
  else fail "holder carries service settings" "$(cat "$plist")"; fi
}

test_a_held_socket_needs_exactly_one_address() {
  new_case
  manifest '[{"id": "holder", "kind": "socket_holder", "why": "w", "profile": "run", "platforms": ["darwin"], "label": "l", "control": "~/c.sock", "sockets": [{"name": "s", "unix": "~/s.sock", "tcp": "127.0.0.1"}], "log": "h.log"}]'
  run check
  if [ "$RC" -eq 2 ] && has 'every held socket needs a "name" and exactly one of "unix" or "tcp"'; then
    pass "a held socket naming both a unix path and a tcp host is refused"
  else fail "held socket address" "rc=$RC" "$OUT"; fi
}

test_the_holders_systemd_units_name_each_socket() {
  holder_case
  PLATFORM=linux run install
  local dir="$CASE/home/.config/systemd/user"
  if [ "$RC" -eq 0 ] && grep -q "FileDescriptorName=store" "$dir/com.example.hold-store.socket" \
     && grep -qxF "Sockets=com.example.hold-control.socket com.example.hold-store.socket" "$dir/com.example.hold.service" \
     && ran "systemctl --user enable --now com.example.hold-control.socket"; then
    pass "on Linux each held unix socket is its own named socket unit, and the holder's service takes them all"
  else fail "holder systemd units" "rc=$RC" "$OUT" "$(ls "$dir" 2>&1)" "$(cat "$CASE/transcript")"; fi
}

# systemd refuses a ListenStream of port 0, so a tcp socket is the holder's to
# bind and systemd's to keep (holder_service_unit).
test_the_holder_binds_its_tcp_sockets_under_systemd() {
  holder_case
  PLATFORM=linux run install
  local dir="$CASE/home/.config/systemd/user" unit
  unit="$dir/com.example.hold.service"
  if [ "$RC" -eq 0 ] && [ ! -e "$dir/com.example.hold-daemon.socket" ] && ! grep -rq ":0$" "$dir" \
     && grep -q '^ExecStart=.*"--bind" "daemon=127.0.0.1"$' "$unit" \
     && grep -qxF "NotifyAccess=main" "$unit" && grep -qxF "FileDescriptorStoreMax=1" "$unit"; then
    pass "on Linux the holder binds each tcp socket itself, and systemd keeps it"
  else fail "holder tcp socket" "rc=$RC" "$OUT" "$(ls "$dir" 2>&1)" "$(cat "$unit")"; fi
}

test_a_holder_of_unix_sockets_alone_asks_systemd_to_keep_nothing() {
  holder_case
  manifest "[$(jq -c '.sockets |= map(select(.unix))' <<<"$HOLDER_ENTRY")]"
  PLATFORM=linux run install
  local unit="$CASE/home/.config/systemd/user/com.example.hold.service"
  if [ "$RC" -eq 0 ] && ! grep -qE -- "--bind|NotifyAccess|FileDescriptorStoreMax" "$unit"; then
    pass "a holder of unix sockets alone binds none and asks systemd to keep none"
  else fail "holder of unix sockets" "rc=$RC" "$OUT" "$(cat "$unit")"; fi
}

# The launchd job and the systemd service run the one argv (HOLDER_JQ's
# holder_argv), but for --bind, which launchd never needs.
# A home the environment names is stated in every definition, since no service
# manager would tell the program of it.
test_a_named_home_is_stated_in_the_definitions() {
  new_case
  manifest "[$SVC_ENTRY, $HOLDER_ENTRY]"
  local sfx agents="$CASE/home/Library/LaunchAgents" units="$CASE/home/.config/systemd/user" named="$CASE/other"
  sfx="$(HOME="$CASE/home" ZETTEL_HOME="$named" zettel_label_suffix)"
  write_stub build 'mkdir -p "$ZETTEL_HOME/bin" && for b in svc sockethold; do printf "#!/bin/sh\n" >"$ZETTEL_HOME/bin/$b" && chmod +x "$ZETTEL_HOME/bin/$b"; done'
  EXTRA_ENV="ZETTEL_HOME=$named" run install
  if [ "$RC" -eq 0 ] && grep_in "$(grep -A1 '<key>ZETTEL_HOME</key>' "$agents/com.example.svc$sfx.plist")" -qF "<string>$named</string>" \
     && grep -qF "<string>ZETTEL_HOME=$named</string>" "$agents/com.example.hold$sfx.plist" \
     && grep -qF "<string>$named/sock/s.sock</string>" "$agents/com.example.hold$sfx.plist"; then
    pass "launchd's definitions state a home the environment names"
  else fail "named home, launchd" "rc=$RC" "$OUT" "$(cat "$agents"/*.plist)"; fi
  EXTRA_ENV="ZETTEL_HOME=$named" PLATFORM=linux run install
  if [ "$RC" -eq 0 ] && grep -qxF "Environment=\"ZETTEL_HOME=$named\"" "$units/com.example.svc$sfx.service" \
     && grep -qF "\"ZETTEL_HOME=$named\" \"$named/bin/sockethold\"" "$units/com.example.hold$sfx.service"; then
    pass "systemd's definitions state a home the environment names"
  else fail "named home, systemd" "rc=$RC" "$OUT" "$(cat "$units"/*.service)"; fi
}

# An install in a home of its own stands beside the default one, so it never
# takes what the default one has: labels, apps, the metrics port, the user's
# one link per skill, or a service the default one's upgrade retires.
named_home_case() {
  new_case
  NAMED="$CASE/other"
  NAMED_SUFFIX="$(HOME="$CASE/home" ZETTEL_HOME="$NAMED" zettel_label_suffix)"
  AGENTS_DIR="$CASE/home/Library/LaunchAgents"
  write_stub build 'mkdir -p "$ZETTEL_HOME/bin" && printf "#!/bin/sh\n" >"$ZETTEL_HOME/bin/svc" && chmod +x "$ZETTEL_HOME/bin/svc"'
}

test_a_named_homes_service_leaves_the_default_homes_alone() {
  named_home_case
  manifest "[$(jq -c '.retires = ["com.example.old"]' <<<"$SVC_ENTRY")]"
  mkdir -p "$AGENTS_DIR"
  echo theirs >"$AGENTS_DIR/com.example.svc.plist"; echo old >"$AGENTS_DIR/com.example.old.plist"
  EXTRA_ENV="ZETTEL_HOME=$NAMED" run install
  if [ "$RC" -eq 0 ] && [ "$(cat "$AGENTS_DIR/com.example.svc.plist")" = theirs ] && [ -f "$AGENTS_DIR/com.example.old.plist" ] \
     && grep -qF "<string>com.example.svc$NAMED_SUFFIX</string>" "$AGENTS_DIR/com.example.svc$NAMED_SUFFIX.plist"; then
    pass "a named home's service carries its own label, and the default home's definitions stand"
  else fail "named home labels" "rc=$RC" "$OUT" "$(ls "$AGENTS_DIR")"; fi
}

test_a_named_homes_service_is_defined_by_its_own_name() {
  named_home_case
  manifest "[$SVC_ENTRY]"
  EXTRA_ENV="ZETTEL_HOME=$NAMED" run define-service com.example.svc
  if [ "$RC" -eq 0 ] && [ -f "$AGENTS_DIR/com.example.svc$NAMED_SUFFIX.plist" ] && [ ! -e "$AGENTS_DIR/com.example.svc.plist" ]; then
    pass "define-service takes a service's own name and writes this install's definition"
  else fail "named home define-service" "rc=$RC" "$OUT"; fi
}

test_a_named_homes_metrics_port_is_filled_in() {
  named_home_case
  mkdir -p "$CASE/module/cfg"
  echo 'port {metrics-port}' >"$CASE/module/cfg/store.json"
  manifest "[$(jq -c '.args = ["-listen=127.0.0.1:{metrics-port}"] | .files = [{from: "cfg/store.json", to: "metrics/store.json"}]' <<<"$SVC_ENTRY")]"
  local port
  port="$(HOME="$CASE/home" ZETTEL_HOME="$NAMED" zettel_metrics_port)"
  EXTRA_ENV="ZETTEL_HOME=$NAMED" run install
  if [ "$RC" -eq 0 ] && [ "$port" != 8428 ] && [ "$(cat "$NAMED/metrics/store.json")" = "port $port" ] \
     && grep -qF "<string>-listen=127.0.0.1:$port</string>" "$AGENTS_DIR/com.example.svc$NAMED_SUFFIX.plist"; then
    pass "the metrics port is this install's own, in the arguments and the files alike"
  else fail "named home metrics port" "rc=$RC" "$OUT"; fi
}

test_a_named_home_leaves_the_users_skill_links_alone() {
  named_home_case
  manifest '[{"id": "skill-a", "kind": "skill_link", "why": "w", "profile": "run", "name": "a", "source": {"repo": "skills/a"}}]'
  EXTRA_ENV="ZETTEL_HOME=$NAMED" run install
  if [ "$RC" -eq 0 ] && [ ! -e "$CASE/home/.claude/skills/a" ] && has "left to the install in Zettel's default home"; then
    pass "a named home links no skill: the user's links are the default install's"
  else fail "named home skill links" "rc=$RC" "$OUT"; fi
}

test_a_named_homes_uninstall_leaves_the_users_skill_links() {
  named_home_case
  manifest "[{\"id\": \"skill-a\", \"kind\": \"skill_link\", \"why\": \"w\", \"profile\": \"run\", \"name\": \"a\", \"source\": {\"repo\": \"skills/a\"}}, $SVC_ENTRY]"
  mkdir -p "$CASE/home/.claude/skills" "$CASE/module/skills/a" "$AGENTS_DIR"
  ln -s "$CASE/module/skills/a" "$CASE/home/.claude/skills/a"
  echo theirs >"$AGENTS_DIR/com.example.svc.plist"
  EXTRA_ENV="ZETTEL_HOME=$NAMED" run install
  EXTRA_ENV="ZETTEL_HOME=$NAMED" run uninstall
  if [ "$RC" -eq 0 ] && [ -L "$CASE/home/.claude/skills/a" ] && [ -f "$AGENTS_DIR/com.example.svc.plist" ] \
     && [ ! -e "$AGENTS_DIR/com.example.svc$NAMED_SUFFIX.plist" ]; then
    pass "a named home's uninstall removes its own services and nothing of the default install's"
  else fail "named home uninstall" "rc=$RC" "$OUT" "$(ls -l "$CASE/home/.claude/skills" "$AGENTS_DIR")"; fi
}

test_the_default_config_root_can_be_named() {
  named_home_case
  manifest "[$(jq -c '.args = ["--roots", "{claude-config-roots}"]' <<<"$SVC_ENTRY")]"
  EXTRA_ENV="ZETTEL_HOME=$NAMED ZETTEL_DEFAULT_CONFIG_DIR=$CASE/claude MULTI_REPO_CONFIG_DIR=" run install
  if [ "$RC" -eq 0 ] && grep -qF "<string>$CASE/claude</string>" "$AGENTS_DIR/com.example.svc$NAMED_SUFFIX.plist"; then
    pass "ZETTEL_DEFAULT_CONFIG_DIR names the Claude config root the services read"
  else fail "named config root" "rc=$RC" "$OUT"; fi
}

test_a_named_homes_emacs_is_its_own_app() {
  named_home_case
  manifest "[$(source_emacs_entry | jq -c '.install.source.darwin.app = "/Applications/Zettel Emacs.app"')]"
  EXTRA_ENV="ZETTEL_HOME=$NAMED" run check
  if has "$NAMED/Applications/Zettel Emacs.app is not installed"; then
    pass "a named home's Emacs stands in its own Applications folder"
  else fail "named home app" "rc=$RC" "$OUT"; fi
}

test_the_holders_launchd_and_systemd_definitions_run_one_argv() {
  holder_case
  run install
  local plist_argv unit_argv
  plist_argv=$(sed -n '/<key>ProgramArguments<\/key>/,/<\/array>/s#^ *<string>\(.*\)</string>$#\1#p' "$CASE/home/Library/LaunchAgents/com.example.hold.plist" | paste -sd' ' -)
  PLATFORM=linux run install
  unit_argv=$(sed -n 's/^ExecStart=//p' "$CASE/home/.config/systemd/user/com.example.hold.service")
  # Each platform's home is its own; systemd's words are quoted.
  plist_argv="${plist_argv//"$Z"/HOME}"
  unit_argv="${unit_argv//"$ZL"/HOME}"
  unit_argv="${unit_argv//\"/}"
  if [ -n "$plist_argv" ] && [ "$plist_argv --bind daemon=127.0.0.1" = "$unit_argv" ]; then
    pass "the holder's launchd job and systemd service run the one argv, but for systemd's --bind"
  else fail "holder argv differs per platform" "launchd: $plist_argv" "systemd: $unit_argv"; fi
}

# ensure-holder is install's holder step for one entry: the daemon's, when a
# probe finds no holder serving the entry's control socket.
test_ensure_holder_installs_and_loads_the_holder_it_names() {
  holder_case
  run ensure-holder holder
  if [ "$RC" -eq 0 ] && ran "build sockethold" && ran "launchctl bootstrap gui/$(id -u)" \
     && [ -d "$Z/sock" ] && has "ensure-holder: com.example.hold is loaded" \
     && diff <(holder_plist_of_case) "$THIS_DIR/testdata/socket-holder.plist" >/dev/null; then
    pass "ensure-holder renders the holder's plist as install does, and loads it"
  else fail "ensure-holder" "rc=$RC" "$OUT" "$(cat "$CASE/transcript")"; fi
}

test_ensure_holder_never_reloads_a_matching_holder() {
  holder_case
  run ensure-holder holder
  : >"$CASE/transcript"
  run ensure-holder holder
  if [ "$RC" -eq 0 ] && ! ran "launchctl bootout"; then
    pass "ensure-holder leaves a holder whose plist matches loaded as it is, so its sockets never close"
  else fail "ensure-holder reloaded" "rc=$RC" "$OUT" "$(cat "$CASE/transcript")"; fi
}

test_ensure_holder_refuses_an_unknown_id() {
  holder_case
  run ensure-holder nothing
  if [ "$RC" -eq 1 ] && has "ensure-holder: no socket_holder entry on darwin has the id nothing" && ! ran "launchctl"; then
    pass "ensure-holder refuses an id no socket_holder entry carries and loads nothing"
  else fail "ensure-holder unknown id" "rc=$RC" "$OUT" "$(cat "$CASE/transcript")"; fi
}

test_ensure_holder_needs_an_id() {
  holder_case
  run ensure-holder
  if [ "$RC" -eq 2 ] && has "ensure-holder needs a socket holder's id"; then
    pass "ensure-holder with no id is a usage error"
  else fail "ensure-holder no id" "rc=$RC" "$OUT"; fi
}

# ensure-service is the daemon's boot step for a service added since this
# machine's install: its program built when absent, its definition written, and
# the service loaded when the service manager does not hold it.
test_ensure_service_builds_a_missing_binary_writes_the_definition_and_loads() {
  service_case
  run ensure-service com.example.svc
  local plist="$CASE/home/Library/LaunchAgents/com.example.svc.plist"
  if [ "$RC" -eq 0 ] && ran "build svc" && [ -x "$Z/bin/svc" ] && [ -f "$plist" ] \
     && ran "launchctl bootstrap gui/$(id -u) $plist" && ! ran "launchctl bootout" \
     && has "ensure-service: built svc into $Z/bin/svc" \
     && has "ensure-service: wrote $plist" && has "ensure-service: com.example.svc is loaded"; then
    pass "ensure-service builds a missing binary, writes the rendered plist and loads the service"
  else fail "ensure-service missing binary" "rc=$RC" "$OUT" "$(cat "$CASE/transcript")"; fi
}

test_ensure_service_with_its_binary_present_builds_nothing_and_leaves_a_loaded_service() {
  service_case
  run ensure-service com.example.svc
  : >"$CASE/transcript"
  run ensure-service com.example.svc
  if [ "$RC" -eq 0 ] && ! ran "build" && ! ran "launchctl bootout" && ! ran "launchctl bootstrap" \
     && has "ensure-service: $Z/bin/svc is installed; nothing was built" \
     && has "ensure-service: com.example.svc is already loaded; nothing was reloaded"; then
    pass "ensure-service with its binary installed builds nothing and leaves a loaded service as it is"
  else fail "ensure-service binary present" "rc=$RC" "$OUT" "$(cat "$CASE/transcript")"; fi
}

test_ensure_service_with_its_binary_present_loads_an_unloaded_service() {
  service_case
  mkdir -p "$Z/bin"
  printf '#!/bin/sh\n' >"$Z/bin/svc"
  chmod +x "$Z/bin/svc"
  run ensure-service com.example.svc
  if [ "$RC" -eq 0 ] && ! ran "build" && ran "launchctl bootstrap gui/$(id -u)" \
     && has "ensure-service: com.example.svc is loaded"; then
    pass "ensure-service with its binary installed builds nothing and loads the unloaded service"
  else fail "ensure-service binary present, unloaded" "rc=$RC" "$OUT" "$(cat "$CASE/transcript")"; fi
}

test_ensure_service_fails_when_its_build_fails() {
  service_case
  write_stub build 'exit 1'
  run ensure-service com.example.svc
  if [ "$RC" -eq 1 ] && has "ensure-service: svc: building svc failed" && ! ran "launchctl" \
     && [ ! -e "$CASE/home/Library/LaunchAgents/com.example.svc.plist" ]; then
    pass "ensure-service whose build fails says so, and writes and loads nothing"
  else fail "ensure-service build failure" "rc=$RC" "$OUT" "$(cat "$CASE/transcript")"; fi
}

test_ensure_service_builds_nothing_for_a_command_service() {
  command_service_case
  tool svcd ""
  run ensure-service com.example.svcd
  if [ "$RC" -eq 0 ] && ! ran "build" && ran "launchctl bootstrap gui/$(id -u)" \
     && has "ensure-service: com.example.svcd runs svcd, which is on PATH; nothing was built"; then
    pass "ensure-service builds nothing for a command service and loads it"
  else fail "ensure-service command service" "rc=$RC" "$OUT" "$(cat "$CASE/transcript")"; fi
}

test_ensure_service_refuses_a_command_service_whose_command_is_missing() {
  command_service_case
  run ensure-service com.example.svcd
  if [ "$RC" -eq 1 ] && has "ensure-service: svcd: svcd is not on PATH; install it first" && ! ran "launchctl"; then
    pass "ensure-service refuses a command service whose command is not on PATH, and loads nothing"
  else fail "ensure-service command missing" "rc=$RC" "$OUT" "$(cat "$CASE/transcript")"; fi
}

test_ensure_service_refuses_an_unknown_label() {
  service_case
  run ensure-service com.example.nothing
  if [ "$RC" -eq 1 ] && has "ensure-service: no service entry on darwin is labelled com.example.nothing" \
     && ! ran "build" && ! ran "launchctl"; then
    pass "ensure-service refuses a label no service entry carries, and builds and loads nothing"
  else fail "ensure-service unknown label" "rc=$RC" "$OUT" "$(cat "$CASE/transcript")"; fi
}

test_ensure_service_needs_a_label() {
  service_case
  run ensure-service
  if [ "$RC" -eq 2 ] && has "ensure-service needs a service label"; then
    pass "ensure-service without a label is a usage error"
  else fail "ensure-service without a label" "rc=$RC" "$OUT"; fi
}

test_ensure_service_from_a_linked_worktree_never_touches_a_service() {
  service_case
  # git answers the case's module as a linked worktree of another checkout.
  write_stub git '
if [ "$3" = worktree ] && [ "$4" = list ]; then
  printf "worktree /main/checkout\nHEAD 0\nbranch refs/heads/master\n\nworktree %s\nHEAD 0\nbranch refs/heads/feature\n" "${STUB_DIR%/stubs}/module"
  exit 0
fi
echo "stub git: unexpected git $*" >&2
exit 1'
  run ensure-service com.example.svc
  if [ "$RC" -eq 1 ] && has "ensure-service: svc: not installed from the linked worktree" && has "main checkout (/main/checkout) only" \
     && ! ran "build svc" && ! ran "launchctl"; then
    pass "ensure-service from a linked worktree builds, renders and loads no service"
  else fail "ensure-service from a linked worktree" "rc=$RC" "$OUT" "$(cat "$CASE/transcript")"; fi
}

# define-service writes the definition install renders, from the same entry,
# and neither builds nor loads: the daemon's deploy starts the service itself.
test_define_service_writes_the_rendered_plist_without_building_or_loading() {
  service_case
  run define-service com.example.svc
  local plist="$CASE/home/Library/LaunchAgents/com.example.svc.plist"
  if [ "$RC" -eq 0 ] && [ -f "$plist" ] && grep -qF "<string>$Z/bin/svc</string>" "$plist" \
     && [ -d "$Z/sock" ] && ! ran "build" && ! ran "launchctl" && has "define-service: wrote $plist"; then
    pass "define-service writes the rendered plist and touches no build or service manager"
  else fail "define-service" "rc=$RC" "$OUT" "$(cat "$CASE/transcript" 2>/dev/null)"; fi
}

test_define_service_writes_the_rendered_systemd_unit() {
  service_case
  PLATFORM=linux run define-service com.example.svc
  local unit="$CASE/home/.config/systemd/user/com.example.svc.service"
  if [ "$RC" -eq 0 ] && [ -f "$unit" ] && ! ran "systemctl"; then
    pass "define-service writes the rendered systemd unit and loads nothing"
  else fail "define-service on linux" "rc=$RC" "$OUT"; fi
}

test_define_service_refuses_an_unknown_label() {
  service_case
  run define-service com.example.nothing
  if [ "$RC" -eq 1 ] && has "define-service: no service entry on darwin is labelled com.example.nothing" \
     && [ ! -e "$CASE/home/Library/LaunchAgents/com.example.nothing.plist" ]; then
    pass "define-service refuses a label no service entry carries and writes nothing"
  else fail "define-service unknown label" "rc=$RC" "$OUT"; fi
}

test_define_service_needs_a_label() {
  service_case
  run define-service
  if [ "$RC" -eq 2 ] && has "define-service needs a service label"; then
    pass "define-service without a label is a usage error"
  else fail "define-service without a label" "rc=$RC" "$OUT"; fi
}

test_a_rendered_service_expands_its_arguments_placeholders() {
  new_case
  manifest "[$(jq -c '.args = ["--config-roots", "{claude-config-roots}"]' <<<"$SVC_ENTRY")]"
  write_stub build 'mkdir -p "$Z/bin" && printf "#!/bin/sh\n" >"$Z/bin/svc" && chmod +x "$Z/bin/svc"'
  EXTRA_ENV="MULTI_REPO_CONFIG_DIR=$CASE/home/.claude-work" run install
  local plist="$CASE/home/Library/LaunchAgents/com.example.svc.plist"
  if [ "$RC" -eq 0 ] && grep -qF "<string>$CASE/home/.claude,$CASE/home/.claude-work</string>" "$plist"; then
    pass "a rendered service's arguments name every Claude config root"
  else fail "service placeholders" "rc=$RC" "$OUT" "$(cat "$plist" 2>&1)"; fi
}

# env_passthrough names the per-user variables a service reads, which no
# service manager inherits from a shell profile: the render takes each from
# the environment it runs in, and leaves out a name unset there.
test_a_rendered_service_carries_the_passthrough_variables_it_names_that_are_set() {
  new_case
  manifest "[$(jq -c '.env_passthrough = ["SVC_HOTSPOT", "SVC_UNSET"]' <<<"$SVC_ENTRY")]"
  write_stub build 'mkdir -p "$Z/bin" && printf "#!/bin/sh\n" >"$Z/bin/svc" && chmod +x "$Z/bin/svc"'
  EXTRA_ENV="SVC_HOTSPOT=Phone" run define-service com.example.svc
  local plist="$CASE/home/Library/LaunchAgents/com.example.svc.plist"
  if [ "$RC" -eq 0 ] && grep -qF "<key>SVC_HOTSPOT</key>" "$plist" && grep -qF "<string>Phone</string>" "$plist" \
     && ! grep -qF "SVC_UNSET" "$plist"; then
    pass "a rendered service carries the passthrough variables it names that are set, and none that are not"
  else fail "env_passthrough on darwin" "rc=$RC" "$OUT" "$(cat "$plist" 2>&1)"; fi
}

test_a_rendered_systemd_unit_carries_the_passthrough_variables_it_names_that_are_set() {
  new_case
  manifest "[$(jq -c '.env_passthrough = ["SVC_HOTSPOT", "SVC_UNSET"]' <<<"$SVC_ENTRY")]"
  PLATFORM=linux EXTRA_ENV="SVC_HOTSPOT=Home" run define-service com.example.svc
  local unit="$CASE/home/.config/systemd/user/com.example.svc.service"
  if [ "$RC" -eq 0 ] && grep -qxF 'Environment="SVC_HOTSPOT=Home"' "$unit" && ! grep -qF "SVC_UNSET" "$unit"; then
    pass "a rendered systemd unit carries the passthrough variables it names that are set, and none that are not"
  else fail "env_passthrough on linux" "rc=$RC" "$OUT" "$(cat "$unit" 2>&1)"; fi
}

test_install_builds_renders_and_starts_a_systemd_service() {
  service_case
  PLATFORM=linux run install
  local unit="$CASE/home/.config/systemd/user/com.example.svc.service" h="$CASE/home"
  if [ "$RC" -eq 0 ] && ran "build svc" && ran "systemctl --user daemon-reload" && ran "systemctl --user enable com.example.svc.service" \
     && ran "systemctl --user restart com.example.svc.service" && ! ran "launchctl" \
     && has "ok          svc: com.example.svc running from $unit"; then
    pass "install builds the service, renders its unit, and enables and starts it"
  else fail "systemd service install" "rc=$RC" "$OUT" "$(cat "$CASE/transcript")"; fi
  local want bad=""
  while IFS= read -r want; do
    grep -qxF -- "$want" "$unit" || bad="$bad [$want]"
  done <<EOF
ExecStart="/usr/bin/env" "$ZL/bin/svc" "--socket" "$ZL/sock/svc.sock" "--roots" "$h/a,$h/b" "--say" "5%% of \$\$HOME & <more>"
Restart=always
RestartSec=10
TimeoutStopSec=20
StandardOutput=append:$ZL/log/svc.out.log
StandardError=append:$ZL/log/svc.err.log
WantedBy=default.target
EOF
  if [ -z "$bad" ] && ! grep -q "^Environment=" "$unit"; then
    pass "a rendered unit runs through /usr/bin/env, kept alive, with ~/ expanded and systemd's % and \$ escaped"
  else fail "rendered unit lacks:$bad" "$(cat "$unit")"; fi
}

test_a_systemd_service_that_is_not_active_is_missing() {
  service_case
  PLATFORM=linux run install
  rm -f "$CASE/stubs/.active-com.example.svc.service"
  PLATFORM=linux run check
  if [ "$RC" -eq 1 ] && has "missing     svc: com.example.svc is not running under the service manager"; then
    pass "a systemd service that is not active is missing"
  else fail "inactive unit" "rc=$RC" "$OUT"; fi
}

test_a_failed_systemctl_step_fails_the_install_naming_it() {
  local verb
  for verb in daemon-reload enable restart; do
    service_case
    EXTRA_ENV="STUB_SYSTEMCTL_FAIL=$verb" PLATFORM=linux run install
    if [ "$RC" -eq 1 ] && has "ERROR: install: svc: systemctl --user $verb" && has "failed"; then
      pass "a failed systemctl $verb fails the install and names the step"
    else fail "systemctl $verb failure" "rc=$RC" "$OUT"; fi
  done
}

test_install_reloads_a_stale_service_definition() {
  service_case
  run install
  printf 'stale\n' >"$CASE/home/Library/LaunchAgents/com.example.svc.plist"
  : >"$CASE/transcript"
  run install
  if [ "$RC" -eq 0 ] && has "svc is outdated" && has "differs from the svc entry's rendering" && ran "launchctl bootout gui/$(id -u)"; then
    pass "a loaded launchd service with a stale plist is booted out and reloaded"
  else fail "service refresh" "rc=$RC" "$OUT" "$(cat "$CASE/transcript")"; fi
  service_case
  PLATFORM=linux run install
  printf 'stale\n' >"$CASE/home/.config/systemd/user/com.example.svc.service"
  : >"$CASE/transcript"
  PLATFORM=linux run install
  if [ "$RC" -eq 0 ] && has "svc is outdated" && ran "systemctl --user daemon-reload" && ran "systemctl --user restart com.example.svc.service"; then
    pass "a systemd service with a stale unit is rendered again, reloaded and restarted"
  else fail "systemd service refresh" "rc=$RC" "$OUT" "$(cat "$CASE/transcript")"; fi
}

test_a_stale_service_definition_names_what_differs() {
  service_case
  run install
  printf 'stale\n' >"$CASE/home/Library/LaunchAgents/com.example.svc.plist"
  run check
  if has "differs from the svc entry's rendering: < stale >"; then
    pass "an outdated service definition names the line that differs"
  else fail "service difference named" "rc=$RC" "$OUT"; fi
}

test_install_from_a_linked_worktree_never_touches_a_service() {
  service_case
  # git answers the case's module as a linked worktree of another checkout.
  write_stub git '
if [ "$3" = worktree ] && [ "$4" = list ]; then
  printf "worktree /main/checkout\nHEAD 0\nbranch refs/heads/master\n\nworktree %s\nHEAD 0\nbranch refs/heads/feature\n" "${STUB_DIR%/stubs}/module"
  exit 0
fi
echo "stub git: unexpected git $*" >&2
exit 1'
  run install
  if [ "$RC" -eq 1 ] && has "not installed from the linked worktree" && has "main checkout (/main/checkout) only" \
     && ! ran "build svc" && ! ran "launchctl"; then
    pass "an install from a linked worktree builds, renders and restarts no service"
  else fail "service from a linked worktree" "rc=$RC" "$OUT" "$(cat "$CASE/transcript")"; fi
}

test_install_retires_the_services_an_entry_replaced() {
  new_case
  local old='{"id": "svc", "kind": "service", "why": "w", "profile": "run", "platforms": ["darwin", "linux"], "label": "com.example.svc", "retires": ["com.example.old"], "args": [], "log": {"stdout": "svc.out.log", "stderr": "svc.err.log"}, "build_target": "svc", "binary": "svc"}'
  manifest "[$old]"
  write_stub build 'mkdir -p "$Z/bin" && printf "#!/bin/sh\n" >"$Z/bin/svc" && chmod +x "$Z/bin/svc"'
  local plist="$CASE/home/Library/LaunchAgents/com.example.old.plist"
  mkdir -p "$CASE/home/Library/LaunchAgents"
  : >"$plist"
  : >"$CASE/stubs/.loaded-com.example.old"
  run install
  if [ "$RC" -eq 0 ] && ran "launchctl bootout gui/$(id -u)/com.example.old" && [ ! -e "$plist" ] \
     && has "booted out the retired service com.example.old" && has "deleted the retired service's definition $plist"; then
    pass "install boots out and deletes the definition of a service its entry retires"
  else fail "retired service" "rc=$RC" "$OUT" "$(cat "$CASE/transcript")"; fi
  # A machine that never had it retires nothing.
  new_case
  manifest "[$old]"
  write_stub build 'mkdir -p "$Z/bin" && printf "#!/bin/sh\n" >"$Z/bin/svc" && chmod +x "$Z/bin/svc"'
  run install
  if [ "$RC" -eq 0 ] && ! ran "bootout" && ! has "retired service"; then pass "install retires nothing on a machine that never had the replaced service"
  else fail "absent retired service" "rc=$RC" "$OUT" "$(cat "$CASE/transcript")"; fi
}

test_uninstall_removes_the_service() {
  service_case
  run install
  run uninstall
  if [ "$RC" -eq 0 ] && [ ! -e "$CASE/home/Library/LaunchAgents/com.example.svc.plist" ] && [ ! -e "$Z/bin/svc" ] \
     && ran "launchctl bootout gui/$(id -u)"; then pass "uninstall boots the launchd service out and removes its plist and binary"; else fail "service uninstall" "rc=$RC" "$OUT"; fi
  service_case
  PLATFORM=linux run install
  PLATFORM=linux run uninstall
  if [ "$RC" -eq 0 ] && [ ! -e "$CASE/home/.config/systemd/user/com.example.svc.service" ] && [ ! -e "$Z/bin/svc" ] \
     && ran "systemctl --user disable --now com.example.svc.service" && [ "$(grep -c "systemctl --user daemon-reload" "$CASE/transcript")" -eq 2 ]; then
    pass "uninstall stops and disables the systemd service, removes its unit and binary, and reloads systemd"
  else fail "systemd service uninstall" "rc=$RC" "$OUT" "$(cat "$CASE/transcript")"; fi
}

test_uninstall_removes_a_socket_holder_after_the_services_on_it() {
  local bootouts
  new_case
  write_stub build 'mkdir -p "$Z/bin" && printf "#!/bin/sh\n" >"$Z/bin/svc" && chmod +x "$Z/bin/svc"'
  manifest "[$HOLDER_ENTRY, $SVC_ENTRY]"
  run install
  : >"$CASE/transcript"
  run uninstall
  bootouts="$(grep "launchctl bootout" "$CASE/transcript")"
  if [ "$RC" -eq 0 ] && [ ! -e "$CASE/home/Library/LaunchAgents/com.example.hold.plist" ] \
     && has "uninstall: removed $CASE/home/Library/LaunchAgents/com.example.hold.plist" \
     && case "$(tail -1 <<<"$bootouts")" in *com.example.hold*) true ;; *) false ;; esac; then
    pass "uninstall boots a socket holder out after the services that stand on it and removes its definition"
  else fail "holder uninstall" "rc=$RC" "$OUT" "$(cat "$CASE/transcript")"; fi
  : >"$CASE/transcript"
  run uninstall
  if [ "$RC" -eq 0 ] && ! has "com.example.hold"; then pass "uninstall says nothing of a socket holder that is not installed"
  else fail "absent holder uninstall" "rc=$RC" "$OUT" "$(cat "$CASE/transcript")"; fi
}

test_uninstall_removes_a_built_app() {
  new_case; manifest "[$APP_BUILD]"; mkdir -p "$Z/Helper.app/Contents"
  run uninstall
  if [ "$RC" -eq 0 ] && [ ! -e "$Z/Helper.app" ] && has "uninstall: removed $Z/Helper.app"; then pass "uninstall removes an app the install built"
  else fail "app uninstall" "rc=$RC" "$OUT"; fi
}

# command_service_case: a service whose program is an installed command, with
# one config file it copies into the cache and one environment variable.
command_service_case() {
  new_case
  mkdir -p "$CASE/module/cfg"
  printf 'scrape_interval: 15s\n' >"$CASE/module/cfg/scrape.yml"
  manifest '[{"id": "svcd", "kind": "service", "why": "w", "profile": "run", "platforms": ["darwin", "linux"], "label": "com.example.svcd", "args": ["-data=~/d"], "env": {"SVCD_ROOT": "~/r"}, "log": {"stdout": "svcd.log", "stderr": "svcd.log"}, "command": "svcd", "files": [{"from": "cfg/scrape.yml", "to": "metrics/scrape.yml"}]}]'
}

test_install_loads_a_command_service_without_building_and_copies_its_files() {
  command_service_case
  tool svcd ""
  run install
  local plist="$CASE/home/Library/LaunchAgents/com.example.svcd.plist"
  if [ "$RC" -eq 0 ] && ! ran "build " && cmp -s "$CASE/module/cfg/scrape.yml" "$Z/metrics/scrape.yml" \
     && ran "launchctl bootstrap gui/$(id -u) $plist" && has "ok          svcd: com.example.svcd running" \
     && grep -qF "<string>svcd</string>" "$plist" && grep -qF "<string>-data=$CASE/home/d</string>" "$plist" \
     && grep -qF "<string>/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin</string>" "$plist" && grep -qF "<string>$CASE/home/r</string>" "$plist"; then
    pass "install loads a command service without building it, with Homebrew on its PATH and its env, and copies its files"
  else fail "command service install" "rc=$RC" "$OUT" "$(cat "$CASE/transcript")" "$(cat "$plist" 2>&1)"; fi
}

test_a_systemd_command_service_finds_its_command_on_the_users_path() {
  command_service_case
  tool svcd ""
  PLATFORM=linux run install
  local unit="$CASE/home/.config/systemd/user/com.example.svcd.service"
  if [ "$RC" -eq 0 ] && grep -qxF "ExecStart=\"/usr/bin/env\" \"svcd\" \"-data=$CASE/home/d\"" "$unit" \
     && grep -qxF "Environment=\"PATH=$CASE/home/.local/bin:/usr/local/bin:/usr/bin:/bin\"" "$unit" \
     && grep -qxF "Environment=\"SVCD_ROOT=$CASE/home/r\"" "$unit"; then
    pass "a systemd command service runs its command by name, with the user's bin dir on its PATH and its env"
  else fail "systemd command service" "rc=$RC" "$OUT" "$(cat "$unit" 2>&1)"; fi
}

test_a_command_service_whose_command_is_missing_is_missing_and_not_installed() {
  command_service_case
  run install
  if [ "$RC" -eq 1 ] && has "svcd is not on PATH" && ! ran "launchctl bootstrap"; then
    pass "a command service whose command is absent is missing, and install loads nothing"
  else fail "missing command service" "rc=$RC" "$OUT" "$(cat "$CASE/transcript")"; fi
}

test_a_changed_service_file_is_outdated_and_reinstalled() {
  command_service_case
  tool svcd ""
  run install
  printf 'scrape_interval: 30s\n' >"$CASE/module/cfg/scrape.yml"
  : >"$CASE/transcript"
  run install
  if [ "$RC" -eq 0 ] && has "svcd is outdated" && has "lacks the module's copy of metrics/scrape.yml" \
     && cmp -s "$CASE/module/cfg/scrape.yml" "$Z/metrics/scrape.yml" && ran "launchctl bootout gui/$(id -u)" && ran "launchctl bootstrap gui/$(id -u)"; then
    pass "a service file that differs from the module's is outdated, copied again and the service restarted"
  else fail "stale service file" "rc=$RC" "$OUT" "$(cat "$CASE/transcript")"; fi
}

test_uninstall_removes_a_command_services_files_and_leaves_its_command() {
  command_service_case
  tool svcd ""
  run install
  run uninstall
  if [ "$RC" -eq 0 ] && [ ! -e "$Z/metrics/scrape.yml" ] && [ -x "$CASE/stubs/svcd" ] \
     && [ ! -e "$CASE/home/Library/LaunchAgents/com.example.svcd.plist" ]; then
    pass "uninstall removes a command service's plist and files and leaves the installed command alone"
  else fail "command service uninstall" "rc=$RC" "$OUT"; fi
}

# A built service whose build installs its program outside the cache (the
# launcher's app bundle) runs from the entry's `program`.
PROGRAM_SVC_ENTRY='{"id": "svc", "kind": "service", "why": "w", "profile": "run", "platforms": ["darwin"], "label": "com.example.svc", "args": ["--resident"], "log": {"stdout": "svc.out.log", "stderr": "svc.err.log"}, "build_target": "svc", "binary": "Svc.app/Contents/MacOS/Svc", "program": "~/Applications/Svc.app/Contents/MacOS/Svc"}'

program_service_case() {
  new_case
  manifest "[$PROGRAM_SVC_ENTRY]"
  write_stub build "$1"
}

test_a_service_with_a_program_runs_from_it() {
  program_service_case 'for d in "$Z/bin/Svc.app/Contents/MacOS" "$HOME/Applications/Svc.app/Contents/MacOS"; do mkdir -p "$d" && printf "#!/bin/sh\n" >"$d/Svc" && chmod +x "$d/Svc"; done'
  run install
  local plist="$CASE/home/Library/LaunchAgents/com.example.svc.plist" h="$CASE/home"
  if [ "$RC" -eq 0 ] && has "ok          svc: com.example.svc running from $plist" \
     && grep -qF "<string>$h/Applications/Svc.app/Contents/MacOS/Svc</string>" "$plist" \
     && ! grep -qF "$Z/bin/Svc.app" "$plist"; then
    pass "a service with a program runs from it, not from the cache"
  else fail "service program" "rc=$RC" "$OUT" "$(cat "$plist" 2>/dev/null)"; fi
}

test_a_service_with_a_program_needs_no_cache_binary() {
  program_service_case 'mkdir -p "$HOME/Applications/Svc.app/Contents/MacOS" && printf "#!/bin/sh\n" >"$HOME/Applications/Svc.app/Contents/MacOS/Svc" && chmod +x "$HOME/Applications/Svc.app/Contents/MacOS/Svc"'
  run install
  if [ "$RC" -eq 0 ] && ! has "is not built"; then
    pass "a service with a program installs without a cache copy of its binary"
  else fail "program without cache binary" "rc=$RC" "$OUT"; fi
}

test_a_service_whose_program_is_not_installed_is_missing() {
  program_service_case ''
  mkdir -p "$Z/bin/Svc.app/Contents/MacOS"
  printf '#!/bin/sh\n' >"$Z/bin/Svc.app/Contents/MacOS/Svc"
  chmod +x "$Z/bin/Svc.app/Contents/MacOS/Svc"
  run check
  if [ "$RC" -eq 1 ] && has "missing     svc: $CASE/home/Applications/Svc.app/Contents/MacOS/Svc is not installed"; then
    pass "a built service whose program is not installed is missing, naming the program"
  else fail "uninstalled program" "rc=$RC" "$OUT"; fi
}

test_a_service_program_without_a_build_is_refused() {
  new_case
  manifest '[{"id": "x", "kind": "service", "why": "w", "profile": "run", "platforms": ["darwin"], "label": "l", "args": [], "log": {"stdout": "o", "stderr": "e"}, "command": "c", "program": "~/p"}]'
  run check
  if [ "$RC" -eq 2 ] && has 'x: a service "program" is where its build installs it, so it needs "build_target"'; then
    pass "a service program without a build is refused"
  else fail "program without build" "rc=$RC" "$OUT"; fi
}

test_a_service_with_both_a_command_and_a_build_is_refused() {
  new_case
  manifest '[{"id": "x", "kind": "service", "why": "w", "profile": "run", "platforms": ["darwin"], "label": "l", "args": [], "log": {"stdout": "o", "stderr": "e"}, "command": "c", "build_target": "b", "binary": "b"}]'
  run check
  if [ "$RC" -eq 2 ] && has 'x: service needs either "command" or both "build_target" and "binary"'; then pass "a service naming both a command and a build is refused"; else fail "command and build" "rc=$RC" "$OUT"; fi
}

test_a_service_with_neither_a_command_nor_a_build_is_refused() {
  new_case
  manifest '[{"id": "x", "kind": "service", "why": "w", "profile": "run", "platforms": ["darwin"], "label": "l", "args": [], "log": {"stdout": "o", "stderr": "e"}, "binary": "b"}]'
  run check
  if [ "$RC" -eq 2 ] && has 'x: service needs either "command" or both "build_target" and "binary"'; then pass "a service naming neither a command nor a whole build is refused"; else fail "neither command nor build" "rc=$RC" "$OUT"; fi
}

test_a_service_file_without_a_destination_is_refused() {
  new_case
  manifest '[{"id": "x", "kind": "service", "why": "w", "profile": "run", "platforms": ["darwin"], "label": "l", "args": [], "log": {"stdout": "o", "stderr": "e"}, "command": "c", "files": [{"from": "a"}]}]'
  run check
  if [ "$RC" -eq 2 ] && has 'x: every service file needs "from" and "to"'; then pass "a service file without a destination is refused"; else fail "file without to" "rc=$RC" "$OUT"; fi
}

test_a_service_lacking_its_arguments_or_a_log_is_refused() {
  local path want
  while IFS='|' read -r path want; do
    new_case; manifest "[$(jq -c "del($path)" <<<"$SVC_ENTRY")]"
    run check
    if [ "$RC" -eq 2 ] && has "$want"; then pass "a service lacking $path is refused, naming it"; else fail "service field $path" "rc=$RC" "$OUT"; fi
  done <<'CASES'
.args|svc: service needs "args"
.log|svc: service needs "log"
.log.stderr|svc: a service log needs "stderr"
.label|svc: service needs "label"
CASES
}

# ---------------------------------------------------------------------------
# download.
# ---------------------------------------------------------------------------

# download_case [PIN]: a download entry whose zip holds words.dic, pinned to
# PIN (the real sha256 of words.dic when absent), served by a curl stub that
# copies the case's fixture zip to its -o path.
download_case() {
  new_case
  mkdir -p "$CASE/zip"
  printf 'hello\nworld\n' >"$CASE/zip/words.dic"
  (cd "$CASE/zip" && /usr/bin/zip -q fixture.zip words.dic)
  local pin="${1:-$(shasum -a 256 "$CASE/zip/words.dic" | cut -d' ' -f1)}"
  manifest "[{\"id\": \"dict\", \"kind\": \"download\", \"why\": \"w\", \"profile\": \"run\", \"url\": \"https://example.test/dict.zip\", \"archive\": \"zip\", \"dest\": \"dictionaries\", \"files\": [{\"from\": \"words.dic\", \"to\": \"en-test.dic\", \"sha256\": \"$pin\"}]}]"
  write_stub curl 'while [ "$#" -gt 0 ]; do [ "$1" = -o ] && { cp "$STUB_DIR/../zip/fixture.zip" "$2"; exit 0; }; shift; done; exit 7'
}

DICT_FILE() { printf '%s\n' "$Z/dictionaries/en-test.dic"; }

test_a_missing_download_fails_the_check_with_its_fix() {
  download_case
  run check
  if [ "$RC" -eq 1 ] && has "missing     dict:" && has "lacks en-test.dic" && has "Fix: download https://example.test/dict.zip"; then
    pass "a missing download fails the check and names its URL"
  else fail "missing download" "rc=$RC" "$OUT"; fi
}

test_install_downloads_checks_and_unpacks_a_download() {
  download_case
  run install
  if [ "$RC" -eq 0 ] && ran "curl -fsSL --retry 2 -o" && ran "https://example.test/dict.zip" \
     && [ "$(cat "$(DICT_FILE)")" = "$(printf 'hello\nworld')" ] && has "ok          dict:"; then
    pass "install downloads the zip and unpacks each pinned file under its cache name"
  else fail "download install" "rc=$RC" "$OUT" "$(cat "$CASE/transcript")"; fi
}

test_a_download_that_differs_from_its_pin_is_outdated_and_replaced() {
  download_case
  mkdir -p "$(dirname "$(DICT_FILE)")"
  printf 'stale\n' >"$(DICT_FILE)"
  run check
  local checked="$OUT" checked_rc="$RC"
  run install
  if [ "$checked_rc" -eq 1 ] && grep -qF "outdated    dict:" <<<"$checked" && [ "$RC" -eq 0 ] \
     && [ "$(cat "$(DICT_FILE)")" = "$(printf 'hello\nworld')" ]; then
    pass "a downloaded file unlike its pin is outdated, and install replaces it"
  else fail "outdated download" "rc=$RC" "$checked" "$OUT"; fi
}

test_install_refuses_a_download_unlike_its_pin() {
  download_case 0000000000000000000000000000000000000000000000000000000000000000
  run install
  if [ "$RC" -eq 1 ] && has "ERROR: install: dict: words.dic from https://example.test/dict.zip has sha256" \
     && has "re-pin the entry" && [ ! -e "$(DICT_FILE)" ]; then
    pass "install refuses an upstream copy unlike its pin and installs nothing"
  else fail "pin mismatch" "rc=$RC" "$OUT"; fi
}

test_install_refuses_an_archive_lacking_a_pinned_file() {
  download_case
  (cd "$CASE/zip" && rm fixture.zip && printf 'x\n' >other.txt && /usr/bin/zip -q fixture.zip other.txt)
  run install
  if [ "$RC" -eq 1 ] && has "ERROR: install: dict: https://example.test/dict.zip holds no words.dic" && [ ! -e "$(DICT_FILE)" ]; then
    pass "install refuses an archive that lacks a pinned file"
  else fail "archive lacks file" "rc=$RC" "$OUT"; fi
}

test_install_reports_a_failed_download() {
  download_case
  write_stub curl 'exit 22'
  run install
  if [ "$RC" -eq 1 ] && has "ERROR: install: dict: downloading https://example.test/dict.zip failed" && [ ! -e "$(DICT_FILE)" ]; then
    pass "a failed download is reported and installs nothing"
  else fail "failed download" "rc=$RC" "$OUT"; fi
}

test_install_reports_an_archive_unzip_cannot_unpack() {
  download_case
  printf 'not a zip\n' >"$CASE/zip/fixture.zip"
  run install
  if [ "$RC" -eq 1 ] && has "ERROR: install: dict: https://example.test/dict.zip is not a zip unzip can unpack" && [ ! -e "$(DICT_FILE)" ]; then
    pass "an archive unzip cannot unpack is reported and installs nothing"
  else fail "bad zip" "rc=$RC" "$OUT"; fi
}

test_uninstall_removes_a_download() {
  download_case
  run install
  run uninstall
  if [ "$RC" -eq 0 ] && [ ! -e "$(DICT_FILE)" ] && [ ! -d "$Z/dictionaries" ] && has "uninstall: removed"; then
    pass "uninstall removes the downloaded files and their emptied dir"
  else fail "download uninstall" "rc=$RC" "$OUT"; fi
}

test_a_download_with_a_bad_archive_or_file_is_refused() {
  local bad=""
  new_case
  manifest '[{"id": "d", "kind": "download", "why": "w", "profile": "run", "url": "u", "archive": "tar", "dest": "x", "files": []}]'
  run list; [ "$RC" -eq 2 ] && has "download archive must be zip, not tar" || bad="$bad archive"
  manifest '[{"id": "d", "kind": "download", "why": "w", "profile": "run", "url": "u", "archive": "zip", "dest": "x", "files": [{"from": "a", "to": "b"}]}]'
  run list; [ "$RC" -eq 2 ] && has 'every download file needs "from", "to" and "sha256"' || bad="$bad file"
  manifest '[{"id": "d", "kind": "download", "why": "w", "profile": "run", "archive": "zip", "dest": "x", "files": []}]'
  run list; [ "$RC" -eq 2 ] && has 'download needs "url"' || bad="$bad url"
  if [ -z "$bad" ]; then pass "a download entry with a bad archive, file or field is refused"; else fail "download validation:$bad" "$OUT"; fi
}

# ---------------------------------------------------------------------------
# Output and usage.
# ---------------------------------------------------------------------------

test_check_json_reports_each_entry() {
  new_case; manifest "[$PROGRAM]"
  run check --json
  if [ "$RC" -eq 1 ] && printf '%s\n' "$OUT" | jq -e '.[0] | .id == "tool" and .status == "missing" and .fix == "brew install tool" and .system == "root" and .optional == false' >/dev/null; then
    pass "check --json reports each entry's status and fix"
  else fail "json" "rc=$RC" "$OUT"; fi
}

test_check_json_with_no_entry_is_an_empty_list() {
  new_case; manifest "[]"
  run check --json
  if [ "$RC" -eq 0 ] && [ "$OUT" = "[]" ]; then
    pass "check --json with no entry prints an empty list"
  else fail "json with no entry" "rc=$RC" "$OUT"; fi
}

# Every jq on this machine's PATH prints it, since the runner takes whichever
# comes first there.
test_check_json_keeps_values_of_every_shape() {
  local bad="" jq got tried=0
  local want='[["one","root","missing","a\nb \"q\" \\ \t","fix\nit",true],["two","root","ok","","",false]]'
  while IFS= read -r jq; do
    tried=$((tried + 1))
    # shellcheck disable=SC2030 # each jq is first on its own subshell's PATH.
    got="$(REQUIREMENTS_SH_LIB=1 PATH="$(dirname "$jq"):$PATH" bash -c '
      . "$1"
      REPORTS=("{\"id\":\"one\",\"kind\":\"k\",\"_system\":\"root\",\"profile\":\"run\",\"optional\":true,\"why\":\"w\"}" missing "$2" "$3"
        "{\"id\":\"two\",\"kind\":\"k\",\"_system\":\"root\",\"profile\":\"run\",\"why\":\"w\"}" ok "" "unused")
      print_reports' _ "$RUNNER" $'a\nb "q" \\ \t' $'fix\nit' 2>&1 | jq -c '[.[] | [.id, .system, .status, .detail, .fix, .optional]]')"
    [ "$got" = "$want" ] || bad="$bad [$jq: $got]"
  done < <(type -ap jq | sort -u)
  if [ -z "$bad" ] && [ "$tried" -gt 0 ]; then
    pass "check --json keeps line breaks, quotes, tabs and empty values, and no fix for a met entry"
  else fail "json values:$bad" "tried $tried"; fi
}

# jq reads raw input a few KB at a time, so the text is long enough to cross that
# many times, and its characters are two and three bytes long.
test_check_json_keeps_long_text_of_wide_characters() {
  new_case
  local entries="" text="" i
  for ((i = 0; i < 40; i++)); do text="${text}設定→é"; done
  for ((i = 0; i < 40; i++)); do entries="$entries${entries:+, }{\"id\": \"e$i\", \"kind\": \"program\", \"why\": \"$text\", \"profile\": \"run\", \"platforms\": [\"darwin\"], \"command\": \"none$i\", \"install\": {\"brew\": \"b\"}}"; done
  manifest "[$entries]"
  run check --json
  if [ "$RC" -eq 1 ] && [ "$(jq -r '.[].why' <<<"$OUT" | sort -u)" = "$text" ] && [ "$(jq length <<<"$OUT")" -eq 40 ]; then
    pass "check --json keeps every character of a long report"
  else fail "long json" "rc=$RC" "$(head -c 400 <<<"$OUT")"; fi
}

test_usage_errors_exit_two() {
  new_case; manifest "[$PROGRAM]"
  local bad=""
  run frobnicate; [ "$RC" -eq 2 ] && has "unknown verb: frobnicate" || bad="$bad verb"
  run install --json; [ "$RC" -eq 2 ] && has "--json is for check" || bad="$bad json"
  run check --profile sometimes; [ "$RC" -eq 2 ] && has "--profile must be run, dev or all" || bad="$bad profile"
  run; [ "$RC" -eq 2 ] && has "no verb given" || bad="$bad none"
  if [ -z "$bad" ]; then pass "usage errors exit 2 naming the mistake"; else fail "usage errors:$bad"; fi
}

test_version_ge() {
  local bad="" have want expect
  # shellcheck source=/dev/null
  REQUIREMENTS_SH_LIB=1 source "$RUNNER"
  while read -r have want expect; do
    if version_ge "$have" "$want"; then got=yes; else got=no; fi
    [ "$got" = "$expect" ] || bad="$bad $have>=$want(want $expect)"
  done <<'EOF'
3.1.0 3.0 yes
3.0 3.0 yes
3 3.0.0 yes
2.9.9 3.0 no
10.0 9.9 yes
1.24.6 1.24 yes
1.23.9 1.24 no
EOF
  if [ -z "$bad" ]; then pass "version_ge compares part by part"; else fail "version_ge:$bad"; fi
}

# ---------------------------------------------------------------------------
# Reading once per run: the worktree list, the hook directory, and every
# entry's fields.
# ---------------------------------------------------------------------------

# SKILLS: two skill links sourced in the repository, so a check asks about
# worktrees for each of them.
SKILLS='{"id": "skill-a", "kind": "skill_link", "why": "w", "profile": "run", "name": "a", "source": {"repo": "skills/a"}}, {"id": "skill-b", "kind": "skill_link", "why": "w", "profile": "run", "name": "b", "source": {"repo": "skills/b"}}'

test_a_run_reads_the_worktree_list_once() {
  new_case
  manifest "[$SKILLS]"
  mkdir -p "$CASE/module/skills/a" "$CASE/module/skills/b" "$CASE/home/.claude/skills"
  run check
  local reads
  reads="$(grep -c "^git -C .* worktree list" "$CASE/transcript" || true)"
  if [ "$reads" -eq 1 ] && has "skill-a" && has "skill-b"; then
    pass "a run asks git for the worktree list once, however many entries ask about worktrees"
  else fail "worktree list read once" "reads=$reads rc=$RC" "$OUT" "$(cat "$CASE/transcript")"; fi
}

test_a_run_with_no_worktree_question_never_asks_git() {
  new_case
  manifest "[$PROGRAM]"
  tool tool ""
  run check
  if [ "$RC" -eq 0 ] && ! ran "git "; then
    pass "a run whose entries ask nothing about worktrees never asks git"
  else fail "no worktree question" "rc=$RC" "$OUT" "$(cat "$CASE/transcript")"; fi
}

test_a_failed_worktree_list_fails_the_run() {
  new_case
  manifest "[$SKILLS]"
  write_stub git 'exit 128'
  run check
  if [ "$RC" -eq 2 ] && has "worktrees: git worktree list failed for $CASE/module"; then
    pass "a worktree list git cannot answer fails the run, naming the module"
  else fail "failed worktree list" "rc=$RC" "$OUT"; fi
}

test_an_empty_worktree_list_fails_the_run() {
  new_case
  manifest "[$SKILLS]"
  write_stub git 'exit 0'
  run check
  if [ "$RC" -eq 2 ] && has "worktrees: git worktree list answered no worktree for $CASE/module"; then
    pass "an empty worktree list fails the run, naming the module"
  else fail "empty worktree list" "rc=$RC" "$OUT"; fi
}

test_a_worktree_question_before_the_list_is_read_fails_hard() {
  local out rc=0
  out="$(REQUIREMENTS_SH_LIB=1 bash -c '. "$1"; module_main_worktree' _ "$RUNNER" 2>&1)" || rc=$?
  if [ "$rc" -eq 2 ] && grep -qF "worktrees: asked before resolve_worktrees read the list" <<<"$out"; then
    pass "asking about worktrees before the list is read fails hard"
  else fail "worktree question before the read" "rc=$rc" "$out"; fi
}

test_a_run_reads_the_hook_directory_once() {
  local out
  out="$(REQUIREMENTS_SH_LIB=1 bash -c '
    . "$1"
    calls="$2"
    git() { echo "git $*" >>"$calls"; case "$3" in rev-parse) [ "$4" = --show-toplevel ] && echo /repo || echo .git/hooks ;; esac; }
    e="{\"id\": \"h\", \"kind\": \"git_hook\", \"hook\": \"pre-commit\", \"source\": \".githooks/pre-commit\"}"
    hook_paths "$e"; hook_paths "$e"
    printf "%s %s\n" "$HOOK_SRC" "$HOOK_DEST"' _ "$RUNNER" "$TMP/hook-git-calls" 2>&1)"
  if [ "$out" = "/repo/.githooks/pre-commit /repo/.git/hooks/pre-commit" ] && [ "$(wc -l <"$TMP/hook-git-calls")" -eq 2 ]; then
    pass "a run reads the repository's top and hooks directory once"
  else fail "hook directory read once" "$out" "$(cat "$TMP/hook-git-calls" 2>&1)"; fi
}

test_field_answers_exactly_as_jq_does() {
  local bad="" e p got want
  # shellcheck source=/dev/null
  REQUIREMENTS_SH_LIB=1 source "$RUNNER"
  e='{"id":"x","name":"","n":1.5,"t":true,"f":false,"z":null,"lines":"a\nb","tabbed":"a\tb","source":{"repo":"r","deep":{"k":"v"}},"platforms":["darwin"],"odd key":{"a":"no"},"install":{"release":{"darwin-arm64":{"url":"u"}}}}'
  # shellcheck disable=SC2034 # ENTRIES is the sourced runner's, read by index_fields.
  ENTRIES="$e"
  index_fields
  for p in .id .name .n .t .f .z .lines .tabbed .source .source.repo .source.deep.k .source.missing .missing .missing.deeper .platforms '.install.release["darwin-arm64"].url' .odd; do
    got="$(field "$e" "$p" 2>&1 || echo "rc=$?")"
    want="$(printf '%s\n' "$e" | jq -r "$p // empty" 2>&1 || echo "rc=$?")"
    [ "$got" = "$want" ] || bad="$bad [$p: got <$got> want <$want>]"
  done
  # A field under an array, and an entry that was never loaded, are jq's.
  got="$(field "$e" .platforms.x 2>&1 || echo "rc=$?")"
  want="$(printf '%s\n' "$e" | jq -r '.platforms.x // empty' 2>&1 || echo "rc=$?")"
  [ "$got" = "$want" ] || bad="$bad [.platforms.x: got <$got> want <$want>]"
  got="$(field '{"id": "unloaded"}' .id)"
  [ "$got" = unloaded ] || bad="$bad [unloaded: got <$got>]"
  if [ -z "$bad" ]; then pass "field answers exactly as jq does, for every shape of field"; else fail "field against jq:$bad"; fi
}

test_the_linked_worktrees_are_resolved_once_per_list() {
  local out
  mkdir -p "$TMP/linked/a/skills" "$TMP/linked/b" "$TMP/linked/c" "$TMP/linked/elsewhere"
  out="$(REQUIREMENTS_SH_LIB=1 bash -c '
    . "$1"; dir="$2"; calls="$2/calls"; : >"$calls"
    module_linked_worktrees() { echo asked >>"$calls"; printf "%s\n" "$WORKTREE_ROOTS"; }
    say_if() { if in_linked_worktree "$1"; then echo "in ${1#"$dir"/}"; else echo "out ${1#"$dir"/}"; fi; }
    WORKTREES_READ=1; WORKTREE_ROOTS="$dir/a"$'"'\n'"'"$dir/b"
    say_if "$dir/a/skills"; say_if "$dir/b"; say_if "$dir/c"; say_if "$dir/elsewhere"; say_if "$dir/bb"
    echo "asked $(wc -l <"$calls" | tr -d " ")"
    WORKTREE_ROOTS="$dir/c"
    say_if "$dir/c/gone/deeper"; say_if "$dir/b"
    echo "asked $(wc -l <"$calls" | tr -d " ")"' _ "$RUNNER" "$TMP/linked" 2>&1)"
  if [ "$out" = "in a/skills
in b
out c
out elsewhere
out bb
asked 1
in c/gone/deeper
out b
asked 2" ]; then
    pass "the linked worktrees are resolved once for a list, and again for another"
  else fail "linked worktrees resolved once" "$out"; fi
}

test_field_list_into_answers_exactly_as_jq_does() {
  local bad="" e p item got want items=()
  # shellcheck source=/dev/null
  REQUIREMENTS_SH_LIB=1 source "$RUNNER"
  e='{"id":"x","plain":["a","b c",3,true,"*"],"none":[],"null":null,"off":false,"empty":["","z"],"lines":["a\nb","c"],"tabs":["a\tb"],"tail":["a\tb",""],"tails":["a\nb","","c",""],"mixed":["a",null,false,"b"],"nested":[["a"],{"k":"v"}],"object":{"k":["deep","er"],"n":1},"text":"word"}'
  # shellcheck disable=SC2034 # ENTRIES is the sourced runner's, read by index_fields.
  ENTRIES="$e"
  index_fields
  for item in "$e" '{"id":"unloaded","plain":["q"]}'; do
    for p in .plain .none .null .off .empty .lines .tabs .tail .tails .mixed .nested .object .object.k .missing .object.missing .missing.deeper; do
      items=(stale)
      field_list_into items "$item" "$p"
      # The "x" keeps the line breaks that end an answer.
      got="$([ "${#items[@]}" -eq 0 ] || printf '%s\n' "${items[@]}"; printf x)"
      want="$(printf '%s\n' "$item" | jq -r "$p // [] | .[]"; printf x)"
      [ "$got" = "$want" ] || bad="$bad [$p: got <$got> want <$want>]"
    done
  done
  # A value that is no list is jq's own refusal, and leaves nothing behind.
  if (field_list_into items "$e" .text) 2>/dev/null; then bad="$bad [.text was answered]"; fi
  if [ -z "$bad" ]; then pass "field_list_into answers exactly as jq does, for every shape of list"; else fail "field_list_into against jq:$bad"; fi
}

test_a_check_never_reads_the_callers_input() {
  new_case
  manifest "[$VERSIONED]"
  write_stub tool 'if read -r line; then echo "tool 1.0 read $line"; else echo "tool 3.1"; fi'
  run check <<<"the caller's input"
  if [ "$RC" -eq 0 ] && has "ok          tool"; then
    pass "a program a check asks never reads the caller's input"
  else fail "check input" "rc=$RC" "$OUT"; fi
}

test_an_entry_jq_cannot_read_as_one_fails_the_run() {
  new_case
  manifest '[{"id": "tool", "kind": "program", "why": "w", "profile": "run", "command": "tool", "install": "text"}]'
  run list
  if [ "$RC" -eq 2 ] && has "load: reading the manifests' entries failed"; then
    pass "a manifest entry jq cannot read as one fails the run, saying so"
  else fail "unreadable entry" "rc=$RC" "$OUT"; fi
}

test_a_git_hook_alone_asks_nothing_about_worktrees() {
  new_case
  manifest '[{"id": "h", "kind": "git_hook", "why": "w", "profile": "dev", "hook": "pre-commit", "source": ".githooks/pre-commit", "markers": ["M"]}]'
  run check --profile run
  if [ "$RC" -eq 0 ] && [ -z "$OUT" ] && ! ran "worktree"; then
    pass "a hook, whose source is a path, is no question about worktrees"
  else fail "hook and worktrees" "rc=$RC" "$OUT" "$(cat "$CASE/transcript")"; fi
}

test_a_source_in_the_repository_is_a_worktree_question_whatever_its_kind() {
  local out
  out="$(REQUIREMENTS_SH_LIB=1 bash -c '
    . "$1"
    worktree_list() { echo /main; }
    ENTRIES="{\"id\":\"x\",\"kind\":\"other\",\"source\":{\"repo\":\"r\"}}"; index_fields; resolve_worktrees; echo "$WORKTREES_READ [$WORKTREE_ROOTS]"' _ "$RUNNER" 2>&1)"
  if [ "$out" = "1 [/main]" ]; then
    pass "an entry sourced in the repository has the worktree list read, whatever its kind"
  else fail "source in the repository" "$out"; fi
}

test_a_link_asked_about_before_the_list_is_read_fails_hard() {
  local out rc=0
  out="$(REQUIREMENTS_SH_LIB=1 bash -c '. "$1"; in_linked_worktree /x; echo answered' _ "$RUNNER" 2>&1)" || rc=$?
  if [ "$rc" -eq 2 ] && grep -qF "worktrees: asked before resolve_worktrees read the list" <<<"$out" && ! grep -q answered <<<"$out"; then
    pass "asking whether a path is in a linked worktree before the list is read fails hard"
  else fail "linked worktree question before the read" "rc=$rc" "$out"; fi
}

test_index_fields_fails_on_entries_it_cannot_decode() {
  local out rc=0
  out="$(REQUIREMENTS_SH_LIB=1 bash -c '. "$1"; ENTRIES="{\"id\":"; index_fields' _ "$RUNNER" 2>&1)" || rc=$?
  if [ "$rc" -eq 2 ] && grep -qF "load: decoding the loaded entries' fields failed" <<<"$out"; then
    pass "entries jq cannot decode fail the run while their fields are indexed"
  else fail "undecodable entries" "rc=$rc" "$out"; fi
}

# ---------------------------------------------------------------------------
# Features: an entry's enabled_by.
# ---------------------------------------------------------------------------

# OFF_PROGRAM: a program of the chesscom feature.
OFF_PROGRAM='{"id": "tool", "enabled_by": ["chesscom"], "kind": "program", "why": "the case needs it", "profile": "run", "platforms": ["darwin"], "command": "tool", "install": {"brew": "tool"}}'

test_enabled_by_naming_an_unknown_feature_is_refused() {
  new_case
  manifest "[${OFF_PROGRAM/\"chesscom\"/\"chess\"}]"
  run list
  if [ "$RC" -eq 2 ] && has 'tool: enabled_by is a list of the features chesscom, slack, not ["chess"]'; then
    pass "an enabled_by naming no known feature is refused"
  else fail "unknown feature" "rc=$RC" "$OUT"; fi
}

test_an_empty_enabled_by_is_refused() {
  new_case
  manifest "[${OFF_PROGRAM/\[\"chesscom\"\]/[]}]"
  run list
  if [ "$RC" -eq 2 ] && has 'tool: enabled_by is a list of the features chesscom, slack, not []'; then
    pass "an empty enabled_by is refused"
  else fail "empty enabled_by" "rc=$RC" "$OUT"; fi
}

test_a_feature_variable_neither_on_nor_off_refuses_the_run() {
  new_case
  manifest "[$PROGRAM]"
  EXTRA_ENV="ZETTEL_SLACK=yes" run check
  if [ "$RC" -eq 2 ] && has 'load: ZETTEL_SLACK is "yes", but only on or off turn the slack feature on or off'; then
    pass "a feature variable that is neither on nor off refuses the run"
  else fail "bad feature value" "rc=$RC" "$OUT"; fi
}

test_an_entry_whose_feature_is_off_is_met_without_being_checked() {
  new_case
  manifest "[$OFF_PROGRAM]"
  run install
  if [ "$RC" -eq 0 ] && has "ok          tool: off: ZETTEL_CHESSCOM is not on" && ! ran "brew"; then
    pass "an entry whose feature is off is met as off, and nothing of it is installed"
  else fail "off entry" "rc=$RC" "$OUT" "$(cat "$CASE/transcript")"; fi
}

test_an_entry_whose_feature_is_on_is_checked_as_itself() {
  new_case
  manifest "[$OFF_PROGRAM]"
  EXTRA_ENV="ZETTEL_CHESSCOM=on" run check
  if [ "$RC" -eq 1 ] && has "missing     tool: tool is not on PATH"; then
    pass "an entry whose feature is on is checked as itself"
  else fail "on entry" "rc=$RC" "$OUT"; fi
}

test_an_entry_of_two_features_is_checked_when_either_is_on() {
  new_case
  manifest "[${OFF_PROGRAM/\[\"chesscom\"\]/[\"chesscom\", \"slack\"]}]"
  EXTRA_ENV="ZETTEL_SLACK=on" run check
  if [ "$RC" -eq 1 ] && has "missing     tool: tool is not on PATH"; then
    pass "an entry of two features is checked when either one is on"
  else fail "either feature" "rc=$RC" "$OUT"; fi
}

test_install_removes_the_service_of_a_feature_turned_off() {
  service_case
  run install
  manifest "[${SVC_ENTRY/\"kind\"/\"enabled_by\": [\"chesscom\"], \"kind\"}]"
  : >"$CASE/transcript"
  run install
  local plist="$CASE/home/Library/LaunchAgents/com.example.svc.plist"
  if [ "$RC" -eq 0 ] && has "install: svc is outdated (com.example.svc is still installed, but ZETTEL_CHESSCOM is not on)" \
     && ran "launchctl bootout gui/$(id -u) $plist" && [ ! -e "$plist" ] && [ ! -e "$Z/bin/svc" ] \
     && has "ok          svc: off: ZETTEL_CHESSCOM is not on"; then
    pass "install boots out and deletes the service of a feature turned off"
  else fail "off service" "rc=$RC" "$OUT" "$(cat "$CASE/transcript")"; fi
}

test_install_removes_the_socket_holder_of_a_feature_turned_off() {
  holder_case
  run install
  manifest "[${HOLDER_ENTRY/\"kind\"/\"enabled_by\": [\"chesscom\"], \"kind\"}]"
  : >"$CASE/transcript"
  run install
  local plist="$CASE/home/Library/LaunchAgents/com.example.hold.plist"
  if [ "$RC" -eq 0 ] && ran "launchctl bootout gui/$(id -u) $plist" && [ ! -e "$plist" ] \
     && has "ok          holder: off: ZETTEL_CHESSCOM is not on"; then
    pass "install unloads and deletes the socket holder of a feature turned off"
  else fail "off holder" "rc=$RC" "$OUT" "$(cat "$CASE/transcript")"; fi
}

test_install_unlinks_the_skill_of_a_feature_turned_off() {
  new_case
  mkdir -p "$CASE/module/skills/a" "$CASE/home/.claude/skills"
  ln -s "$CASE/module/skills/a" "$CASE/home/.claude/skills/a"
  manifest '[{"id": "skill-a", "enabled_by": ["slack"], "kind": "skill_link", "why": "w", "profile": "run", "name": "a", "source": {"repo": "skills/a"}}]'
  run install
  if [ "$RC" -eq 0 ] && [ ! -e "$CASE/home/.claude/skills/a" ] && [ ! -L "$CASE/home/.claude/skills/a" ] \
     && has "ok          skill-a:"; then
    pass "install removes our link to the skill of a feature turned off"
  else fail "off skill" "rc=$RC" "$OUT"; fi
}

test_the_ensure_verbs_refuse_an_entry_whose_feature_is_off() {
  new_case
  manifest "[${SVC_ENTRY/\"kind\"/\"enabled_by\": [\"chesscom\"], \"kind\"}, ${HOLDER_ENTRY/\"kind\"/\"enabled_by\": [\"chesscom\"], \"kind\"}]"
  local bad=""
  run ensure-service com.example.svc
  { [ "$RC" -eq 1 ] && has "ensure-service: svc is off: ZETTEL_CHESSCOM is not on"; } || bad="$bad [ensure-service rc=$RC $OUT]"
  run define-service com.example.svc
  { [ "$RC" -eq 1 ] && has "define-service: svc is off: ZETTEL_CHESSCOM is not on"; } || bad="$bad [define-service rc=$RC $OUT]"
  run ensure-holder holder
  { [ "$RC" -eq 1 ] && has "ensure-holder: holder is off: ZETTEL_CHESSCOM is not on"; } || bad="$bad [ensure-holder rc=$RC $OUT]"
  if [ -z "$bad" ] && ! ran "launchctl" && ! ran "build"; then
    pass "ensure-service, define-service and ensure-holder refuse an entry whose feature is off"
  else fail "ensure verbs on an off entry:$bad" "$(cat "$CASE/transcript")"; fi
}

# ---------------------------------------------------------------------------
# playwright_browser.
# ---------------------------------------------------------------------------

# browser_case: a case whose package "app" has playwright-core installed; its
# node names $CASE/webkit as the build's executable, and its npx install makes
# that file.
browser_case() {
  new_case
  mkdir -p "$CASE/module/app/node_modules/playwright-core"
  printf '#!/bin/sh\necho "ensure-deps $*" >>"%s/transcript"\n' "$CASE" >"$CASE/module/tools/build/ensure-deps.sh"
  chmod +x "$CASE/module/tools/build/ensure-deps.sh"
  write_stub node "printf '%s' '$CASE/webkit'"
  write_stub npx ": >'$CASE/webkit' && chmod +x '$CASE/webkit'"
  manifest '[{"id": "webkit", "kind": "playwright_browser", "why": "w", "profile": "run", "platforms": ["darwin"], "package": "app", "browser": "webkit"}]'
}

test_an_installed_playwright_browser_is_ok() {
  browser_case
  : >"$CASE/webkit" && chmod +x "$CASE/webkit"
  run check
  if [ "$RC" -eq 0 ] && has "ok          webkit:"; then
    pass "a playwright browser whose executable is there is ok"
  else fail "present browser" "rc=$RC" "$OUT"; fi
}

test_a_missing_playwright_browser_fails_the_check_with_its_fix() {
  browser_case
  run check
  if [ "$RC" -eq 1 ] && has "$CASE/webkit is not installed" && has "npx playwright-core install webkit" && [ ! -e "$CASE/webkit" ]; then
    pass "a missing playwright browser fails the check, names the install and fetches nothing"
  else fail "missing browser" "rc=$RC" "$OUT"; fi
}

test_a_package_without_playwright_core_reports_its_browser_missing() {
  browser_case
  rmdir "$CASE/module/app/node_modules/playwright-core"
  run check
  if [ "$RC" -eq 1 ] && has "has no playwright-core installed to name the webkit build"; then
    pass "a package with no installed playwright-core reports its browser missing"
  else fail "no playwright-core" "rc=$RC" "$OUT"; fi
}

test_a_playwright_core_that_cannot_name_its_build_fails() {
  browser_case
  write_stub node 'echo boom >&2; exit 1'
  run check
  if [ "$RC" -eq 1 ] && has "playwright-core for its webkit build failed: boom"; then
    pass "a playwright-core that cannot name its build fails with its error"
  else fail "node failure" "rc=$RC" "$OUT"; fi
}

test_install_fetches_a_missing_playwright_browser() {
  browser_case
  run install
  if [ "$RC" -eq 0 ] && ran "ensure-deps $CASE/module/app" && ran "npx playwright-core install webkit" && [ -x "$CASE/webkit" ]; then
    pass "install ensures the package's deps and fetches its playwright browser"
  else fail "browser install" "rc=$RC" "$OUT" "$(cat "$CASE/transcript")"; fi
}

# ---------------------------------------------------------------------------
# The groups the test runner places side by side. A case belongs to exactly one
# (lib-test-split.sh refuses to run otherwise), and makes its own world, so no
# case relies on another's.
# ---------------------------------------------------------------------------

group_manifest() {
  test_an_unknown_kind_is_refused
  test_a_missing_field_is_refused
  test_a_command_link_with_no_name_is_refused
  test_a_command_link_sourced_outside_the_repository_is_refused
  test_a_broken_manifest_fails_the_load_naming_it
  test_a_bad_profile_is_refused
  test_a_missing_include_is_refused
  test_a_shared_id_declared_differently_is_refused
  test_a_shared_id_declared_identically_loads_once
  test_the_run_profile_leaves_dev_entries_out
  test_check_and_install_act_on_the_profiles_entries_of_this_platform
  test_uninstall_acts_on_every_profiles_entries_of_this_platform
  test_another_platforms_entry_is_left_out
  test_check_json_reports_each_entry
  test_check_json_with_no_entry_is_an_empty_list
  test_check_json_keeps_values_of_every_shape
  test_check_json_keeps_long_text_of_wide_characters
  test_usage_errors_exit_two
  test_version_ge
}

group_program() {
  test_a_present_program_is_ok
  test_a_missing_program_fails_the_check_with_its_fix
  test_a_program_at_its_minimum_is_ok
  test_a_program_below_its_minimum_is_outdated
  test_a_failing_version_query_is_failed
  test_a_version_answer_with_no_number_is_failed
  test_install_brews_a_missing_program
  test_install_upgrades_an_outdated_program
  test_install_taps_and_passes_options
  test_install_brews_a_cask
  test_install_go_installs
  test_a_manual_program_needs_the_user
  test_install_apt_installs_a_missing_linux_program_after_refreshing_its_lists
  test_install_runs_each_linux_package_managers_own_install
  test_the_linux_package_manager_is_apt_before_dnf
  test_a_failed_linux_install_names_the_command_to_run
  test_a_linux_entry_without_this_managers_package_says_to_add_it
  test_a_linux_entry_go_installs_without_a_package
  test_an_unknown_package_manager_override_is_refused
  test_an_unmet_optional_entry_does_not_fail_the_run
}

group_program_releases() {
  test_a_go_installed_program_is_found_in_the_user_bin_dir
  test_install_runs_a_publishers_own_installer
  test_a_publishers_installer_that_fails_fails_the_install
  test_a_publishers_installer_that_does_not_download_runs_nothing
  test_a_missing_script_program_names_the_installer_as_its_fix
  test_install_installs_a_pinned_release_into_the_bin_dir
  test_a_missing_release_program_names_the_download_as_its_fix
  test_a_release_unlike_its_pin_installs_nothing
  test_a_machine_with_no_pinned_release_installs_nothing_and_says_to_pin_one
  test_a_release_lacking_its_program_installs_nothing
  test_a_failed_release_download_installs_nothing
  test_a_release_that_is_not_an_archive_installs_nothing
  test_a_release_lacking_a_field_is_refused
  test_a_program_in_the_bin_dir_is_found_when_the_dir_is_not_on_path
  test_machine_names_the_platform_and_the_publishers_arch
}

group_settings() {
  test_a_set_variable_is_ok
  test_an_unset_variable_needs_the_user
  test_a_freeze_list_is_ok_and_reported
  test_a_freeze_value_of_none_is_flagged_as_freezing_nothing
  test_a_refused_freeze_value_is_reported
  test_an_unbuilt_freeze_program_is_reported_not_guessed
  test_install_never_installs_a_freeze_value
  test_a_marked_hotspot_is_ok
  test_an_unmarked_hotspot_is_installed_with_set
  test_a_hotspot_only_the_owner_can_mark_needs_the_user
  test_a_failed_hotspot_check_is_reported
  test_an_unbuilt_hotspot_program_is_reported_not_guessed
  test_a_user_in_the_group_is_ok
  test_a_user_outside_the_group_needs_an_administrator
  test_a_group_entry_needs_its_name
  test_install_writes_the_shells_environment_once
  test_an_environment_that_cannot_be_read_fails_with_why
  test_the_installed_module_is_the_main_checkouts_unless_the_home_is_named
  test_only_acts_on_the_one_entry_named
  test_only_refuses_an_id_no_entry_has
  test_only_is_refused_by_every_other_verb
  test_expand_placeholders
  test_expand_placeholders_reads_a_layout_entry
  test_expand_placeholders_keeps_an_ampersand_in_a_path
  test_expand_placeholders_fails_when_gcc_cannot_say_its_version
  test_claude_config_roots_adds_the_work_accounts_root_only_when_named
  test_skills_dirs_are_the_config_roots_skills_dirs
}

group_emacs_check() {
  test_an_emacs_with_its_features_is_ok
  test_an_emacs_lacking_a_feature_is_outdated
  test_an_old_emacs_is_outdated
  test_an_emacs_at_its_pinned_revision_is_ok
  test_an_emacs_app_without_this_checkouts_starter_is_outdated
  test_an_emacs_app_wanting_only_its_starter_is_branded_and_not_built
  test_entries_install_after_what_makes_them
  test_an_installer_that_reads_its_input_takes_no_later_entry_or_dependency
  test_a_starter_that_does_not_compile_leaves_the_installed_app
  test_an_emacs_outside_the_configured_app_is_missing
  test_an_emacs_built_from_another_revision_is_outdated
  test_an_emacs_with_no_recorded_revision_is_outdated
  test_an_emacs_configured_without_a_feature_is_outdated
  test_an_emacs_source_fix_names_the_build
  test_an_emacs_source_without_a_revision_is_refused
  test_an_emacs_source_lacking_a_field_is_refused
  test_an_emacs_without_its_platform_blocks_configuration_feature_is_outdated
}

group_emacs_build() {
  test_installing_a_linux_emacs_source_installs_deps_then_builds_into_the_prefix
  test_a_linux_emacs_source_without_this_managers_deps_builds_nothing
  test_a_failed_linux_emacs_dependency_install_builds_nothing
  test_installing_an_emacs_source_builds_and_replaces_the_app
  test_an_emacs_source_is_built_at_its_directorys_real_path
  test_a_build_directory_whose_path_holds_a_space_is_refused
  test_a_build_directory_that_cannot_be_made_is_said
  test_installing_an_emacs_source_names_and_signs_the_app_as_zettel_emacs
  test_installing_an_emacs_source_prunes_only_the_dated_zettel_emacs_backups
  test_installing_an_emacs_source_leaves_and_logs_the_old_emacs_app
  test_a_dated_backup_that_cannot_be_removed_is_an_error_naming_it
  test_a_failed_emacs_app_rename_leaves_the_installed_app
  test_a_failed_emacs_app_signature_leaves_the_installed_app
  test_an_emacs_install_without_a_signing_identity_signs_nothing
  test_a_failed_emacs_source_configure_leaves_the_app
  test_a_source_build_that_makes_no_app_leaves_the_app
  test_a_failed_emacs_source_fetch_stops_the_build
}

group_emacs_packages() {
  test_install_clones_and_compiles_each_package_after_what_it_needs
  test_a_new_commit_builds_the_package_and_what_needs_it_again
  test_another_build_of_emacs_compiles_the_packages_again
  test_a_native_module_is_built_at_its_directorys_real_path
  test_a_failed_packages_install_says_which_step_and_leaves_no_stamp
  test_a_start_that_cannot_be_prepared_fails_the_install_and_says_why
  test_a_start_that_cannot_be_checked_is_not_ok
  test_the_packages_wait_for_the_emacs_that_compiles_them
  test_the_users_packages_are_installed_beside_zettels_and_removed_with_their_name
  test_a_users_manifest_that_breaks_the_shape_is_theirs_to_correct
  test_zettels_own_broken_manifest_fails
  test_a_file_of_the_users_at_the_checkout_link_is_never_replaced
  test_uninstall_removes_the_packages_and_keeps_the_users_configuration
}

group_emacs_packages_check() {
  test_the_packages_check_names_what_is_not_as_installed
}

group_apps() {
  test_an_authorized_notifier_is_ok
  test_install_asks_for_an_unauthorized_notifiers_permission
  test_a_notifier_at_a_home_path_is_found
  test_an_accessibility_permission_is_checked_and_asked_by_its_own_flags
  test_an_app_permission_with_no_permission_is_refused
  test_an_app_permission_naming_an_unknown_permission_is_refused
  test_an_app_built_from_the_checkouts_sources_is_ok
  test_an_app_not_built_is_missing_and_install_builds_it
  test_an_app_built_from_other_sources_is_outdated_and_rebuilt
  test_an_app_built_from_the_same_sources_is_never_rebuilt
  test_an_app_build_with_no_module_path_is_refused
  test_an_authorized_helper_is_ok
  test_install_asks_for_an_unauthorized_helpers_location_services
  test_a_location_permission_for_an_app_not_built_is_missing
}

group_grants() {
  test_a_listed_signing_identity_is_ok
  test_a_missing_signing_identity_the_user_names_is_theirs_to_fix
  test_install_makes_a_missing_signing_identity_in_the_login_keychain
  test_install_lets_codesign_use_the_new_key_unprompted
  test_install_reports_a_partition_list_it_could_not_set
  test_install_reports_a_signing_identity_it_could_not_make
  test_install_unlocks_the_new_keys_partition_list_with_the_named_password
  test_the_signing_identity_is_made_as_macos_own_openssl_makes_it
  test_a_signing_identity_with_no_name_is_refused
  test_a_sudo_grant_listing_every_invocation_is_ok
  test_a_sudo_grant_lacking_invocations_needs_the_user_naming_exactly_those
  test_a_sudo_grant_that_asks_for_a_password_is_not_granted
  test_a_sudo_grant_tag_holds_until_another_tag_on_its_line
  test_a_sudo_grant_running_as_another_user_is_not_granted
  test_a_nopasswd_grant_of_the_bare_command_covers_every_invocation
  test_a_nopasswd_grant_of_all_covers_every_invocation
  test_a_sudo_that_cannot_list_grants_none
  test_install_never_runs_sudo_beyond_listing_a_sudo_grant
  test_a_sudo_grant_fix_checks_then_installs_every_invocation
  test_a_sudo_grant_fix_that_visudo_refuses_installs_nothing
  test_uninstall_names_the_command_that_removes_a_sudo_grant
  test_a_sudo_grant_lacking_a_field_is_refused
  test_a_sudo_grant_with_a_relative_command_is_refused
  test_a_sudo_grant_invocation_sudoers_would_misread_is_refused
  test_a_sudo_grant_file_sudo_would_skip_is_refused
}

group_service_install() {
  test_install_builds_renders_and_loads_a_launchd_service
  test_install_builds_renders_and_starts_a_systemd_service
  test_a_systemd_service_that_is_not_active_is_missing
  test_a_failed_systemctl_step_fails_the_install_naming_it
  test_install_reloads_a_stale_service_definition
  test_a_stale_service_definition_names_what_differs
  test_install_from_a_linked_worktree_never_touches_a_service
  test_install_retires_the_services_an_entry_replaced
  test_uninstall_removes_the_service
  test_uninstall_removes_a_built_app
  test_install_loads_a_command_service_without_building_and_copies_its_files
  test_a_systemd_command_service_finds_its_command_on_the_users_path
  test_a_command_service_whose_command_is_missing_is_missing_and_not_installed
  test_a_changed_service_file_is_outdated_and_reinstalled
  test_uninstall_removes_a_command_services_files_and_leaves_its_command
  test_a_service_with_a_program_runs_from_it
  test_a_service_with_a_program_needs_no_cache_binary
  test_a_service_whose_program_is_not_installed_is_missing
  test_a_service_program_without_a_build_is_refused
  test_a_service_with_both_a_command_and_a_build_is_refused
  test_a_service_with_neither_a_command_nor_a_build_is_refused
  test_a_service_file_without_a_destination_is_refused
  test_a_service_lacking_its_arguments_or_a_log_is_refused
}

group_socket_holder() {
  test_install_renders_the_holders_plist_exactly_and_loads_it
  test_a_loaded_holder_matching_its_rendering_is_never_reloaded
  test_a_holder_whose_plist_differs_is_outdated_and_reloaded
  test_the_holders_service_settings_never_follow_the_services
  test_a_held_socket_needs_exactly_one_address
  test_the_holders_systemd_units_name_each_socket
  test_the_holder_binds_its_tcp_sockets_under_systemd
  test_a_holder_of_unix_sockets_alone_asks_systemd_to_keep_nothing
  test_the_holders_launchd_and_systemd_definitions_run_one_argv
  test_ensure_holder_installs_and_loads_the_holder_it_names
  test_ensure_holder_never_reloads_a_matching_holder
  test_ensure_holder_refuses_an_unknown_id
  test_ensure_holder_needs_an_id
  test_a_rendered_service_expands_its_arguments_placeholders
  test_uninstall_removes_a_socket_holder_after_the_services_on_it
}

group_named_home() {
  test_a_named_home_is_stated_in_the_definitions
  test_a_named_homes_service_leaves_the_default_homes_alone
  test_a_named_homes_service_is_defined_by_its_own_name
  test_a_named_homes_metrics_port_is_filled_in
  test_a_named_home_leaves_the_users_skill_links_alone
  test_a_named_homes_uninstall_leaves_the_users_skill_links
  test_the_default_config_root_can_be_named
  test_a_named_homes_emacs_is_its_own_app
}

group_service_define() {
  test_ensure_service_builds_a_missing_binary_writes_the_definition_and_loads
  test_ensure_service_with_its_binary_present_builds_nothing_and_leaves_a_loaded_service
  test_ensure_service_with_its_binary_present_loads_an_unloaded_service
  test_ensure_service_fails_when_its_build_fails
  test_ensure_service_builds_nothing_for_a_command_service
  test_ensure_service_refuses_a_command_service_whose_command_is_missing
  test_ensure_service_refuses_an_unknown_label
  test_ensure_service_needs_a_label
  test_ensure_service_from_a_linked_worktree_never_touches_a_service
  test_define_service_writes_the_rendered_plist_without_building_or_loading
  test_define_service_writes_the_rendered_systemd_unit
  test_define_service_refuses_an_unknown_label
  test_define_service_needs_a_label
  test_a_rendered_service_carries_the_passthrough_variables_it_names_that_are_set
  test_a_rendered_systemd_unit_carries_the_passthrough_variables_it_names_that_are_set
}

group_downloads() {
  test_a_missing_download_fails_the_check_with_its_fix
  test_install_downloads_checks_and_unpacks_a_download
  test_a_download_that_differs_from_its_pin_is_outdated_and_replaced
  test_install_refuses_a_download_unlike_its_pin
  test_install_refuses_an_archive_lacking_a_pinned_file
  test_install_reports_a_failed_download
  test_install_reports_an_archive_unzip_cannot_unpack
  test_uninstall_removes_a_download
  test_a_download_with_a_bad_archive_or_file_is_refused
  test_an_installed_playwright_browser_is_ok
  test_a_missing_playwright_browser_fails_the_check_with_its_fix
  test_a_package_without_playwright_core_reports_its_browser_missing
  test_a_playwright_core_that_cannot_name_its_build_fails
  test_install_fetches_a_missing_playwright_browser
}

group_loading() {
  test_a_run_reads_the_worktree_list_once
  test_a_run_with_no_worktree_question_never_asks_git
  test_a_failed_worktree_list_fails_the_run
  test_an_empty_worktree_list_fails_the_run
  test_a_worktree_question_before_the_list_is_read_fails_hard
  test_a_run_reads_the_hook_directory_once
  test_field_answers_exactly_as_jq_does
  test_the_linked_worktrees_are_resolved_once_per_list
  test_field_list_into_answers_exactly_as_jq_does
  test_a_check_never_reads_the_callers_input
  test_an_entry_jq_cannot_read_as_one_fails_the_run
  test_a_git_hook_alone_asks_nothing_about_worktrees
  test_a_source_in_the_repository_is_a_worktree_question_whatever_its_kind
  test_a_link_asked_about_before_the_list_is_read_fails_hard
  test_index_fields_fails_on_entries_it_cannot_decode
  test_enabled_by_naming_an_unknown_feature_is_refused
  test_an_empty_enabled_by_is_refused
  test_a_feature_variable_neither_on_nor_off_refuses_the_run
  test_an_entry_whose_feature_is_off_is_met_without_being_checked
  test_an_entry_whose_feature_is_on_is_checked_as_itself
  test_an_entry_of_two_features_is_checked_when_either_is_on
  test_install_removes_the_service_of_a_feature_turned_off
  test_install_removes_the_socket_holder_of_a_feature_turned_off
  test_install_unlinks_the_skill_of_a_feature_turned_off
  test_the_ensure_verbs_refuse_an_entry_whose_feature_is_off
}

test_split_run manifest group_manifest
test_split_run program group_program
test_split_run program-releases group_program_releases
test_split_run settings group_settings
test_split_run emacs-check group_emacs_check
test_split_run emacs-build group_emacs_build
test_split_run emacs-packages group_emacs_packages
test_split_run emacs-packages-check group_emacs_packages_check
test_split_run apps group_apps
test_split_run grants group_grants
test_split_run service-install group_service_install
test_split_run socket-holder group_socket_holder
test_split_run named-home group_named_home
test_split_run service-define group_service_define
test_split_run downloads group_downloads
test_split_run loading group_loading

harness_finish
