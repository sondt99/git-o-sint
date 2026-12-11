// Package handler is the Vercel Function entrypoint for /api/stored.
// Its tests are in hosted/entrypoints_test.go: a test file here would be
// globbed by the Vercel runtime as another function to build.
package handler

import (
	"net/http"

	"github.com/sondt99/gosint/hosted"
)

// Handler reads, lists and removes the scans this deployment kept.
func Handler(w http.ResponseWriter, r *http.Request) { hosted.Stored(w, r) }
