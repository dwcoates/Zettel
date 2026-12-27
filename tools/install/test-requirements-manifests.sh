#!/usr/bin/env bash
# Tests of the module's own requirements manifests: that the runner loads them
# on both platforms, and that what they declare agrees with the user guide, the
# checked-in hooks, the skills and the packages Zettel ships.
#
# THE MANIFESTS READ ARE THE ROOT'S AND THE ONES IT INCLUDES (manifest_files),
# never a walk of the checkout, so this suite's inputs are those files and it
# reruns only when one of them, or what they are held against, changes. That no
# system's manifest is left out of the root's includes is a repository scan
# (src/daemon/reposcans/checkoutscans, packages_test.go). The runner's own
# behavior, on manifests written for each case, is tools/install/test-requirements.sh.

# shellcheck disable=SC2016,SC2329
# SC2016: a backquoted name is a literal of the guide's table on purpose.
# SC2329: the tests are found and run by name (declare -F), so shellcheck sees
# no caller for them or their helpers.

# Tests run only at background priority: re-exec once through tools/test/background.sh.
[[ -n ${ZETTEL_BACKGROUND_PRIORITY:-} ]] || exec "$(dirname "${BASH_SOURCE[0]}")/../test/background.sh" bash "${BASH_SOURCE[0]}" "$@"

set -euo pipefail

THIS_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)"
RUNNER="$THIS_DIR/requirements.sh"
MODULE="$(cd "$THIS_DIR/../.." && pwd -P)"
TMP="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
trap 'rm -rf "$TMP"' EXIT
# shellcheck source=../lib/lib-harness-report.sh
. "$THIS_DIR/../lib/lib-harness-report.sh"

# manifest_files: every manifest the runner loads, the root's first,
# NUL-ended.
manifest_files() {
  printf '%s/requirements.json\0' "$MODULE"
  jq -r '.includes[]' "$MODULE/requirements.json" | while IFS= read -r rel; do
    printf '%s/%s\0' "$MODULE" "$rel"
  done
}

test_the_root_manifest_includes_the_systems() {
  # Every case below reads manifest_files, so an empty list would pass them.
  local count
  count="$(manifest_files | tr '\0' '\n' | grep -c '/requirements\.json$')"
  if [ "$count" -gt 1 ]; then pass "the root manifest includes the systems' own"; else fail "manifests found: $count"; fi
}

test_the_real_manifests_honor_the_contract() {
  set +e
  OUT="$(env -i HOME="$TMP" PATH="/usr/bin:/bin" ZETTEL_REQUIREMENTS_PLATFORM=darwin /bin/bash "$RUNNER" list 2>&1)"
  RC=$?
  set -e
  if [ "$RC" -eq 0 ] && grep -q '^service-launcher	' <<<"$OUT" && grep -q '^service-shim-store	' <<<"$OUT"; then
    pass "the real manifests load, validate and list"
  else
    fail "the real manifests" "rc=$RC" "$OUT"
  fi
}

