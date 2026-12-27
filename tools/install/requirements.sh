#!/bin/bash
#
# requirements.sh — check and install everything Zettel needs on a machine,
# as the requirement manifests declare it.
#
# Usage:
#   requirements.sh check     [--profile run|dev|all] [--only ID] [--json]
#   requirements.sh install   [--profile run|dev|all] [--only ID]
#   requirements.sh uninstall
#   requirements.sh list      [--profile run|dev|all]
#   requirements.sh purge-legacy-hooks
#   requirements.sh define-service LABEL
#   requirements.sh ensure-holder ID
#   requirements.sh ensure-service LABEL
#
# THE MANIFESTS ARE THE ONE RECORD. `requirements.json` at the module root
# names Zettel's own requirements and `includes` each system's manifest
# (src/daemon/, src/..., src/proto/, tests/e2e/), which sits beside the code
# that needs it. Nothing here names a requirement: this script only knows the
# KINDS an entry may be, and checks and installs each kind one way. A new
# dependency is a manifest entry, never an edit here. The Requirements section
# of AGENTS.md is the contract for writing entries.
#
# Kinds:
#   program                  a command on PATH, optionally at a minimum version
#   emacs                    the emacs on PATH at a minimum version, with features;
#                            with `revision`, built from that commit of a source
#                            repository (`install.source`, with one build block
#                            per platform) with its configuration features
#                            (`configuration_features`, and the platform block's)
#   env                      an environment variable the user sets
#   freeze_apps              the applications persistent wifi freezes while the lid
#                            is closed (`name`, the variable naming them):
#                            `binary`, a built program in the cache's bin dir,
#                            answers `freeze-config` with what the value
#                            freezes (exit 0 a list, 3 nothing, 1 refused).
#                            Never installed: the value is the user's, and the
#                            install skill's survey proposes additions
#   hotspot_low_data         the phone hotspot (`name`, the variable naming it) is
#                            marked low-data so the machine sends less over it:
#                            `binary`, a built program in the cache's bin dir,
#                            answers `hotspot-data check` (exit 0 marked, 4 not
#                            marked and `hotspot-data set` can mark it, 3 only
#                            the owner can, 1 the check failed). Installed
#                            where `set` can (Linux's NetworkManager metered
#                            flag); macOS's per-network Low Data Mode cannot be
#                            read or set unattended, so the owner switches it
#                            and runs `hotspot-data confirm`
#   group                    the user belongs to a group (`name`), which only an
#                            administrator grants
#   app_permission           macOS allows an app one `permission`
#                            (`notifications`, `accessibility`): `command` (a `~/` path is the
#                            user's home) answers `--check-<permission>` (exit
#                            0 when allowed) and asks with
#                            `--request-<permission>`
#   app_build                a macOS app built from the module (`build.module`, a
#                            script taking the app's path, which answers its
#                            sources' hash under `--source-hash`) into the cache
#                            (`app`), rebuilt only when that hash changed
#   location_permission      macOS lets a helper app (`app`, in the cache) name
#                            Wi-Fi networks: Location Services allowed
#   signing_identity         a self-signed code-signing identity (`name`) in the
#                            login keychain, made once, that a helper app is
#                            signed with so a rebuild keeps what macOS allowed it
#   sudo_grant               sudo runs each of a command's `invocations` without a
#                            password; the user installs the missing grant
#                            (`file`, under /etc/sudoers.d) with the printed
#                            command, since only they can give sudo a password
#   skill_link               a Claude Code skill linked into the skills directory of
#                            every Claude config root Zettel runs sessions under
#                            (`"retired": true`: our link is removed instead)
#   command_link             a command of the repository linked into the user's
#                            bin dir (ZETTEL_BIN_DIR, ~/.local/bin by
#                            default), which must be on PATH
#   playwright_browser       a browser build the pinned playwright-core of an
#                            npm package (`package`, in the module) launches
#                            (`browser`, such as `webkit`), fetched with
#                            `playwright-core install`
#   git_hook                 a managed git hook in the repository's hooks dir
#   service                  a service the platform's service manager keeps
#                            running (launchd on macOS, systemd --user on
#                            Linux), rendered from the entry: its program built
#                            here (`build_target` + `binary`) or an installed
#                            command (`command`), its `args`, `env` and `log`
#                            files, with any `files` copied from the module into
#                            the cache; a built program its build installs
#                            outside the cache runs from `program` (a `~/` path
#                            is the user's home)
#   socket_holder            listening sockets (`sockets`, each a `unix` path or a
#                            `tcp` host) the platform's service manager keeps (and
#                            creates, but for a `tcp` one under systemd) for a sockethold program (`label`), which
#                            hands each to the server that asks on its `control`
#                            socket. Its definition is rendered by its own
#                            template and never changes with the services'
#                            (docs/investigations/2026-11-18-stable-sockets-design.md)
#   emacs_packages           the Emacs packages the file `manifest` (in the module)
#                            names, and the user's own that config/packages.json
#                            under the home names in the same shape: each at its
#                            commit in the home's emacs/packages, compiled by the
#                            Emacs the manifests configure, the home's
#                            `checkout` link naming the module, and what every
#                            start of Emacs repeats done ahead, in the home's
#                            emacs/prepared (src/emacs/init/zettel-prepare.el)
#   env_file                 the environment of the user's login shell, written to
#                            `env` in the state directory (tools/lib/lib-emacs.sh)
#   download                 files unpacked from a zip at a URL into the cache,
#                            each pinned by its sha256
#
# Profiles: `run` entries are needed to use Zettel, `dev` entries to build
# and test it. `--profile all` (the default) selects both.
#
# Features: an entry with `enabled_by` (a list of FEATURES) belongs to the
# optional features it names, and is needed only while one of them is on. A
# feature is on when its variable (ZETTEL_<FEATURE>, upper-cased) is `on`;
# unset or `off` is off, and any other value refuses the run. An entry whose
# features are all off is never checked or installed as itself: what of it
# Zettel put on the machine comes out instead (its skill links, its
# service, its socket holder), and anything else of it is reported off.
#
# Statuses: ok, missing and outdated (install acts on these), needs-user (only
# the user can supply it: a value, or a file of theirs in the way, which is
# never overwritten), failed (a broken entry: fix the manifest). An entry marked `optional` never fails
# the run; it is reported so it is never silent.
#
# Exit: 0 when every selected required entry is ok, 1 when one is not, 2 on a
# usage error or a manifest that breaks the contract.
#
# Runs on the bash every Mac ships (3.2) and reads the manifests with jq, which
# macOS 15 and later ship at /usr/bin/jq: a fresh machine can run it before
# anything is installed.
#
# PACKAGES COME FROM THE PLATFORM'S OWN PACKAGE MANAGER: Homebrew on macOS, and
# on Linux the distribution's, the first of apt, dnf, pacman and zypper on PATH
# (PACKAGE_MANAGER). An entry names its package for each under `install`
# (`brew`, `apt`, `dnf`, `pacman`, `zypper`). A program its publisher installs
# and updates itself names that installer instead (`script`, a URL), with what
# is left to the user after it (`then`). A program no Linux package manager
# carries everywhere names a pinned `release` instead: an archive its
# publisher ships per machine, checked against its sha256 and installed into
# the user's bin dir. A Linux install runs as root
# through sudo, which asks for a password only when it has a terminal to ask
# on; without one it never prompts (`sudo -n`), and an install it cannot run
# says so with the command for the user to run.
#
# Test seams (tools/install/test-requirements.sh): ZETTEL_REQUIREMENTS_ROOT (the
# module dir), ZETTEL_REQUIREMENTS_PLATFORM, ZETTEL_REQUIREMENTS_ARCH,
# ZETTEL_REQUIREMENTS_PACKAGE_MANAGER, ZETTEL_REQUIREMENTS_BUILD
# (tools/build/build-frontend.sh), ZETTEL_REQUIREMENTS_OPENSSL, ZETTEL_LAUNCHCTL, ZETTEL_SYSTEMCTL,
# ZETTEL_LAUNCH_AGENTS_DIR and ZETTEL_SYSTEMD_USER_DIR (lib-service.sh),
# and HOME / PATH.

set -euo pipefail

# Here-documents and here-strings go to regular files, never to a pipe whose
# write can hang before its reader starts (AGENTS.md, the shell pipe rules).
BASH_COMPAT=50

# A replacement in ${text//pattern/$value} is VALUE as it stands. Bash 5.2 reads
# an `&` in it as the matched text, so a home at /r&d expanded wrongly. A bash
# with no such option never does that, and refusing its name is all that can fail.
shopt -u patsub_replacement 2>/dev/null || true

THIS_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)"
# shellcheck source=../lib/lib-signing.sh
. "$THIS_DIR/../lib/lib-signing.sh"
MODULE_DIR="${ZETTEL_REQUIREMENTS_ROOT:-$(cd "$THIS_DIR/../.." && pwd -P)}"
SYSTEM_OPENSSL="${ZETTEL_REQUIREMENTS_OPENSSL:-/usr/bin/openssl}"
BUILD_FRONTEND="${ZETTEL_REQUIREMENTS_BUILD:-}"
# DEFAULT_CONFIG_ROOT is the Claude config root every session runs under unless
# its workspace is routed to the work account's (claude_config_roots).
# ZETTEL_DEFAULT_CONFIG_DIR names another, for an install whose sessions run
# under a root of their own.
DEFAULT_CONFIG_ROOT="${ZETTEL_DEFAULT_CONFIG_DIR:-$HOME/.claude}"
# BIN_DIR is where a command_link puts its command: the user's own bin dir.
BIN_DIR="${ZETTEL_BIN_DIR:-$HOME/.local/bin}"

# claude_config_roots: every Claude config root a session runs under, one per
# line. A session runs under ~/.claude, or, for a workspace under
# MULTI_REPO_ROOT, under the work account's config root MULTI_REPO_CONFIG_DIR
# (the same value Emacs passes the daemon as --multi-repo-config-dir). Skills
# are linked into each root, and the sidecar watches each one
# (`{claude-config-roots}`, expand_placeholders).
claude_config_roots() {
  printf '%s\n' "$DEFAULT_CONFIG_ROOT"
  if [ -n "${MULTI_REPO_CONFIG_DIR:-}" ]; then
    printf '%s\n' "$MULTI_REPO_CONFIG_DIR"
  fi
}

# skills_dirs: every skills directory a skill link is kept in, one per line:
# each config root's. A skill linked into the first alone is missing from
# every session of the second.
skills_dirs() {
  local root
  while IFS= read -r root; do
    printf '%s/skills\n' "$root"
  done < <(claude_config_roots)
}

# ---------------------------------------------------------------------------
# Reporting. THE ONE OUTPUT PATH: every line this script prints goes through
# say (progress, to stdout) or err (an error, to stderr, always naming the
# operation and the entry), so the run's record reads from one place.
# ---------------------------------------------------------------------------

say() { printf '[requirements] %s\n' "$*"; }
err() { printf '[requirements] ERROR: %s\n' "$*" >&2; }

usage() {
  sed -n '5,14p' "${BASH_SOURCE[0]}" | sed 's/^# \{0,1\}//'
}

die_usage() {
  err "$1"
  usage >&2
  exit 2
}

# ---------------------------------------------------------------------------
# Platform and repository.
# ---------------------------------------------------------------------------

platform() {
  if [ -n "${ZETTEL_REQUIREMENTS_PLATFORM:-}" ]; then
    printf '%s\n' "$ZETTEL_REQUIREMENTS_PLATFORM"
    return
  fi
  case "$(uname -s)" in
    Darwin) echo darwin ;;
    Linux) echo linux ;;
    *) err "platform: $(uname -s) is not a platform the manifests describe"; exit 2 ;;
  esac
}

# ZETTEL_DIR is Zettel's home, which every program, service and download the
# manifests name is installed into, and STATE_DIR the daemon's state directory.
# shellcheck source=../lib/lib-home.sh
. "$THIS_DIR/../lib/lib-home.sh"
# THIS_PLATFORM is the run's platform, asked for once: it cannot change under a
# run, and every entry's check needs it.
THIS_PLATFORM="$(platform)"
ZETTEL_SERVICE_PLATFORM="$THIS_PLATFORM"
zettel_home_facts
ZETTEL_DIR="$ZETTEL_FACT_HOME"
# NAMED_HOME is that home when it is not the platform's own, else empty: a
# service definition states it, since no service manager would tell the program.
NAMED_HOME="$ZETTEL_FACT_NAMED_HOME"
STATE_DIR="$ZETTEL_FACT_STATE_DIR"
# LABEL_SUFFIX and METRICS_PORT keep an install in a home of its own apart from
# the default one beside it (src/proto/vocab/home.json).
LABEL_SUFFIX="$ZETTEL_FACT_LABEL_SUFFIX"
METRICS_PORT="$ZETTEL_FACT_METRICS_PORT"

# machine: this machine as a release names it, `<platform>-<arch>` with the
# arch spelled the way Go and most publishers do (arm64, amd64).
machine() {
  local arch="${ZETTEL_REQUIREMENTS_ARCH:-$(uname -m)}"
  case "$arch" in
    aarch64) arch=arm64 ;;
    x86_64) arch=amd64 ;;
  esac
  printf '%s-%s\n' "$(platform)" "$arch"
}

# find_program CMD: the path CMD runs from: PATH's, else the user's bin dir
# (BIN_DIR), where a source-built Emacs and a pinned release are installed.
# Whether that dir is on the user's PATH is one entry's to say (the
# command_link kind), not every program's.
find_program() { PATH="$PATH:$BIN_DIR" command -v "$1" 2>/dev/null; }

# The Linux package managers install knows, in the order
# resolve_package_manager prefers them.
LINUX_PACKAGE_MANAGERS="apt dnf pacman zypper"

# PACKAGE_MANAGER is the package manager an entry's packages come from, resolved
# once per run by resolve_package_manager, outside any subshell so a refused
# override ends the run: brew on macOS; on Linux
# ZETTEL_REQUIREMENTS_PACKAGE_MANAGER when it is set (one of
# LINUX_PACKAGE_MANAGERS, else a usage error), otherwise the first of them
# whose command is on PATH. Empty when a Linux machine has none of them.
PACKAGE_MANAGER=""

resolve_package_manager() {
  if [ "$THIS_PLATFORM" = darwin ]; then
    PACKAGE_MANAGER=brew
    return
  fi
  local pm
  if [ -n "${ZETTEL_REQUIREMENTS_PACKAGE_MANAGER:-}" ]; then
    case " $LINUX_PACKAGE_MANAGERS " in
      *" $ZETTEL_REQUIREMENTS_PACKAGE_MANAGER "*) PACKAGE_MANAGER="$ZETTEL_REQUIREMENTS_PACKAGE_MANAGER"; return ;;
    esac
    err "platform: ZETTEL_REQUIREMENTS_PACKAGE_MANAGER=$ZETTEL_REQUIREMENTS_PACKAGE_MANAGER is not one of: $LINUX_PACKAGE_MANAGERS"
    exit 2
  fi
  for pm in $LINUX_PACKAGE_MANAGERS; do
    if command -v "$(package_manager_command "$pm")" >/dev/null 2>&1; then
      PACKAGE_MANAGER="$pm"
      return
    fi
  done
}

# package_manager_command PM: the command PM runs as.
package_manager_command() {
  case "$1" in
    apt) echo apt-get ;;
    *) echo "$1" ;;
  esac
}

# package_install_argv PM: the words that install packages through Linux
# package manager PM without asking anything, the packages following them.
package_install_argv() {
  case "$1" in
    # apt waits for dpkg's lock, which another apt (Ubuntu's own unattended
    # upgrades, most often) may hold, rather than failing on it at once.
    apt) echo "apt-get -o DPkg::Lock::Timeout=600 install -y" ;;
    dnf) echo "dnf install -y" ;;
    pacman) echo "pacman -S --needed --noconfirm" ;;
    zypper) echo "zypper --non-interactive install" ;;
  esac
}

# as_root ARGV...: ARGV run as root through sudo. With a terminal on stdin sudo
# may ask for the password there; without one it must not ask at all.
as_root() {
  if [ -t 0 ]; then
    sudo "$@"
  else
    sudo -n "$@"
  fi
}

# APT_UPDATED is set once this run has refreshed apt's package lists: a fresh
# machine's lists can be empty or stale, and every apt install after the first
# reuses the refresh.
APT_UPDATED=""

# os_install PM PACKAGE...: install PACKAGEs through Linux package manager PM,
# as root. A package already installed is left as it is.
os_install() {
  local pm="$1" argv
  shift
  if [ "$pm" = apt ] && [ -z "$APT_UPDATED" ]; then
    as_root apt-get update -q || { err "install: apt-get update failed"; return 1; }
    APT_UPDATED=1
  fi
  read -r -a argv <<<"$(package_install_argv "$pm")"
  as_root "${argv[@]}" "$@" || { err "install: sudo ${argv[*]} $* failed"; return 1; }
}

# packages ENTRY PATH PM: the packages the object at jq PATH of ENTRY names
# for PM (a string or a list), space-separated; empty when it names none.
packages() {
  printf '%s\n' "$1" | jq -r --arg pm "$3" "$2"' | .[$pm] // empty | if type == "array" then join(" ") else . end'
}

# shellcheck source=../lib/lib-worktrees.sh
. "$THIS_DIR/../lib/lib-worktrees.sh"
# shellcheck source=../lib/lib-service.sh
. "$THIS_DIR/../lib/lib-service.sh"
# shellcheck source=../lib/lib-layout.sh
. "$THIS_DIR/../lib/lib-layout.sh"
# shellcheck source=../lib/lib-emacs.sh
. "$THIS_DIR/../lib/lib-emacs.sh"

# build_frontend TARGET...: run the build, where the layout names it now unless
# the environment names another.
build_frontend() {
  local script="$BUILD_FRONTEND"
  [ -n "$script" ] || script="$(zettel_source "$MODULE_DIR" build_script)" || return 1
  "$script" "$@"
}
SERVICE_PLATFORM="$THIS_PLATFORM"

# The repository's MAIN worktree. A skill link must never point into a linked
# worktree, whose path dangles the moment it is pruned, so repo-relative skill
# sources always resolve here, whichever worktree runs the script.
#
#
# THE WORKTREE LIST IS READ ONCE PER RUN (resolve_worktrees, from
# prepare_entries): a run's worktrees cannot change under it, and every link
# check and every holder or service install asks for them, so reading git's
# list per question cost a git call each (27 per install of the install
# harness's synthetic repository, 2026-11-20).
WORKTREE_ROOTS=""
WORKTREES_READ=0
module_main_worktree() {
  worktrees_read_or_die
  roots_main "$WORKTREE_ROOTS"
}

# module_linked_worktrees: every linked worktree of the module's repository, one
# a line, from the list read once.
module_linked_worktrees() {
  worktrees_read_or_die
  roots_linked "$WORKTREE_ROOTS"
}

# worktrees_read_or_die: a question about the worktrees before the list was
# read is a bug in this script (resolve_worktrees reads it for every entry kind
# that asks), so it fails hard rather than reading the list again.
worktrees_read_or_die() {
  [ "$WORKTREES_READ" = 1 ] || { err "worktrees: asked before resolve_worktrees read the list; an entry kind that asks is missing from resolve_worktrees"; exit 2; }
}

# linked_roots: leave every linked worktree's root, spelled physically, in
# LINKED_ROOTS. They are resolved once per worktree list: every link's check asks
# for all of them, and a repository can have hundreds (one link's check among 165
# worktrees cost 3.4 s of CPU, 2026-12-24).
LINKED_ROOTS=()
LINKED_ROOTS_OF=""
linked_roots() {
  local root
  worktrees_read_or_die
  [ "$LINKED_ROOTS_OF" != "$WORKTREE_ROOTS" ] || return 0
  LINKED_ROOTS=()
  while IFS= read -r root; do
    [ -z "$root" ] || LINKED_ROOTS+=("$root")
  done < <(module_linked_worktrees | physical_paths)
  LINKED_ROOTS_OF="$WORKTREE_ROOTS"
}

# resolve_worktrees: read the module repository's worktree list into
# WORKTREE_ROOTS, in the script's own shell so every later subshell reads it,
# when any loaded entry asks about worktrees: a link (its source is resolved in
# the main worktree and refused inside a linked one), or a holder or service
# (installed from the main checkout only). A run that needs none never asks git.
resolve_worktrees() {
  local e kind repo needed=""
  for e in ${FIELD_JSON[@]+"${FIELD_JSON[@]}"}; do
    field_into kind "$e" .kind
    case "$kind" in skill_link|command_link|socket_holder|service|emacs_packages) needed=1; break ;; esac
    # Only a source that is an object can name one: a git hook's is a path.
    fields_of "$e"
    case "$FIELDS_OF" in *$'\n.source\tobject\t'*) ;; *) continue ;; esac
    field_into repo "$e" .source.repo
    if [ -n "$repo" ]; then needed=1; break; fi
  done
  [ -n "$needed" ] || return 0
  WORKTREE_ROOTS="$(worktree_list "$MODULE_DIR")" || { err "worktrees: git worktree list failed for $MODULE_DIR"; exit 2; }
  [ -n "$WORKTREE_ROOTS" ] || { err "worktrees: git worktree list answered no worktree for $MODULE_DIR"; exit 2; }
  WORKTREES_READ=1
}

