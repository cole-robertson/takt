// Package takt carries the one-line installer, install.sh, in the build,
// so a coordinator serves the same script its join line runs.
package takt

import _ "embed"

// InstallScript is install.sh, as https://takt.now/install serves it.
//
//go:embed install.sh
var InstallScript string
