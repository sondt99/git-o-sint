// Package handler is the Vercel Function entrypoint for POST /api/scan.
//
// Vercel's Go runtime builds each file under api/ into its own function and
// expects exactly one exported http.HandlerFunc in it, so every route gets its
// own directory and the real work lives in internal/hosted.
// Its tests are in hosted/entrypoints_test.go: a test file here would be
// globbed by the Vercel runtime as another function to build.
package handler

import (
	"net/http"

	"github.com/sondt99/gosint/hosted"
)

// Handler runs one bounded, hosted scan.
func Handler(w http.ResponseWriter, r *http.Request) { hosted.Scan(w, r) }
