#!/usr/bin/env bash

# shellcheck disable=SC2250,SC2292,SC2312,SC2310
# Opt-in (`-o all`) style checks, declined for the same reasons spelled out at
# the top of build-frontend.sh.
#
# readiness-report.sh — print ONE JSON document saying, per Zettel system,
# whether what is deployed is what master says it should be.
#
# The problem it answers is the one AGENTS.md opens with: every component here
# is a built artifact and every running process keeps serving the image it
# started with, so a merged commit deploys nothing. A merged-but-undeployed fix
# looks exactly like a fix that does not work. This report makes that state
# visible instead of leaving it to be rediscovered during a debugging session.
#
# Systems reported: daemon, shim, webapp, shim-store, shim-claude-sidecar, learn, zettel-tests, zettel-wifi, zettel-watcher, zettel-login, zettel-chessboard, zettel-newsdigest, zettel-resources,
# shim-lock, and on macOS launcher (Zettel.app, installed in ~/Applications). shim-lock has no long-lived process — it takes
# a claim and exits — so it reports staleness only, never a running build. So
# does vendor-holder: each one lives as long as its vendor child, on the build
# that child was started under, which no deploy replaces.
#
# A SYSTEM OF AN OPTIONAL FEATURE THAT IS OFF IS NOT INSTALLED, not behind:
# neither the installer nor a deploy puts it on the machine (zettel-chessboard,
# of the chesscom feature, ZETTEL_CHESSCOM). It is reported as
# {"name": …, "installed": false, "ready": null, "reason": …}.
#
# ELISP IS DELIBERATELY NOT REPORTED. Every other system's deployed revision is
# recoverable from disk, but elisp is deployed by LOADING it into a live Emacs,
# and only that Emacs knows which definitions are currently in its obarray — a
# file's mtime, its git sha, and even its presence say nothing about whether
# the running image has it. Any answer this script could give would be a guess,
# so it gives none. (Emacs itself is the only honest reporter there.)
#
# Three questions per system:
#
#   0. STALENESS — whether the `.source-tree` stamp beside the artifact names
#      the source revision the checkout is standing at. This is the verdict;
#      it is the same comparison build-frontend.sh rebuilds on, off the same
#      stamp and the same shared pathspec table, so the report and the build
#      cannot reach opposite answers.
#
#   1. DEPLOYED revision — read from the `.built-sha` stamp written beside the
#      artifact by build-frontend.sh. A missing stamp reports
#      "unknown"; it is never inferred from mtimes or from repo HEAD, because a
#      guess is indistinguishable from a fact once it is in the JSON.
#
#   2. SOURCE revision — the newest commit touching a file that system's build
#      reads (lib-deploy-stamp.sh derives the files from the build's own
#      tool). A generated binding is in the set of the systems that compile
#      from it and in no other's, so a proto edit stales exactly those.
#
#   3. RUNNING staleness — whether a live process is serving an older image
#      than the one installed on disk. Only systems with a single long-lived
#      process have this: the daemon, and the two launchd services. The shim is
#      spawned per session and the webapp is loaded into webviews, and BOTH
#      reach the user through a daemon bounce rather than through a process of
#      their own, so they report "running": null rather than a fabricated one.
#
# Distance is measured with the system's pathspec applied
# (`git rev-list --count <deployed>..<source> -- <paths>`), not repo-wide. A
# deployed artifact is built at repo HEAD, which is almost never the same
# commit as the newest commit touching that one system, so the unfiltered count
# would report every unrelated commit in between as a deploy gap. With the
# pathspec applied the count is exactly "changes to THIS system that the
# deployed build does not have", and it is zero precisely when the build is
# current.
#
# Output is ALWAYS a single valid JSON document. A system that cannot be
# assessed carries an "error" string and nulls rather than aborting the run;
# exit stays 0. Exit is non-zero only when the report itself cannot be produced
# at all (no git checkout).
#
# Shape:
#   { "generated_at": "<iso8601>",
#     "repo_head": { "sha": "<sha>" },
#     "systems": [ { "name": …, "deployed_sha": …|null, "deployed_dirty": bool,
#                    "source_sha": …|null, "commits_behind": int|null,
#                    "minutes_behind": int|null,
#                    "built_tree": …|null, "source_tree": …|null,
#                    "source_tree_stale": bool, "source_dirty": bool,
#                    "running": { "pid": int, "started_at": …|null,
#                                 "stale_binary": bool } | null,
#                    "ready": bool, "error": … (only when something failed) } ] }
#
# The launcher's two stamps are the ones beside the installed Zettel.app, in the
# applications directory, where the deploy and an in-place build write them.
#
# The running daemon is the process whose pid `daemon.addr` advertises, in the
# state directory. It is never found by name: every `zettel` command runs the
# same binary.
#
# `ready` is true when the artifact's `.source-tree` stamp equals the source
# revision the checkout is standing at AND no running process is serving a stale
# binary. That first comparison is build-frontend.sh's own staleness rule, read
# off the same stamp file, so a system this report calls not-ready is exactly a
# system a plain (un-forced) build will rebuild. `commits_behind` is reported as
# the human-facing distance but does NOT gate: a change and its revert count as
# two commits with identical content, and failing on that would be a gate no
# rebuild could clear.
#
# Cost: git plumbing and pgrep only, never a build. It is meant to be polled
# (Emacs runs it every ~15s), so nothing here may block on the network, take a
# lock, or touch launchd. Every value of every system is printed or left in a
# variable, never captured from a function of ours: each `$(...)` is a process,
# and one more per value is sixteen more per report.
#
# `--require-ready SYSTEM` turns the report into a structural deployment gate
# for one named system.  It still writes the complete JSON document; its
# top-level `gate` object repeats the selected system's source and deployed
# revisions, so a failing invocation is actionable from its output alone.
#
# Exit codes:
#   0  a report was produced; the requested gate, when present, passed
#   1  no report could be produced (not a git checkout)
#   2  bad usage
#   3  a report was produced but the requested gate failed

