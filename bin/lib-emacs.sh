#!/usr/bin/env bash

# lib-emacs.sh — running Zettel's Emacs on Zettel's own init directory, emacs/.
# Needs lib-home.sh.

# emacs_batch EMACS ARGS...: run EMACS with ARGS and no window, configuration
# or question, writing whatever it keeps under Zettel's home and never into
# another Emacs's directory.
emacs_batch() {
    local emacs="$1" home
    shift
    home="$(zettel_home)" || return
    "$emacs" --init-directory "$home/emacs" -Q --batch "$@" </dev/null
}

# emacs_start EMACS MODULE COMMAND: run COMMAND of emacs/zettel-prepare.el, which
# does ahead what every start of EMACS on the checkout MODULE repeats. Without
# -Q, so its load path is the one an editor starts with.
emacs_start() {
    local home
    home="$(zettel_home)" || return
    "$1" --init-directory "$home/emacs" --batch --load "$2/emacs/early-init.el" \
        --load "$2/emacs/zettel-prepare.el" --eval "($3)" </dev/null
}

# write_env_file EMACS MODULE: write the environment of the user's login shell
# to Zettel's state directory, with the Lisp of the checkout MODULE
# (emacs/zettel-env.el says what is left out). Prints the file's path.
write_env_file() {
    local state
    state="$(zettel_state_dir)" || return
    emacs_batch "$1" --load "$2/emacs/zettel-env.el" --eval '(zettel-env-write-command)' "$state/env" || return
    printf '%s\n' "$state/env"
}

# zettel_emacs_program: the Emacs that runs Zettel: ZETTEL_EMACS_PROGRAM when it
# is set (the macOS app names its own: src/launcher/EmacsStarter/starter.c), else
# the one Zettel installs. Non-zero, printing what was looked for, when that is
# no program.
zettel_emacs_program() {
    local program="${ZETTEL_EMACS_PROGRAM:-}" app
    if [ -z "$program" ]; then
        if [ "$(uname -s)" = Darwin ]; then
            app="$(zettel_app "/Applications/Zettel Emacs.app")" || return
            program="$app/Contents/MacOS/Emacs"
        else
            program="$(command -v emacs)" || { printf 'emacs on PATH\n'; return 1; }
        fi
    fi
    printf '%s\n' "$program"
    [ -x "$program" ]
}
