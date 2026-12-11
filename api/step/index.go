// Package handler is the Vercel Function entrypoint for POST /api/step.
package handler

import (
	"net/http"

	"github.com/sondt99/gosint/hosted"
)

// Handler runs one collector of a scan, continuing from the report the page holds.
func Handler(w http.ResponseWriter, r *http.Request) { hosted.Step(w, r) }
