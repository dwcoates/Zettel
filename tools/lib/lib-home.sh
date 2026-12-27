#!/usr/bin/env bash

# lib-home.sh — where Zettel keeps everything it installs or stores.
#
# The shell's one resolver of src/proto/vocab/home.json's contract, which the
# other runtimes' resolvers are asserted against too. No other script joins a
# default path of its own (src/daemon/reposcans/checkoutscans).
#
# Each zettel_* function prints its answer, or says why it has none on stderr
# and returns non-zero: a caller under `set -e` assigns it on a line of its own,
# so a refusal ends the script.
#
# Each load_* function leaves its answer in a variable instead, on the same
# rule, so that asking starts a process only to learn a platform that
# ZETTEL_SERVICE_PLATFORM does not name, or to hash a named home. The printing
# functions are made of them. This file sources nothing: scripts and harnesses
# copy it alone.

# load_sha256: leave the hex SHA-256 of standard input in ZETTEL_SHA256. The one
# digest of the scripts that source this file. macOS ships a compiled sha256sum
# of its own; shasum, a perl script, costs about five times as much a call and is
# asked only where that one is missing.
ZETTEL_SYSTEM_SHA256SUM=/sbin/sha256sum
ZETTEL_SHA256=""
load_sha256() {
    local sum
    if [ -x "$ZETTEL_SYSTEM_SHA256SUM" ]; then
        sum="$("$ZETTEL_SYSTEM_SHA256SUM")" || return
    elif command -v shasum >/dev/null 2>&1; then
        sum="$(shasum -a 256)" || return
    else
        sum="$(sha256sum)" || return
    fi
    ZETTEL_SHA256="${sum%% *}"
}