repo_top() { git -C "$MODULE_DIR" rev-parse --show-toplevel; }

# ---------------------------------------------------------------------------
# Loading. Every manifest is read once into ENTRIES: one compact JSON entry per
# line, each tagged with the system that declared it. An id declared by more
# than one system must be declared identically, so two systems that share a
# toolchain can never disagree about it.
# ---------------------------------------------------------------------------

ENTRIES=""

load_manifests() {
  if ! command -v jq >/dev/null 2>&1; then
    err "load: jq is not installed, and every manifest is read with it; macOS 15 and later ship /usr/bin/jq, else install it (brew install jq) and re-run"
    exit 2
  fi
  ROOT_MANIFEST="$(zettel_source "$MODULE_DIR" requirements_manifest)" || exit 2
  [ -f "$ROOT_MANIFEST" ] || { err "load: no root manifest at $ROOT_MANIFEST"; exit 2; }
  local rel loaded line
  local files=("$ROOT_MANIFEST")
  while IFS= read -r rel; do
    [ -n "$rel" ] || continue
    [ -f "$MODULE_DIR/$rel" ] || { err "load: $ROOT_MANIFEST includes $rel, which does not exist"; exit 2; }
    files+=("$MODULE_DIR/$rel")
  done < <(jq -r '.includes // [] | .[]' "$ROOT_MANIFEST")
  # One jq reads them all, holds them to the contract (MANIFEST_CONTRACT_JQ) and
  # answers "entries" and the entries to load, or "problems" and what is wrong. It
  # reads them as `inputs`, so an error in any of them ends it (over files of its
  # own it answers for the last alone), and it counts them, since an empty file
  # holds no manifest and no error.
  #
  # Of entries that share an id the first declaration stays; the contract proved
  # the rest equal.
  # INSTALL ORDER FOLLOWS FROM WHAT AN ENTRY IS, never from where its manifest
  # puts it: the programs a package manager installs, then what those programs
  # make for the entries after it (a go_install program needs go, a signing
  # identity openssl), then every entry built, signed or linked. On a clean
  # machine go stood after the services built with it, and the signing identity
  # after the Emacs signed with it (GitHub macOS runner, 2026-12-23). sort_by is
  # stable, so entries of one rank keep their manifests' order.
  # THE ENTRIES OF AN INSTALL IN A HOME OF ITS OWN are settled there: its
  # services carry their own labels, its apps stand in the home's Applications
  # folder, and it retires nothing, since what an earlier install left is the
  # default home's.
  loaded="$(jq -nr --argjson files "${#files[@]}" --arg known "$FEATURES" \
    --arg named "$NAMED_HOME" --arg suffix "$LABEL_SUFFIX" --arg apps "$NAMED_HOME/Applications/" "$MANIFEST_CONTRACT_JQ"'
    def rank: if .kind == "program" and .install.go_install == null then 0
      elif .kind == "program" or .kind == "signing_identity" then 1
      else 2 end;
    def settled: del(.retires)
      | if .label and (.kind == "service" or .kind == "socket_holder") then .label += $suffix else . end
      | (.. | strings) |= sub("^(~|)/Applications/"; $apps);
    [inputs | {file: input_filename, manifest: .}]
    | if length == $files then . else error("\($files) manifests were named and \(length) read") end
    | [.[] | .file as $f | .manifest.system as $s | .manifest.requirements[] | . + {_system: $s, _file: $f}]
    | [problems($known | split(" "))] as $problems
    | if ($problems | length) > 0 then "problems", $problems[] else "entries",
        (reduce .[] as $e ({seen: {}, out: []};
            if .seen[$e.id] then . else .seen[$e.id] = true | .out += [$e] end)
          | .out | sort_by(rank) | .[] | if $named == "" then . else settled end | tojson) end' "${files[@]}")" \
    || refuse_broken_manifests "${files[@]}"
  validate_features
  case "$loaded" in
    entries|entries$'\n'*) ;;
    *)
      while IFS= read -r line; do err "manifest: $line"; done < <(printf '%s\n' "${loaded#problems$'\n'}")
      exit 2 ;;
  esac
  ENTRIES="${loaded#entries}"
  ENTRIES="${ENTRIES#$'\n'}"
}

# refuse_broken_manifests FILE...: end the run naming each FILE that is no
# manifest, which jq's own error does not.
refuse_broken_manifests() {
  local f
  for f in "$@"; do
    jq -e '.requirements | type == "array"' "$f" >/dev/null 2>&1 \
      || err "load: $f is no manifest: it must be JSON with a list of \"requirements\""
  done
  err "load: reading the manifests' entries failed"
  exit 2
}

# prepare_entries: what every verb that acts on entries reads once per run, after
# load_manifests: every entry's fields, and the worktree list. list asks for
# neither.
prepare_entries() {
  index_fields
  only_is_an_entry
  resolve_worktrees
}

# FEATURES are the optional features an entry may name in `enabled_by`; the
# daemon reads the same ones (src/daemon/internal/features).
FEATURES="chesscom slack"

# feature_var FEATURE: leave the name of the variable that turns FEATURE on in
# FEATURE_VAR. Bash 3.2 has no upper-casing of its own.
FEATURE_VAR=""
feature_var() {
  local rest="$1" c before lower=abcdefghijklmnopqrstuvwxyz upper=ABCDEFGHIJKLMNOPQRSTUVWXYZ
  FEATURE_VAR=ZETTEL_
  while [ -n "$rest" ]; do
    c="${rest:0:1}"; rest="${rest:1}"
    before="${lower%%"$c"*}"
    [ "$before" = "$lower" ] || c="${upper:${#before}:1}"
    FEATURE_VAR="$FEATURE_VAR$c"
  done
}

# validate_features: every feature's variable is on, off or unset; any other
# value is a mistake of the user's, never a feature guessed off.
validate_features() {
  local f var value
  for f in $FEATURES; do
    feature_var "$f"; var="$FEATURE_VAR"
    value="${!var:-}"
    case "$value" in
      on|off|"") ;;
      *) err "load: $var is \"$value\", but only on or off turn the $f feature on or off"; exit 2 ;;
    esac
  done
}

# entry_enabled ENTRY: 0 when the entry belongs to no feature, or to one that
# is on.
entry_enabled() {
  local f features
  ! left_to_default_home "$1" || return 1
  field_list_into features "$1" .enabled_by
  [ "${#features[@]}" -gt 0 ] || return 0
  for f in "${features[@]}"; do
    feature_var "$f"
    [ "${!FEATURE_VAR:-}" = on ] && return 0
  done
  return 1
}

# left_to_default_home ENTRY: 0 when the entry is one the user has a single one
# of (a skill or a command found by name, the checkout's git hooks, a grant),
# and this install is in a home of its own: it is the default install's, and
# this one neither links it, removes it nor asks for it.
left_to_default_home() {
  [ -n "$NAMED_HOME" ] || return 1
  local kind
  field_into kind "$1" .kind
  case "$kind" in
    skill_link|command_link|git_hook|sudo_grant|app_permission|location_permission) return 0 ;;
    *) return 1 ;;
  esac
}

# entry_features_off ENTRY: the words saying which variables an off entry waits on.
entry_features_off() {
  local f features vars=""
  field_list_into features "$1" .enabled_by
  for f in ${features[@]+"${features[@]}"}; do feature_var "$f"; vars="${vars:+$vars or }$FEATURE_VAR"; done
  printf '%s is not on\n' "$vars"
}

# The manifest contract, checked before anything runs: problems(FEATURES) is one
# line for each way the loaded entries break it.
# shellcheck disable=SC2016 # a jq program: its variables are jq's, never the shell's
MANIFEST_CONTRACT_JQ='
  def problems($features):
    def need($e; $fields): $fields[] as $f | select($e[$f] == null) | "\($e._file): \($e.id // "?"): \($e.kind) needs \"\($f)\"";
    (.[] | . as $e |
      (["id", "kind", "why", "profile"][] as $f | select($e[$f] == null) | "\($e._file): \($e.id // "?"): every entry needs \"\($f)\""),
      (select(($e.profile != "run") and ($e.profile != "dev")) | "\($e._file): \($e.id): profile must be run or dev, not \($e.profile)"),
      (select($e.enabled_by != null and (($e.enabled_by | type) != "array" or ($e.enabled_by | length) == 0
              or ($e.enabled_by | any(. as $f | $features | index($f) | not))))
        | "\($e._file): \($e.id): enabled_by is a list of the features \($features | join(", ")), not \($e.enabled_by | tojson)"),
      (if $e.kind == "program" then need($e; ["command", "install", "platforms"]),
         (select($e.install.release != null) | $e.install.release
           | (select(.file == null) | "\($e._file): \($e.id): an install.release needs \"file\""),
             (to_entries[] | select(.key != "file") | .key as $m | .value
               | ("url", "sha256") as $f | select(.[$f] == null)
               | "\($e._file): \($e.id): install.release.\($m) needs \"\($f)\""))
       elif $e.kind == "emacs" then need($e; ["command", "min", "features", "install", "platforms"]),
         (select($e.install.source != null) | need($e; ["revision"]),
           (select($e.install.source.repo == null)
             | "\($e._file): \($e.id): an emacs install.source needs \"repo\""),
           ($e.platforms // [] | .[] as $p
             | (select($e.install.source[$p] == null)
                 | "\($e._file): \($e.id): an emacs install.source needs a \"\($p)\" build block"),
               (select($e.install.source[$p] != null and $e.install.source[$p].configure == null)
                 | "\($e._file): \($e.id): an emacs install.source.\($p) needs \"configure\""),
               (select($p == "darwin" and $e.install.source[$p] != null and $e.install.source[$p].app == null)
                 | "\($e._file): \($e.id): an emacs install.source.darwin needs \"app\"")))
       elif $e.kind == "env" then need($e; ["name", "doc"])
       elif $e.kind == "freeze_apps" then need($e; ["name", "binary", "doc"])
       elif $e.kind == "hotspot_low_data" then need($e; ["name", "binary", "doc"])
       elif $e.kind == "group" then need($e; ["name", "platforms"])
       elif $e.kind == "app_permission" then need($e; ["command", "permission", "platforms"]),
         (select($e.permission != null and ($e.permission | IN("notifications", "accessibility") | not))
           | "\($e._file): \($e.id): an app_permission permission is notifications or accessibility, not \($e.permission)")
       elif $e.kind == "app_build" then need($e; ["app", "build", "platforms"]),
         (select($e.build != null and $e.build.module == null) | "\($e._file): \($e.id): an app_build build is a path in the module (\"module\")")
       elif $e.kind == "location_permission" then need($e; ["app", "platforms"])
       elif $e.kind == "playwright_browser" then need($e; ["package", "browser", "platforms"])
       elif $e.kind == "signing_identity" then need($e; ["name", "platforms"])
       elif $e.kind == "sudo_grant" then need($e; ["command", "invocations", "file", "platforms"]),
         (select($e.command != null and ($e.command | test("^/[A-Za-z0-9_./-]+$") | not))
           | "\($e._file): \($e.id): a sudo_grant command is an absolute path of plain characters, not \($e.command)"),
         ($e.invocations // [] | .[] | select(test("^[A-Za-z0-9_./ -]+$") | not)
           | "\($e._file): \($e.id): a sudo_grant invocation is plain words, not \(.)"),
         (select($e.file != null and ($e.file | test("^[A-Za-z0-9_-]+$") | not))
           | "\($e._file): \($e.id): a sudo_grant file is a plain name sudo reads from /etc/sudoers.d, not \($e.file)")
       elif $e.kind == "skill_link" then need($e; ["name", "source"])
       elif $e.kind == "command_link" then need($e; ["name", "source"]),
         (select($e.source != null and $e.source.repo == null) | "\($e._file): \($e.id): a command_link source is a path in the repository (\"repo\")")
       elif $e.kind == "git_hook" then need($e; ["hook", "source", "markers"])
       elif $e.kind == "service" then need($e; ["label", "args", "log", "platforms"]),
         (("stdout", "stderr") as $f | select($e.log != null and $e.log[$f] == null)
           | "\($e._file): \($e.id): a service log needs \"\($f)\""),
         (select((($e.command != null) and (($e.build_target != null) or ($e.binary != null)))
                 or (($e.command == null) and (($e.build_target == null) or ($e.binary == null))))
           | "\($e._file): \($e.id): service needs either \"command\" or both \"build_target\" and \"binary\""),
         (select($e.program != null and $e.build_target == null)
           | "\($e._file): \($e.id): a service \"program\" is where its build installs it, so it needs \"build_target\""),
         ($e.files // [] | .[] | select(.from == null or .to == null)
           | "\($e._file): \($e.id): every service file needs \"from\" and \"to\"")
       elif $e.kind == "socket_holder" then need($e; ["label", "control", "sockets", "log", "platforms"]),
         ($e.sockets // [] | .[] | select(.name == null or ((.unix == null) == (.tcp == null)))
           | "\($e._file): \($e.id): every held socket needs a \"name\" and exactly one of \"unix\" or \"tcp\"")
       elif $e.kind == "emacs_packages" then need($e; ["manifest", "platforms"])
       elif $e.kind == "env_file" then need($e; ["platforms"])
       elif $e.kind == "download" then need($e; ["url", "archive", "dest", "files"]),
         (select($e.archive != null and $e.archive != "zip") | "\($e._file): \($e.id): download archive must be zip, not \($e.archive)"),
         ($e.files // [] | .[] | select(.from == null or .to == null or .sha256 == null)
           | "\($e._file): \($e.id): every download file needs \"from\", \"to\" and \"sha256\"")
       else "\($e._file): \($e.id): unknown kind \($e.kind)" end)),
    (group_by(.id)[] | select((map(del(._system, ._file)) | unique | length) > 1)
      | "\(.[0].id): declared differently by \(map(._file) | join(" and ")); a shared requirement must be declared identically");
'

# field ENTRY JQ-PATH: one field of an entry, empty when absent.
#
# EVERY LOADED ENTRY'S FIELDS ARE DECODED ONCE PER RUN (index_fields, from
# prepare_entries), so a field of a loaded entry at a plain dotted path is
# answered without a jq process: an install of the install harness's synthetic
# repository spawned 114 jq processes, one per field asked (2026-11-20). Every
# other question (an entry not loaded, a bracketed path, a field holding an
# object or array or a line break) is jq's own, exactly as before, so the
# answer never differs from jq's.
field() {
  local _field_answer
  field_into _field_answer "$1" "$2" || return
  [ -z "$_field_answer" ] || printf '%s\n' "$_field_answer"
}

# field_into VAR ENTRY JQ-PATH: field's answer, left in the variable VAR, so a
# field that is indexed starts no process. Its own variables are named so that
# none can be VAR.
field_into() {
  local _fi_flat="" _fi_rest _fi_line
  if [[ $3 =~ ^(\.[A-Za-z_][A-Za-z0-9_]*)+$ ]]; then fields_of "$2"; _fi_flat="$FIELDS_OF"; fi
  if [ -n "$_fi_flat" ]; then
    case "$_fi_flat" in
      *$'\n'"$3"$'\t'*)
        _fi_rest="${_fi_flat#*$'\n'"$3"$'\t'}"
        _fi_line="${_fi_rest%%$'\n'*}"
        case "${_fi_line%%$'\t'*}" in
          string|number|true) printf -v "$1" '%s' "${_fi_line#*$'\t'}"; return ;;
          false|null) printf -v "$1" '%s' ''; return ;;
        esac ;;
      *)
        # Absent: jq answers empty when the nearest present ancestor is an
        # object, and decides for itself (an error, for one) otherwise.
        if field_absent_under_object "$_fi_flat" "$3"; then printf -v "$1" '%s' ''; return; fi ;;
    esac
  fi
  _fi_line="$(printf '%s\n' "$2" | jq -r "$3 // empty")" || return
  printf -v "$1" '%s' "$_fi_line"
}

# field_list_into VAR ENTRY PATH: the items of the list at the plain dotted PATH,
# left in the array VAR, as `jq -r "PATH // [] | .[]"` prints them, one item a
# line. An indexed list of plain items starts no process.
field_list_into() {
  local _fl_flat _fl_rest _fl_line _fl_items=() _fl_plain=1
  fields_of "$2"; _fl_flat="$FIELDS_OF"
  case "$_fl_flat" in
    "") _fl_plain="" ;;
    *$'\n'"$3"$'\tarray\t'*)
      while :; do
        case "$_fl_flat" in *$'\n'"$3[${#_fl_items[@]}]"$'\t'*) ;; *) break ;; esac
        _fl_rest="${_fl_flat#*$'\n'"$3[${#_fl_items[@]}]"$'\t'}"
        _fl_line="${_fl_rest%%$'\n'*}"
        case "${_fl_line%%$'\t'*}" in
          string|number|true) _fl_items+=("${_fl_line#*$'\t'}") ;;
          *) _fl_plain=""; break ;;
        esac
      done ;;
    *) field_absent_under_object "$_fl_flat" "$3" && [[ $_fl_flat != *$'\n'"$3"$'\t'* ]] || _fl_plain="" ;;
  esac
  if [ -z "$_fl_plain" ]; then
    _fl_items=()
    # The "x" keeps the line breaks that end the answer, and an empty last item.
    _fl_rest="$(printf '%s\n' "$2" | jq -r "$3 // [] | .[]" && printf x)" || return
    while IFS= read -r _fl_line; do _fl_items+=("$_fl_line"); done < <(printf '%s' "${_fl_rest%x}")
  fi
  eval "$1=(\${_fl_items[@]+\"\${_fl_items[@]}\"})"
}

# fields_of ENTRY: leave ENTRY's indexed fields in FIELDS_OF, empty when ENTRY was
# not loaded. An entry's fields are asked for one after another, so the last
# entry found is looked at first.
FIELDS_OF=""
FIELDS_AT=0
fields_of() {
  local i
  FIELDS_OF=""
  if [ "${FIELD_JSON[$FIELDS_AT]:-}" != "$1" ]; then
    for i in "${!FIELD_JSON[@]}"; do
      if [ "${FIELD_JSON[$i]}" = "$1" ]; then FIELDS_AT="$i"; break; fi
    done
    [ "${FIELD_JSON[$FIELDS_AT]:-}" = "$1" ] || return 0
  fi
  FIELDS_OF="${FIELD_FLAT[$FIELDS_AT]:-}"
}

# FIELD_JSON and FIELD_FLAT: each loaded entry, and its fields one a line as
# "<dotted path>\t<type>\t<value>", led by a line break. A field whose value
# holds a tab or a line break is typed "text", which field leaves to jq.
# FIELD_HERE says of each whether it is an entry of this platform.
FIELD_JSON=()
FIELD_FLAT=()
FIELD_HERE=()

# index_fields: decode every loaded entry's fields once, with one jq process.
# jq writes each entry as an ASCII record separator (\036), "here" or "other" for
# its platforms, its compact JSON, and its field lines; its output is read whole
# first, so a jq failure fails the run before anything is indexed.
index_fields() {
  local out rec records
  FIELD_JSON=()
  FIELD_FLAT=()
  FIELD_HERE=()
  out="$(printf '%s\n' "$ENTRIES" | jq -j --arg p "$THIS_PLATFORM" '
    def key: if type == "number" then "[\(.)]" elif test("^[A-Za-z_][A-Za-z0-9_]*$") then ".\(.)" else ".[\(tojson)]" end;
    . as $e | "\u001e" + (if (.platforms == null) or (.platforms | index($p)) then "here" else "other" end) + "\n" + tojson +
      ([paths as $p | ($e | getpath($p)) as $v
        | "\n" + ($p | map(key) | join("")) + "\t" +
          (if ($v | type) == "string" then (if ($v | test("[\t\n\u001e]")) then "text\t" else "string\t" + $v end)
           elif ($v | type) == "number" then "number\t" + ($v | tostring)
           elif $v == true then "true\ttrue"
           elif $v == false then "false\t"
           elif $v == null then "null\t"
           else ($v | type) + "\t" end)] | join(""))')" || { err "load: decoding the loaded entries' fields failed"; exit 2; }
  # The whole answer is split at once: taking one record after another off the
  # front copies the rest each time, which cost bash 3.2 half a second for the
  # module's own manifests (2026-12-24).
  local IFS=$'\036'
  set -f
  # shellcheck disable=SC2206 # split on the record separator, which is the point
  records=(${out#$'\036'})
  set +f
  unset IFS
  for rec in ${records[@]+"${records[@]}"}; do
    FIELD_HERE+=("${rec%%$'\n'*}")
    rec="${rec#*$'\n'}"
    # Compact JSON holds no line break, and the field lines each begin with one.
    FIELD_JSON+=("${rec%%$'\n'*}")
    case "$rec" in
      *$'\n'*) FIELD_FLAT+=($'\n'"${rec#*$'\n'}") ;;
      *) FIELD_FLAT+=("") ;;
    esac
  done
  local loaded=0 line
  while IFS= read -r line; do [ -z "$line" ] || loaded=$((loaded + 1)); done < <(printf '%s\n' "$ENTRIES")
  [ "${#FIELD_JSON[@]}" -eq "$loaded" ] || { err "load: decoded the fields of ${#FIELD_JSON[@]} entries, but $loaded were loaded"; exit 2; }
}

