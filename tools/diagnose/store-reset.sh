#!/usr/bin/env bash
# store-reset.sh -- discard the record store's database and bring the pair back up.
#
# DURING DEVELOPMENT THE STORE NEEDS NO RETENTION (owner ruling 2026-09-13). THIS
# LOSES RECORDS: the sidecar re-reads the vendor's transcripts from offset zero
# once its cursors are gone, but the live stream's rows, and any conversation whose
# transcript the vendor has purged, exist nowhere else. Still, the answer to a
# store that has grown past what its host wants to carry is to throw the file
# away, not to prune it -- exactly the reasoning `internal/db`'s "nuked, never
# migrated" already applies to a superseded schema. A database the store set
# aside (events.db.set-aside-*) is left; delete those by hand.
#
# WHY THE SIDECAR IS STOPPED FIRST AND STARTED LAST. The sidecar's reader
# positions live in `cursor`, IN THIS DATABASE. A sidecar left running across
# the unlink keeps writing into a deleted inode and holds cursors for a file
# that no longer exists, so its next successful batch would advance positions
# against a database that never saw the records they claim. Stopping it first
# and starting it after the store is serving is the same recorded safe order
# the daemon's deploy (src/daemon/internal/deploy) uses (store strictly before
# sidecar, with a wait on the socket in between); a simultaneous bounce once
# cost a silent full re-read.
#
# WHY THE OPT-IN ENVIRONMENT VARIABLE. This deletes every stored record on the
# host, and the sidecar's re-read of the owner's whole corpus afterwards is
# hours of work. A flag alone is too easy to reach by tab-completion or by
# copying a line out of a document, so the intent is stated twice: the script
# must be asked, and the environment must say ZETTEL_STORE_RESET=1.

set -euo pipefail

# Here-documents and here-strings go to regular files, never to a pipe whose
# write can hang before its reader starts (AGENTS.md, the shell pipe rules).
BASH_COMPAT=50

log()  { echo "[store-reset] $*"; }
die()  { echo "[store-reset] $*" >&2; exit 1; }

usage() {
    cat <<'EOF'
Usage:
  ZETTEL_STORE_RESET=1 tools/diagnose/store-reset.sh [--keep-down]

Stops the sidecar and the store, removes events.db, its -wal/-shm siblings
and the copies a rewrite of it keeps, then starts the store, waits for its socket, and starts the
sidecar.

  --keep-down   remove the database but leave both services stopped

Refuses unless ZETTEL_STORE_RESET=1 is set in the environment.

Honored environment:
  ZETTEL_STORE_RESET   must be exactly 1, or the script refuses
  ZETTEL_HOME          locates the store directory (default: Zettel's home)
  ZETTEL_LAUNCHCTL     launchctl to drive on macOS (default: the one on PATH)
  ZETTEL_SYSTEMCTL     systemctl to drive on Linux (default: the one on PATH)
  ZETTEL_LAUNCH_AGENTS_DIR  where the installed plists live
                           (default ~/Library/LaunchAgents)
  ZETTEL_SYSTEMD_USER_DIR   where the installed units live
                           (default ~/.config/systemd/user)
  ZETTEL_STORE_SOCK_MAX  seconds to wait for the socket (default 180)
EOF
}

KEEP_DOWN=0
while [ $# -gt 0 ]; do
    case "$1" in
        --keep-down) KEEP_DOWN=1 ;;
        -h|--help)   usage; exit 0 ;;
        *) echo "[store-reset] unknown argument: $1" >&2; usage >&2; exit 2 ;;
    esac
    shift
done

# THE GUARD IS AN EXACT MATCH, not "non-empty". `ZETTEL_STORE_RESET=0` and
# `ZETTEL_STORE_RESET=no` are somebody saying no in the only two spellings
# they are likely to reach for, and a truthiness test would read both as yes.
if [ "${ZETTEL_STORE_RESET:-}" != "1" ]; then
    die "refusing: this deletes every stored record. Re-run with ZETTEL_STORE_RESET=1 to confirm."
fi

# shellcheck source=../lib/lib-home.sh
. "$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)/../lib/lib-home.sh"
ZETTEL_DIR="$(zettel_home)"
STORE_DIR="$ZETTEL_DIR/store"
STORE_DB="$STORE_DIR/events.db"
STORE_SOCK="$ZETTEL_DIR/sock/store.sock"
LABEL_SUFFIX="$(zettel_label_suffix)"
STORE_LABEL="com.zettel.shim-store$LABEL_SUFFIX"
SIDECAR_LABEL="com.zettel.shim-claude-sidecar$LABEL_SUFFIX"
SOCK_MAX="${ZETTEL_STORE_SOCK_MAX:-180}"

# THE SERVICE MANAGER IS DRIVEN THROUGH lib-service.sh: launchd on macOS,
# `systemd --user' on Linux, each overridable (ZETTEL_LAUNCHCTL,
# ZETTEL_SYSTEMCTL) so the hermetic harness substitutes its stub: reaching
# the LIVE service manager from a test run is exactly what must never happen.
# shellcheck source=../lib/lib-service.sh
. "$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)/../lib/lib-service.sh"
# shellcheck source=../lib/lib-poll.sh
. "$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)/../lib/lib-poll.sh"
SERVICE_PLATFORM="$(service_host_platform)" || die "this host has no service manager the reset drives"

