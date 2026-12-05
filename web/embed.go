// Package web expõe o front compilado, embutido no binário.
package web

import "embed"

// Dist contém o conteúdo de web/dist, gerado por `make web`.
// Enquanto o front não existe, só carrega o .gitkeep.
//
//go:embed all:dist
var Dist embed.FS