# field_absent_under_object FLAT PATH: 0 when PATH is absent from FLAT and its
# nearest present ancestor is an object (the entry itself at the top).
field_absent_under_object() {
  local flat="$1" path="$2" parent rest
  parent="${path%.*}"
  while [ -n "$parent" ]; do
    case "$flat" in
      *$'\n'"$parent"$'\t'*)
        rest="${flat#*$'\n'"$parent"$'\t'}"
        [ "${rest%%$'\t'*}" = object ]
        return ;;
    esac
    parent="${parent%.*}"
  done
  return 0
}

# ---------------------------------------------------------------------------
# Versions.
# ---------------------------------------------------------------------------

# first_version TEXT: the first dotted number in TEXT, empty when it has none.
first_version() {
  local dotted='[0-9]+(\.[0-9]+)*'
  if [[ $1 =~ $dotted ]]; then printf '%s\n' "${BASH_REMATCH[0]}"; fi
}

# version_ge HAVE WANT: 0 when HAVE is at least WANT, part by part.
version_ge() {
  local have="$1" want="$2" h w
  while [ -n "$have$want" ]; do
    h="${have%%.*}"; w="${want%%.*}"
    h="${h:-0}"; w="${w:-0}"
    if [ "$h" -gt "$w" ]; then return 0; fi
    if [ "$h" -lt "$w" ]; then return 1; fi
    if [ "$have" = "${have#*.}" ]; then have=""; else have="${have#*.}"; fi
    if [ "$want" = "${want#*.}" ]; then want=""; else want="${want#*.}"; fi
  done
  return 0
}

# ---------------------------------------------------------------------------
# Checks. check_<kind> ENTRY sets STATUS and DETAIL, and FIX: what install
# does, or what the user must do, when STATUS is not ok.
# ---------------------------------------------------------------------------

STATUS=""
DETAIL=""
FIX=""

# install_text ENTRY: the install action an entry's `install` names for this
# machine's package manager, as text.
install_text() {
  local e="$1" how pm
  pm="$PACKAGE_MANAGER"
  if [ "$pm" != brew ]; then
    how="$(printf '%s\n' "$e" | jq -r --arg pm "$pm" --arg argv "$(package_install_argv "$pm")" --arg known "$LINUX_PACKAGE_MANAGERS" \
      --arg machine "$(machine)" --arg bin "$BIN_DIR" --arg command "$(field "$e" .command)" '.install |
      if $pm != "" and .[$pm] then "sudo \($argv) \(.[$pm] | if type == "array" then join(" ") else . end)"
      elif .go_install then "go install \(.go_install)"
      elif .release then (if .release[$machine] then "download the pinned \(.release[$machine].url) and install its \(.release.file) as \($bin)/\($command)"
                          else "no release is pinned for \($machine); add install.release.\($machine) to its manifest entry" end)
      elif .script then "download \(.script) and run it with bash" + (if .then then ", then \(.then)" else "" end)
      elif .source then "build \(.source.repo) at the pinned revision and install it"
      elif .manual then .manual
      elif $pm == "" then "install it yourself: no package manager install knows (\($known)) is on PATH"
      else "no \($pm) package is declared for it; add install.\($pm) to its manifest entry" end')"
    printf '%s\n' "$how"
    return
  fi
  how="$(printf '%s\n' "$e" | jq -r '.install |
    if .brew then ((if .tap then "brew tap \(.tap) && " else "" end) + "brew install \(.brew)" + ((.options // []) | map(" " + .) | join("")))
    elif .brew_cask then "brew install --cask \(.brew_cask)"
    elif .go_install then "go install \(.go_install)"
    elif .script then "download \(.script) and run it with bash" + (if .then then ", then \(.then)" else "" end)
    elif .source then "build \(.source.repo) at the pinned revision and install it as \(.source.darwin.app)"
    elif .manual then .manual
    else "no install step" end')"
  printf '%s\n' "$how"
}

check_program() {
  local e="$1"
  program_status "$e"
  # A met entry needs no fix, so what the fix is is worked out only for others.
  [ "$STATUS" = ok ] || FIX="$(install_text "$e")"
}

# program_status ENTRY: check_program's STATUS and DETAIL.
program_status() {
  local e="$1" cmd path min args out have
  field_into cmd "$e" .command
  if ! path="$(find_program "$cmd")"; then
    STATUS=missing; DETAIL="$cmd is not on PATH"; return
  fi
  field_into min "$e" .version.min
  if [ -z "$min" ]; then
    STATUS=ok; DETAIL="$path"; return
  fi
  field_list_into args "$e" .version.args
  if ! out="$("$path" "${args[@]}" 2>&1)"; then
    STATUS=failed; DETAIL="$path ${args[*]} failed: $out"; return
  fi
  have="$(first_version "$out")"
  if [ -z "$have" ]; then
    STATUS=failed; DETAIL="$path ${args[*]} answered no version: $out"; return
  fi
  if version_ge "$have" "$min"; then
    STATUS=ok; DETAIL="$path $have"
  else
    STATUS=outdated; DETAIL="$path is $have, older than $min (an older copy earlier on PATH shadows a newer one the same way)"
  fi
}

# EMACS_ONLY_STARTER is 1 when the last check_emacs found the app right in
# everything but its starter.
EMACS_ONLY_STARTER=0

check_emacs() {
  local e="$1" cmd path min have lacking
  EMACS_ONLY_STARTER=0
  field_into cmd "$e" .command
  FIX="$(install_text "$e")"
  # THE CONFIGURED APP IS THE ONE EMACS THAT COUNTS where the platform names
  # one (macOS's install.source.darwin.app): the launcher brings forward only
  # that app, so an Emacs found anywhere else, even at the pinned commit, left
  # the requirement met while every banner click failed to bring Emacs
  # forward (2026-12-20).
  local app
  app="$(printf '%s\n' "$e" | jq -r --arg p "$THIS_PLATFORM" '.install.source[$p].app // empty')"
  if [ -n "$app" ]; then
    path="$app/Contents/MacOS/$cmd"
    if [ ! -x "$path" ]; then
      STATUS=missing; DETAIL="$app is not installed"; return
    fi
  elif ! path="$(find_program "$cmd")"; then
    STATUS=missing; DETAIL="$cmd is not on PATH"; return
  fi
  field_into min "$e" .min
  if ! have="$("$path" --batch --eval '(princ emacs-version)' 2>&1)"; then
    STATUS=failed; DETAIL="$path --batch could not report its version: $have"; return
  fi
  lacking="$("$path" --batch --eval "(princ (mapconcat #'symbol-name (seq-remove #'featurep '($(printf '%s\n' "$e" | jq -r '.features | join(" ")'))) \" \"))" 2>&1)"
  if ! version_ge "$(first_version "$have")" "$min"; then
    STATUS=outdated; DETAIL="$path is Emacs $have, older than $min"; return
  elif [ -n "$lacking" ]; then
    STATUS=outdated; DETAIL="$path (Emacs $have) lacks: $lacking"; return
  fi
  local revision built configured missing="" f
  field_into revision "$e" .revision
  if [ -n "$revision" ]; then
    built="$("$path" --batch --eval '(princ (or emacs-repository-version ""))' 2>&1)"
    if [ "$built" != "$revision" ]; then
      STATUS=outdated; DETAIL="$path (Emacs $have) was built from ${built:-no recorded commit}, not the pinned $revision"; return
    fi
  fi
  configured=" $("$path" --batch --eval '(princ system-configuration-features)' 2>&1) "
  while IFS= read -r f; do
    [ -n "$f" ] || continue
    case "$configured" in *" $f "*) ;; *) missing="$missing $f" ;; esac
  done < <(printf '%s\n' "$e" | jq -r --arg p "$THIS_PLATFORM" '(.configuration_features // []) + (.install.source[$p].configuration_features // []) | .[]')
  if [ -n "$missing" ]; then
    STATUS=outdated; DETAIL="$path (Emacs $have) was configured without:$missing"
  elif [ -n "$app" ] && ! emacs_starter_current "$app"; then
    EMACS_ONLY_STARTER=1
    STATUS=outdated; DETAIL="$app does not open with this checkout's starter for $ZETTEL_DIR"
  else
    STATUS=ok; DETAIL="$path Emacs $have${revision:+ at $revision}"
  fi
}

check_env() {
  local e="$1" name
  field_into name "$e" .name
  FIX="set $name in your shell profile, then run \`bin/zettel-emacs-refresh\` (see $(field "$e" .doc))"
  if [ -n "${!name:-}" ]; then
    STATUS=ok; DETAIL="$name is set"
  else
    STATUS=needs-user; DETAIL="$name is not set"
  fi
}

# installed_module: the module directory this install runs from. The default
# home's is the main checkout's, whichever worktree runs the script, since a
# linked worktree goes once its work lands; a home of its own runs what
# installed it.
installed_module() {
  local root module main
  module="$(physical "$MODULE_DIR")"
  if [ -z "$NAMED_HOME" ]; then
    main="$(module_main_worktree)"
    linked_roots
    for root in ${LINKED_ROOTS[@]+"${LINKED_ROOTS[@]}"}; do
      case "$module" in "$root"|"$root"/*) printf '%s%s\n' "$main" "${module#"$root"}"; return ;; esac
    done
  fi
  printf '%s\n' "$module"
}

# configured_emacs: the Emacs the manifest configures (check_emacs); non-zero
# when it is not installed.
configured_emacs() {
  local e app="" cmd=emacs
  e="$(printf '%s\n' "$ENTRIES" | jq -c 'select(.kind == "emacs")')"
  if [ -n "$e" ]; then
    field_into cmd "$e" .command
    app="$(printf '%s\n' "$e" | jq -r --arg p "$THIS_PLATFORM" '.install.source[$p].app // empty')"
  fi
  if [ -n "$app" ]; then
    printf '%s\n' "$app/Contents/MacOS/$cmd"
    [ -x "$app/Contents/MacOS/$cmd" ]
  else
    find_program "$cmd"
  fi
}

# PACKAGES_*: what an emacs_packages entry's check and install both act on, set
# by packages_facts. PACKAGES_LIST is one line a package, after every package it
# needs, its fields separated by tabs:
#   NAME REPO COMMIT LISP MODULE FILES NEEDS
# LISP is the directory of its Lisp in the clone, MODULE its native module or
# "-", FILES the wildcards of its sources, and NEEDS the Lisp directories, under
# PACKAGES_DIR and each followed by @ and its commit, of every package it needs,
# directly or not, or "-".
PACKAGES_DIR="" PACKAGES_MODULE="" PACKAGES_EMACS="" PACKAGES_BUILD="" PACKAGES_LIST=""

# packages_facts ENTRY: set PACKAGES_*; non-zero, with STATUS and DETAIL saying
# why, when there is no Emacs to compile with or a manifest breaks the shape.
packages_facts() {
  local e="$1" own user problems
  PACKAGES_DIR="$ZETTEL_DIR/emacs/packages"
  PACKAGES_MODULE="$(installed_module)"
  own="$PACKAGES_MODULE/$(field "$e" .manifest)"
  user="$ZETTEL_DIR/config/packages.json"
  STATUS=missing
  if ! PACKAGES_EMACS="$(configured_emacs)"; then
    DETAIL="the packages are compiled by ${PACKAGES_EMACS:-the Emacs Zettel runs on}, which is not installed"; return 1
  fi
  if ! PACKAGES_BUILD="$(emacs_batch "$PACKAGES_EMACS" --eval '(princ (concat emacs-version " " emacs-repository-version))' 2>&1)"; then
    DETAIL="$PACKAGES_EMACS --batch could not report its version: $PACKAGES_BUILD"; return 1
  fi
  STATUS=failed
  if [ ! -f "$own" ]; then DETAIL="$own, which names Emacs's packages, is not there"; return 1; fi
  if ! problems="$(package_problems "$own" '{"packages": []}' 2>&1)" || [ -n "$problems" ]; then
    DETAIL="$own is not a list of packages: $(printf '%s' "$problems" | paste -sd';' -)"; return 1
  fi
  if [ -f "$user" ]; then
    STATUS=needs-user
    FIX="correct $user (docs/user/USER-GUIDE.md says its shape)"
    if ! problems="$(package_problems "$user" "$(cat "$own")" 2>&1)" || [ -n "$problems" ]; then
      DETAIL="$user is not a list of packages: $(printf '%s' "$problems" | paste -sd';' -)"; return 1
    fi
  else
    user=/dev/null
  fi
  PACKAGES_LIST="$(cat "$own" "$user" | jq -rs '
    [.[].packages[]] as $all
    | def path: .name + (if (.lisp // ".") == "." then "" else "/" + .lisp end) + "@" + .commit;
      {done: [], left: $all, needs: {}}
    | until(.left == []; . as $s
        | [.left[] | select((.needs // []) - ($s.done | map(.name)) == [])] as $ready
        | .done += $ready
        | .left -= $ready
        | reduce $ready[] as $p (.; .needs[$p.name] = ([($p.needs // [])[] as $n
            | ($all[] | select(.name == $n) | path), $s.needs[$n][]] | unique)))
    | .needs as $needs
    | .done[]
    | [.name, .repo, .commit, .lisp // ".", .cmake_module // "-", (.files // ["*.el"] | join(" ")),
       (if $needs[.name] == [] then "-" else $needs[.name] | join("\t") end)] | join("\t")')" \
    || { STATUS=failed; DETAIL="ordering the packages of $own and $user failed"; return 1; }
}

# package_problems FILE KNOWN: what breaks the shape of a package
# manifest in FILE, a line each, given the packages of the manifest text KNOWN,
# which its own may need and may not name again. Non-zero when it is no JSON.
package_problems() {
  jq -r --argjson known "$2" '
    def text: type == "string";
    def plain: text and test("^[A-Za-z0-9*][A-Za-z0-9*._+-]*(/[A-Za-z0-9*][A-Za-z0-9*._+-]*)*$");
    def list(ok): type == "array" and length > 0 and all(.[]; ok);
    if type != "object" or (.packages | type) != "array" then "it holds no \"packages\" list"
    else
      ($known.packages | map(.name)) as $theirs
      | (.packages | map(.name? // empty)) as $mine
      | (.packages[] | if type != "object" or (.name | text | not) then "every package needs a \"name\"" else
          .name as $n
          | (select($n | test("^[a-z0-9][a-z0-9._+-]*$") | not) | "\($n): a name is lower-case letters, digits and .+_-"),
            (select($theirs | index($n)) | "\($n): Zettel installs it already"),
            (select([$mine[] | select(. == $n)] | length > 1) | "\($n): named twice"),
            (select((.repo | text and test("^https://[^[:space:]]+$")) | not) | "\($n): \"repo\" is the https address of a git repository"),
            (select((.commit | text and test("^[0-9a-f]{40}$")) | not) | "\($n): \"commit\" is a full commit hash of 40 digits"),
            (select(.lisp != null and (.lisp | . == "." or plain | not)) | "\($n): \"lisp\" is a directory in the repository"),
            (select(.files != null and (.files | list(plain) | not)) | "\($n): \"files\" is a list of wildcards in \"lisp\""),
            (select(.cmake_module != null and (.cmake_module | plain | not)) | "\($n): \"cmake_module\" is the name of the module cmake builds"),
            (select(.needs != null and (.needs | list(text) | not)) | "\($n): \"needs\" is a list of package names"),
            (.needs | arrays | .[] | select(text) | . as $need | select($theirs + $mine | index($need) | not) | "\($n): needs \($need), which no manifest names"),
            (keys[] | select(IN("name", "why", "repo", "commit", "lisp", "files", "needs", "cmake_module") | not) | "\($n): \"\(.)\" means nothing here")
        end),
        ([.packages[] | objects | {name, needs: [(.needs | arrays | .[]) as $x | select($mine | index($x)) | $x]}]
          | until(length == 0 or all(.[]; .needs != []); [.[] | select(.needs == []) | .name] as $free
              | [.[] | select(.needs != []) | .needs -= $free])
          | select(length > 0) | "\(map(.name) | join(", ")): each needs another of these first")
    end' "$1"
}

# package_stamp LINE: what a finished build of the package LINE of PACKAGES_LIST
# follows from: the line, and the Emacs that compiled it. install_package writes
# it last, so a build that stopped halfway has none.
package_stamp() { printf '%s\n%s\n' "$1" "$PACKAGES_BUILD"; }

# native_module DIR NAME: the built module NAME in DIR; non-zero when there is
# none.
native_module() {
  local f
  for f in "$1/$2.so" "$1/$2.dylib"; do
    [ -f "$f" ] && { printf '%s\n' "$f"; return 0; }
  done
  return 1
}

# package_unmet LINE: what is not as installed of the package LINE names;
# nothing when it is all there.
package_unmet() {
  local name commit module dir have
  IFS=$'\t' read -r name _ commit _ module _ < <(printf '%s\n' "$1")
  dir="$PACKAGES_DIR/$name"
  if [ ! -d "$dir/.git" ]; then printf '%s is not installed\n' "$name"; return; fi
  have="$(git -C "$dir" rev-parse HEAD 2>&1)" || { printf '%s has no commit checked out (%s)\n' "$name" "$have"; return; }
  if [ "$have" != "$commit" ]; then printf '%s is at %s, not the pinned %s\n' "$name" "$have" "$commit"; return; fi
  if [ "$(cat "$dir/.git/zettel-built" 2>/dev/null || true)" != "$(package_stamp "$1")" ]; then
    printf '%s was not built for this Emacs\n' "$name"; return
  fi
  if [ "$module" != - ] && ! native_module "$dir" "$module" >/dev/null; then printf '%s has no built %s\n' "$name" "$module"; fi
}

# packages_left_over: the packages standing in PACKAGES_DIR that no manifest names.
packages_left_over() {
  local dir
  for dir in "$PACKAGES_DIR"/*/; do
    [ -d "$dir" ] || continue
    dir="$(basename "$dir")"
    grep -q "^$dir"$'\t' < <(printf '%s\n' "$PACKAGES_LIST") || printf '%s\n' "$dir"
  done
}

check_emacs_packages() {
  local e="$1" line lacks=() left
  FIX="clone each package at its commit into $ZETTEL_DIR/emacs/packages and compile it"
  packages_facts "$e" || return 0
  FIX="clone each package at its commit into $PACKAGES_DIR and compile it"
  while IFS= read -r line; do
    left="$(package_unmet "$line")"
    [ -z "$left" ] || lacks+=("$left")
  done < <(printf '%s\n' "$PACKAGES_LIST")
  while IFS= read -r line; do
    [ -z "$line" ] || lacks+=("$line is installed and no manifest names it")
  done < <(packages_left_over)
  if [ "$(readlink "$ZETTEL_DIR/checkout" 2>/dev/null || true)" != "$PACKAGES_MODULE" ]; then
    lacks+=("$ZETTEL_DIR/checkout does not link $PACKAGES_MODULE")
  fi
  # A start is prepared from the packages, so only once they are all as they should be.
  if [ "${#lacks[@]}" -eq 0 ]; then
    if ! left="$(emacs_start "$PACKAGES_EMACS" "$PACKAGES_MODULE" zettel-prepare-check-command 2>&1)"; then
      lacks+=("whether Emacs's start is prepared could not be read: $(paste -sd';' - <<<"$left")")
    elif [ "${left%not prepared}" != "$left" ] || [ "${left%prepared}" = "$left" ]; then
      lacks+=("Emacs's start is not prepared for the files it is made from now")
    fi
  fi
  if [ "${#lacks[@]}" -gt 0 ]; then
    STATUS=outdated; DETAIL="${lacks[0]}"
    [ "${#lacks[@]}" -eq 1 ] || DETAIL="$DETAIL, and $((${#lacks[@]} - 1)) more"
  else
    STATUS=ok; DETAIL="$(grep -c . < <(printf '%s\n' "$PACKAGES_LIST")) packages in $PACKAGES_DIR"
  fi
}

check_env_file() {
  FIX="write your login shell's environment to $STATE_DIR/env"
  if [ -s "$STATE_DIR/env" ]; then
    STATUS=ok; DETAIL="$STATE_DIR/env holds your shell's environment"
  else
    STATUS=missing; DETAIL="$STATE_DIR/env, your shell's environment for Emacs, is not written"
  fi
}

# built_or_needs_user BINARY WHAT: succeeds when BINARY, a program install
# builds, exists; otherwise sets the needs-user STATUS, DETAIL and FIX every
# check reading WHAT through it reports, and fails.
built_or_needs_user() {
  [ -x "$1" ] && return 0
  STATUS=needs-user; DETAIL="$2 cannot be read until $1 is built"
  FIX="run install so $1 is built, then check again"
  return 1
}

# check_freeze_apps: what the configured freeze list freezes, as the built
# service program reads it (the same refusals the service starts under). The
# value is the user's, so nothing is ever missing: a list is ok, and `none`,
# a platform with no default and a refused value are needs-user, each said.
check_freeze_apps() {
  local e="$1" name binary out rc
  field_into name "$e" .name
  binary="$ZETTEL_DIR/bin/$(field "$e" .binary)"
  FIX="set $name in your shell profile to the applications to freeze, comma-separated (see $(field "$e" .doc)); the install skill's survey (\`$(field "$e" .binary) freeze-survey\`) proposes high-energy applications"
  if ! built_or_needs_user "$binary" "$name"; then return; fi
  rc=0
  out="$("$binary" freeze-config 2>&1)" || rc=$?
  case "$rc" in
    0) STATUS=ok; DETAIL="$out" ;;
    3) STATUS=needs-user; DETAIL="$out" ;;
    *) STATUS=needs-user; DETAIL="${out:-freeze-config exited $rc}" ;;
  esac
}

