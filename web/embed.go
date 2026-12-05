package web

import "embed"

//go:embed all:dist
var Dist embed.FS

//go:embed all:locales
var Locales embed.FS
