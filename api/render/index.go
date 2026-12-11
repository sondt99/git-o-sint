// Package handler is the Vercel Function entrypoint for POST /api/render.
// Its tests are in hosted/entrypoints_test.go: a test file here would be
// globbed by the Vercel runtime as another function to build.
package handler

import (
	"net/http"

	"github.com/sondt99/gosint/hosted"
)

// Handler renders a posted report as Markdown or CSV.
func Handler(w http.ResponseWriter, r *http.Request) { hosted.Render(w, r) }
