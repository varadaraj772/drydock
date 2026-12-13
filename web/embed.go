// Package web embeds the compiled React dashboard.
package web

import "embed"

// Dist contains the Vite production build.
//
//go:embed all:dist
var Dist embed.FS