set -euo pipefail

THIS_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT="$(cd "$THIS_DIR/../.." && pwd)"

# shellcheck source=../lib/lib-deploy-stamp.sh
. "$THIS_DIR/../lib/lib-deploy-stamp.sh"
# shellcheck source=../lib/lib-stat.sh
. "$THIS_DIR/../lib/lib-stat.sh"

usage() {
    echo "usage: readiness-report.sh [--require-ready SYSTEM]" >&2
    echo "  prints one JSON deploy-readiness document for Zettel" >&2
}

REQUIRED_SYSTEM=""
case "$#" in
    0) ;;
    1)
        case "$1" in
            -h|--help) usage; exit 0 ;;
            *) echo "readiness-report.sh: unknown argument: $1" >&2; usage; exit 2 ;;
        esac
        ;;
    2)
        if [ "$1" != "--require-ready" ]; then
            echo "readiness-report.sh: unknown argument: $1" >&2
            usage
            exit 2
        fi
        REQUIRED_SYSTEM="$2"
        ;;
    *) echo "readiness-report.sh: expected no arguments or --require-ready SYSTEM" >&2; usage; exit 2 ;;
esac

command -v git >/dev/null 2>&1 || {
    echo "readiness-report.sh: git is not on PATH; no report can be produced" >&2
    exit 1
}

REPO_ROOT="$(git -C "$ROOT" rev-parse --show-toplevel 2>/dev/null)" || {
    echo "readiness-report.sh: $ROOT is not inside a git checkout; no report can be produced" >&2
    exit 1
}

REPO_HEAD="$(git -C "$REPO_ROOT" rev-parse HEAD 2>/dev/null)" || {
    echo "readiness-report.sh: $REPO_ROOT has no HEAD commit; no report can be produced" >&2
    exit 1
}

# Where the module sits inside the checkout, derived rather than
# assumed to be its top: the layout is the repo's to change, and a stale
# hardcoded prefix would make every pathspec silently match nothing — which
# reads as "fully deployed".
REL_ROOT="$(deploy_stamp_rel_root "$REPO_ROOT" "$ROOT")"