# STOP MEANS STOPPED. Both services are kept alive, so on macOS launchd
# relaunches the process the instant it exits: a `launchctl kill` -- even
# SIGKILL -- is answered by a new pid within a second, and a poll for "launchd
# reports no pid" can never succeed. That is not a hypothetical; it is what this
# script did three times on 2026-09-13, timing out at 180s per service having
# stopped nothing. So the stop takes the service out of the manager's hands
# (service_stop: a `bootout', or systemd's own stop), and the poll asks the
# question that stop can answer -- does the manager still hold the label.
service_let_go() { ! service_held "$1"; } # LABEL
stop_service() { # LABEL
    local label="$1" pid
    if ! service_held "$label"; then
        log "$label: already stopped"
        return 0
    fi
    pid="$(service_pid "$label")"
    log "$label: stopping (pid ${pid:-none})..."
    service_stop "$label" || true
    poll_until "$SOCK_MAX" service_let_go "$label" ||
        die "$label did not exit within ${SOCK_MAX}s; nothing was removed and no service was restarted"
    log "$label: stopped"
}

# A STOPPED SERVICE COMES BACK FROM ITS INSTALLED DEFINITION (service_start: a
# bootstrap of its plist, which runs it, or systemd's start).
start_service() { # LABEL
    log "$1: starting from $(service_definition_path "$1")..."
    service_start "$1"
}

# store_sock_up answers whether the store's socket is there, and ends the reset
# when the store that would bind it has died since BEGAN.
store_sock_up() { # BEGAN
    [ ! -S "$STORE_SOCK" ] || return 0
    [ -n "$(service_pid "$STORE_LABEL")" ] ||
        die "the store died before $STORE_SOCK appeared ($((SECONDS - $1))s after start). The sidecar was NOT started."
    return 1
}

wait_for_store_sock() {
    poll_until "$SOCK_MAX" store_sock_up "$SECONDS" ||
        die "$STORE_SOCK did not appear within the ${SOCK_MAX}s upper bound. The sidecar was NOT started."
    log "store: socket up ($STORE_SOCK)"
}

# A DIRECTORY AT THE DATABASE PATH IS REPORTED, NEVER REMOVED -- the same guard
# `db.Open` applies before it unlinks anything, and for the same reason:
# deleting whatever happens to sit at a path is how a tool destroys somebody
# else's data. An ABSENT database is not an error; the reset's postcondition is
# "no database here", and it already holds.
if [ -e "$STORE_DB" ] && [ ! -f "$STORE_DB" ]; then
    die "$STORE_DB exists and is not a regular file; refusing to remove it"
fi

# THE DEFINITIONS ARE CHECKED BEFORE ANYTHING IS STOPPED. A stop with no
# definition to start back from would leave the host with no store and no
# sidecar and no way for this script to return them, so a missing file is a
# refusal taken while everything is still running and nothing has been removed.
if [ "$KEEP_DOWN" -eq 0 ]; then
    for label in "$STORE_LABEL" "$SIDECAR_LABEL"; do
        definition="$(service_definition_path "$label")"
        [ -f "$definition" ] || die "$definition is missing; this reset stops the services and needs their definitions to bring them back. Nothing was stopped and nothing was removed. Re-run bin/zettel-install to reinstall them."
    done
fi

# The sidecar goes down first (its cursors live in the file), then the store.
stop_service "$SIDECAR_LABEL"
stop_service "$STORE_LABEL"

# THE SIBLINGS GO WITH IT. A stale -wal beside a fresh database is how a
# "recreated" store comes up carrying fragments of the one it replaced.
#
# SO DOES WHAT A REWRITE OF THE FILE KEEPS BESIDE IT (internal/db/rewritefiles.go):
# the file from before the last one, which holds every record still, a second
# file left half written, and the marker of a rewrite that did not finish.
#
# THE DATABASE GOES LAST. The store refuses to start with its log, the kept file or
# the second file and no database, so a reset cut short in between would leave it
# down.
removed=0
for f in "$STORE_DB.before-rewrite" "$STORE_DB.rewrite" "$STORE_DB.rewrite-attempt" \
         "$STORE_DB-wal" "$STORE_DB-shm" "$STORE_DB-journal" "$STORE_DB"; do
    if [ -f "$f" ]; then
        rm -f "$f" || die "could not remove $f"
        removed=$((removed + 1))
    fi
done
log "removed $removed database file(s) under $STORE_DIR"

if [ "$KEEP_DOWN" -eq 1 ]; then
    log "--keep-down: the store and the sidecar are left stopped"
    exit 0
fi

start_service "$STORE_LABEL"
wait_for_store_sock
start_service "$SIDECAR_LABEL"
log "done: the store is serving an empty database and the sidecar is re-reading from offset zero"
