package web

import (
	"context"
	"strings"
	"sync"

	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/listcache"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
)

// newSeenMax bounds the repositories newSeen remembers; past it, the
// organization with the most of them forgets its oldest first (never
// another organization's), so a repository may be checked once more
// (which saves nothing for one Mergepace already knows).
const newSeenMax = 10000

// newSeen remembers the repositories startNewSeen checked on this server
// copy, so each is checked once.
type newSeen struct {
	once sync.Once
	seen *listcache.LRU[string, struct{}]
}

// first reports whether repo (any case) wasn't checked yet, and notes it.
func (n *newSeen) first(repo string) bool {
	n.once.Do(func() {
		n.seen = listcache.NewLRU[string, struct{}](newSeenMax, newSeenMax, seenOwner)
	})
	key := strings.ToLower(repo)
	// The check and the note are not one step, so two calls for a new
	// repository at once may both say first; the check is harmless twice.
	if _, ok := n.seen.Get(key); ok {
		return false
	}
	n.seen.Put(key, struct{}{})
	return true
}

// startNewSeen starts repo on the NewRepoUsage preset (Small,
// Settings.StartNew) the first time a server without the GitHub App sees
// it (#1465). Such a server gets no installation event (startNewRepos), so
// the first webhook or agent call naming the repository is its first
// sight; callers call this before recording anything for it. Only a
// repository with no saved settings and nothing recorded at all
// (noEvents, as startWatching checks) is new: one Mergepace has worked
// with keeps what it has. While that can't be told, nothing is saved (the
// defaults stay, as before). StartNew never saves a size looser than
// the defaults in force; the one line that does get looser, on purpose and only
// for a new repository, is an approval carrying over (newRepoStart, #1319). It starts the repository watching too, as the
// installation event does (startWatching, #1612). Each repository is checked once per server copy.
func (s *Server) startNewSeen(ctx context.Context, repo string) {
	if s.App != nil || s.Settings == nil || s.Events == nil || !validRepo(repo) || !s.settingsReady() {
		return
	}
	if !s.newSeen.first(repo) {
		return
	}
	if _, saved := s.Settings.Get(repo); saved || !s.noEvents(ctx, repo) {
		return
	}
	done, err := s.Settings.StartNew(repo, newRepoBy, s.Now(), newRepoStart(ctx, s, repo)...)
	switch {
	case err != nil:
		s.Log.Warn("new repository: couldn't start it on Small; it keeps the defaults", "repo", repo, "err", err)
	case done:
		s.Log.Info("settings saved", "repo", repo, "by", newRepoBy, "setting", "usage_"+settings.NewRepoUsage)
		// Its level too, so it never runs with the server's larger count
		// once levels are read.
		s.heldToLevel(ctx, repo, levels.Agents, levels.ApprovalCarriesOver)
		s.afterSettings(repo)
	}
	// Watch only too, as an App install does (startWatching re-checks
	// everything and only makes the mode stricter).
	s.startWatching(ctx, repo)
}

// newRepoStart is what a new repository starts with beside the Small
// preset (#1319): an approval that counts after main is merged in, unless a
// level above (an organization, a project or the server) locks it off or
// allows only stricter, or that can't be told (nothing is saved then, so
// it stays off). Without saved levels nothing is above the repository.
func newRepoStart(ctx context.Context, s *Server, repo string) []settings.StartOpt {
	if s.levelsStore() == nil {
		return []settings.StartOpt{settings.WithCarryOver()}
	}
	if carryOverAllowed(ctx, s, repo) {
		return []settings.StartOpt{settings.WithCarryOver()}
	}
	return nil
}

// carryOverAllowed says whether the repository may set the carry-over on
// at its own level (the same check as a person's save, heldAllowed).
func carryOverAllowed(ctx context.Context, s *Server, repo string) bool {
	ctx, cancel := context.WithTimeout(ctx, pageWait(heldSaveWait))
	defer cancel()
	db := s.levelsStore()
	r, err := s.levelsRepo(ctx, repo, s.readRepoID(ctx, repo))
	if err != nil {
		return false
	}
	chain, err := db.ReadChain(ctx, r)
	if err != nil {
		return false
	}
	ensureRepoLevel(&chain.Repo, r)
	server, _ := s.serverLevel()
	return heldAllowed(chain, server, []store.Change{{Setting: levels.ApprovalCarriesOver, Op: store.SetValue, Value: true}}) == nil
}

// ensureRepoLevel gives a chain an empty repository level for r when none is
// saved yet, so a check or a save can treat it like any other level.
func ensureRepoLevel(level **store.StoredLevel, r store.Repository) {
	if *level == nil {
		*level = &store.StoredLevel{Level: levels.Level{Ref: levels.Ref{Kind: levels.Repo, ID: store.RepoKey(r.Host, r.RepoID), Name: r.Name}}}
	}
}
