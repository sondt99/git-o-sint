// Package handler is the Vercel Function entrypoint for GET /api/repo.
package handler

import (
	"net/http"

	"github.com/sondt99/gosint/hosted"
)

// Handler reads one repository's commit history, bounded by the function's
// time limit.
func Handler(w http.ResponseWriter, r *http.Request) { hosted.RepoHistory(w, r) }