# shellcheck source=../lib/lib-home.sh
. "$THIS_DIR/../lib/lib-home.sh"
# shellcheck source=../lib/lib-layout.sh
. "$THIS_DIR/../lib/lib-layout.sh"
# Where the built artifacts are installed: what runs, and what carries the
# stamps.
INSTALLED_DAEMON="$(zettel_installed "$ROOT" daemon)" || exit 2
INSTALLED_SHIM="$(zettel_installed "$ROOT" shim)" || exit 2
INSTALLED_WEBAPP="$(zettel_installed "$ROOT" webapp)" || exit 2
ZETTEL_DIR="$(zettel_home)"
CACHE_BIN="$ZETTEL_DIR/bin"
STATE_DIR="$(zettel_state_dir)" || exit 2
DAEMON_ADDR="$STATE_DIR/daemon.addr"

SYSTEMS=(daemon shim webapp shim-store shim-claude-sidecar shim-lock vendor-holder learn zettel-tests zettel-wifi zettel-watcher zettel-login zettel-chessboard zettel-newsdigest zettel-resources)
# The launcher is macOS's alone: elsewhere a banner program posts.
[ "$(uname)" != Darwin ] || SYSTEMS+=(launcher)
APPLICATIONS_DIR="${ZETTEL_APPLICATIONS_DIR:-$(zettel_applications)}"

system_known() {
    local system
    for system in "${SYSTEMS[@]}"; do
        [ "$system" = "$1" ] && return 0
    done
    return 1
}

if [ -n "$REQUIRED_SYSTEM" ] && ! system_known "$REQUIRED_SYSTEM"; then
    echo "readiness-report.sh: unknown system for --require-ready: $REQUIRED_SYSTEM" >&2
    usage
    exit 2
fi

GATE_READY=""
GATE_DEPLOYED_SHA=""
GATE_SOURCE_SHA=""
GATE_ERROR=""

# load_system_stamps NAME — the two stamps beside NAME's artifact:
#
#   BUILT_SHA_STAMP    `.built-sha`: the revision the artifact is compiled from.
#   SOURCE_TREE_STAMP  `.source-tree`: what build-frontend.sh recorded the
#                      artifact was BUILT FROM.
#
# The second is the same file build-frontend.sh consults to decide whether to
# rebuild, and this report's `ready` verdict is that same comparison. That is
# deliberate and load-bearing. When the two questions were computed separately —
# the build scanning a hand-listed set of mtimes, the report counting commits
# over a pathspec — they could disagree, and on 2026-09-09 they did: the gate
# reported the shim three commits behind while every un-forced build declared it
# fresh and refused to rebuild it. A gate that no rebuild can clear is worse than
# no gate. One stamp, one comparison, one answer.
BUILT_SHA_STAMP=""
SOURCE_TREE_STAMP=""
load_system_stamps() {
    local prefix
    case "$1" in
        daemon)   prefix="${INSTALLED_DAEMON%/*}/." ;;
        shim)     prefix="${INSTALLED_SHIM%/*}/." ;;
        webapp)   prefix="$INSTALLED_WEBAPP/." ;;
        # The launcher's stamps are named for its bundle, Zettel.app, and
        # stand beside the installed one, where the deploy writes them. The
        # cache bin holds only staged builds of it.
        launcher) prefix="$APPLICATIONS_DIR/.Zettel.app." ;;
        *)        prefix="$CACHE_BIN/.$1." ;;
    esac
    BUILT_SHA_STAMP="${prefix}built-sha"
    SOURCE_TREE_STAMP="${prefix}source-tree"
}

# load_system_pathspec NAME — fill DEPLOY_STAMP_PATHSPEC with the files NAME's
# build reads, or return 1 when they cannot be determined. Read from the
# shared table in lib-deploy-stamp.sh, which is also what build-frontend.sh
# builds its staleness answer from; a second copy here is exactly the drift the
# shared table exists to prevent.
load_system_pathspec() { deploy_stamp_load_pathspec "$1" "$REPO_ROOT" "$REL_ROOT"; }

