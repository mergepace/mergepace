package web

import (
	"context"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/newdefaults"

	"github.com/mergepace/mergepace/internal/stuck"
)

// What to do for a pull request only the moved base branch holds when
// nothing will update it (#6095), by what is off.
const (
	behindFixUpdatesOff = "On Merging, open “A change falls behind or conflicts” and let Mergepace update it. Or press Update branch on the pull request."
	behindFixTrainCI    = "Tests don't run on the branches Mergepace makes to test pull requests together, so that never starts. Make CI run on pushes to them (see Setup), or press Update branch on the pull request."
	behindFixUpdate     = "Press Update branch on the pull request, or merge the base branch into it."
)

// behindMainFacts fills p's BehindMain facts when the hold the kept
// decision ans carries is only the fresh-base rule ("main moved"), and no
// merge train, branch update or builder start is coming for it. It reads
// only what Mergepace already has (the saved hold, the settings, the
// train's state): nothing from the code host.
func (s *Server) behindMainFacts(ctx context.Context, repo string, p *stuck.PR, ans mergeAnswer) {
	if p.Draft || !p.MergeAllowed || p.HoldWhy == "" || p.HoldSince.IsZero() {
		return
	}
	r, held := s.freshHeldSeen(repo, p.Number, ans.Head)
	if !held || !r.moved || r.behind > 0 {
		return
	}
	cfg, err := s.Router.ConfigOf(repo)
	if err != nil {
		return // unreadable settings: nothing is claimed
	}
	if cfg.ConflictsOn() || s.trainOn(ctx, repo) {
		return // a builder is started, or a train takes it
	}
	updates := cfg.BranchUpdatesOn() && s.branchUpdatesAllowed(repo) && branchUpdatesComing(ctx, s, repo, cfg)
	if updates {
		if _, gaveUp := s.branchGivenUp(repo, p.Number, ans.Head); !gaveUp {
			return // Mergepace updates the branch itself
		}
	}
	p.BehindMain, p.BehindMainSince, p.Base = true, p.HoldSince, cmpBase(ans.base)
	switch possible, _ := s.trainPossible(repo); {
	case !updates:
		p.BehindMainFix = behindFixUpdatesOff
	case possible:
		p.BehindMainFix = behindFixTrainCI
	default:
		p.BehindMainFix = behindFixUpdate
	}
}

// cmpBase is the base branch's short name for the item's words.
func cmpBase(base string) string { return branchName(base) }

// branchUpdatesComing reports whether a branch update in repo (cfg, the
// settings in force) will come as far as being told goes, reading only
// what is saved: always when a person set it, else newdefaults.Coming.
func branchUpdatesComing(ctx context.Context, s *Server, repo string, cfg config.Config) bool {
	if !cfg.BranchUpdatesDefault() {
		return true
	}
	ctx, cancel := context.WithTimeout(ctx, pageWait(newDefaultsWait))
	defer cancel()
	return newdefaults.Coming(ctx, newDefaultsOf(s), repo, newdefaults.BranchUpdates)
}