test_every_linux_program_names_its_package_for_each_main_linux_package_manager() {
  # A Linux program comes from apt, dnf and pacman alike, so no distribution
  # family is left with "add install.<manager>"; only a program no package
  # manager carries (a go_install, a pinned release, or a manual step on every
  # platform) names none of them.
  local missing
  missing="$(manifest_files \
    | xargs -0 jq -r '.requirements[]
        | select(.kind == "program" and ((.platforms // []) | index("linux")))
        | select(.install.go_install == null and .install.release == null)
        | select((.install | keys | map(select(. == "apt" or . == "dnf" or . == "pacman" or . == "brew" or . == "brew_cask")) | length) > 0)
        | select(.install.apt == null or .install.dnf == null or .install.pacman == null)
        | .id' | sort -u)"
  if [ -z "$missing" ]; then pass "every linux program names its apt, dnf and pacman packages"; else fail "linux programs missing a package:" "$missing"; fi
}

test_the_real_manifests_load_on_linux_with_every_service() {
  set +e
  OUT="$(env -i HOME="$TMP" PATH="/usr/bin:/bin" ZETTEL_REQUIREMENTS_PLATFORM=linux /bin/bash "$RUNNER" list 2>&1)"
  RC=$?
  set -e
  if [ "$RC" -eq 0 ] && grep -q '^service-shim-store	' <<<"$OUT" && grep -q '^service-shim-claude-sidecar	' <<<"$OUT" \
     && grep -q '^service-learn	' <<<"$OUT" && grep -q '^service-victoriametrics	' <<<"$OUT" && grep -q '^emacs	' <<<"$OUT"; then
    pass "the real manifests load on linux and list every service"
  else
    fail "the real manifests on linux" "rc=$RC" "$OUT"
  fi
}

# A service is one entry rendered for either service manager, so none may be
# left to one platform. The one exception is the launcher: Zettel.app is a
# macOS app, and Linux's banners are notify-send's (src/services/AGENTS.md).
test_every_real_service_runs_on_macos_and_linux() {
  local bad
  bad="$(manifest_files \
    | xargs -0 jq -r '.requirements[]? | select(.kind == "service") | select(.id != "service-launcher") | select((.platforms | index("darwin") and index("linux")) | not) | .id')"
  if [ -z "$bad" ]; then pass "every real service runs on macOS and Linux"; else fail "services left to one platform:" "$bad"; fi
}

# A value only the user can supply is told to them with the guide's Setup table
# as its fix, so every such value has a row there.
test_every_value_the_user_supplies_has_a_guide_row() {
  local missing="" names name
  names="$(manifest_files \
    | xargs -0 jq -r '.requirements[]? | select(.kind | IN("env", "freeze_apps", "hotspot_low_data")) | .name' | sort -u)"
  [ -n "$names" ] || { fail "no manifest names a value the user supplies: the kinds this test reads moved"; return; }
  while IFS= read -r name; do
    grep -q "^| \`$name\` |" "$MODULE/docs/user/USER-GUIDE.md" || missing="$missing $name"
  done <<<"$names"
  if [ -z "$missing" ]; then pass "every value the user supplies has a row in the guide's Setup table"; else fail "values with no Setup row in the user guide:$missing"; fi
}

# Every hook checked in under .githooks is installed by a git_hook entry, so a
# machine whose hooks directory holds copies (no core.hooksPath) has them all.
test_every_checked_in_hook_has_a_git_hook_entry() {
  local missing="" hook name
  for hook in "$MODULE/.githooks"/*; do
    name="${hook##*/}"
    case "$name" in test-*) continue ;; esac
    jq -e --arg h "$name" '[.requirements[]? | select(.kind == "git_hook" and .hook == $h)] | length == 1' \
      "$MODULE/requirements.json" >/dev/null || missing="$missing $name"
  done
  if [ -z "$missing" ]; then pass "every checked-in hook has exactly one git_hook entry"; else fail "checked-in hooks without a git_hook entry:$missing"; fi
}

# availability_rows AVAILABILITY: the skill names the install skill's table
# lists with AVAILABILITY (global or repository), one per line, sorted.
availability_rows() {
  sed -n 's/^| `\/\([^`]*\)` | '"$1"' | .*/\1/p' "$MODULE/skills/zettel-install/SKILL.md" | sort
}

# live_skill_links: the names of the skills the manifest links globally from
# this module and has not retired, one per line, sorted.
live_skill_links() {
  jq -r '.requirements[] | select(.kind == "skill_link" and (.retired | not) and ((.source.repo // "") | startswith("skills/"))) | .name' \
    "$MODULE/requirements.json" | sort
}

test_every_global_skill_in_the_table_has_a_live_link_and_no_other() {
  local table links
  table="$(availability_rows global)"
  links="$(live_skill_links)"
  if [ -n "$table" ] && [ "$table" = "$links" ]; then
    pass "the availability table's global skills are exactly the manifest's live skill links"
  else
    fail "global skills and live skill links differ" "table:" "$table" "links:" "$links"
  fi
}

test_no_repository_skill_has_a_live_global_link() {
  local linked
  linked="$(comm -12 <(availability_rows repository) <(live_skill_links))"
  if [ -z "$linked" ]; then pass "no repository-only skill is linked globally"; else fail "repository-only skills linked globally:" "$linked"; fi
}

test_every_shipped_skill_has_one_availability_row() {
  local shipped listed
  shipped="$(find "$MODULE/skills" -mindepth 2 -maxdepth 2 -name SKILL.md | sed 's#.*/skills/\([^/]*\)/SKILL.md#\1#' | sort)"
  listed="$( { availability_rows global; availability_rows repository; } | sort)"
  if [ "$shipped" = "$listed" ]; then
    pass "every skill the module ships has exactly one availability row"
  else
    fail "shipped skills and availability rows differ" "shipped:" "$shipped" "listed:" "$listed"
  fi
}

test_the_module_installs_every_tool_before_what_is_built_with_it() {
  local ids bad="" pair
  ids="$(/bin/bash "$RUNNER" list | cut -f1)"
  for pair in go:protoc-gen-go go:socket-holder-daemon go:service-watcher node:service-watcher cmake:emacs-packages emacs:emacs-packages emacs:shell-environment shell-environment:emacs-packages; do
    [ "$(grep -nx "${pair%%:*}" <<<"$ids" | cut -d: -f1)" -lt "$(grep -nx "${pair#*:}" <<<"$ids" | cut -d: -f1)" ] || bad="$bad $pair"
  done
  if [ "$(uname)" = Darwin ]; then
    [ "$(grep -nx local-signing <<<"$ids" | cut -d: -f1)" -lt "$(grep -nx emacs <<<"$ids" | cut -d: -f1)" ] || bad="$bad local-signing:emacs"
  fi
  if [ -z "$bad" ]; then pass "the module's own tools are installed before what is built with them"; else fail "module order" "$bad" "$ids"; fi
}

test_the_modules_own_packages_honor_the_shape_and_the_adapter_pins_the_same() {
  local bad name commit
  # shellcheck source=/dev/null
  bad="$(REQUIREMENTS_SH_LIB=1 source "$RUNNER"; package_problems "$MODULE/src/emacs/init/packages.json" '{"packages": []}')"
  while read -r name commit; do
    [ "$(jq -r --arg n "$name" '.packages[] | select(.name == $n) | .commit' "$MODULE/src/emacs/init/packages.json")" = "$commit" ] || bad="$bad [the adapter pins $name to '$commit']"
  done < <(sed -n 's/^ *(package! \([^ ]*\)\(.*:pin "\([0-9a-f]*\)"\)\{0,1\}.*/\1 \3/p' "$MODULE/src/emacs/doom/app/zettel/packages.el")
  grep -q 'package!' "$MODULE/src/emacs/doom/app/zettel/packages.el" || bad="$bad [the adapter declares nothing]"
  if [ -z "$bad" ]; then pass "every package Zettel names is pinned in the shape, and the Doom adapter pins the same commits"; else fail "the module's packages" "$bad"; fi
}

test_the_launcher_is_signed_before_it_asks_for_its_permissions() {
  local order
  order="$(jq -r '.requirements[] | select(.id == "local-signing") | .id' "$MODULE/requirements.json")"
  order="$order $(jq -r '.requirements[] | select(.id == "service-launcher" or .id == "launcher-accessibility-permission") | .id' "$MODULE/src/launcher/requirements.json" | paste -sd' ' -)"
  if [ "$order" = "local-signing service-launcher launcher-accessibility-permission" ] \
    && jq -e '.includes | index("src/launcher/requirements.json")' "$MODULE/requirements.json" >/dev/null; then
    pass "the local signing identity is made before the launcher is built, and the launcher before it asks for Accessibility"
  else fail "launcher order" "$order"; fi
}

test_the_wifi_helper_is_built_after_its_signing_identity() {
  local order
  order="$(jq -r '.requirements[] | select(.id == "local-signing" or .id == "wifi-helper") | .id' "$MODULE/requirements.json" | paste -sd' ' -)"
  if [ "$order" = "local-signing wifi-helper" ]; then
    pass "the Wi-Fi helper's signing identity is made before the helper is built"
  else fail "signing before build" "order: $order"; fi
}

test_the_real_pmset_grant_covers_every_persistent_wifi_invocation() {
  local got want
  got="$(jq -r '.requirements[] | select(.kind == "sudo_grant" and .command == "/usr/bin/pmset") | .platforms, .invocations | join(",")' "$MODULE/src/daemon/requirements.json")"
  want="$(printf '%s\n' darwin "-a disablesleep 1,-a disablesleep 0,-a networkoversleep 1,-a networkoversleep 0,-a womp 1,-a womp 0,-a powermode 0,-a powermode 1,-a powermode 2")"
  if [ "$got" = "$want" ]; then pass "the daemon's pmset grant is macOS-only and names every persistent-wifi invocation"
  else fail "real pmset grant" "$got"; fi
}

# A config root is one person's, so a service names the roots through
# {claude-config-roots} rather than any literal one.
test_no_real_service_names_a_literal_claude_config_root() {
  local bad
  bad="$(manifest_files \
    | xargs -0 jq -r '.requirements[]? | select(.kind == "service") | (.args // []) as $a
        | select([range(0; ($a | length) - 1) | select($a[.] == "--config-roots") | $a[. + 1]] | any(. != "{claude-config-roots}")) | .id')"
  if [ -z "$bad" ]; then pass "no real service names a literal Claude config root"; else fail "services naming a literal config root:" "$bad"; fi
}

for t in $(declare -F | awk '{print $3}' | grep '^test_'); do
  "$t"
done

harness_finish
