#!/usr/bin/env bash
# The Wi-Fi helper's build is src/services/wifi/helper/build.sh. This path
# stays because a deploy runs it from the NEWER checkout under the OLDER
# daemon, which names it (src/proto/vocab/staged-build.json,
# "wifi_helper_command"): a fact of that contract is never removed.
exec bash "$(dirname "$0")/../src/services/wifi/helper/build.sh" "$@"
