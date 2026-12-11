// Package handler is the Vercel Function entrypoint for GET /api/meta.
// Its tests are in hosted/entrypoints_test.go: a test file here would be
// globbed by the Vercel runtime as another function to build.
package handler

import (
	"net/http"

	"github.com/sondt99/gosint/hosted"
)

// Handler reports the deployment mode and its limits.
func Handler(w http.ResponseWriter, r *http.Request) { hosted.Meta(w, r) }
