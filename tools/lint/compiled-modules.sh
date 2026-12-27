#!/usr/bin/env bash
# The `compiled-modules` suite's gate: compile what src/emacs/lisp/loader.el loads as the
# editor has it compiled, and load the compiled code in its order. The check
# is tools/lint/byte-compile.sh's; it is a script of its own because the test runner
# finds a suite by the one script it runs, and that one is `byte-compile's.
set -euo pipefail

exec "$(dirname "${BASH_SOURCE[0]}")/byte-compile.sh" --modules
