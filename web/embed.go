// Package web holds the embedded UI.
package web

import "embed"

// FS contains the static UI files.
//
//go:embed index.html
var FS embed.FS