# load_system_process_match NAME — leave in PROCESS_MATCH the absolute binary
# path a live process for NAME runs, or nothing when NAME has no single
# long-lived process.
PROCESS_MATCH=""
load_system_process_match() {
    case "$1" in
        daemon)   PROCESS_MATCH="$INSTALLED_DAEMON" ;;
        launcher) PROCESS_MATCH="$APPLICATIONS_DIR/Zettel.app/Contents/MacOS/Zettel" ;;
        shim-store|shim-claude-sidecar|learn|zettel-*)
                  PROCESS_MATCH="$CACHE_BIN/$1" ;;
        *)        PROCESS_MATCH="" ;;
    esac
}

# load_daemon_pid — leave in DAEMON_PID the pid of the daemon that advertises
# itself in DAEMON_ADDR (its `pid=<n>` line; src/shared/daemonaddr), or nothing
# when none does; return 1 when an advertisement stands that names no pid.
DAEMON_PID=""
load_daemon_pid() {
    local line shape='^pid=([1-9][0-9]*)$'
    DAEMON_PID=""
    [ -e "$DAEMON_ADDR" ] || return 0
    while IFS= read -r line || [ -n "$line" ]; do
        if [[ "$line" =~ $shape ]]; then DAEMON_PID="${BASH_REMATCH[1]}"; fi
    done < "$DAEMON_ADDR"
    [ -n "$DAEMON_PID" ]
}

# load_system_off NAME — leave in SYSTEM_OFF why NAME is not installed on this
# machine, or nothing when it is meant to be; return 1, with the reason in
# SYSTEM_OFF, when the variable of its feature cannot be read. The daemon's
# deploy and the installer read the same variables (`enabled_by` in the
# requirement manifests; src/shared/features).
SYSTEM_OFF=""
load_system_off() {
    SYSTEM_OFF=""
    case "$1" in
        zettel-chessboard)
            case "${ZETTEL_CHESSCOM:-}" in
                on) ;;
                off|"") SYSTEM_OFF="the chesscom feature is off (ZETTEL_CHESSCOM is not on), so it is not installed" ;;
                *) SYSTEM_OFF="ZETTEL_CHESSCOM is \"$ZETTEL_CHESSCOM\", but only on or off turn the chesscom feature on or off"
                   return 1 ;;
            esac
            ;;
    esac
}

# ---- JSON emission ---------------------------------------------------------

# Each put_* prints one JSON value and starts no process.

put_str() {
    local s="$1"
    s="${s//\\/\\\\}"
    s="${s//\"/\\\"}"
    s="${s//$'\n'/\\n}"
    s="${s//$'\r'/\\r}"
    s="${s//$'\t'/\\t}"
    printf '"%s"' "$s"
}

# put_str_or_null VALUE — a JSON string, or the JSON null literal when empty. The
# distinction is the whole point of the report: null means "not known", and it
# must never render as the empty string, which reads as a known-empty answer.
put_str_or_null() {
    if [ -n "$1" ]; then put_str "$1"; else printf 'null'; fi
}

put_num_or_null() { printf '%s' "${1:-null}"; }

put_bool() { if [ "$1" = 1 ]; then printf 'true'; else printf 'false'; fi; }

# put_member NAME KIND VALUE — one more member of the object being printed, its
# value printed by put_KIND.
put_member() {
    printf ', "%s": ' "$1"
    "put_$2" "$3"
}

iso8601() { # EPOCH -> UTC ISO8601
    date -u -r "$1" +%Y-%m-%dT%H:%M:%SZ 2>/dev/null ||
        date -u -d "@$1" +%Y-%m-%dT%H:%M:%SZ 2>/dev/null ||
        printf ''
}

file_mtime() {
    if [ -e "$1" ]; then
        stat_mtime "$1"
    else
        printf '0'
    fi
}

