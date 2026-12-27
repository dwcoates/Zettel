//go:build zettel_built_config

package builtconfig

import _ "embed"

// lifecycle is embedded from the file the build's overlay stands here; the
// source tree holds none.
//
//go:embed lifecycle.yaml
var lifecycle []byte

const carriesLifecycle = true