install_freeze_apps() { return 1; }

# check_hotspot_low_data: the hotspot's low-data standing, as the built service
# program reads it (`hotspot-data check`). Marked is ok, a hotspot the program
# can mark itself is missing (install runs `hotspot-data set`), and one only
# the owner can mark, an unnamed hotspot or a failed check is needs-user.
check_hotspot_low_data() {
  local e="$1" name binary out rc
  field_into name "$e" .name
  binary="$ZETTEL_DIR/bin/$(field "$e" .binary)"
  FIX="mark the hotspot named by $name low-data: on macOS open System Settings > Wi-Fi, click Details next to the hotspot, turn on Low data mode, then run \`$binary hotspot-data confirm\`; on Linux run \`nmcli connection modify <connection> connection.metered yes\` (see $(field "$e" .doc))"
  if ! built_or_needs_user "$binary" "the hotspot's low-data setting"; then return; fi
  rc=0
  out="$("$binary" hotspot-data check 2>&1)" || rc=$?
  case "$rc" in
    0) STATUS=ok; DETAIL="$out" ;;
    4) STATUS=missing; DETAIL="$out" ;;
    *) STATUS=needs-user; DETAIL="${out:-hotspot-data check exited $rc}" ;;
  esac
}

# install_hotspot_low_data: `hotspot-data set`, which only Linux's metered flag
# allows; a refusal is the owner's, and the fix names what they do.
install_hotspot_low_data() {
  local e="$1"
  "$ZETTEL_DIR/bin/$(field "$e" .binary)" hotspot-data set
}

# check_group: the user's groups, as the kernel holds them for this login
# (`id -nG`). A group granted since takes a new login, which the fix says.
check_group() {
  local e="$1" name
  field_into name "$e" .name
  FIX="sudo usermod -aG $name \"\$USER\", then log out and back in"
  if grep -qx "$name" < <(printf '%s\n' "$(id -nG | tr ' ' '\n')"); then
    STATUS=ok; DETAIL="this user is in the $name group"
  else
    STATUS=needs-user; DETAIL="this user is not in the $name group"
  fi
}

# permission_command ENTRY: the app_permission entry's command, a leading
# `~/` taken as the user's home.
permission_command() { field "$1" .command | sed "s|^~/|$HOME/|"; }

# permission_fix PERMISSION: what the user does once install has asked macOS
# for PERMISSION.
permission_fix() {
  case "$1" in
    notifications) printf '%s\n' "install asks macOS (its prompt, the first time); then allow it in System Settings → Notifications" ;;
    accessibility) printf '%s\n' "install asks macOS, which opens System Settings → Privacy & Security → Accessibility; turn the app on there" ;;
  esac
}

check_app_permission() {
  local e="$1" cmd permission out
  cmd="$(permission_command "$e")"
  field_into permission "$e" .permission
  FIX="$(permission_fix "$permission")"
  if ! command -v "$cmd" >/dev/null 2>&1; then
    STATUS=missing; DETAIL="$cmd is not installed"; return
  fi
  if out="$("$cmd" "--check-$permission" 2>&1)"; then STATUS=ok; else STATUS=missing; fi
  # The answer's first line is the detail.
  DETAIL="${out%%$'\n'*}"
}

# app_path ENTRY: where an app_build or location_permission entry's app is
# installed, in the cache.
app_path() { printf '%s/%s\n' "$ZETTEL_DIR" "$(field "$1" .app)"; }

# app_build_script ENTRY: the app_build entry's build script, in the module.
app_build_script() { printf '%s/%s\n' "$MODULE_DIR" "$(field "$1" .build.module)"; }

check_app_build() {
  local e="$1" app script want have
  app="$(app_path "$e")"
  script="$(app_build_script "$e")"
  FIX="install builds it: $script $app"
  if [ ! -d "$app" ]; then
    STATUS=missing; DETAIL="$app is not built"; return
  fi
  if ! want="$("$script" --source-hash </dev/null 2>&1)"; then
    STATUS=failed; DETAIL="$script --source-hash failed: $want"; return
  fi
  have="$(cat "$app/Contents/Resources/source-sha256" 2>/dev/null || true)"
  if [ "$have" = "$want" ]; then
    STATUS=ok; DETAIL="$app"
  else
    STATUS=outdated; DETAIL="$app was built from other sources than the checkout's"
  fi
}

# check_location_permission: the helper's own scan names its standing
# (src/services/wifi/helper/main.swift); only "authorized" names networks.
check_location_permission() {
  local e="$1" app out standing
  app="$(app_path "$e")"
  FIX="install asks once; then allow \"zettel Wi-Fi\" in System Settings → Privacy & Security → Location Services"
  if [ ! -d "$app" ]; then
    STATUS=missing; DETAIL="$app is not built"; return
  fi
  out="$(mktemp "${TMPDIR:-/tmp}/zettel-wifi-check.XXXXXX")"
  # </dev/null: the install loop reads its entries from stdin.
  if ! open -W -n -g -a "$app" --args scan --out "$out" </dev/null >/dev/null 2>&1; then
    rm -f "$out"
    STATUS=failed; DETAIL="$app could not be run"; return
  fi
  standing="$(jq -r '.authorization // empty' "$out" 2>/dev/null || true)"
  rm -f "$out"
  case "$standing" in
    authorized) STATUS=ok; DETAIL="$app may name Wi-Fi networks" ;;
    "") STATUS=failed; DETAIL="$app answered no standing" ;;
    *) STATUS=missing; DETAIL="$app may not name Wi-Fi networks: $standing" ;;
  esac
}

# check_signing_identity: the login keychain holds a code-signing identity
# named NAME. It is self-signed, so macOS never calls it valid; a signature
# made with it still names its certificate, which is what keeps a rebuilt
# app's Location Services permission (src/services/wifi/helper/build.sh). An identity the
# user names (ZETTEL_SIGNING_IDENTITY, lib-signing.sh) is theirs, so a missing
# one is never made.
check_signing_identity() {
  local e="$1" name listed
  name="$(signing_identity_name "$(field "$e" .name)")"
  FIX="install makes it: a self-signed code-signing certificate named \"$name\" in the login keychain"
  listed="$(security find-identity -p codesigning </dev/null 2>/dev/null || true)"
  if grep -qF "\"$name\"" < <(printf '%s\n' "$listed"); then
    STATUS=ok; DETAIL="the login keychain signs code as \"$name\""
  elif [ -n "${ZETTEL_SIGNING_IDENTITY:-}" ]; then
    STATUS=needs-user; DETAIL="the login keychain holds no code-signing identity named \"$name\", which ZETTEL_SIGNING_IDENTITY names"
    FIX="set ZETTEL_SIGNING_IDENTITY to an identity \`security find-identity -p codesigning\` lists, or unset it so install makes one"
  else
    STATUS=missing; DETAIL="the login keychain holds no code-signing identity named \"$name\""
  fi
}

# SUDOERS_DIR is where a sudo_grant's file is installed; sudo reads every file
# in it without a dot or a trailing ~ in its name.
SUDOERS_DIR=/etc/sudoers.d

