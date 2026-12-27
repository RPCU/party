// Package web embeds the page and its assets into the binary.
package web

import "embed"

// FS holds the page, the notice template and the static assets.
//
//go:embed static notice.html signin.html card.html
var FS embed.FS