# need_number WHAT VALUE — end the report with status 1 unless VALUE is a whole
# number. Asked before a value another program printed is read as one: bash
# answers a number it cannot read in $(( )) by leaving the loop over the systems
# and carrying on, whatever `set -e` says, so the report would end early with
# status 0, and could pass the deployment gate.
need_number() {
    case "$2" in
        ''|*[!0-9]*)
            printf 'readiness-report: %s is "%s", which is not a number\n' "$1" "$2" >&2
            exit 1
            ;;
    esac
}

# load_proc_start PID — leave in PROC_STARTED when the process started, derived
# from `ps -o etime` ([[dd-]hh:]mm:ss) rather than parsing `ps -o lstart`, whose human date format
# needs a different `date` invocation on BSD and GNU and would silently produce
# a wrong answer on the wrong one. Leaves it empty when PID is gone.
#
# Any other answer ends the report with status 1, for need_number's reason.
PROC_STARTED=""
load_proc_start() {
    local et days=0 hours=0 mins secs rest shape='^(([0-9]+-)?[0-9]+:)?[0-9]+:[0-9]+$'
    PROC_STARTED=""
    et="$(ps -o etime= -p "$1" 2>/dev/null)" || return 0
    et="${et//[[:space:]]/}"
    [ -n "$et" ] || return 0
    if ! [[ "$et" =~ $shape ]]; then
        printf 'readiness-report: ps gives pid %s an elapsed time of "%s", which is not [[dd-]hh:]mm:ss\n' "$1" "$et" >&2
        exit 1
    fi
    rest="$et"
    case "$rest" in *-*) days="${rest%%-*}"; rest="${rest#*-}" ;; esac
    secs="${rest##*:}"
    rest="${rest%:*}"
    mins="${rest##*:}"
    case "$rest" in *:*) hours="${rest%%:*}" ;; esac
    # 10#: etime zero-pads, and bash reads a leading-zero literal as octal, so
    # "08" would be a syntax error rather than eight.
    PROC_STARTED="$(( $(date +%s) - (10#$days * 86400 + 10#$hours * 3600 + 10#$mins * 60 + 10#$secs) ))"
}

# ---- per-system assessment -------------------------------------------------