# load_home_default: the platform's own home, under $HOME, in
# ZETTEL_FACT_DEFAULT_HOME.
load_home_default() {
    local platform="${ZETTEL_SERVICE_PLATFORM:-}"
    ZETTEL_FACT_DEFAULT_HOME=""
    if [ -z "$platform" ]; then
        platform="$(uname -s)" || return
        case "$platform" in
            Darwin) platform=darwin ;;
            Linux) platform=linux ;;
            *) platform="$(printf '%s' "$platform" | tr '[:upper:]' '[:lower:]')" ;;
        esac
    fi
    case "${HOME:-}" in
        /*) ;;
        *) echo "lib-home: HOME is '${HOME:-}', no absolute path to put Zettel's home under; set HOME or ZETTEL_HOME" >&2; return 1 ;;
    esac
    case "$platform" in
        darwin) ZETTEL_FACT_DEFAULT_HOME="$HOME/Library/Application Support/Zettel" ;;
        linux) ZETTEL_FACT_DEFAULT_HOME="$HOME/.local/share/zettel" ;;
        *) echo "lib-home: Zettel has no default home on $platform; set ZETTEL_HOME" >&2; return 1 ;;
    esac
}

# load_home: the home itself, with no trailing slash, in ZETTEL_FACT_HOME.
load_home() {
    ZETTEL_FACT_HOME=""
    case "${ZETTEL_HOME:-}" in
        "")
            load_home_default || return
            ZETTEL_FACT_HOME="$ZETTEL_FACT_DEFAULT_HOME"
            ;;
        /*)
            ZETTEL_FACT_HOME="$ZETTEL_HOME"
            while [ "${ZETTEL_FACT_HOME%/}" != "$ZETTEL_FACT_HOME" ] && [ "$ZETTEL_FACT_HOME" != / ]; do
                ZETTEL_FACT_HOME="${ZETTEL_FACT_HOME%/}"
            done
            ;;
        *) echo "lib-home: ZETTEL_HOME is '$ZETTEL_HOME', which is not an absolute path" >&2; return 1 ;;
    esac
}

# load_named_home: the home load_home left when it is not the platform's own,
# else nothing, in ZETTEL_FACT_NAMED_HOME. Always answers: where the platform has
# no home of its own (load_home_default says why), every home is a named one.
load_named_home() {
    ZETTEL_FACT_NAMED_HOME=""
    [ -n "${ZETTEL_HOME:-}" ] || return 0
    load_home_default || true
    [ "$ZETTEL_FACT_HOME" = "$ZETTEL_FACT_DEFAULT_HOME" ] || ZETTEL_FACT_NAMED_HOME="$ZETTEL_FACT_HOME"
}

# load_state_dir: the daemon's state directory, in ZETTEL_FACT_STATE_DIR.
load_state_dir() {
    ZETTEL_FACT_STATE_DIR=""
    case "${ZETTEL_STATE_DIR:-}" in
        "") load_home || return; ZETTEL_FACT_STATE_DIR="$ZETTEL_FACT_HOME/state" ;;
        /*) ZETTEL_FACT_STATE_DIR="$ZETTEL_STATE_DIR" ;;
        *) echo "lib-home: ZETTEL_STATE_DIR is '$ZETTEL_STATE_DIR', which is not an absolute path" >&2; return 1 ;;
    esac
}

# load_install_names: what keeps an install in the home load_named_home left
# apart from the platform's own install (src/proto/vocab/home.json says the rule):
#   ZETTEL_FACT_HOME_HASH     the hex SHA-256 of a named home, else empty
#   ZETTEL_FACT_LABEL_SUFFIX  what its service labels end in, else empty
#   ZETTEL_FACT_METRICS_PORT  the loopback port its metrics store listens on
load_install_names() {
    ZETTEL_FACT_HOME_HASH=""
    ZETTEL_FACT_LABEL_SUFFIX=""
    ZETTEL_FACT_METRICS_PORT=8428
    [ -n "$ZETTEL_FACT_NAMED_HOME" ] || return 0
    load_sha256 < <(printf '%s' "$ZETTEL_FACT_NAMED_HOME") || return
    ZETTEL_FACT_HOME_HASH="$ZETTEL_SHA256"
    ZETTEL_FACT_LABEL_SUFFIX=".${ZETTEL_FACT_HOME_HASH:0:8}"
    ZETTEL_FACT_METRICS_PORT=$((20000 + 16#${ZETTEL_FACT_HOME_HASH:0:4} % 10000))
}

# load_install: the home, whether it is a named one, and its names. That the
# platform has no home of its own is no fault of a named one, so it goes unsaid.
load_install() {
    load_home || return
    load_named_home 2>/dev/null
    load_install_names
}

# zettel_home_default: the platform's own home, under $HOME.
zettel_home_default() { load_home_default && printf '%s\n' "$ZETTEL_FACT_DEFAULT_HOME"; }

# zettel_home: the home itself, with no trailing slash.
zettel_home() { load_home && printf '%s\n' "$ZETTEL_FACT_HOME"; }

# zettel_state_dir: the daemon's state directory.
zettel_state_dir() { load_state_dir && printf '%s\n' "$ZETTEL_FACT_STATE_DIR"; }

# zettel_label_suffix: what keeps this install's service labels apart from
# another install's: empty for the default home, else a dot and eight hex
# digits of the home's SHA-256.
zettel_label_suffix() {
    load_install || return
    [ -z "$ZETTEL_FACT_LABEL_SUFFIX" ] || printf '%s\n' "$ZETTEL_FACT_LABEL_SUFFIX"
}

# load_app APP: where the app the manifests name APP stands, in ZETTEL_FACT_APP:
# APP itself for the default home, else under the home's own Applications folder.
load_app() {
    ZETTEL_FACT_APP=""
    load_home || return
    load_named_home 2>/dev/null
    ZETTEL_FACT_APP="$1"
    [ -z "$ZETTEL_FACT_NAMED_HOME" ] || ZETTEL_FACT_APP="$ZETTEL_FACT_NAMED_HOME/Applications/${1##*/}"
}

# zettel_app APP: where the app the manifests name APP stands.
zettel_app() { load_app "$1" && printf '%s\n' "$ZETTEL_FACT_APP"; }

# zettel_applications: the folder Zettel.app is installed in, on the same rule.
zettel_applications() { load_app "$HOME/Applications/Zettel.app" && printf '%s\n' "${ZETTEL_FACT_APP%/*}"; }

# zettel_metrics_port: the loopback port this install's metrics store listens on.
zettel_metrics_port() { load_install && printf '%s\n' "$ZETTEL_FACT_METRICS_PORT"; }

# zettel_home_facts: every answer a script that installs into the home asks for,
# resolved once and left in variables, so no question starts a process:
#   ZETTEL_FACT_HOME          zettel_home
#   ZETTEL_FACT_NAMED_HOME    that home when it is not the platform's own, else empty
#   ZETTEL_FACT_STATE_DIR     zettel_state_dir
#   ZETTEL_FACT_LABEL_SUFFIX  zettel_label_suffix
#   ZETTEL_FACT_METRICS_PORT  zettel_metrics_port
# Non-zero, with the reason on stderr, when any of them has no answer.
#
# A home is hashed only when it is not the default one, whose names are fixed.
zettel_home_facts() {
    load_home || return
    load_named_home
    load_state_dir || return
    load_install_names
}
