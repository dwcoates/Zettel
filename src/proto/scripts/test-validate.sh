#!/usr/bin/env bash
# test-validate.sh -- the proto suite: lint the contract's sources, check the
# conversation package's isolation, and prove every committed binding is what
# its source generates (src/proto/Makefile `validate`).
#
# IT READS THE CONTRACT ALONE, so a run is reused until the contract, its
# generators or the launcher's pinned swift-protobuf change. Whether a daemon or
# webapp source imports the store's own half (I7) is the repository scan's to
# check (src/daemon/reposcans/checkoutscans), which reads both. The test runner's
# sandbox refuses SwiftPM's nested one, as src/launcher/test.sh says.

# Tests run only at background priority: re-exec once through tools/test/background.sh.
[[ -n ${ZETTEL_BACKGROUND_PRIORITY:-} ]] || exec "$(dirname "${BASH_SOURCE[0]}")/../../../tools/test/background.sh" bash "${BASH_SOURCE[0]}" "$@"

set -euo pipefail

exec make -C "$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)" validate \
    ISOLATION_FLAGS=--contract-only SWIFT_BUILD_FLAGS=--disable-sandbox
