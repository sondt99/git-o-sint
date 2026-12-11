package collect

import (
	"context"
	"fmt"
	"sort"

	"github.com/sondt99/gosint/internal/model"
)

// Discussions reads the public discussions the account took part in: the
// ones it opened, and the ones somebody else opened that it commented in.
//
// Issues, pull requests and reviews were already collected. Discussions were
// not, and for many projects that is where questions, proposals and
// announcements now happen. An account can be active in public and have none
// of it show up in a report that reads only the older surfaces.
//
// With a token the GraphQL search answers in one request for each of the two
// roles. Without one the search page of github.com is read, ten results to a
// page. See discussion_search.go for what each of them can and cannot do.
type Discussions struct{}

// Name implements Collector.
func (Discussions) Name() string { return "discussions" }

// discussionsPerRequest is how many discussions one GraphQL request is
// asked for, per page of the plan.
const discussionsPerRequest = 50

// Collect implements Collector.
func (d Discussions) Collect(ctx context.Context, t *Task) error {
	pages := t.Opts.DiscussionPages
	if pages <= 0 {
		t.Warn(d.Name(), "discussions this account took part in were not read in this scan")
		return nil
	}
	roles := []struct {
		role, query, label, what string
	}{
		{"opened", fmt.Sprintf("author:%s is:public", t.Target),
			"Discussions opened", "discussions this account opened"},
		// Its own discussions are left out of the second list: a reply in a
		// thread it opened is already counted by the first.
		{"commented", fmt.Sprintf("commenter:%s is:public -author:%s", t.Target, t.Target),
			"Discussions commented in", "discussions this account commented in"},
	}

	var all []model.Discussion
	for _, r := range roles {
		hits, total, source, err := d.read(ctx, t, r.query, r.what, pages)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			t.Warn(d.Name(), "the %s could not be searched (%v), so an absence of them here means nothing", r.what, err)
			continue
		}
		for _, h := range hits {
			all = append(all, model.Discussion{
				Role: r.role, Repo: h.Repo, Number: h.Number, Title: h.Title, Author: h.Opener,
				Comments: h.Comments, CreatedAt: h.Created, UpdatedAt: h.Updated, URL: h.URL,
				Prov: Prov(source, model.Verified, "returned by a search for "+r.what),
			})
		}
		if total > len(hits) {
			t.Warn(d.Name(), "read %d of %d %s, so the rest are not listed. The total is what the search reports", len(hits), total, r.what)
		}
		t.AddStats(model.Stat{Label: r.label, Value: total, Note: "in public repositories, as the search reports it"})
	}

	sort.SliceStable(all, func(i, j int) bool { return all[i].UpdatedAt.After(all[j].UpdatedAt) })
	if len(all) > 0 {
		t.SetDiscussions(all)
	}
	return nil
}

// read searches for one role's discussions and says which source answered.
// With a token it asks the API, and falls back to the page if that fails.
// Without one the page is all there is.
func (d Discussions) read(ctx context.Context, t *Task, query, what string, pages int) (hits []discussionHit, total int, source string, err error) {
	if !t.Anonymous() {
		var private int
		hits, total, private, err = searchDiscussionsGraph(ctx, t, d.Name(), "the search for "+what, query, pages*discussionsPerRequest)
		if err == nil {
			if private > 0 {
				t.Withheld(d.Name(), "%d of the %s are in private repositories and were left out: only the scanning token can see them", private, what)
			}
			return hits, total, discussionGraphSource, nil
		}
		if ctx.Err() != nil {
			return nil, 0, "", err
		}
	}
	for page := 1; page <= pages; page++ {
		batch, count, offered, perr := searchDiscussionsPage(ctx, t, query, page)
		if perr != nil {
			if page == 1 {
				return nil, 0, "", perr
			}
			// Later pages failing leaves the earlier ones, and the total
			// against them says the list is short.
			break
		}
		hits, total = append(hits, batch...), count
		if page >= offered || len(batch) == 0 {
			break
		}
	}
	return hits, total, discussionPageSource, nil
}
