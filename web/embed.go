package web

import "embed"

// DistFS embeds the built Svelte frontend assets from web/dist.
//
//go:embed all:dist
var DistFS embed.FS
