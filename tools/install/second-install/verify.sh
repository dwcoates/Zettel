#!/usr/bin/env bash
# verify.sh: run this checkout's commit as a second install, in a home of its
# own beside the running one, prove it serves, and take it down again. The
# running install is never touched, so a build that does not come up costs
# nothing.
#
#   verify.sh [--keep] [--config DIR]
#     --keep        leave the second install standing on failure
#     --config DIR  run it with the user's own Emacs configuration in DIR (what
#                   `config` under Zettel's home holds), and fail on an error in it
#
# It runs from a clone of its own inside that home: a daemon registers the
# repository it was built from, and a worktree of the running install's
# repository would lead it to the running install's main checkout.
#
# The second install calls no model (the fake vendor answers), signs in to
# nothing (its Claude config root is empty). Its Wi-Fi keeper only stands by:
# this script holds the machine for as long as it runs, whatever build the
# running install's keeper is (src/services/wifi/internal/persistentwifi/onekeeper.go).
set -euo pipefail

# Here-documents and here-strings go to regular files, never to a pipe whose
# write can hang before its reader starts (AGENTS.md, the shell pipe rules).
BASH_COMPAT=50
KEEP=
CONFIG=
while [ $# -gt 0 ]; do
    case "$1" in
        --keep) KEEP=1; shift ;;
        --config) CONFIG="$(cd "${2:?--config needs a directory}" && pwd -P)"; shift 2 ;;
        *) echo "verify.sh: unknown argument: $1" >&2; exit 2 ;;
    esac
done
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)"
# shellcheck source=lib.sh
. "$HERE/lib.sh"
# The names a session of the running install exports are not this one's, but the
# signing identity is the machine's.
while IFS= read -r name; do unset "$name"; done < <(compgen -e | grep -E '^(ZETTEL_|CLAUDE|MULTI_REPO_|DOOM|EMACSDIR)' | grep -vx ZETTEL_SIGNING_IDENTITY)
# IN THE TEMPORARY DIRECTORY, the one place a run on the fake vendor may keep
# metrics (src/daemon/cmd/zettel refuses any other). Its name holds a space, as
# the real home's path does, and is short, for a socket's path is limited.
CHECK_HOME="${TMPDIR%/}/Zettel 2"
export ZETTEL_HOME="$CHECK_HOME"
export ZETTEL_FORBID_VENDOR_CALLS=1
# A daemon registers a repository in the temporary directory only when told its
# test run stands there (src/shared/tempdirs).
export ZETTEL_TEMPORARY_REGISTRATION_TEST_ROOT="$CHECK_HOME"
export ZETTEL_DEFAULT_CONFIG_DIR="$CHECK_HOME/check/claude"
export CLAUDE_CONFIG_DIR="$ZETTEL_DEFAULT_CONFIG_DIR"
REPO="$CHECK_HOME/check/zettel"
CHECK_MODULE="$REPO"
INSTALLED_PACKAGES="$(ZETTEL_HOME="" zettel_home)/emacs/packages"
SUFFIX="$(zettel_label_suffix)"
[ -n "$SUFFIX" ] || die "$CHECK_HOME has no suffix of its own; it would be the running install"
CHECK_APP="$CHECK_HOME/Applications/Zettel Emacs.app"
CHECK_CLIENT="$CHECK_APP/Contents/MacOS/bin/emacsclient"
CHECK_ZETTEL="$CHECK_MODULE/src/daemon/bin/zettel"

check_eval() { "$CHECK_CLIENT" -s "server$SUFFIX" --eval "$1"; }
# Every process of the second install names its home in its command: its
# programs, its Emacs and its scripts all stand there.
check_pids() { ps -axo pid=,command= | CHECK_HOME="$CHECK_HOME" awk -v self="$$" 'index($0, ENVIRON["CHECK_HOME"]) && $1 != self { print $1 }'; }
check_labels() { installed_labels | grep -F "$SUFFIX" || true; }

# stop_all: one pass over what still stands, and whether nothing did. Passes
# repeat because a script the daemon started may still be bringing a service up.
stop_all() {
    local label pids
    pids="$(check_pids)"
    # shellcheck disable=SC2086
    [ -z "$pids" ] || kill -TERM $pids 2>/dev/null || true
    while IFS= read -r label; do
        [ -n "$label" ] || continue
        ! service_held "$label" || service_stop "$label" || say "launchd did not let go of $label"
        rm "$(service_definition_path "$label")"
    done < <(printf '%s\n' "$(check_labels)")
    [ -z "$pids" ] && [ -z "$(check_labels)" ]
}
take_down() {
    check_eval '(let ((kill-emacs-query-functions nil) (confirm-kill-emacs nil)) (kill-emacs))' >/dev/null 2>&1 || true
    if ! wait_until 30 "the second install stopped" stop_all; then
        say "still running: $(check_pids | tr '\n' ' ')"
        return 1
    fi
    rm -rf "$CHECK_HOME"
}
ended() {
    [ "$1" -eq 0 ] && return 0
    if [ -n "$KEEP" ]; then
        say "FAILED with status $1; the second install is left standing in $CHECK_HOME"
    else
        mkdir -p "$HOME/Library/Logs"
        rm -rf "$HOME/Library/Logs/zettel-check"
        cp -R "$CHECK_HOME/state/logs" "$HOME/Library/Logs/zettel-check" 2>/dev/null || true
        take_down || say "the second install could not be taken down"
        say "FAILED with status $1; its logs are in ~/Library/Logs/zettel-check"
    fi
}

