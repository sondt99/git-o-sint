// Package handler is the Vercel Function entrypoint for POST /api/scan.
//
// Vercel's Go runtime builds each file under api/ into its own function and
// expects exactly one exported http.HandlerFunc in it, so every route gets its
// own directory and the real work lives in internal/hosted.
package handler

import (
	"net/http"

	"github.com/sondt99/git-o-sint/internal/hosted"
)

// Handler runs one bounded, hosted scan.
func Handler(w http.ResponseWriter, r *http.Request) { hosted.Scan(w, r) }
