package collect

import (
	"sort"
	"strings"

	"github.com/sondt99/gosint/internal/model"
)

// basisRank orders the reasons an account elsewhere is tied to the target,
// strongest first. An unknown basis ranks last, below a shared name.
var basisRank = map[string]int{
	model.BasisProof:    0,
	model.BasisLogin:    1,
	model.BasisDeclared: 2,
	model.BasisPackages: 3,
	model.BasisAddress:  4,
	model.BasisSameName: 5,
}

func basisOrder(basis string) int {
	if r, ok := basisRank[basis]; ok {
		return r
	}
	return len(basisRank)
}

// presenceKey identifies one account on one service. The handle is compared
// without case, as every service here does. An entry with no handle is known
// only by its address.
func presenceKey(p model.Presence) string {
	id := strings.ToLower(strings.TrimSpace(p.Handle))
	if id == "" {
		id = strings.ToLower(strings.TrimRight(strings.TrimSpace(p.URL), "/"))
	}
	return strings.ToLower(p.Platform) + "\x00" + id
}

// mergePresence adds found to have. The same account reached two ways is one
// account: it is kept on the stronger basis, and what the weaker entry knew
// that the stronger did not is carried over. A shared name that a proof later
// confirms must not stay in the report as a second, weaker row.
func mergePresence(have, found []model.Presence) []model.Presence {
	index := make(map[string]int, len(have))
	for i, p := range have {
		index[presenceKey(p)] = i
	}
	for _, p := range found {
		if p.Platform == "" || (p.Handle == "" && p.URL == "") {
			continue
		}
		key := presenceKey(p)
		i, seen := index[key]
		if !seen {
			index[key] = len(have)
			have = append(have, p)
			continue
		}
		keep, other := have[i], p
		if basisOrder(p.Basis) < basisOrder(keep.Basis) {
			keep, other = p, keep
		}
		if keep.URL == "" {
			keep.URL = other.URL
		}
		if keep.Name == "" {
			keep.Name = other.Name
		}
		if keep.Detail == "" {
			keep.Detail = other.Detail
		}
		have[i] = keep
	}
	sort.SliceStable(have, func(i, j int) bool {
		if a, b := basisOrder(have[i].Basis), basisOrder(have[j].Basis); a != b {
			return a < b
		}
		if have[i].Platform != have[j].Platform {
			return have[i].Platform < have[j].Platform
		}
		return strings.ToLower(have[i].Handle) < strings.ToLower(have[j].Handle)
	})
	return have
}
