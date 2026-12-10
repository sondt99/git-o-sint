// Package handler is the Vercel Function entrypoint for POST /api/render.
package handler

import (
	"net/http"

	"github.com/sondt99/git-o-sint/hosted"
)

// Handler renders a posted report as Markdown or CSV.
func Handler(w http.ResponseWriter, r *http.Request) { hosted.Render(w, r) }
