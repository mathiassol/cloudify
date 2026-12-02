// Package scripts embeds the installer so every node can serve it.
package scripts

import _ "embed"

// Install is install.sh.
//
//go:embed install.sh
var Install []byte