emit_system() { # NAME
    local name="$1"
    local deployed_sha="" deployed_commit="" deployed_dirty=0
    local source_sha="" source_ct="" deployed_ct="" commits_behind="" minutes_behind=""
    local error="" ready=0
    local pid="" started_at="" stale=0 binary_mtime
    local built_tree="" current_tree="" source_tree_stale=1 source_dirty=0 paths_known=1
    local off_unknown=0 unidentified=0

    load_system_off "$name" || off_unknown=1
    if [ -n "$SYSTEM_OFF" ]; then
        if [ "$name" = "$REQUIRED_SYSTEM" ]; then
            GATE_READY=0
            GATE_ERROR="$SYSTEM_OFF"
        fi
        printf '    {"name": '
        put_str "$name"
        if [ "$off_unknown" -eq 0 ]; then
            printf ', "installed": false, "ready": null'
            put_member reason str "$SYSTEM_OFF"
        else
            printf ', "ready": false'
            put_member error str "$SYSTEM_OFF"
        fi
        printf '}'
        return 0
    fi

    load_system_stamps "$name"
    load_system_pathspec "$name" || paths_known=0

    # 1. deployed revision, strictly from the stamp.
    if load_stamp "$BUILT_SHA_STAMP"; then
        deployed_sha="$DEPLOY_STAMP_VALUE"
        deployed_commit="${deployed_sha%-dirty}"
        if built_sha_is_dirty "$deployed_sha"; then deployed_dirty=1; fi
    else
        # Reported here rather than at the end so that an artifact no stamping
        # build ever touched is named by the stamp family a reader looks for
        # first, instead of by whichever later check happened to fire.
        error="no .built-sha stamp at $BUILT_SHA_STAMP; this artifact has not been built by a stamping build"
    fi

    # 2. newest commit touching the system, with its commit timestamp.
    local log_line
    if [ "$paths_known" -eq 1 ] && log_line="$(git -C "$REPO_ROOT" log -1 --format='%H %ct' -- "${DEPLOY_STAMP_PATHSPEC[@]}" 2>/dev/null)" \
       && [ -n "$log_line" ]; then
        source_sha="${log_line%% *}"
        source_ct="${log_line##* }"
    else
        if [ "$paths_known" -eq 0 ]; then
            error="the files this system's build reads could not be determined"
        else
            error="no commit touches this system's source files (${#DEPLOY_STAMP_PATHSPEC[@]} paths)"
        fi
    fi

    # 3. distances, only when both ends are known commits in THIS checkout.
    if [ -n "$deployed_commit" ] && [ -n "$source_sha" ]; then
        if ! deployed_ct="$(git -C "$REPO_ROOT" show -s --format=%ct "$deployed_commit" 2>/dev/null)"; then
            deployed_ct=""
            error="deployed revision $deployed_commit is not present in this checkout"
        else
            if ! commits_behind="$(git -C "$REPO_ROOT" rev-list --count "$deployed_commit..$source_sha" -- "${DEPLOY_STAMP_PATHSPEC[@]}" 2>/dev/null)"; then
                commits_behind=""
                error="could not count commits between $deployed_commit and $source_sha"
            elif need_number "the count of commits behind $source_sha" "$commits_behind"; [ "$commits_behind" -eq 0 ]; then
                # The deployed build already carries every committed change to
                # this system, even when it was built at an older repo HEAD.
                minutes_behind=0
            else
                need_number "the commit time of $source_sha" "$source_ct"
                need_number "the commit time of $deployed_commit" "$deployed_ct"
                minutes_behind=$(( (source_ct - deployed_ct) / 60 ))
                [ "$minutes_behind" -lt 0 ] && minutes_behind=0
            fi
        fi
    fi

    # 3b. THE STALENESS VERDICT, read off the same stamp build-frontend.sh
    # decides a rebuild from. `commits_behind` above is the human-facing
    # distance and stays informational: it counts commits, so a change followed
    # by its own revert reads as two commits behind while the source content is
    # identical — a state no rebuild can clear, and therefore one this gate must
    # not fail on. The stamp comparison answers the question that actually
    # gates: is the artifact standing here built from the source standing here.
    if [ "$paths_known" -eq 0 ] || ! load_source_tree_id "$REPO_ROOT" "${DEPLOY_STAMP_PATHSPEC[@]}"; then
        [ -n "$error" ] || error="the source set for this system could not be determined"
    elif current_tree="$DEPLOY_STAMP_TREE_ID"; load_stamp "$SOURCE_TREE_STAMP"; then
        built_tree="$DEPLOY_STAMP_VALUE"
        if source_tree_is_dirty "$current_tree"; then source_dirty=1; fi
        # Bases, not full ids: an uncommitted edit makes the build stale (and
        # build-frontend.sh does rebuild every time) but must not make the gate
        # unpassable — see source_trees_share_base.
        if source_trees_share_base "$built_tree" "$current_tree"; then
            source_tree_stale=0
        else
            [ -n "$error" ] || error="the artifact is built from source revision $built_tree, but the checkout is at $current_tree"
        fi
    else
        [ -n "$error" ] || error="no .source-tree stamp at $SOURCE_TREE_STAMP; this artifact has not been built by a stamping build"
    fi

    # 4. running process, where one exists.
    load_system_process_match "$name"
    if [ -n "$PROCESS_MATCH" ]; then
        if [ "$name" = daemon ]; then
            if ! load_daemon_pid; then
                unidentified=1
                [ -n "$error" ] || error="$DAEMON_ADDR names no pid, so the serving daemon cannot be identified"
            fi
            pid="$DAEMON_PID"
        else
            pid="$(pgrep -f "$PROCESS_MATCH" 2>/dev/null)" || pid=""
            pid="${pid%%$'\n'*}"
        fi
        if [ -n "$pid" ]; then
            load_proc_start "$pid"
            if [ -n "$PROC_STARTED" ]; then
                started_at="$(iso8601 "$PROC_STARTED")"
            elif [ "$name" = daemon ]; then
                # A daemon that died without withdrawing its advertisement.
                pid=""
            fi
        fi
        if [ -n "$pid" ]; then
            case "$name" in
                daemon)
                    # No build report exists for the daemon (Emacs owns its
                    # lifecycle), so staleness is the direct question: was the
                    # binary written after this process began executing it?
                    if [ -n "$PROC_STARTED" ]; then
                        binary_mtime="$(file_mtime "$PROCESS_MATCH")" || binary_mtime=""
                        need_number "the modification time of $PROCESS_MATCH" "$binary_mtime"
                        [ "$binary_mtime" -le "$PROC_STARTED" ] || stale=1
                    fi
                    ;;
                *)
                    # The launchd services report the build they run
                    # themselves (a pid + binary hash file written at boot),
                    # the same report the daemon's deploy bounces on. Reading
                    # it through service_needs_bounce keeps this report and
                    # the deploy from disagreeing about "already deployed".
                    if service_needs_bounce "$PROCESS_MATCH" "$name"; then stale=1; fi
                    ;;
            esac
        fi
    fi

    # 5. verdict.
    if [ "$source_tree_stale" -eq 0 ] && [ "$stale" -eq 0 ] && [ "$unidentified" -eq 0 ]; then
        ready=1
    fi

    if [ "$name" = "$REQUIRED_SYSTEM" ]; then
        GATE_READY="$ready"
        GATE_DEPLOYED_SHA="$deployed_sha"
        GATE_SOURCE_SHA="$source_sha"
        GATE_ERROR="$error"
    fi

    printf '    {"name": '
    put_str "$name"
    put_member deployed_sha str_or_null "$deployed_sha"
    put_member deployed_dirty bool "$deployed_dirty"
    put_member source_sha str_or_null "$source_sha"
    put_member commits_behind num_or_null "$commits_behind"
    put_member minutes_behind num_or_null "$minutes_behind"
    put_member built_tree str_or_null "$built_tree"
    put_member source_tree str_or_null "$current_tree"
    put_member source_tree_stale bool "$source_tree_stale"
    put_member source_dirty bool "$source_dirty"
    if [ -n "$pid" ]; then
        printf ', "running": {"pid": %s' "$pid"
        put_member started_at str_or_null "$started_at"
        put_member stale_binary bool "$stale"
        printf '}'
    else
        printf ', "running": null'
    fi
    put_member ready bool "$ready"
    [ -z "$error" ] || put_member error str "$error"
    printf '}'
}

