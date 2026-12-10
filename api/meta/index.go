// Package handler is the Vercel Function entrypoint for GET /api/meta.
package handler

import (
	"net/http"

	"github.com/sondt99/git-o-sint/internal/hosted"
)

// Handler reports the deployment mode and its limits.
func Handler(w http.ResponseWriter, r *http.Request) { hosted.Meta(w, r) }
