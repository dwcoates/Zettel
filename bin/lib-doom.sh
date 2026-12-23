#!/usr/bin/env bash

# lib-doom.sh — running the Doom Zettel installs, never another one.

# doom_environment DOOM CONFIG: export what makes DOOM the Doom an Emacs
# started from here runs, configured by the directory CONFIG. Every other
# variable Doom reads is dropped: one left over from an Emacs of the user's own
# would lead this one into that Emacs's files.
doom_environment() {
    unset DOOMLOCALDIR DOOMDATADIR DOOMCACHEDIR DOOMSTATEDIR DOOMPROFILE DOOMPROFILELOADFILE DOOMPROFILELOADPATH
    export EMACSDIR="$1/" DOOMDIR="$2/"
}

# doom_command EMACS DOOM CONFIG ARGS...: run the Doom command ARGS.
#
# NOT THROUGH bin/doom'S OWN FIRST LINE, which hands its path to `eval`
# unquoted and so cannot run from a directory whose name has a space, as the
# macOS home's has. The variables are the ones that line sets for the program
# it starts. Nothing answers a question here, so stdin is closed.
doom_command() {
    local emacs="$1" doom="$2" config="$3"
    shift 3
    (
        doom_environment "$doom" "$config"
        export EMACS_PLUS_NO_PATH_INJECTION=1 __DOOMPID="$$" __DOOMSTEP=0 __DOOMGEOM=100x40 __DOOMPIPE=01
        exec "$emacs" -q --no-site-file --batch --load "$doom/bin/doom" -- "$@" </dev/null
    )
}

# doom_env EMACS DOOM CONFIG ARGS...: write the env file Zettel's Doom loads
# from this shell's environment.
#
# WHAT NAMES ONE RUNNING PROGRAM IS LEFT OUT: the home and the state directory
# are the starter's to state at each start, and an agent's own variables would
# make every program Emacs starts later take itself for that agent's.
doom_env() {
    local emacs="$1" doom="$2" config="$3"
    shift 3
    doom_command "$emacs" "$doom" "$config" env \
        -d '^ZETTEL_\(HOME\|STATE_DIR\|EMACS_PROGRAM\|STARTER_NO_ALERT\|BACKGROUND_PRIORITY\)$' \
        -d '^CLAUDECODE$' -d '^CLAUDE_CODE_' "$@"
}

# zettel_emacs_program: the Emacs that runs Zettel: ZETTEL_EMACS_PROGRAM when it
# is set (the macOS app names its own: launcher/EmacsStarter/starter.c), else
# the one Zettel installs. Non-zero, printing what was looked for, when that is
# no program. Needs lib-home.sh.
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