SOURCE="${HERE_MODULE%}"
COMMIT="$(git -C "$SOURCE" rev-parse HEAD)"
[ -z "$(git -C "$SOURCE" status --porcelain --untracked-files=no)" ] || die "$SOURCE has uncommitted changes, which a clone would not hold"
[ ! -e "$CHECK_HOME" ] || die "$CHECK_HOME exists; a check is running, or one was left standing"
[ -z "$(check_labels)" ] || die "services of a second install are still defined"
trap 'ended "$?"' EXIT
# The descriptor is this shell's, so the kernel lets go of it at any exit; perl
# takes the lock on it, since macOS has no flock program.
exec 9<"$HOME"
perl -e 'use Fcntl ":flock"; open(my $d, "<&=", 9) or die $!; flock($d, LOCK_EX | LOCK_NB) or $!{EWOULDBLOCK} or die $!'

# ---- 1. build it ----
mkdir -p "$CHECK_HOME/Applications" "$ZETTEL_DEFAULT_CONFIG_DIR"
[ -z "$CONFIG" ] || ln -s "$CONFIG" "$CHECK_HOME/config"
cp -c -R "$EMACS_APP" "$CHECK_HOME/Applications/"
# The running install's Emacs packages are cloned only to spare the downloads:
# the installer below brings each to this commit's pin. With none installed yet,
# it fetches everything.
if [ -d "$INSTALLED_PACKAGES" ]; then
    mkdir -p "$CHECK_HOME/emacs"
    cp -c -R "$INSTALLED_PACKAGES" "$CHECK_HOME/emacs/packages"
fi
# The shell its environment is read from: this run's own environment, without
# what the user's profile sets for the running install.
export -p >"$CHECK_HOME/check/environment.sh"
cat >"$CHECK_HOME/check/shell" <<'EOF'
#!/bin/bash
. "$(dirname "$0")/environment.sh"
exec /bin/bash -c "$4"
EOF
chmod +x "$CHECK_HOME/check/shell"
git clone -q --shared "$SOURCE" "$REPO"
git -C "$REPO" remote remove origin
git -C "$REPO" checkout -q -B master "$COMMIT"
# Its Emacs opens with its own starter, on packages of its own. The two installs
# and the build touch nothing of each other's, so they run at once.
install_one() { "$CHECK_MODULE/tools/install/requirements.sh" install --only "$1" >"$CHECK_HOME/check/$1.log" 2>&1; }
(install_one emacs && install_one emacs-packages && SHELL="$CHECK_HOME/check/shell" install_one shell-environment) &
EDITOR_PID=$!
"$CHECK_MODULE/tools/build/build-frontend.sh" >"$CHECK_HOME/check/build.log" 2>&1 || { tail -20 "$CHECK_HOME/check/build.log"; die "the build failed"; }
wait "$EDITOR_PID" || { tail -n 20 "$CHECK_HOME"/check/{emacs,emacs-packages,shell-environment}.log; die "Emacs or its packages did not install"; }
say "built"

# ---- 2. start it, hidden ----
app_env=()
for name in ZETTEL_HOME ZETTEL_FORBID_VENDOR_CALLS ZETTEL_TEMPORARY_REGISTRATION_TEST_ROOT ZETTEL_DEFAULT_CONFIG_DIR CLAUDE_CONFIG_DIR; do
    app_env+=(--env "$name=${!name}")
done
open -gjn -a "$CHECK_APP" "${app_env[@]}"
serving() { ask "$CHECK_ZETTEL" workspace list >/dev/null 2>&1; }
# A refused launch is final, so it ends the wait at once.
launch_failed() { grep -hsE 'elisp\.daemon\.(launch-failed|exited)' "$CHECK_HOME/state/logs/emacs.central.warn.log"; }
served_or_failed() { launch_failed >/dev/null || serving; }
wait_until 240 "the second install's daemon answered" served_or_failed || die "the second install's daemon did not serve within 240s"
! launch_failed | cut -c1-1500 || die "the second install's daemon did not start"
broken="$(check_eval "(mapconcat (lambda (f) (format \"%s: %S\" (car f) (cdr f))) zettel-user-config-errors \"; \")")"
[ "$broken" = '""' ] || die "the configuration in $CONFIG has errors: $broken"

# ---- 3. one turn, end to end ----
# A workspace of its own: a worktree, a session and a turn, which Emacs shows.
(cd "$REPO" && ask "$CHECK_ZETTEL" workspace create -repository here -relationship child -parent here \
    -context fresh -name check -prompt hello -as-user >/dev/null) || die "the second install did not create a workspace"
turn_ended() { [ "$(ask "$CHECK_ZETTEL" workspace list | jq -r 'select(.name == "check") | .roster.status.arm')" = "done" ]; }
wait_until 90 "a new workspace's turn ended" turn_ended || die "the new workspace's turn did not end within 90s"
[ "$(check_eval '(length (zettel-workspace--live-ws-names))')" -ge 2 ] || die "the second Emacs does not show the new workspace"

# ---- 4. nothing went wrong that a service left out does not explain ----
# The services come up one by one after the daemon serves, so a record naming
# the socket of one still to come, or the metrics store, is no fault of the
# build. Nor is the fake vendor's refusal, nor a dictionary the installer brings.
faults="$(cat "$CHECK_HOME"/state/logs/*.warn.log | jq -r --arg home "$CHECK_HOME" '
    select(.level == "error" or .level == "warn") | (tostring) as $all
    | select(($all | test("dial unix [^:]*/sock/[a-z-]+\\.sock: connect: no such file") or contains("/metrics/store.json: no such file")
              or contains("guard_refused") or contains("elisp.spell.enable")) | not)
    | "\(.runtime) \(.operation): \(.message)"' | cut -c1-600)"
[ -z "$faults" ] || { printf '%s\n' "$faults"; die "the second install logged faults"; }

take_down || die "the second install could not be taken down"
say "VERIFIED: this commit builds, starts and runs a turn beside the running install"
