package collect

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/sondt99/gosint/internal/ghclient"
	"github.com/sondt99/gosint/internal/model"
)

// Stars reads what the account itself starred, and when.
//
// The date is the point. One star is the cheapest action on the platform and
// means almost nothing; a dated list of them shows what the account was
// reading about in a given month and whose work it keeps coming back to.
//
// The date only comes back when the request asks for the star media type. The
// default response for the very same URL leaves starred_at out entirely, which
// is also why the transport keys its cache on the media type as well as the
// URL: otherwise a cached default response would be served to this collector
// with every date missing.
//
// It also reads the named lists the account sorts its stars into, which are
// on a page and not in the API: see starlists.go.
type Stars struct{}

// Name implements Collector.
func (Stars) Name() string { return "stars" }

type starJSON struct {
	StarredAt time.Time `json:"starred_at"`
	Repo      struct {
		FullName string `json:"full_name"`
		Private  bool   `json:"private"`
		Language string `json:"language"`
		Stars    int    `json:"stargazers_count"`
		Owner    struct {
			Login string `json:"login"`
		} `json:"owner"`
	} `json:"repo"`
}

// Collect implements Collector.
func (s Stars) Collect(ctx context.Context, t *Task) error {
	pages := t.Opts.StarPages
	if pages <= 0 {
		t.Warn(s.Name(), "what this account starred was not read in this scan")
		return nil
	}
	err := s.starred(ctx, t, pages)
	// The lists the stars are sorted into are a page of their own, read here
	// so that they add no step to the pipeline. They do not wait on the list
	// above: an account whose starred list failed, or is empty, can still
	// have them.
	s.lists(ctx, t)
	return err
}

// starred reads the starred list itself.
func (s Stars) starred(ctx context.Context, t *Task, pages int) error {
	path := fmt.Sprintf("/users/%s/starred?sort=created&direction=desc&per_page=100", t.Target)
	source := "GET /users/{login}/starred"

	var out []model.Star
	private := 0
	more, err := t.Client.PaginateMore(ctx, path, ghclient.AcceptStar, pages, func(page []byte) (bool, error) {
		var chunk []starJSON
		if err := json.Unmarshal(page, &chunk); err != nil {
			return false, err
		}
		for _, it := range chunk {
			if it.Repo.FullName == "" {
				continue
			}
			// Defensive. Scanning its own account, a token can see stars on
			// repositories nobody else can.
			if it.Repo.Private {
				private++
				continue
			}
			out = append(out, model.Star{
				Repo:      it.Repo.FullName,
				Owner:     it.Repo.Owner.Login,
				StarredAt: it.StarredAt,
				Language:  it.Repo.Language,
				Stars:     it.Repo.Stars,
				Prov:      Prov(source, model.Verified, "starred by the account, with the time GitHub recorded"),
			})
		}
		return len(chunk) > 0, nil
	})
	if err != nil && ctx.Err() == nil {
		t.Warn(s.Name(), "the starred list could not be read in full (%v), so it may be short", err)
	}
	if private > 0 {
		t.Withheld(s.Name(), "%d starred private repository/repositories were left out: only the scanning token can see them", private)
	}
	if len(out) == 0 {
		return nil
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].StarredAt.After(out[j].StarredAt) })
	t.SetStarred(out)

	// Asked of GitHub, not worked out from the rows kept. A page with one
	// private star on it keeps 99, and counting rows then missed the cut.
	if more {
		t.Warn(s.Name(), "read the newest %d starred repositories and stopped there, so older stars are not in this report", len(out))
	}

	// Whose work the account stars most often, counted by owner.
	byOwner := make(map[string]int)
	for _, st := range out {
		if !strings.EqualFold(st.Owner, t.Target) {
			byOwner[st.Owner]++
		}
	}
	t.AddStats(
		model.Stat{Label: "Starred repositories read", Value: len(out), Note: "newest first, each with the date it was starred"},
		model.Stat{Label: "Distinct owners starred", Value: len(byOwner), Note: "accounts and organizations whose repositories this account starred"},
	)
	return nil
}