# sudo_nopasswd_commands: every command `sudo -n -l` lists the user may run as
# root without a password, one per line ("ALL" for any command). A listing line
# is `(RUNAS) [TAG: ...]CMD, [TAG: ...]CMD, ...`; a tag holds for the commands
# after it on the line until another tag resets it, and a command runs as root
# only when RUNAS names root or ALL. Answers non-zero when sudo cannot list
# without a password, printing its answer.
sudo_nopasswd_commands() {
  local out
  out="$(sudo -n -l 2>&1)" || { printf '%s\n' "$out"; return 1; }
  printf '%s\n' "$out" | awk '
    /^[ \t]+\(/ {
      line = $0
      sub(/^[ \t]+\(/, "", line)
      runas = substr(line, 1, index(line, ")") - 1)
      rest = substr(line, index(line, ")") + 1)
      sub(/^[ \t]+/, "", rest)
      split(runas, users, ":")
      gsub(/[ \t]/, "", users[1])
      asroot = 0
      n = split(users[1], who, ",")
      for (i = 1; i <= n; i++) if (who[i] == "root" || who[i] == "ALL") asroot = 1
      nopasswd = 0
      n = split(rest, cmds, /, /)
      for (i = 1; i <= n; i++) {
        cmd = cmds[i]
        while (match(cmd, /^[A-Z_]+:[ \t]*/)) {
          tag = substr(cmd, 1, index(cmd, ":") - 1)
          if (tag == "NOPASSWD") nopasswd = 1
          if (tag == "PASSWD") nopasswd = 0
          cmd = substr(cmd, RLENGTH + 1)
        }
        if (asroot && nopasswd) print cmd
      }
    }'
}

# sudo_grant_lines ENTRY: each invocation of the entry, as `COMMAND ARGS`.
sudo_grant_lines() {
  printf '%s\n' "$1" | jq -r '.command as $c | .invocations[] | "\($c) \(.)"'
}

# sudo_grant_fix ENTRY: the one command that installs the entry's file. It
# writes every invocation, so it can be run again over the file it made; a line
# another file already grants is a harmless duplicate. visudo checks the file
# before it goes in, and no existing sudoers file is ever edited.
sudo_grant_fix() {
  local e="$1" line quoted=""
  while IFS= read -r line; do quoted="$quoted \"$line\""; done < <(sudo_grant_lines "$e")
  printf '%s' "(f=\"\$(mktemp \"\${TMPDIR:-/tmp}/zettel-sudoers.XXXXXX\")\" && trap 'rm -f \"\$f\"' EXIT && u=\"\$(id -un)\" && for c in$quoted; do printf '%s ALL=(root) NOPASSWD: %s\\n' \"\$u\" \"\$c\"; done >\"\$f\" && sudo visudo -c -f \"\$f\" && sudo install -m 0440 -o root -g wheel \"\$f\" $SUDOERS_DIR/$(field "$e" .file))"
}

check_sudo_grant() {
  local e="$1" granted line missing=""
  FIX="run this in a terminal; it asks for your password: $(sudo_grant_fix "$e")"
  if ! granted="$(sudo_nopasswd_commands)"; then
    STATUS=needs-user
    DETAIL="sudo -n -l could not list your grants ($(sed -n 1p < <(printf '%s\n' "$granted"))), so none of $(sudo_grant_lines "$e" | paste -sd ',' - | sed 's/,/, /g') is granted"
    return
  fi
  while IFS= read -r line; do
    if ! grep -qxF -e "$line" -e "$(field "$e" .command)" -e ALL < <(printf '%s\n' "$granted"); then
      missing="${missing:+$missing, }$line"
    fi
  done < <(sudo_grant_lines "$e")
  if [ -z "$missing" ]; then
    STATUS=ok; DETAIL="sudo runs every invocation of $(field "$e" .command) without a password"
  else
    STATUS=needs-user; DETAIL="sudo asks for a password for $missing"
  fi
}

# link_source ENTRY: the canonical source path of a link entry (a skill link or
# a command link), or empty when its env root is unset.
link_source() {
  local e="$1" repo env path
  field_into repo "$e" .source.repo
  if [ -n "$repo" ]; then
    printf '%s/%s\n' "$(module_main_worktree)" "$repo"
    return
  fi
  field_into env "$e" .source.env
  field_into path "$e" .source.path
  [ -n "${!env:-}" ] || return 0
  printf '%s/%s\n' "${!env}" "$path"
}

# physical_paths: each path on stdin, one a line, with its existing directory
# part spelled physically, as git spells worktree roots (macOS's /var is
# /private/var). One subshell answers for all of them.
physical_paths() (
  while IFS= read -r dir; do
    [ -n "$dir" ] || continue
    rest=""
    while [ ! -d "$dir" ] && [ "$dir" != / ]; do
      rest="/$(basename "$dir")$rest"
      dir="$(dirname "$dir")"
    done
    if cd -P "$dir"; then printf '%s%s\n' "$PWD" "$rest"; else printf '%s\n' "$rest"; fi
  done
)

# physical PATH: physical_paths' answer for PATH.
physical() { physical_paths < <(printf '%s\n' "$1"); }

# in_linked_worktree PATH: 0 when PATH lies inside a linked worktree.
in_linked_worktree() {
  local root path
  linked_roots
  path="$(physical "$1")"
  for root in ${LINKED_ROOTS[@]+"${LINKED_ROOTS[@]}"}; do
    case "$path" in "$root"/*|"$root") return 0 ;; esac
  done
  return 1
}

# check_retired_skill_link ENTRY: a RETIRED skill is met once no link of ours
# stands at its name; a file of the user's there is theirs, and not ours to
# report.
check_retired_skill_link() {
  local e="$1" dir="$2" dest src
  dest="$dir/$(field "$e" .name)"
  src="$(link_source "$e")"
  FIX="rm $dest"
  if [ -L "$dest" ] && { [ "$(readlink "$dest")" = "$src" ] || [ ! -e "$dest" ]; }; then
    STATUS=outdated; DETAIL="$dest still links the retired skill"
  else
    STATUS=ok; DETAIL="$(field "$e" .name) is retired and not linked"
  fi
}

# check_skill_link ENTRY: the link checked in every skills directory
# (skills_dirs); the first directory where it is not ok decides the status.
check_skill_link() {
  local e="$1" dir joined=""
  while IFS= read -r dir; do
    check_skill_link_in "$e" "$dir"
    if [ "$STATUS" != ok ]; then return; fi
    joined="${joined:+$joined; }$DETAIL"
  done < <(skills_dirs)
  DETAIL="$joined"
}

# check_skill_link_in ENTRY DIR: the link checked in the one skills directory DIR.
check_skill_link_in() {
  local e="$1" dir="$2" name src dest
  if [ "$(field "$e" .retired)" = true ]; then
    check_retired_skill_link "$e" "$dir"
    return
  fi
  field_into name "$e" .name
  dest="$dir/$name"
  src="$(link_source "$e")"
  if [ -z "$src" ]; then
    STATUS=needs-user; DETAIL="$(field "$e" .source.env) is not set, so $name has no source"
    FIX="set $(field "$e" .source.env), then re-run install"; return
  fi
  check_link "$name" "$src" "$dest"
}

# check_link NAME SRC DEST: the one check of a link this script keeps, for
# every link kind. SRC must be a main-worktree path that exists; a file of the
# user's at DEST is theirs and never overwritten.
check_link() {
  local name="$1" src="$2" dest="$3"
  FIX="ln -sfn $src $dest"
  if in_linked_worktree "$src"; then
    STATUS=failed; DETAIL="$name's source $src is inside a linked worktree, whose path dangles once it is pruned"
    FIX="point the entry at the main worktree"; return
  fi
  if [ ! -e "$src" ]; then
    STATUS=failed; DETAIL="$name's source $src does not exist"; FIX="fix the entry's source"; return
  fi
  if [ -e "$dest" ] && [ ! -L "$dest" ]; then
    STATUS=needs-user; DETAIL="$dest is a file of yours, not a link; it is never overwritten"
    FIX="move $dest aside, then re-run install"; return
  fi
  if [ -L "$dest" ] && [ "$(readlink "$dest")" = "$src" ]; then
    STATUS=ok; DETAIL="$dest -> $src"
  elif [ -L "$dest" ]; then
    STATUS=outdated; DETAIL="$dest -> $(readlink "$dest"), not $src"
  else
    STATUS=missing; DETAIL="$dest is not linked"
  fi
}

# check_command_link ENTRY: the command linked into BIN_DIR, and BIN_DIR on
# PATH ahead of any other command of that name, so a shell, an agent's tool
# call and a skill all reach it by its bare name.
check_command_link() {
  local e="$1" name src dest found
  field_into name "$e" .name
  dest="$BIN_DIR/$name"
  src="$(link_source "$e")"
  check_link "$name" "$src" "$dest"
  [ "$STATUS" = ok ] || return 0
  case ":$PATH:" in
    *":$BIN_DIR:"*) ;;
    *)
      STATUS=needs-user; DETAIL="$dest is linked, but $BIN_DIR is not on PATH, so $name is not found by name"
      FIX="add export PATH=\"$BIN_DIR:\$PATH\" to your shell profile, then run \`bin/zettel-emacs-refresh\`"; return ;;
  esac
  found="$(command -v "$name" 2>/dev/null || true)"
  if [ "$found" != "$dest" ]; then
    STATUS=needs-user; DETAIL="$name is found at $found ahead of $dest on PATH"
    FIX="move $BIN_DIR ahead of $(dirname "$found") on PATH in your shell profile, or remove $found"; return
  fi
  DETAIL="$dest -> $src, on PATH"
}

# hook_paths ENTRY: sets HOOK_SRC and HOOK_DEST for a git_hook entry.
#
# The repository's top and hooks directory are read once per run (HOOK_TOP,
# HOOK_DIR): neither changes under a run, and a hook's check, install and
# re-check each asked git again.
HOOK_SRC=""
HOOK_DEST=""
HOOK_TOP=""
HOOK_DIR=""
hook_paths() {
  local e="$1"
  if [ -z "$HOOK_TOP" ]; then
    HOOK_TOP="$(repo_top)"
    HOOK_DIR="$(git -C "$HOOK_TOP" rev-parse --git-path hooks)"
    case "$HOOK_DIR" in /*) ;; *) HOOK_DIR="$HOOK_TOP/$HOOK_DIR" ;; esac
  fi
  HOOK_SRC="$HOOK_TOP/$(field "$e" .source)"
  HOOK_DEST="$HOOK_DIR/$(field "$e" .hook)"
}

# is_managed_hook ENTRY FILE: 0 when FILE carries one of the entry's markers.
is_managed_hook() {
  local marker
  while IFS= read -r marker; do
    grep -qF -- "$marker" "$2" 2>/dev/null && return 0
  done < <(printf '%s\n' "$1" | jq -r '.markers[]')
  return 1
}

check_git_hook() {
  local e="$1"
  hook_paths "$e"
  FIX="cp $HOOK_SRC $HOOK_DEST"
  [ -f "$HOOK_SRC" ] || { STATUS=failed; DETAIL="the hook source $HOOK_SRC does not exist"; FIX="fix the entry's source"; return; }
  if [ -e "$HOOK_DEST" ] && [ "$HOOK_SRC" -ef "$HOOK_DEST" ]; then
    # core.hooksPath reads the managed source dir: the hook is live as checked in.
    STATUS=ok; DETAIL="$HOOK_DEST is the checked-in hook (core.hooksPath)"
  elif [ ! -f "$HOOK_DEST" ]; then
    STATUS=missing; DETAIL="$HOOK_DEST is not installed"
  elif ! is_managed_hook "$e" "$HOOK_DEST"; then
    STATUS=needs-user; DETAIL="$HOOK_DEST is a hook of yours; it is never overwritten"
    FIX="append the body of $HOOK_SRC to $HOOK_DEST"
  elif cmp -s "$HOOK_SRC" "$HOOK_DEST"; then
    STATUS=ok; DETAIL="$HOOK_DEST"
  else
    STATUS=outdated; DETAIL="$HOOK_DEST differs from $HOOK_SRC"
  fi
}

# The service's settings every platform renders alike: a service is started at
# login and kept running, restarted no faster than every SERVICE_RESTART_SECONDS
# when it crash-loops, and killed when a stop it was asked for is not done
# within SERVICE_STOP_SECONDS (each service bounds its own shutdown well inside
# that, so reaching it means the process is stuck).
SERVICE_RESTART_SECONDS=10
SERVICE_STOP_SECONDS=20

# command_service_path: the PATH a `command` service's program is found on. A
# service manager's own PATH holds neither Homebrew's prefixes nor the user's
# bin dir.
command_service_path() {
  if [ "$THIS_PLATFORM" = darwin ]; then
    echo "/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin"
  else
    echo "$HOME/.local/bin:/usr/local/bin:/usr/bin:/bin"
  fi
}

# service_definition ENTRY: where the platform's service manager reads the
# service's definition from (lib-service.sh): a launchd plist, or a systemd
# user unit.
service_definition() { service_definition_path "$(field "$1" .label)"; }

# rendered_service ENTRY: the service's definition for this platform, rendered
# from the entry, so a plist and a unit can never disagree about a service.
# Every argument's placeholders are expanded (expand_placeholders), and every
# `~/` becomes the absolute $HOME (no service manager expands ~).
#
# THE PROGRAM IS RUN THROUGH /usr/bin/env ON BOTH PLATFORMS. On macOS the
# background task manager names a login item by its program's code signature,
# and a binary built here is only ad-hoc signed, so every rebuild read as a new
# item and posted an "App Background Activity" notice; Apple-signed
# /usr/bin/env never changes. A `command` service needs env to find its
# program on PATH on either platform.
#
# A macOS SERVICE IS `ProcessType` `Interactive`: the live editor waits on
# these services, and the test service's runs keep normal work's CPU priority
# (owner ruling 2026-11-13). Measured 2026-11-17 on battery: a launchd agent and
# its children run at priority 20 (utility's clamp) under `Standard` or no
# ProcessType, 4 under `Adaptive` and darwinbg under `Background`, and 31
# (normal work's, as a shell's child) only under `Interactive`.
rendered_service() {
  local entry="$1" arg args=()
  while IFS= read -r arg; do
    args+=("$(expand_placeholders "$arg")") || return 1
  done < <(printf '%s\n' "$entry" | jq -r '(.args // [])[]')
  # The arguments go to jq as JSON, never as its own argv, where one opening
  # with a dash would read as a jq option.
  local json="[]"
  if [ "${#args[@]}" -gt 0 ]; then
    json="$(printf '%s\n' "${args[@]}" | jq -Rn '[inputs]')"
  fi
  entry="$(printf '%s\n' "$entry" | jq -c --argjson args "$json" '.args = $args')"
  # `env_passthrough` NAMES THE PER-USER VARIABLES a service reads from the
  # environment this render runs in (the installer's, or the deploy's
  # define-service), because no service manager inherits a shell profile. A
  # name unset or empty here is left out of the definition.
  local passed="{}" name
  while IFS= read -r name; do
    [ -n "$name" ] || continue
    [ -n "${!name:-}" ] || continue
    passed="$(printf '%s\n' "$passed" | jq -c --arg k "$name" --arg v "${!name}" '.[$k] = $v')"
  done < <(printf '%s\n' "$entry" | jq -r '(.env_passthrough // [])[]')
  if [ -n "$NAMED_HOME" ]; then
    passed="$(printf '%s\n' "$passed" | jq -c --arg v "$NAMED_HOME" '.ZETTEL_HOME = $v')"
  fi
  printf '%s\n' "$entry" | jq -r --argjson passed "$passed" --arg home "$HOME" --arg platform "$THIS_PLATFORM" --arg zettel "$ZETTEL_DIR" \
    --arg path "$(command_service_path)" --arg restart "$SERVICE_RESTART_SECONDS" --arg stop "$SERVICE_STOP_SECONDS" '
    def home: gsub("~/"; $home + "/") | gsub("\\{zettel\\}"; $zettel);
    def xml: gsub("&"; "&amp;") | gsub("<"; "&lt;") | gsub(">"; "&gt;");
    def unit: gsub("%"; "%%");
    def word: "\"" + (gsub("\\\\"; "\\\\") | gsub("\""; "\\\"") | gsub("\\$"; "$$") | unit) + "\"";
    (if .command then .command elif .program then .program else $zettel + "/bin/" + .binary end) as $program
    | (["/usr/bin/env", $program] + .args | map(home)) as $argv
    | ((if .command then {PATH: $path} else {} end) + ((.env // {}) | map_values(home)) + $passed) as $env
    | ($zettel + "/log/" + .log.stdout) as $out | ($zettel + "/log/" + .log.stderr) as $err
    | "Rendered by tools/install/requirements.sh from the \(.id) entry of its requirements.json; change that entry, never this file." as $note
    | if $platform == "darwin" then
        ["<?xml version=\"1.0\" encoding=\"UTF-8\"?>",
         "<!-- \($note | xml) -->",
         "<!DOCTYPE plist PUBLIC \"-//Apple//DTD PLIST 1.0//EN\" \"http://www.apple.com/DTDs/PropertyList-1.0.dtd\">",
         "<plist version=\"1.0\">", "<dict>",
         "    <key>Label</key>", "    <string>\(.label | xml)</string>",
         "    <key>ProgramArguments</key>", "    <array>",
         ($argv[] | "        <string>\(xml)</string>"),
         "    </array>",
         (if ($env | length) > 0 then
            "    <key>EnvironmentVariables</key>", "    <dict>",
            ($env | to_entries[] | "        <key>\(.key | xml)</key>", "        <string>\(.value | xml)</string>"),
            "    </dict>"
          else empty end),
         "    <key>RunAtLoad</key>", "    <true/>",
         "    <key>KeepAlive</key>", "    <true/>",
         "    <key>ThrottleInterval</key>", "    <integer>\($restart)</integer>",
         "    <key>ExitTimeOut</key>", "    <integer>\($stop)</integer>",
         "    <key>ProcessType</key>", "    <string>Interactive</string>",
         "    <key>StandardOutPath</key>", "    <string>\($out | xml)</string>",
         "    <key>StandardErrorPath</key>", "    <string>\($err | xml)</string>",
         "</dict>", "</plist>"]
      else
        ["# \($note)",
         "[Unit]", "Description=zettel \(.label)",
         "", "[Service]",
         "ExecStart=\($argv | map(word) | join(" "))",
         ($env | to_entries[] | "Environment=\((.key + "=" + .value) | word)"),
         "Restart=always", "RestartSec=\($restart)", "TimeoutStopSec=\($stop)",
         "StandardOutput=append:\($out | unit)", "StandardError=append:\($err | unit)",
         "", "[Install]", "WantedBy=default.target"]
      end | .[]'
}

# THE HOLDER'S TEMPLATE IS ITS OWN, and every service-wide setting above is
# deliberately absent from it: a change to those re-renders every service and
# reloads it, and a reloaded holder closes its sockets, which is the failure
# the holder exists to remove (docs/investigations/
# 2026-11-18-stable-sockets-design.md). test-requirements.sh pins this
# rendering byte for byte.
#
# HOLDER_JQ is the jq every holder rendering shares, so launchd's job and
# systemd's service run the one argv: `home` expands a leading ~/ against
# $home, `holder_argv` is the sockethold command line of a holder ENTRY
# under $zettel, `holder_sockets` is every socket it holds, its control
# socket's first, and `holder_unit_sockets` is each of those systemd creates.
HOLDER_JQ='
    def home: gsub("~/"; $home + "/") | gsub("\\{zettel\\}"; $zettel);
    def holder_argv:
      ["/usr/bin/env"] + (if $named == "" then [] else ["ZETTEL_HOME=" + $named] end)
        + [$zettel + "/bin/sockethold", "--control", "control"]
        + ([.sockets[] | "--hold", .name]) + ["--log", $zettel + "/log/" + .log];
    def unit: gsub("%"; "%%");
    def word: "\"" + (gsub("\\\\"; "\\\\") | gsub("\""; "\\\"") | gsub("\\$"; "$$") | unit) + "\"";
    def holder_sockets: [{name: "control", unix: .control}] + .sockets;
    def holder_unit_sockets: holder_sockets | map(select(.unix));
'

# holder_plist ENTRY: the holder's launchd plist. Its Sockets are created by
# launchd at load and kept while the job is loaded.
holder_plist() {
  printf '%s\n' "$1" | jq -r --arg home "$HOME" --arg zettel "$ZETTEL_DIR" --arg named "$NAMED_HOME" "$HOLDER_JQ"'
    def xml: gsub("&"; "&amp;") | gsub("<"; "&lt;") | gsub(">"; "&gt;");
    holder_argv as $argv
    | holder_sockets as $socks
    | ["<?xml version=\"1.0\" encoding=\"UTF-8\"?>",
       "<!-- Rendered by tools/install/requirements.sh holder_plist from the \(.id | xml) entry; it never changes with the services. -->",
       "<!DOCTYPE plist PUBLIC \"-//Apple//DTD PLIST 1.0//EN\" \"http://www.apple.com/DTDs/PropertyList-1.0.dtd\">",
       "<plist version=\"1.0\">", "<dict>",
       "    <key>Label</key>", "    <string>\(.label | xml)</string>",
       "    <key>ProgramArguments</key>", "    <array>",
       ($argv[] | "        <string>\(home | xml)</string>"),
       "    </array>",
       "    <key>Sockets</key>", "    <dict>",
       ($socks[] |
         "        <key>\(.name | xml)</key>", "        <dict>",
         (if .unix then
            "            <key>SockPathName</key>", "            <string>\(.unix | home | xml)</string>",
            "            <key>SockPathMode</key>", "            <integer>384</integer>"
          else
            "            <key>SockNodeName</key>", "            <string>\(.tcp | xml)</string>",
            "            <key>SockServiceName</key>", "            <string>0</string>",
            "            <key>SockFamily</key>", "            <string>IPv4</string>"
          end),
         "        </dict>"),
       "    </dict>",
       "    <key>RunAtLoad</key>", "    <true/>",
       "    <key>KeepAlive</key>", "    <true/>",
       "</dict>", "</plist>"] | .[]'
}

# holder_service_unit ENTRY: the holder's systemd service, which takes every
# socket unit of the holder (holder_socket_unit). A `tcp` socket has none:
# systemd refuses a ListenStream of port 0, which launchd takes as any free
# port (GitHub's ubuntu-24.04, 2026-12-23). The holder binds it (--bind) and
# systemd keeps it in the service's descriptor store, across every restart.
holder_service_unit() {
  printf '%s\n' "$1" | jq -r --arg home "$HOME" --arg zettel "$ZETTEL_DIR" --arg named "$NAMED_HOME" "$HOLDER_JQ"'
    (.sockets | map(select(.tcp))) as $bound
    | (holder_argv + [$bound[] | "--bind", "\(.name)=\(.tcp)"]) as $argv
    | ["# Rendered by tools/install/requirements.sh holder_service_unit from the \(.id) entry; it never changes with the services.",
       "[Unit]", "Description=zettel socket holder \(.label)",
       "", "[Service]",
       "ExecStart=\($argv | map(home | word) | join(" "))",
       "Sockets=\(holder_unit_sockets | map("\($ENV.HOLDER_LABEL)-\(.name).socket") | join(" "))",
       (if ($bound | length) > 0 then "NotifyAccess=main", "FileDescriptorStoreMax=\($bound | length)" else empty end),
       "Restart=always",
       "", "[Install]", "WantedBy=default.target"] | .[]'
}

# holder_socket_unit ENTRY NAME: the systemd socket unit of the holder\'s unix
# socket NAME ("control" for its control socket).
holder_socket_unit() {
  printf '%s\n' "$1" | jq -r --arg home "$HOME" --arg zettel "$ZETTEL_DIR" --arg named "$NAMED_HOME" --arg name "$2" "$HOLDER_JQ"'
    (holder_sockets | map(select(.name == $name)) | .[0]) as $s
    | ["# Rendered by tools/install/requirements.sh holder_socket_unit from the \(.id) entry; it never changes with the services.",
       "[Socket]",
       "ListenStream=\($s.unix | home)",
       "FileDescriptorName=\($s.name)",
       "SocketMode=0600",
       "Service=\(.label).service",
       "", "[Install]", "WantedBy=sockets.target"] | .[]'
}

# holder_unit_names ENTRY: the names of the holder's sockets that systemd
# creates, its control socket's first.
holder_unit_names() { printf '%s\n' "$1" | jq -r --arg home "$HOME" --arg zettel "$ZETTEL_DIR" --arg named "$NAMED_HOME" "$HOLDER_JQ"' holder_unit_sockets[] | .name'; }

# holder_definitions ENTRY: one "PATH<tab>NAME" line per definition file the
# holder renders; NAME is empty for the plist or the service unit.
holder_definitions() {
  local e="$1" label def dir name
  field_into label "$e" .label
  def="$(service_definition_path "$label")"
  printf '%s\t\n' "$def"
  if [ "$THIS_PLATFORM" = linux ]; then
    dir="$(dirname "$def")"
    while IFS= read -r name; do printf '%s\t%s\n' "$dir/$label-$name.socket" "$name"; done < <(holder_unit_names "$e")
  fi
}

# holder_render ENTRY NAME: the rendering of one holder definition file.
holder_render() {
  if [ "$THIS_PLATFORM" = darwin ]; then holder_plist "$1"
  elif [ -z "$2" ]; then HOLDER_LABEL="$(field "$1" .label)" holder_service_unit "$1"
  else holder_socket_unit "$1" "$2"; fi
}

check_socket_holder() {
  local e="$1" label path name stale=""
  field_into label "$e" .label
  FIX="build sockethold with tools/build/build-frontend.sh, install the holder's definitions, and load $label"
  while IFS=$'\t' read -r path name; do
    if [ ! -f "$path" ] || ! holder_render "$e" "$name" | cmp -s - "$path"; then stale="$stale $path"; fi
  done < <(holder_definitions "$e")
  if [ ! -x "$ZETTEL_DIR/bin/sockethold" ]; then
    STATUS=missing; DETAIL="$ZETTEL_DIR/bin/sockethold is not built"
  elif [ -n "$stale" ]; then
    STATUS=outdated; DETAIL="the holder's definitions differ from the $(field "$e" .id) entry's rendering:$stale"
  elif ! service_held "$label"; then
    STATUS=missing; DETAIL="$label is not loaded under the service manager"
  else
    STATUS=ok; DETAIL="$label holds its sockets"
  fi
}

install_socket_holder() {
  local e="$1" label path name uid
  field_into label "$e" .label
  if [ -z "$NAMED_HOME" ] && in_linked_worktree "$MODULE_DIR"; then
    err "install: $(field "$e" .id): not installed from the linked worktree $MODULE_DIR; the holders every workspace shares are installed from the main checkout ($(module_main_worktree)) only"
    return 1
  fi
  # launchd and systemd create the held sockets, never the directory they sit in.
  mkdir -p "$ZETTEL_DIR/bin" "$ZETTEL_DIR/log" "$ZETTEL_DIR/sock"
  build_frontend sockethold
  while IFS=$'\t' read -r path name; do
    mkdir -p "$(dirname "$path")"
    holder_render "$e" "$name" >"$path"
  done < <(holder_definitions "$e")
  if [ "$THIS_PLATFORM" = darwin ]; then
    # A loaded holder is reloaded only here, when its definition changed on
    # purpose: that is the one moment its sockets close.
    service_load "$label" || { err "install: $(field "$e" .id): $SERVICE_FAILED_STEP failed"; return 1; }
  else
    service_step systemctl "$SERVICE_SYSTEMCTL" --user daemon-reload || return 1
    while IFS= read -r name; do
      service_step systemctl "$SERVICE_SYSTEMCTL" --user enable --now "$label-$name.socket" || return 1
    done < <(holder_unit_names "$e")
    service_step systemctl "$SERVICE_SYSTEMCTL" --user enable "$label.service" || return 1
    service_step systemctl "$SERVICE_SYSTEMCTL" --user restart "$label.service" || return 1
  fi
}

# holder_defined ENTRY: succeeds when a definition the holder renders stands.
holder_defined() {
  local path name
  while IFS=$'\t' read -r path name; do
    [ ! -f "$path" ] || return 0
  done < <(holder_definitions "$1")
  return 1
}

# uninstall_socket_holder VERB ENTRY: unload the holder and delete every
# definition it renders, so the sockets it held are gone with it. VERB, the one
# running, opens each line it prints.
uninstall_socket_holder() {
  local verb="$1" e="$2" label path name
  field_into label "$e" .label
  if [ "$THIS_PLATFORM" = linux ]; then
    while IFS= read -r name; do
      service_step systemctl "$SERVICE_SYSTEMCTL" --user disable --now "$label-$name.socket" || return 1
    done < <(holder_unit_names "$e")
  fi
  service_unload "$label" || { err "$verb: $(field "$e" .id): $SERVICE_FAILED_STEP failed"; return 1; }
  while IFS=$'\t' read -r path name; do
    if [ -f "$path" ]; then rm -f "$path"; say "$verb: removed $path"; fi
  done < <(holder_definitions "$e")
  service_forget || { err "$verb: $(field "$e" .id): $SERVICE_FAILED_STEP failed"; return 1; }
}

# service_files ENTRY: one "FROM<tab>TO" line per file a service copies from
# the module into the cache.
service_files() { printf '%s\n' "$1" | jq -r '(.files // [])[] | "\(.from)\t\(.to)"'; }

# module_file FROM: the module's file FROM as a service's copy of it reads,
# with the port of this install's metrics store filled in.
module_file() { sed "s/{metrics-port}/$METRICS_PORT/g" "$MODULE_DIR/$1"; }

check_service() {
  local e="$1" label command binary program dest from to stale=""
  field_into label "$e" .label
  field_into command "$e" .command
  field_into program "$e" .program
  program="${program/#\~\//$HOME/}"
  dest="$(service_definition "$e")"
  if [ -n "$command" ]; then
    FIX="install $command, install $dest, and start $label"
  else
    binary="$ZETTEL_DIR/bin/$(field "$e" .binary)"
    FIX="build $(field "$e" .build_target) with tools/build/build-frontend.sh, install $dest, and start $label"
  fi
  while IFS=$'\t' read -r from to; do
    [ -n "$from" ] || continue
    module_file "$from" | cmp -s - "$ZETTEL_DIR/$to" || stale="$stale $to"
  done < <(service_files "$e")
  if [ -n "$command" ] && ! find_program "$command" >/dev/null; then
    STATUS=missing; DETAIL="$command is not on PATH"
  elif [ -z "$command" ] && [ -z "$program" ] && [ ! -x "$binary" ]; then
    # A service with a program runs from where its build installs it, so the
    # cache copy (the launcher's stands at Zettel.app.staged, never as a
    # second Zettel.app) is not what it needs.
    STATUS=missing; DETAIL="$binary is not built"
  elif [ -n "$program" ] && [ ! -x "$program" ]; then
    STATUS=missing; DETAIL="$program is not installed"
  elif [ ! -f "$dest" ]; then
    STATUS=missing; DETAIL="$dest is not installed"
  elif ! rendered_service "$e" | cmp -s - "$dest"; then
    # THE DIFFERENCE IS NAMED, so an install it causes says why.
    local differs
    # diff answers 1 for files that differ, which is this branch's case.
    differs="$(rendered_service "$e" | diff "$dest" - | grep -E '^[<>]' | sed -n '1,2p' | tr '\n' ' ' || true)"
    STATUS=outdated; DETAIL="$dest differs from the $(field "$e" .id) entry's rendering: ${differs% }"
  elif [ -n "$stale" ]; then
    STATUS=outdated; DETAIL="$ZETTEL_DIR lacks the module's copy of$stale"
  elif ! service_held "$label"; then
    STATUS=missing; DETAIL="$label is not running under the service manager"
  else
    STATUS=ok; DETAIL="$label running from $dest"
  fi
}

# download_dir ENTRY: the cache dir a download entry's files are unpacked into.
download_dir() { printf '%s/%s\n' "$ZETTEL_DIR" "$(field "$1" .dest)"; }

# download_files ENTRY: one "FROM<tab>TO<tab>SHA256" line per pinned file.
download_files() { printf '%s\n' "$1" | jq -r '.files[] | "\(.from)\t\(.to)\t\(.sha256)"'; }

# sha256_of FILE: FILE's sha256, as the manifests pin it.
sha256_of() { load_sha256 <"$1" && printf '%s\n' "$ZETTEL_SHA256"; }

check_download() {
  local e="$1" dir from to want missing="" stale=""
  dir="$(download_dir "$e")"
  FIX="download $(field "$e" .url), check each file's sha256, and unpack it into $dir"
  while IFS=$'\t' read -r from to want; do
    if [ ! -f "$dir/$to" ]; then
      missing="$missing $to"
    elif [ "$(sha256_of "$dir/$to")" != "$want" ]; then
      stale="$stale $to"
    fi
  done < <(download_files "$e")
  if [ -n "$missing" ]; then
    STATUS=missing; DETAIL="$dir lacks$missing"
  elif [ -n "$stale" ]; then
    STATUS=outdated; DETAIL="$dir holds another copy of$stale than the entry pins"
  else
    STATUS=ok; DETAIL="$dir holds every pinned file"
  fi
}

# playwright_package_dir ENTRY: the npm package whose playwright-core names the build.
playwright_package_dir() { printf '%s/%s\n' "$MODULE_DIR" "$(field "$1" .package)"; }

# check_playwright_browser ENTRY: the browser build the package's installed
# playwright-core launches is on the machine. The build is the one its version
# pins, so only that package can name it.
check_playwright_browser() {
  local e="$1" dir browser exe
  dir="$(playwright_package_dir "$e")"
  field_into browser "$e" .browser
  FIX="install fetches it: (cd $dir && npx playwright-core install $browser)"
  if [ ! -d "$dir/node_modules/playwright-core" ]; then
    STATUS=missing; DETAIL="$dir has no playwright-core installed to name the $browser build"; return
  fi
  if ! exe="$(cd "$dir" && node -e 'process.stdout.write(require("playwright-core")[process.argv[1]].executablePath())' "$browser" </dev/null 2>&1)"; then
    STATUS=failed; DETAIL="asking $dir's playwright-core for its $browser build failed: $exe"; return
  fi
  if [ -x "$exe" ]; then
    STATUS=ok; DETAIL="$exe"
  else
    STATUS=missing; DETAIL="$exe is not installed"
  fi
}

check_entry() {
  STATUS=""; DETAIL=""; FIX=""
  local kind
  if entry_enabled "$1"; then
    field_into kind "$1" .kind
    "check_$kind" "$1"
  else
    check_off "$1"
  fi
}

# check_off ENTRY: an entry whose features are all off is met once nothing of
# it that Zettel put on the machine is left: no link of ours at its skill,
# no definition or running copy of its service or socket holder. Every other
# kind is never removed, so it is met as it stands.
check_off() {
  local e="$1" off dir label path name left=""
  if left_to_default_home "$e"; then
    STATUS=ok; DETAIL="left to the install in Zettel's default home"; return
  fi
  off="$(entry_features_off "$e")"
  case "$(field "$e" .kind)" in
    skill_link)
      while IFS= read -r dir; do
        check_retired_skill_link "$e" "$dir"
        if [ "$STATUS" != ok ]; then DETAIL="$DETAIL, but $off"; FIX="re-run install to remove it"; return; fi
      done < <(skills_dirs) ;;
    service)
      field_into label "$e" .label
      path="$(service_definition "$e")"
      if [ -f "$path" ] || service_held "$label"; then
        STATUS=outdated; DETAIL="$label is still installed, but $off"; FIX="re-run install to remove it"; return
      fi ;;
    socket_holder)
      field_into label "$e" .label
      while IFS=$'\t' read -r path name; do
        [ -f "$path" ] && left="$left $path"
      done < <(holder_definitions "$e")
      if [ -n "$left" ] || service_held "$label"; then
        STATUS=outdated; DETAIL="$label is still installed, but $off"; FIX="re-run install to remove it"; return
      fi ;;
  esac
  STATUS=ok; DETAIL="off: $off"
}

# install_off ENTRY: remove what check_off found left of an off entry.
install_off() {
  local e="$1"
  case "$(field "$e" .kind)" in
    skill_link) unlink_our_skill "$e" ;;
    service) uninstall_entry "$e" ;;
    socket_holder) uninstall_socket_holder install "$e" ;;
    *) return 1 ;;
  esac
}

# ---------------------------------------------------------------------------
# Installs. install_<kind> ENTRY acts on an entry check_entry found not ok,
# and answers non-zero when nothing could be done (a manual step).
# ---------------------------------------------------------------------------

install_program() {
  local e="$1" brew tap cask goi pm pkgs
  if [ -n "$(field "$e" .install.script)" ]; then install_script "$e"; return; fi
  pm="$PACKAGE_MANAGER"
  field_into goi "$e" .install.go_install
  if [ "$pm" != brew ]; then
    pkgs="$(packages "$e" .install "$pm")"
    if [ -n "$pm" ] && [ -n "$pkgs" ]; then
      # shellcheck disable=SC2086 # the packages are one word each
      os_install "$pm" $pkgs
    elif [ -n "$goi" ]; then
      install_go "$goi"
    elif [ -n "$(field "$e" .install.release.file)" ]; then
      install_release "$e"
    else
      return 1
    fi
    return
  fi
  field_into brew "$e" .install.brew
  field_into tap "$e" .install.tap
  field_into cask "$e" .install.brew_cask
  if [ -n "$brew" ]; then
    local options=()
    while IFS= read -r o; do [ -n "$o" ] && options+=("$o"); done < <(printf '%s\n' "$e" | jq -r '.install.options // [] | .[]')
    if [ -n "$tap" ]; then brew tap "$tap"; fi
    if brew list --formula "$brew" >/dev/null 2>&1; then
      brew upgrade "$brew"
    else
      brew install "$brew" ${options[@]+"${options[@]}"}
    fi
  elif [ -n "$cask" ]; then
    brew install --cask "$cask"
  elif [ -n "$goi" ]; then
    install_go "$goi"
  else
    return 1
  fi
}

# install_go MODULE@VERSION: go-install a program into the user's bin dir, the
# one find_program looks in beside PATH. Go's own default, ~/go/bin, is on no
# PATH a fresh Linux machine sets, so a program installed there read missing
# after its install (Lima VM, 2026-11-16).
install_go() {
  mkdir -p "$BIN_DIR"
  GOBIN="$BIN_DIR" go install "$1"
}

# install_script ENTRY: install the program with its publisher's own installer,
# which checks what it downloads, installs into the user's bin dir and keeps the
# program updated. The script is downloaded whole before any of it runs. What
# only the user can do after it (`then`) is said last.
install_script() {
  local e="$1" id url script status=0
  field_into id "$e" .id
  field_into url "$e" .install.script
  script="$(mktemp "${TMPDIR:-/tmp}/zettel-install-script.XXXXXX")" || { err "install: $id: no temporary file could be made"; return 1; }
  if ! curl -fsSL --retry 2 -o "$script" "$url"; then
    err "install: $id: downloading $url failed"; rm -f "$script"; return 1
  fi
  bash "$script" || status=$?
  rm -f "$script"
  [ "$status" -eq 0 ] || { err "install: $id: the installer $url failed (exit $status); its output above says why"; return 1; }
  say "install: $id: installed by $url"
  [ -z "$(field "$e" .install.then)" ] || say "install: $id: one step is yours: $(field "$e" .install.then)"
}

# install_release ENTRY: install the program from the release its entry pins
# for this machine: download the archive, check it against the pinned sha256,
# unpack it, and put its `file` into the user's bin dir under the entry's
# command name. Nothing reaches the bin dir unless the archive is the one
# pinned: a changed upstream copy is an entry to re-pin, never a file to run.
install_release() {
  local e="$1" id m url want have file cmd work
  field_into id "$e" .id
  m="$(machine)"
  url="$(field "$e" ".install.release[\"$m\"].url")"
  want="$(field "$e" ".install.release[\"$m\"].sha256")"
  field_into file "$e" .install.release.file
  field_into cmd "$e" .command
  if [ -z "$url" ]; then
    err "install: $id: no release is pinned for $m; add install.release.$m to its manifest entry"; return 1
  fi
  work="$(mktemp -d "${TMPDIR:-/tmp}/zettel-release.XXXXXX")" || { err "install: $id: no temporary directory could be made"; return 1; }
  if ! curl -fsSL --retry 2 -o "$work/archive.tar.gz" "$url"; then
    err "install: $id: downloading $url failed"; rm -rf "$work"; return 1
  fi
  have="$(sha256_of "$work/archive.tar.gz")"
  if [ "$have" != "$want" ]; then
    err "install: $id: $url has sha256 $have, not the pinned $want; the upstream copy changed, so re-pin the entry"; rm -rf "$work"; return 1
  fi
  mkdir -p "$work/unpacked"
  if ! tar -xzf "$work/archive.tar.gz" -C "$work/unpacked"; then
    err "install: $id: $url is not a tar.gz tar can unpack"; rm -rf "$work"; return 1
  fi
  if [ ! -f "$work/unpacked/$file" ]; then
    err "install: $id: $url holds no $file; fix the entry's install.release.file"; rm -rf "$work"; return 1
  fi
  mkdir -p "$BIN_DIR"
  # Written beside its final name and renamed, so a running copy is never
  # truncated and a failed copy never leaves half a program.
  if ! cp "$work/unpacked/$file" "$BIN_DIR/.$cmd.new" || ! chmod 755 "$BIN_DIR/.$cmd.new" || ! mv -f "$BIN_DIR/.$cmd.new" "$BIN_DIR/$cmd"; then
    err "install: $id: installing $file as $BIN_DIR/$cmd failed"; rm -f "$BIN_DIR/.$cmd.new"; rm -rf "$work"; return 1
  fi
  rm -rf "$work"
  say "install: $id: installed $BIN_DIR/$cmd from $url"
}

install_emacs() {
  if [ -n "$(field "$1" .install.source.repo)" ]; then
    install_emacs_source "$1"
  else
    install_program "$1"
  fi
}

# install_emacs_packages ENTRY: bring every package to its commit, compile it,
# remove the ones no manifest names any more, link the module, and prepare the
# start of Emacs from them all.
install_emacs_packages() {
  local id link line left output
  field_into id "$1" .id
  packages_facts "$1" || { err "install: $id: $DETAIL"; return 1; }
  link="$ZETTEL_DIR/checkout"
  if [ -e "$link" ] && [ ! -L "$link" ]; then
    err "install: $id: $link is not a link of Zettel's; move it aside"; return 1
  fi
  mkdir -p "$PACKAGES_DIR" || return 1
  # On a descriptor of its own, so nothing a build starts reads the list.
  while IFS= read -r line <&3; do
    left="$(package_unmet "$line")"
    [ -z "$left" ] || install_package "$id" "$line" || return 1
  done 3< <(printf '%s\n' "$PACKAGES_LIST")
  while IFS= read -r left; do
    [ -n "$left" ] || continue
    rm -rf "${PACKAGES_DIR:?}/$left" || return 1
    say "install: $id: removed $left, which no manifest names"
  done < <(packages_left_over)
  ln -sfn "$PACKAGES_MODULE" "$link" || { err "install: $id: linking $link to $PACKAGES_MODULE failed"; return 1; }
  if ! output="$(emacs_start "$PACKAGES_EMACS" "$PACKAGES_MODULE" zettel-prepare-command 2>&1)"; then
    printf '%s\n' "$output" >&2
    err "install: $id: preparing Emacs's start in $ZETTEL_DIR/emacs/prepared failed; the lines above say why"; return 1
  fi
}

# install_package ID LINE: clone, build and compile the package LINE of
# PACKAGES_LIST names.
install_package() {
  local id="$1" line="$2" name repo commit lisp module files needed need dir have output
  local argv=()
  IFS=$'\t' read -r name repo commit lisp module files needed < <(printf '%s\n' "$line")
  dir="$PACKAGES_DIR/$name"
  say "install: $id: $name at $commit"
  if [ "$(git -C "$dir" rev-parse HEAD 2>/dev/null || true)" != "$commit" ] || [ ! -d "$dir/.git" ]; then
    git init -q "$dir" </dev/null || { err "install: $id: git init in $dir failed"; return 1; }
    GIT_TERMINAL_PROMPT=0 git -C "$dir" fetch -q --depth 1 "$repo" "$commit" </dev/null || { err "install: $id: fetching $name at $commit from $repo failed"; return 1; }
    git -C "$dir" checkout -q --force "$commit" </dev/null || { err "install: $id: checking out $commit in $dir failed"; return 1; }
    have="$(git -C "$dir" rev-parse HEAD </dev/null)" || return 1
    [ "$have" = "$commit" ] || { err "install: $id: $dir is at $have, not the pinned $commit"; return 1; }
  fi
  rm -f "$dir/.git/zettel-built" || return 1
  # What an earlier build left is not this commit's, or not this Emacs's.
  git -C "$dir" clean -fdxq </dev/null || { err "install: $id: clearing the earlier build in $dir failed"; return 1; }
  if [ "$module" != - ]; then build_native_module "$id" "$dir" "$module" || return 1; fi
  argv=("$name" "$dir/$lisp" "$files")
  [ "$lisp" != . ] || argv[1]="$dir"
  if [ "$needed" != - ]; then
    while IFS= read -r need; do argv+=("$PACKAGES_DIR/${need%@*}"); done < <(printf '%s\n' "$needed" | tr '\t' '\n')
  fi
  if ! output="$(emacs_batch "$PACKAGES_EMACS" --load "$(zettel_source "$PACKAGES_MODULE" emacs_init)/zettel-packages.el" \
      --eval '(zettel-packages-build-command)' "${argv[@]}" 2>&1)"; then
    printf '%s\n' "$output" >&2
    err "install: $id: compiling $name in $dir failed; the lines above say why"; return 1
  fi
  package_stamp "$line" >"$dir/.git/zettel-built" || { err "install: $id: writing $dir/.git/zettel-built failed"; return 1; }
}

# new_build_dir ID WHAT PREFIX: make a new temporary directory, named for PREFIX,
# to build WHAT in, and print its real path.
#
# THE REAL PATH, because Emacs names each native library by a hash of its
# source's path below the build's own lisp directory, and it resolves the
# source's links before it looks for that directory. At macOS's /var/folders, a
# link to /private/var/folders, it never found it: every name held the whole
# path, so the installed Emacs found no shipped library under the name it looked
# for, and compiled each again for the user (2026-12-24).
new_build_dir() {
  local id="$1" what="$2" prefix="$3" made dir
  made="$(mktemp -d "${TMPDIR:-/tmp}/$prefix.XXXXXX")" || { err "install: $id: no build directory could be made under ${TMPDIR:-/tmp}"; return 1; }
  dir="$(cd "$made" && pwd -P)" || { err "install: $id: the build directory $made could not be entered"; return 1; }
  case "$dir" in
    *[[:space:]]*) err "install: $id: $what does not build in a path holding a space, and the temporary directory gives $dir; set TMPDIR to one without"; rmdir "$dir"; return 1 ;;
  esac
  printf '%s\n' "$dir"
}

# build_native_module ID SOURCE NAME: build the native module NAME of the
# package in SOURCE with cmake, so nothing asks to compile it later.
#
# IT BUILDS IN THE TEMPORARY DIRECTORY, like Emacs (install_emacs_source):
# libvterm's Makefile splits its own path at a space, which the macOS home has.
build_native_module() {
  local id="$1" source="$2" name="$3" dir built=""
  dir="$(new_build_dir "$id" "$name" zettel-module)" || return 1
  if ! cp -R "$source/." "$dir/" || ! rm -rf "$dir/build" || ! mkdir "$dir/build"; then
    err "install: $id: copying $source to $dir failed"; return 1
  fi
  (cd "$dir/build" && cmake -G 'Unix Makefiles' .. </dev/null && make </dev/null) \
    || { err "install: $id: building $name in $dir failed; its output above says why"; return 1; }
  built="$(native_module "$dir" "$name")" || { err "install: $id: the build made no $name in $dir"; return 1; }
  cp "$built" "$source/" || { err "install: $id: copying $built to $source failed"; return 1; }
  rm -rf "$dir"
}

install_env_file() {
  local id emacs
  field_into id "$1" .id
  emacs="$(configured_emacs)" || { err "install: $id: your environment is read by ${emacs:-the Emacs Zettel runs on}, which is not installed"; return 1; }
  write_env_file "$emacs" "$(physical "$MODULE_DIR")" >/dev/null || { err "install: $id: writing $STATE_DIR/env failed; the lines above say why"; return 1; }
}

# expand_placeholders ARG: ARG with its placeholders replaced, so a manifest
# names a path or a version without naming a machine's: `{home}` is the home
# directory, `{zettel}` Zettel's home and `{state}` its state directory,
# `{gcc-major}` the major version of the gcc on PATH, `{brew}`
# Homebrew's prefix, `{brew:FORMULA}` that formula's,
# `{claude-config-roots}` every Claude config root, comma-separated
# (claude_config_roots), `{metrics-port}` the port of this install's metrics
# store (zettel_metrics_port), and `{module}` this Zettel module's directory
# (MODULE_DIR), for a service that reads a file the checkout ships (the
# Watcher's prompts); and `{layout:NAME}` where the checkout's layout puts its
# source NAME, so a service is re-pointed when a landing moves what it reads.
expand_placeholders() {
  local arg="$1" out="" name
  if [[ "$arg" == *"{claude-config-roots}"* ]]; then
    local roots
    roots="$(claude_config_roots | paste -sd, -)"
    arg="${arg//\{claude-config-roots\}/$roots}"
  fi
  if [[ "$arg" == *"{gcc-major}"* ]]; then
    local major
    major="$(gcc -dumpversion)" || { err "expand: $arg names {gcc-major}, and gcc -dumpversion failed"; return 1; }
    arg="${arg//\{gcc-major\}/${major%%.*}}"
  fi
  arg="${arg//\{home\}/$HOME}"
  arg="${arg//\{zettel\}/$ZETTEL_DIR}"
  arg="${arg//\{state\}/$STATE_DIR}"
  arg="${arg//\{module\}/$MODULE_DIR}"
  arg="${arg//\{metrics-port\}/$METRICS_PORT}"
  local layout_name layout_at layout_re='[{]layout:([a-z_]+)[}]'
  while [[ "$arg" =~ $layout_re ]]; do
    layout_name="${BASH_REMATCH[1]}"
    layout_at="$(zettel_source "$MODULE_DIR" "$layout_name")" || { err "expand: $arg names {layout:$layout_name}, and the layout does not"; return 1; }
    arg="${arg//\{layout:$layout_name\}/$layout_at}"
  done
  while [[ "$arg" == *"{brew"* ]]; do
    out="$out${arg%%\{brew*}"
    arg="${arg#*\{brew}"
    if [ "${arg:0:1}" = ":" ]; then
      name="${arg:1}"; name="${name%%\}*}"
      out="$out$(brew --prefix "$name")"
      arg="${arg#*\}}"
    else
      out="$out$(brew --prefix)"
      arg="${arg#\}}"
    fi
  done
  printf '%s\n' "$out$arg"
}

# install_source_deps ENTRY ID: install the build dependencies the platform
# block names for this machine's package manager. On macOS each Homebrew
# formula not yet installed is installed; on Linux one install of them all
# runs, the dependencies naming `{gcc-major}` after the rest, since gcc is
# itself among the rest on a machine that has none yet.
install_source_deps() {
  local e="$1" id="$2" pm dep first=() later=()
  pm="$PACKAGE_MANAGER"
  if [ "$pm" = brew ]; then
    # Every name is read before any is installed: brew reads its standard input,
    # and took the names after texinfo from a loop still reading them, so Emacs
    # was configured with no libgccjit (GitHub macOS runner, 2026-12-23).
    while IFS= read -r dep; do
      [ -z "$dep" ] || first+=("$dep")
    done < <(printf '%s\n' "$e" | jq -r '.install.source.darwin.deps.brew // [] | .[]')
    for dep in ${first[@]+"${first[@]}"}; do
      if ! brew list --formula "$dep" >/dev/null 2>&1; then
        brew install "$dep" || { err "install: $id: brew install $dep failed"; return 1; }
      fi
    done
    return
  fi
  [ -n "$pm" ] || { err "install: $id: no package manager install knows ($LINUX_PACKAGE_MANAGERS) is on PATH for its build dependencies"; return 1; }
  if [ "$(printf '%s\n' "$e" | jq -r --arg pm "$pm" '.install.source.linux.deps[$pm] // empty | length')" = "" ]; then
    err "install: $id: no $pm build dependencies are declared for it; add install.source.linux.deps.$pm to its manifest entry"
    return 1
  fi
  while IFS= read -r dep; do
    [ -n "$dep" ] || continue
    case "$dep" in
      *"{gcc-major}"*) later+=("$dep") ;;
      *) first+=("$dep") ;;
    esac
  done < <(printf '%s\n' "$e" | jq -r --arg pm "$pm" '.install.source.linux.deps[$pm] // [] | .[]')
  if [ "${#first[@]}" -gt 0 ]; then
    os_install "$pm" "${first[@]}" || return 1
  fi
  if [ "${#later[@]}" -gt 0 ]; then
    local expanded=()
    local x
    for dep in "${later[@]}"; do
      x="$(expand_placeholders "$dep")" || return 1
      expanded+=("$x")
    done
    os_install "$pm" "${expanded[@]}" || return 1
  fi
}

# The canonical zettel-emacs app: the one identity every macOS permission
# grant (Screen Recording, Accessibility) names, so a rebuild never changes it.
ZETTEL_EMACS_NAME="Zettel Emacs"
ZETTEL_EMACS_BUNDLE_ID="app.zettel.emacs"

# prune_zettel_emacs_backups APPS_DIR: remove the dated backups an earlier
# installer left beside the app, exactly APPS_DIR/Emacs-<8 digits>-<6 digits>.app.
# Nothing else is ever removed: Emacs-29.3.app, Emacs-2026-05-21.app, a
# Homebrew Emacs and the old APPS_DIR/Emacs.app all fail the pattern.
prune_zettel_emacs_backups() {
  local dir="$1" id="$2" entry name
  for entry in "$dir"/Emacs-*.app; do
    [ -e "$entry" ] || continue
    name="$(basename "$entry")"
    [[ "$name" =~ ^Emacs-[0-9]{8}-[0-9]{6}\.app$ ]] || continue
    rm -rf "$entry" || { err "install: $id: removing the dated backup $entry failed"; return 1; }
    say "install: $id: removed the dated backup $entry"
  done
}

# The program the app opens with (its CFBundleExecutable), which starts the
# app's Emacs on Zettel's init directory.
EMACS_STARTER_SOURCE="$THIS_DIR/../../src/launcher/EmacsStarter/starter.c"
EMACS_STARTER_NAME="zettel-starter"

# emacs_starter_current APP: 0 when APP opens with the starter built from this
# checkout's source, for this home.
emacs_starter_current() {
  local resources="$1/Contents/Resources"
  [ "$(cat "$resources/zettel-home" 2>/dev/null || true)" = "$ZETTEL_DIR" ] \
    && [ "$(cat "$resources/zettel-starter-source" 2>/dev/null || true)" = "$(sha256_of "$EMACS_STARTER_SOURCE")" ]
}

# add_emacs_starter APP ID: build the starter into APP and make APP open with it.
add_emacs_starter() {
  local app="$1" id="$2"
  cc -O2 -Wall -Wextra -Werror -o "$app/Contents/MacOS/$EMACS_STARTER_NAME" "$EMACS_STARTER_SOURCE" \
    || { err "install: $id: compiling $EMACS_STARTER_SOURCE into $app failed"; return 1; }
  mkdir -p "$app/Contents/Resources" \
    && printf '%s\n' "$ZETTEL_DIR" >"$app/Contents/Resources/zettel-home" \
    && sha256_of "$EMACS_STARTER_SOURCE" >"$app/Contents/Resources/zettel-starter-source" \
    || { err "install: $id: writing the starter's files into $app/Contents/Resources failed"; return 1; }
  plutil -replace CFBundleExecutable -string "$EMACS_STARTER_NAME" "$app/Contents/Info.plist" \
    || { err "install: $id: setting CFBundleExecutable to $EMACS_STARTER_NAME in $app/Contents/Info.plist failed"; return 1; }
}

# brand_zettel_emacs_app APP ID: give the app its own name, bundle identifier
# and starter, then sign it with the local identity (tools/lib/lib-signing.sh), so its
# signature, hence its permission grants, is the same at every rebuild.
brand_zettel_emacs_app() {
  local app="$1" id="$2" key identity
  for key in CFBundleName CFBundleDisplayName; do
    plutil -replace "$key" -string "$ZETTEL_EMACS_NAME" "$app/Contents/Info.plist" \
      || { err "install: $id: setting $key to $ZETTEL_EMACS_NAME in $app/Contents/Info.plist failed"; return 1; }
  done
  plutil -replace CFBundleIdentifier -string "$ZETTEL_EMACS_BUNDLE_ID" "$app/Contents/Info.plist" \
    || { err "install: $id: setting CFBundleIdentifier to $ZETTEL_EMACS_BUNDLE_ID in $app/Contents/Info.plist failed"; return 1; }
  add_emacs_starter "$app" "$id" || return 1
  identity="$(local_signing_identity "$MODULE_DIR")" \
    || { err "install: $id: no local signing identity to sign $app with; install the local-signing requirement first"; return 1; }
  # EMACS CARRIES THE APP'S IDENTIFIER, since it is the program that runs once
  # the starter has handed over, and macOS holds a permission grant against the
  # identifier and signer of the running program. It is signed on its own, and
  # the app is then sealed again around it.
  codesign --force --deep --sign "$identity" "$app" \
    && codesign --force --sign "$identity" --identifier "$ZETTEL_EMACS_BUNDLE_ID" "$app/Contents/MacOS/Emacs" \
    && codesign --force --sign "$identity" "$app" \
    || { err "install: $id: signing $app with the local identity failed"; return 1; }
}

# place_zettel_emacs_app FROM APP ID: copy the app FROM beside APP, brand the
# copy, and put it in APP's place, so APP is only ever a whole, signed app.
place_zettel_emacs_app() {
  local from="$1" app="$2" id="$3"
  rm -rf "$app.new"
  mkdir -p "$(dirname "$app")"
  cp -R "$from" "$app.new" || { err "install: $id: copying $from to $app.new failed"; return 1; }
  brand_zettel_emacs_app "$app.new" "$id" || { rm -rf "$app.new"; return 1; }
  rm -rf "$app" || { err "install: $id: removing the previous $app failed"; return 1; }
  mv "$app.new" "$app" || { err "install: $id: moving $app.new to $app failed"; return 1; }
}

# install_emacs_source ENTRY: build Emacs from the entry's source repository at
# its pinned revision, with the platform block's dependencies and configure
# arguments. Nothing installed is touched until the build has succeeded: on
# macOS the app it makes is named and signed as the canonical Zettel Emacs, then
# replaces install.source.darwin.app in place, and the dated backups of earlier
# installs are pruned (the old Emacs.app, not verifiably ours, is left and
# logged); on Linux `make install` installs into
# the configure prefix only once `make` has built everything.
#
# IT BUILDS IN A DIRECTORY OF ITS OWN under the temporary directory, never in
# Zettel's home: autoconf refuses a source path holding a space, which the
# macOS home has. The directory goes once the build is installed, and stays when
# a step fails, for its logs.
install_emacs_source() {
  local e="$1" id repo revision dir built jobs plat app
  field_into id "$e" .id
  plat="$THIS_PLATFORM"
  field_into repo "$e" .install.source.repo
  field_into revision "$e" .revision
  app="$(field "$e" ".install.source.$plat.app")"
  # check_emacs names the starter only once everything else about the app is
  # as pinned, so an app whose starter alone is old needs no build.
  if [ -n "$app" ] && [ "$EMACS_ONLY_STARTER" = 1 ]; then
    place_zettel_emacs_app "$app" "$app" "$id" || return 1
    say "install: $id: $app now opens with this checkout's starter; restart Emacs to run it"
    return 0
  fi
  install_source_deps "$e" "$id" || return 1
  local args=() a x
  while IFS= read -r a; do
    x="$(expand_placeholders "$a")" || return 1
    args+=("$x")
  done < <(printf '%s\n' "$e" | jq -r --arg p "$plat" '.install.source[$p].configure[]')
  dir="$(new_build_dir "$id" Emacs zettel-emacs)" || return 1
  git -C "$dir" init -q || { err "install: $id: git init in $dir failed"; return 1; }
  git -C "$dir" fetch -q --depth 1 "$repo" "$revision" || { err "install: $id: fetching $revision from $repo failed"; return 1; }
  git -C "$dir" checkout -q --force "$revision" || { err "install: $id: checking out $revision in $dir failed"; return 1; }
  jobs="$(getconf _NPROCESSORS_ONLN 2>/dev/null || echo 4)"
  (cd "$dir" && ./autogen.sh) || { err "install: $id: autogen.sh in $dir failed"; return 1; }
  (cd "$dir" && ./configure ${args[@]+"${args[@]}"}) || { err "install: $id: configure in $dir failed; config.log there says why"; return 1; }
  (cd "$dir" && make -j"$jobs") || { err "install: $id: make in $dir failed"; return 1; }
  (cd "$dir" && make install) || { err "install: $id: make install in $dir failed"; return 1; }
  if [ "$plat" != darwin ]; then
    rm -rf "$dir"
    say "install: $id: installed Emacs built from $revision into its configure prefix; restart Emacs to run it"
    return 0
  fi
  built="$dir/nextstep/Emacs.app"
  [ -d "$built" ] || { err "install: $id: the build made no $built"; return 1; }
  place_zettel_emacs_app "$built" "$app" "$id" || return 1
  rm -rf "$dir"
  prune_zettel_emacs_backups "$(dirname "$app")" "$id" || return 1
  if [ -e "$(dirname "$app")/Emacs.app" ] && [ "$(dirname "$app")/Emacs.app" != "$app" ]; then
    say "install: $id: left $(dirname "$app")/Emacs.app alone: it is not verifiably a previous zettel-emacs build"
  fi
  say "install: $id: installed $app, built from $revision; restart Emacs to run it"
}

install_env() { return 1; }

install_group() { return 1; }

install_app_permission() {
  local cmd permission
  cmd="$(permission_command "$1")"
  field_into permission "$1" .permission
  command -v "$cmd" >/dev/null 2>&1 || return 1
  # Asking is what makes macOS prompt, once; a refusal is the not-yet-allowed
  # state the re-check reports.
  "$cmd" "--request-$permission" >/dev/null 2>&1 \
    || say "install: macOS has not allowed $cmd its $permission permission; $(permission_fix "$permission")"
  return 0
}

install_playwright_browser() {
  local e="$1" dir
  dir="$(playwright_package_dir "$e")"
  # </dev/null: the install loop reads its entries from stdin, which neither
  # command may consume.
  "$MODULE_DIR/tools/build/ensure-deps.sh" "$dir" </dev/null &&
    (cd "$dir" && npx playwright-core install "$(field "$e" .browser)" </dev/null)
}

install_app_build() {
  local e="$1"
  # </dev/null: the install loop reads its entries from stdin, which a build
  # must never consume.
  "$(app_build_script "$e")" "$(app_path "$e")" </dev/null
}

install_location_permission() {
  local app
  app="$(app_path "$1")"
  [ -d "$app" ] || return 1
  # The helper's authorize verb is what makes macOS ask; it waits for the
  # owner's answer, so it is left running, and the re-check reports the
  # permission until it is given.
  open -n -g -a "$app" --args authorize --out "$(mktemp "${TMPDIR:-/tmp}/zettel-wifi-authorize.XXXXXX")" </dev/null >/dev/null 2>&1 \
    || say "install: $app could not ask for Location Services"
  return 0
}
# install_signing_identity: a self-signed certificate for code signing alone,
# with its key, imported into the login keychain with codesign allowed to use
# the key, so a build signs with it unprompted.
#
# The openssl is macOS's own, which every Mac has: it writes the identity in the
# form security reads, where Homebrew's needs a -legacy flag macOS's refuses.
# ZETTEL_KEYCHAIN_PASSWORD is the login keychain's password on a machine nobody
# sits at; without it security asks for the password itself.
install_signing_identity() {
  local name dir keychain rc=0 password=()
  field_into name "$1" .name
  dir="$(mktemp -d "${TMPDIR:-/tmp}/zettel-signing.XXXXXX")"
  keychain="$(security login-keychain </dev/null | tr -d ' "')"
  printf '[req]\ndistinguished_name=dn\nx509_extensions=ext\nprompt=no\n[dn]\nCN=%s\n[ext]\nbasicConstraints=critical,CA:false\nkeyUsage=critical,digitalSignature\nextendedKeyUsage=critical,codeSigning\n' "$name" >"$dir/cert.cnf"
  { "$SYSTEM_OPENSSL" req -x509 -newkey rsa:2048 -nodes -days 36500 -keyout "$dir/key.pem" -out "$dir/cert.pem" -config "$dir/cert.cnf" \
    && "$SYSTEM_OPENSSL" pkcs12 -export -name "$name" -inkey "$dir/key.pem" -in "$dir/cert.pem" -out "$dir/identity.p12" -passout pass:zettel \
    && security import "$dir/identity.p12" -k "$keychain" -P zettel -T /usr/bin/codesign; } </dev/null >"$dir/log" 2>&1 \
    || { err "install: the signing identity \"$name\" could not be made: $(tail -n 3 "$dir/log" | tr '\n' ' ')"; rc=1; }
  # The key carries the identity's name as its label (-name above), which is
  # how the partition list finds it.
  # THE KEY'S PARTITION LIST names the tools that may use it unprompted. An
  # import's -T alone leaves it unset, so macOS asked for the login keychain's
  # password at every codesign (2026-11-18). Setting it needs that password
  # once.
  if [ "$rc" = 0 ]; then
    [ -z "${ZETTEL_KEYCHAIN_PASSWORD:-}" ] || password=(-k "$ZETTEL_KEYCHAIN_PASSWORD")
    security set-key-partition-list -S apple-tool:,apple:,codesign: -s -l "$name" ${password[@]+"${password[@]}"} "$keychain" >/dev/null \
      || { say "install: the signing identity \"$name\" was made, but codesign could not be allowed to use its key unprompted"; rc=1; }
  fi
  rm -rf "$dir"
  return "$rc"
}

# A grant needs the user's password, which install never asks for.
install_sudo_grant() { return 1; }

# unlink_our_skill ENTRY: remove the entry's link from every skills directory.
# Only a link of ours comes out; a file or a foreign link is the user's.
unlink_our_skill() {
  local e="$1" src dir name
  field_into name "$e" .name
  src="$(link_source "$e")"
  while IFS= read -r dir; do
    if [ -L "$dir/$name" ] && { [ "$(readlink "$dir/$name")" = "$src" ] || [ ! -e "$dir/$name" ]; }; then
      rm -f "$dir/$name"
    fi
  done < <(skills_dirs)
}

install_skill_link() {
  local e="$1" src dir name
  field_into name "$e" .name
  if [ "$(field "$e" .retired)" = true ]; then
    unlink_our_skill "$e"
    return
  fi
  src="$(link_source "$e")"
  [ -n "$src" ] && [ -e "$src" ] || return 1
  while IFS= read -r dir; do
    mkdir -p "$dir"
    ln -sfn "$src" "$dir/$name"
  done < <(skills_dirs)
}

install_command_link() {
  local e="$1" src
  src="$(link_source "$e")"
  [ -n "$src" ] && [ -e "$src" ] || return 1
  mkdir -p "$BIN_DIR"
  ln -sfn "$src" "$BIN_DIR/$(field "$e" .name)"
}

install_git_hook() {
  local e="$1"
  hook_paths "$e"
  if [ -f "$HOOK_DEST" ] && ! is_managed_hook "$e" "$HOOK_DEST"; then return 1; fi
  mkdir -p "$(dirname "$HOOK_DEST")"
  cp "$HOOK_SRC" "$HOOK_DEST"
  chmod +x "$HOOK_DEST"
}

# write_service_definition ENTRY: the directories the service runs in, the
# files the entry ships beside its program, and its rendered definition, which
# the service manager loads next. install's step, and the daemon's
# (define-service, ensure-service).
write_service_definition() {
  local e="$1" dest from to
  dest="$(service_definition "$e")"
  # No service manager creates these, and the services bind sockets and open
  # their logs and databases in them.
  mkdir -p "$ZETTEL_DIR/bin" "$ZETTEL_DIR/log" "$ZETTEL_DIR/sock" "$ZETTEL_DIR/store" "$(dirname "$dest")"
  while IFS=$'\t' read -r from to; do
    [ -n "$from" ] || continue
    mkdir -p "$(dirname "$ZETTEL_DIR/$to")"
    module_file "$from" >"$ZETTEL_DIR/$to"
  done < <(service_files "$e")
  rendered_service "$e" >"$dest"
}

# cmd_define_service LABEL: write the definition of the service LABEL names,
# from its entry, without building or loading anything. The daemon's restart
# of a service runs it, so the service restarts on the definition its entry
# renders now (a service added since this machine's install is brought up by
# ensure-service instead, which also builds its program).
cmd_define_service() {
  local label="$1$LABEL_SUFFIX" e
  e="$(printf '%s\n' "$ENTRIES" | jq -c --arg l "$label" --arg p "$THIS_PLATFORM" '
    select(.kind == "service" and .label == $l)
    | select((.platforms == null) or (.platforms | index($p)))')"
  if [ -z "$e" ]; then
    err "define-service: no service entry on $THIS_PLATFORM is labelled $label"; return 1
  fi
  if ! entry_enabled "$e"; then
    err "define-service: $(field "$e" .id) is off: $(entry_features_off "$e")"; return 1
  fi
  write_service_definition "$e"
  say "define-service: wrote $(service_definition "$e")"
}

# cmd_ensure_holder ID: install the socket holder entry ID, the daemon's step
# when a probe of the holder's control socket finds no holder serving it (a
# holder added since this machine's install). It is install_socket_holder, so
# a holder whose definitions match its rendering is never reloaded.
cmd_ensure_holder() {
  local id="$1" e
  e="$(printf '%s\n' "$ENTRIES" | jq -c --arg id "$id" --arg p "$THIS_PLATFORM" '
    select(.kind == "socket_holder" and .id == $id)
    | select((.platforms == null) or (.platforms | index($p)))')"
  if [ -z "$e" ]; then
    err "ensure-holder: no socket_holder entry on $THIS_PLATFORM has the id $id"; return 1
  fi
  if ! entry_enabled "$e"; then
    err "ensure-holder: $(field "$e" .id) is off: $(entry_features_off "$e")"; return 1
  fi
  # A HOLDER ALREADY UP TO DATE AND LOADED IS LEFT ALONE: a reload is the one
  # moment its sockets close, and its probe failing is then the holder's own
  # failure, which the caller's take reports.
  check_socket_holder "$e"
  if [ "$STATUS" = ok ]; then
    say "ensure-holder: $(field "$e" .label) is already loaded; nothing was reloaded"
    return 0
  fi
  install_socket_holder "$e" || return 1
  say "ensure-holder: $(field "$e" .label) is loaded"
}

# cmd_ensure_service LABEL: bring up the service LABEL names from its entry,
# the daemon's step when its boot finds the service unloaded with no
# definition, or its installed binary absent (a service added since this
# machine's install, whose first deploy a daemon that predated it ran: the
# persistent-wifi service on 2026-11-26, which launchd then respawned at exit
# 127 every 10s). Its program is built when it is not installed, its
# definition is written, and it is loaded when the service manager does not
# hold it. A held service is never reloaded here: the caller decides restarts.
cmd_ensure_service() {
  local label="$1$LABEL_SUFFIX" e binary
  e="$(printf '%s\n' "$ENTRIES" | jq -c --arg l "$label" --arg p "$THIS_PLATFORM" '
    select(.kind == "service" and .label == $l)
    | select((.platforms == null) or (.platforms | index($p)))')"
  if [ -z "$e" ]; then
    err "ensure-service: no service entry on $THIS_PLATFORM is labelled $label"; return 1
  fi
  if ! entry_enabled "$e"; then
    err "ensure-service: $(field "$e" .id) is off: $(entry_features_off "$e")"; return 1
  fi
  # THE SERVICES ARE EVERY WORKSPACE'S: built and installed from the main
  # checkout only, as install_service is.
  if [ -z "$NAMED_HOME" ] && in_linked_worktree "$MODULE_DIR"; then
    err "ensure-service: $(field "$e" .id): not installed from the linked worktree $MODULE_DIR; the services every workspace shares are installed from the main checkout ($(module_main_worktree)) only"
    return 1
  fi
  if [ -n "$(field "$e" .command)" ]; then
    if ! find_program "$(field "$e" .command)" >/dev/null; then
      err "ensure-service: $(field "$e" .id): $(field "$e" .command) is not on PATH; install it first"; return 1
    fi
    say "ensure-service: $label runs $(field "$e" .command), which is on PATH; nothing was built"
  else
    binary="$ZETTEL_DIR/bin/$(field "$e" .binary)"
    if [ -e "$binary" ]; then
      say "ensure-service: $binary is installed; nothing was built"
    else
      mkdir -p "$ZETTEL_DIR/bin"
      build_frontend "$(field "$e" .build_target)" || { err "ensure-service: $(field "$e" .id): building $(field "$e" .build_target) failed"; return 1; }
      say "ensure-service: built $(field "$e" .build_target) into $binary"
    fi
  fi
  write_service_definition "$e"
  say "ensure-service: wrote $(service_definition "$e")"
  if service_held "$label"; then
    say "ensure-service: $label is already loaded; nothing was reloaded"
    return 0
  fi
  service_load "$label" || { err "ensure-service: $(field "$e" .id): $SERVICE_FAILED_STEP failed"; return 1; }
  say "ensure-service: $label is loaded"
}

# retire_services ENTRY: boot out and delete the definition of every service
# the entry's retires lists, the services this entry replaced, so a machine
# that installed one stops running it beside its replacement. The daemon's
# deploy retires the same labels (deploy.RetiredNotifierLabel).
retire_services() {
  local retired definition
  while IFS= read -r retired; do
    [ -n "$retired" ] || continue
    if service_held "$retired"; then
      service_stop "$retired" || { err "install: $(field "$1" .id): could not boot out the retired service $retired"; return 1; }
      say "install: $(field "$1" .id): booted out the retired service $retired"
    fi
    definition="$(service_definition_path "$retired")"
    if [ -e "$definition" ]; then
      rm -f "$definition" || { err "install: $(field "$1" .id): could not delete $definition"; return 1; }
      say "install: $(field "$1" .id): deleted the retired service's definition $definition"
    fi
  done < <(printf '%s\n' "$1" | jq -r '(.retires // [])[]')
}

install_service() {
  local e="$1" label dest
  field_into label "$e" .label
  dest="$(service_definition "$e")"
  # THE SERVICES ARE EVERY WORKSPACE'S (owner report, 2026-11-14): an install
  # run from a linked worktree rebuilt and restarted the store from that
  # worktree's source, which severed every session at once. They are installed
  # from the main checkout only.
  if [ -z "$NAMED_HOME" ] && in_linked_worktree "$MODULE_DIR"; then
    err "install: $(field "$e" .id): not installed from the linked worktree $MODULE_DIR; the services every workspace shares are installed from the main checkout ($(module_main_worktree)) only"
    return 1
  fi
  if [ -n "$(field "$e" .command)" ]; then
    if ! find_program "$(field "$e" .command)" >/dev/null; then
      err "install: $(field "$e" .id): $(field "$e" .command) is not on PATH; install it first"; return 1
    fi
  else
    mkdir -p "$ZETTEL_DIR/bin"
    build_frontend "$(field "$e" .build_target)"
  fi
  write_service_definition "$e"
  # The service manager reads the definition just written, keeps the service
  # at every login, and runs it now from that definition (lib-service.sh).
  service_load "$label" || { err "install: $(field "$e" .id): $SERVICE_FAILED_STEP failed"; return 1; }
  retire_services "$e"
}

# fetch_download ENTRY WORK: download and unzip the entry's archive into WORK,
# and check every pinned file's sha256 there. Nothing reaches the cache unless
# every file is the one the entry pins: a changed upstream copy is an entry to
# re-pin, never a file to install.
fetch_download() {
  local e="$1" work="$2" id url from to want have
  field_into id "$e" .id
  field_into url "$e" .url
  if ! curl -fsSL --retry 2 -o "$work/archive.zip" "$url"; then
    err "install: $id: downloading $url failed"; return 1
  fi
  if ! unzip -q "$work/archive.zip" -d "$work/unpacked"; then
    err "install: $id: $url is not a zip unzip can unpack"; return 1
  fi
  while IFS=$'\t' read -r from to want; do
    if [ ! -f "$work/unpacked/$from" ]; then
      err "install: $id: $url holds no $from; fix the entry's files"; return 1
    fi
    have="$(sha256_of "$work/unpacked/$from")"
    if [ "$have" != "$want" ]; then
      err "install: $id: $from from $url has sha256 $have, not the pinned $want; the upstream copy changed, so re-pin the entry"; return 1
    fi
  done < <(download_files "$e")
}

install_download() {
  local e="$1" dir work from to want rc=0
  dir="$(download_dir "$e")"
  work="$(mktemp -d "${TMPDIR:-/tmp}/zettel-download.XXXXXX")"
  if fetch_download "$e" "$work"; then
    mkdir -p "$dir"
    while IFS=$'\t' read -r from to want; do
      mv -f "$work/unpacked/$from" "$dir/$to"
    done < <(download_files "$e")
  else
    rc=1
  fi
  rm -rf "$work"
  return "$rc"
}

# ---------------------------------------------------------------------------
# Uninstall: only what this script itself put in place (links, hooks,
# services, downloads). Shared programs are never removed.
# ---------------------------------------------------------------------------

uninstall_entry() {
  local e="$1" kind dest src label uid dir from to want
  field_into kind "$e" .kind
  # What the default home's install keeps for the user is its own to remove.
  if left_to_default_home "$e"; then return 0; fi
  case "$kind" in
    skill_link)
      src="$(link_source "$e")"
      while IFS= read -r dir; do
        dest="$dir/$(field "$e" .name)"
        if [ -L "$dest" ] && [ -n "$src" ] && [ "$(readlink "$dest")" = "$src" ]; then
          rm -f "$dest"; say "uninstall: removed $dest"
        fi
      done < <(skills_dirs) ;;
    command_link)
      src="$(link_source "$e")"
      dest="$BIN_DIR/$(field "$e" .name)"
      if [ -L "$dest" ] && [ -n "$src" ] && [ "$(readlink "$dest")" = "$src" ]; then
        rm -f "$dest"; say "uninstall: removed $dest"
      fi ;;
    git_hook)
      hook_paths "$e"
      if [ -e "$HOOK_DEST" ] && [ "$HOOK_SRC" -ef "$HOOK_DEST" ]; then
        say "uninstall: $HOOK_DEST is the checked-in hook (core.hooksPath); left in place"
      elif [ -f "$HOOK_DEST" ] && is_managed_hook "$e" "$HOOK_DEST"; then
        rm -f "$HOOK_DEST"; say "uninstall: removed $HOOK_DEST"
      fi ;;
    service)
      field_into label "$e" .label
      dest="$(service_definition "$e")"
      if [ -f "$dest" ] || service_held "$label"; then
        if service_unload "$label"; then say "uninstall: stopped and unloaded $label"
        else err "uninstall: $SERVICE_FAILED_STEP failed"; fi
      fi
      if [ -f "$dest" ]; then rm -f "$dest"; say "uninstall: removed $dest"; fi
      service_forget || err "uninstall: $SERVICE_FAILED_STEP failed"
      if [ -n "$(field "$e" .binary)" ] && [ -f "$ZETTEL_DIR/bin/$(field "$e" .binary)" ]; then
        rm -f "$ZETTEL_DIR/bin/$(field "$e" .binary)"; say "uninstall: removed $ZETTEL_DIR/bin/$(field "$e" .binary)"
      fi
      while IFS=$'\t' read -r from to; do
        [ -n "$from" ] || continue
        if [ -f "$ZETTEL_DIR/$to" ]; then rm -f "$ZETTEL_DIR/$to"; say "uninstall: removed $ZETTEL_DIR/$to"; fi
      done < <(service_files "$e") ;;
    socket_holder)
      # A machine that never loaded it has nothing to unload.
      if service_held "$(field "$e" .label)" || holder_defined "$e"; then uninstall_socket_holder uninstall "$e"; fi ;;
    app_build)
      dest="$(app_path "$e")"
      if [ -d "$dest" ]; then rm -rf "$dest"; say "uninstall: removed $dest"; fi ;;
    sudo_grant)
      dest="$SUDOERS_DIR/$(field "$e" .file)"
      if [ -e "$dest" ]; then
        say "uninstall: $dest is root's; remove it with \`sudo rm $dest\`"
      fi ;;
    emacs_packages)
      # With what Emacs kept beside them. The user's own configuration, in the
      # home's config directory, stays.
      if [ -L "$ZETTEL_DIR/checkout" ]; then rm -f "$ZETTEL_DIR/checkout"; say "uninstall: removed $ZETTEL_DIR/checkout"; fi
      if [ -d "$ZETTEL_DIR/emacs" ]; then rm -rf "$ZETTEL_DIR/emacs"; say "uninstall: removed $ZETTEL_DIR/emacs"; fi ;;
    env_file)
      if [ -f "$STATE_DIR/env" ]; then rm -f "$STATE_DIR/env"; say "uninstall: removed $STATE_DIR/env"; fi ;;
    download)
      dir="$(download_dir "$e")"
      while IFS=$'\t' read -r from to want; do
        if [ -f "$dir/$to" ]; then rm -f "$dir/$to"; say "uninstall: removed $dir/$to"; fi
      done < <(download_files "$e")
      if [ -d "$dir" ]; then rmdir "$dir" 2>/dev/null || true; fi ;;
  esac
}

# ---------------------------------------------------------------------------
# Selection and the verbs.
# ---------------------------------------------------------------------------

PROFILE=all
JSON=0
# ONLY is the one entry check and install act on, by id; empty is every entry.
ONLY=""

# only_is_an_entry: the entry --only names must be one this platform selects,
# so a misspelt id never reads as nothing to do.
only_is_an_entry() {
  [ -n "$ONLY" ] || return 0
  select_entries "$PROFILE"
  [ "${#SELECTED[@]}" -gt 0 ] || die_usage "--only names $ONLY, which is no entry of the $PROFILE profile on $THIS_PLATFORM"
}

# select_entries PROFILE: leave every loaded entry for this platform and PROFILE,
# and of them the one --only names, in SELECTED.
SELECTED=()
select_entries() {
  local i profile id
  SELECTED=()
  for i in "${!FIELD_JSON[@]}"; do
    [ "${FIELD_HERE[$i]}" = here ] || continue
    field_into profile "${FIELD_JSON[$i]}" .profile
    field_into id "${FIELD_JSON[$i]}" .id
    [ "$1" = all ] || [ "$profile" = "$1" ] || continue
    [ -z "$ONLY" ] || [ "$id" = "$ONLY" ] || continue
    SELECTED+=("${FIELD_JSON[$i]}")
  done
}

# report ENTRY: one line (or one JSON object) for the entry's checked status.
# A run's JSON is written whole at its end (print_reports), from what is kept
# here: four values an entry.
REPORTS=()
report() {
  local e="$1" id optional why status
  if [ "$JSON" -eq 1 ]; then
    REPORTS+=("$e" "$STATUS" "$DETAIL" "$FIX")
    return
  fi
  field_into id "$e" .id
  if [ "$STATUS" = ok ]; then
    say "ok          $id: $DETAIL"
    return
  fi
  field_into optional "$e" .optional
  field_into why "$e" .why
  if [ "$optional" = true ]; then
    say "optional    $id ($STATUS): $DETAIL; $why. To add it: $FIX"
  else
    printf -v status '%-11s' "$STATUS"
    say "$status $id: $DETAIL. $why. Fix: $FIX"
  fi
}

# print_reports: every kept report as one JSON list. The values reach jq as
# arguments, each behind an "=" so that none reads as an option. Never as its raw
# input: jq decodes that a few KB at a time, and a character across two reads
# comes out as U+FFFD.
print_reports() {
  if [ "${#REPORTS[@]}" -eq 0 ]; then printf '[]\n'; return; fi
  jq -n '[$ARGS.positional[] | .[1:]] as $v
    | [range(0; $v | length; 4) as $i | $v[$i + 1] as $s
      | $v[$i] | fromjson
      | {id, kind, system: ._system, profile, optional: (.optional // false), why, status: $s, detail: $v[$i + 2], fix: (if $s == "ok" then "" else $v[$i + 3] end)}]' --args "${REPORTS[@]/#/=}"
}

# required_failed ENTRY: 0 when the entry is required and not ok.
required_failed() {
  local optional
  [ "$STATUS" != ok ] || return 1
  field_into optional "$1" .optional
  [ "$optional" != true ]
}

cmd_check() {
  local e unmet=0
  select_entries "$PROFILE"
  # Nothing a check runs may wait on the user's terminal.
  for e in ${SELECTED[@]+"${SELECTED[@]}"}; do
    check_entry "$e"
    report "$e"
    if required_failed "$e"; then unmet=$((unmet + 1)); fi
  done </dev/null
  if [ "$JSON" -eq 1 ]; then print_reports; fi
  [ "$unmet" -eq 0 ]
}

cmd_install() {
  local e unmet=0 kind install
  # An installer that reads its standard input gets the user's, never the entries
  # still to come, which are in SELECTED.
  select_entries "$PROFILE"
  for e in ${SELECTED[@]+"${SELECTED[@]}"}; do
    check_entry "$e"
    # Only a missing or outdated entry is installed: needs-user is the user's
    # to supply (a value, a file of theirs in the way), and failed is a broken
    # entry, which install must never paper over.
    if [ "$STATUS" = missing ] || [ "$STATUS" = outdated ]; then
      field_into kind "$e" .kind
      say "install: $(field "$e" .id) is $STATUS ($DETAIL); installing"
      if entry_enabled "$e"; then install="install_$kind"; else install=install_off; fi
      if "$install" "$e"; then
        check_entry "$e"
      else
        say "install: $(field "$e" .id) was not installed; it needs you: $FIX"
      fi
    fi
    report "$e"
    if required_failed "$e"; then
      unmet=$((unmet + 1))
      err "install: $(field "$e" .id) is $STATUS after install: $DETAIL"
    fi
  done
  if [ "$unmet" -gt 0 ]; then
    err "install: $unmet required entr(y/ies) still unmet; each line above says why"
    return 1
  fi
  say "install: every required entry is met"
}

# cmd_uninstall: the socket holders go last, once no service stands on them.
cmd_uninstall() {
  local e kind holders=() failed=0
  select_entries all
  for e in ${SELECTED[@]+"${SELECTED[@]}"}; do
    field_into kind "$e" .kind
    if [ "$kind" = socket_holder ]; then holders+=("$e"); continue; fi
    uninstall_entry "$e" || failed=1
  done
  for e in ${holders[@]+"${holders[@]}"}; do uninstall_entry "$e" || failed=1; done
  [ "$failed" -eq 0 ] || return 1
  [ -n "$NAMED_HOME" ] || purge_legacy_hook_entries
  say "uninstall: done"
}

cmd_list() {
  printf '%s\n' "$ENTRIES" | jq -r --arg p "$THIS_PLATFORM" --arg profile "$PROFILE" \
    'select((.platforms == null) or (.platforms | index($p))) | select($profile == "all" or .profile == $profile)
      | "\(.id)\t\(._system)\t\(.profile)\t\(.kind)\t\(.why)"'
}

# ---------------------------------------------------------------------------
# purge-legacy-hooks: remove this module's pre-cutover Claude Code hook
# entries from every config dir's settings.json, and the orphaned scripts.
#
# Before the sentinel cutover this module registered one hook entry per
# notify script in the user's settings.json. The cutover deleted the scripts
# and the registrar, but not what they wrote, so the remover lives on. An
# entry is ours ONLY when its command's basename is in the table below AND
# its path runs through a `hooks/` dir; every other key round-trips untouched.
# ---------------------------------------------------------------------------

LEGACY_HOOK_SCRIPTS=(
  "permission-notify.sh"
  "permission-request-notify.sh"
  "prompt-submit-notify.sh"
  "session-start-notify.sh"
  "stop-failure-notify.sh"
  "stop-notify.sh"
  "subagent-start-notify.sh"
  "subagent-stop-notify.sh"
)

_legacy_hook_settings_files() {
  local dir
  for dir in "$HOME/.claude" "$HOME"/.claude-*; do
    [ -d "$dir" ] || continue
    [ -f "$dir/settings.json" ] || continue
    echo "$dir/settings.json"
  done
}

# shellcheck disable=SC2016 # a jq program: its $names is jq's, never the shell's
_LEGACY_HOOK_JQ_PRUNE='
def ours($names):
  (. // "") as $cmd
  | ($cmd | split("/") | last) as $base
  | (($names | index($base)) != null) and ($cmd | test("/hooks/"));
if has("hooks") and (.hooks | type) == "object" then
  .hooks |= (
    with_entries(
      .value |= (
        map(if has("hooks") and (.hooks | type) == "array"
            then .hooks |= map(select((.command | ours($names)) | not))
            else . end)
        | map(select(((.hooks // []) | length) > 0))
      )
    )
    | with_entries(select((.value | length) > 0))
  )
else . end'

# shellcheck disable=SC2016 # a jq program: its $names is jq's, never the shell's
_LEGACY_HOOK_JQ_LIST='
def ours($names):
  (. // "") as $cmd
  | ($cmd | split("/") | last) as $base
  | (($names | index($base)) != null) and ($cmd | test("/hooks/"));
(.hooks // {}) | to_entries[] | .key as $event
| .value[]? | .hooks[]?
| select(.command | ours($names))
| "\($event)\t\(.command)"'

purge_legacy_hook_entries() {
  say "purge-hooks: removing this module's pre-cutover settings.json hook entries"
  local names_json settings removed backup tmp total=0
  names_json="$(printf '%s\n' "${LEGACY_HOOK_SCRIPTS[@]}" | jq -R . | jq -s .)"
  while IFS= read -r settings; do
    [ -n "$settings" ] || continue
    if ! jq -e . "$settings" >/dev/null 2>&1; then
      err "purge-hooks: $settings is not valid JSON; left untouched"
      return 1
    fi
    removed="$(jq -r --argjson names "$names_json" "$_LEGACY_HOOK_JQ_LIST" "$settings")"
    if [ -z "$removed" ]; then
      say "purge-hooks: $settings: no legacy entries"
      continue
    fi
    backup="$settings.pre-purge-$(date +%Y%m%d-%H%M%S)"
    cp "$settings" "$backup"
    tmp="$settings.purge-tmp-$$"
    jq --indent 2 --argjson names "$names_json" "$_LEGACY_HOOK_JQ_PRUNE" "$settings" >"$tmp"
    mv "$tmp" "$settings"
    say "purge-hooks: $settings: backed up to $backup"
    printf '%s\n' "$removed" | while IFS= read -r line; do say "purge-hooks:   removed: $line"; done
    total=$((total + $(printf '%s\n' "$removed" | wc -l | tr -d ' ')))
  done < <(_legacy_hook_settings_files)
  # The scripts go only after the entries invoking them, so no registered hook
  # ever points at a deleted file.
  local dir script
  for dir in "$HOME/.claude" "$HOME"/.claude-*; do
    [ -d "$dir/hooks" ] || continue
    for script in "${LEGACY_HOOK_SCRIPTS[@]}"; do
      if [ -f "$dir/hooks/$script" ]; then
        rm -f "$dir/hooks/$script"
        say "purge-hooks: removed orphaned script $dir/hooks/$script"
      fi
    done
  done
  say "purge-hooks: done, $total entr(y/ies) removed"
}

# ---------------------------------------------------------------------------
# Dispatch.
# ---------------------------------------------------------------------------

main() {
  [ "$#" -ge 1 ] || die_usage "no verb given"
  local verb="$1" label=""
  shift
  if [ "$verb" = define-service ]; then
    [ "$#" -ge 1 ] || die_usage "define-service needs a service label"
    label="$1"
    shift
  fi
  if [ "$verb" = ensure-holder ]; then
    [ "$#" -ge 1 ] || die_usage "ensure-holder needs a socket holder's id"
    label="$1"
    shift
  fi
  if [ "$verb" = ensure-service ]; then
    [ "$#" -ge 1 ] || die_usage "ensure-service needs a service label"
    label="$1"
    shift
  fi
  while [ "$#" -gt 0 ]; do
    case "$1" in
      --profile)
        [ "$#" -ge 2 ] || die_usage "--profile needs run, dev or all"
        case "$2" in run|dev|all) PROFILE="$2" ;; *) die_usage "--profile must be run, dev or all, not $2" ;; esac
        shift 2 ;;
      --only)
        [ "$#" -ge 2 ] || die_usage "--only needs the id of an entry"
        case "$verb" in check|install) ONLY="$2" ;; *) die_usage "--only is for check and install" ;; esac
        shift 2 ;;
      --json) JSON=1; shift ;;
      -h|--help) usage; exit 0 ;;
      *) die_usage "unknown argument: $1" ;;
    esac
  done
  case "$verb" in
    check|install|uninstall|list|define-service|ensure-holder|ensure-service) resolve_package_manager ;;
  esac
  case "$verb" in
    check) load_manifests; prepare_entries; cmd_check ;;
    install) [ "$JSON" -eq 0 ] || die_usage "--json is for check"; load_manifests; prepare_entries; cmd_install ;;
    uninstall) load_manifests; prepare_entries; cmd_uninstall ;;
    list) load_manifests; cmd_list ;;
    define-service) load_manifests; prepare_entries; cmd_define_service "$label" ;;
    ensure-holder) load_manifests; prepare_entries; cmd_ensure_holder "$label" ;;
    ensure-service) load_manifests; prepare_entries; cmd_ensure_service "$label" ;;
    purge-legacy-hooks) command -v jq >/dev/null 2>&1 || { err "purge-hooks: jq is not installed; settings.json is never edited without it"; exit 2; }; purge_legacy_hook_entries ;;
    help|-h|--help) usage ;;
    *) die_usage "unknown verb: $verb" ;;
  esac
}

if [ "${REQUIREMENTS_SH_LIB:-}" != 1 ]; then
  main "$@"
fi