# ---- document --------------------------------------------------------------

GENERATED_AT="$(iso8601 "$(date +%s)")"
printf '{\n  "generated_at": '
put_str "$GENERATED_AT"
printf ',\n  "repo_head": {"sha": '
put_str "$REPO_HEAD"
printf '},\n  "systems": [\n'
FIRST=1
for sys in "${SYSTEMS[@]}"; do
    if [ "$FIRST" -eq 0 ]; then printf ',\n'; fi
    FIRST=0
    emit_system "$sys"
done
printf '\n  ]'
if [ -n "$REQUIRED_SYSTEM" ]; then
    if [ "$GATE_READY" = 1 ]; then
        GATE_ERROR=""
    elif [ -z "$GATE_ERROR" ]; then
        GATE_ERROR="required system is not ready"
    fi
    printf ',\n  "gate": {"system": '
    put_str "$REQUIRED_SYSTEM"
    put_member ready bool "$GATE_READY"
    put_member deployed_sha str_or_null "$GATE_DEPLOYED_SHA"
    put_member source_sha str_or_null "$GATE_SOURCE_SHA"
    [ -z "$GATE_ERROR" ] || put_member error str "$GATE_ERROR"
    printf '}'
fi
printf '\n}\n'

# As text: a system the loop never reached leaves GATE_READY empty, and that is a
# failed gate, never a comparison that errors and passes.
if [ -n "$REQUIRED_SYSTEM" ] && [ "$GATE_READY" != 1 ]; then
    exit 3
fi
