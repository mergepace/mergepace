package web

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"slices"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/settings"
)

// repoIDRead is a repository's current ID as settingsChecked reads it.
type repoIDRead struct {
	// byID: RepoIDs is set, so settings are read for the ID (host and id,
	// both "" while it can't be read). Without it, by name.
	byID     bool
	host, id string
}

// key tells two reads apart: equal keys are the same repository.
func (r repoIDRead) key() string {
	if !r.byID {
		return ""
	}
	return r.host + "/" + r.id
}

// readRepoID reads repo's current ID for settingsAt (within 10 seconds).
// Under keptIDsOnly it reads only the ID kept in memory (RepoIDs.Cached),
// never the code host: one not kept counts as unreadable, as when the
// code host can't be reached.
func (s *Server) readRepoID(ctx context.Context, repo string) repoIDRead {
	if s.RepoIDs == nil {
		return repoIDRead{}
	}
	if keptIDs(ctx) {
		if h, i, elsewhere := identElsewhere(ctx, s.Router, repo); elsewhere {
			return repoIDRead{byID: true, host: h, id: i}
		}
		if s.GitHub == nil || s.GitHub.Host() == "" {
			return repoIDRead{byID: true}
		}
		id, err := s.RepoIDs.Cached(repo)
		if err != nil {
			return repoIDRead{byID: true}
		}
		return repoIDRead{byID: true, host: s.GitHub.Host(), id: id}
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	host, id := s.CurrentRepoID(ctx, repo)
	return repoIDRead{byID: true, host: host, id: id}
}

// keptIDsKey marks a context whose repository ID reads use only the IDs
// kept in memory (keptIDsOnly).
type keptIDsKey struct{}

// keptIDsOnly is ctx for a page that must not read the code host (Your
// repositories): readRepoID under it, and so the Setup badge's count
// (setupTab, setupIDStop), uses only the IDs kept in memory.
func keptIDsOnly(ctx context.Context) context.Context {
	return context.WithValue(ctx, keptIDsKey{}, true)
}

// keptIDs says whether ctx is keptIDsOnly's.
func keptIDs(ctx context.Context) bool {
	on, _ := ctx.Value(keptIDsKey{}).(bool)
	return on
}

// settingsAt is settingsChecked for the ID rid already read.
func (s *Server) settingsAt(repo string, rid repoIDRead) (st settings.Settings, own bool, err error) {
	if !rid.byID {
		st, own = s.Settings.Get(repo)
		if !own {
			st = s.Settings.For(repo)
		}
		return st, own, nil
	}
	return s.Settings.CheckedSaved(repo, rid.host, rid.id)
}

// configChecked is settingsChecked as the full settings in force, with
// the repository's found entries joined in (withFound): with
// settings.ErrReplaced the server's defaults; on any other error it must
// not be used.
func (s *Server) configChecked(ctx context.Context, repo string) (config.Config, error) {
	cfg, _, err := s.configAt(ctx, repo, s.readRepoID(ctx, repo))
	return cfg, err
}

// configAt is configChecked for the ID rid already read, also saying
// whether that read of the found entries could load the saved ones
// (withFound). Once the switch is on, the settings levels hold are those
// in force at levels (configLevels).
func (s *Server) configAt(ctx context.Context, repo string, rid repoIDRead) (config.Config, foundLoad, error) {
	lv, err := s.readLevels(ctx, repo, rid)
	if err != nil {
		return config.Config{}, foundLoaded, err
	}
	cfg, load, _, err := s.configLevels(ctx, repo, rid, lv)
	return cfg, load, err
}

// configLevels is configAt with the settings at levels lv already read (nil
// while the switch is off), also giving the merge sets a pull request is
// decided with (levels.Effective.MergeSets, each with its risky files
// filled in, found entries joined): nil while the switch is off. The last
// set's rules are cfg.Merge.
func (s *Server) configLevels(ctx context.Context, repo string, rid repoIDRead, lv *levelsRead) (cfg config.Config, load foundLoad, sets []levels.MergeSet, err error) {
	var off []string
	if s.Settings == nil {
		cfg = s.Config
	} else if cfg, off, err = s.savedConfigAt(repo, rid); settingsStop(err) {
		return cfg, foundLoaded, nil, err
	}
	if lv != nil {
		var lerr error
		if cfg, off, lerr = effectiveConfig(cfg, lv.eff); lerr != nil {
			return config.Config{}, foundLoaded, nil, lerr
		}
		cfg = s.withServerAgents(cfg)
	}
	cfg, load, risky := s.withFoundRisky(ctx, repo, cfg, off)
	if lv != nil {
		sets = slices.Clone(lv.eff.WithFound(risky).MergeSets)
		server := serverDetection(s.Config)
		for i := range sets {
			sets[i].Policy = setPolicy(sets[i])
			sets[i].Agents = server.Add(sets[i].Agents)
		}
		// The set in force is decided with exactly the rules the rest of
		// the decision reads (the brake, the found entries joined).
		sets[len(sets)-1].Policy = cfg.Merge
	}
	return cfg, load, sets, err
}

// savedConfigAt is configAt without the found entries: the settings as
// saved (or the server's), which the forms show and a save changes. off is
// the repository's own risky_found_off (none with the server's settings).
func (s *Server) savedConfigAt(repo string, rid repoIDRead) (cfg config.Config, off []string, err error) {
	st, own, err := s.settingsAt(repo, rid)
	switch {
	case settingsStop(err):
		return config.Config{}, nil, err
	case !own:
		return s.Settings.Base, nil, err
	}
	return st.Apply(s.Settings.Base), st.RiskyFoundOff, nil
}

// withFound is cfg, the settings in force for repo, with the entries found
// in the repository's own files joined in, minus off (settings.JoinFound;
// ui design, "Lists found in each repository"): the risky ones join the
// risky-files list every decision, task tier, Overview and check run
// reads, the generated ones the generated files. They come from the tree
// cache pages and routing share, read through the pages' code host at most
// once per head, else the last saved ones; with none found or saved yet
// cfg is used alone. The read waits at most foundWait (longer than the
// tree cache's own ReadTimeout, so a slow but working code host is still
// read, as before), so a caller holding a repository's lock isn't held up
// past it; cut short, the entries kept or saved are in force. load says
// whether this read could load the saved entries, and if not why
// (foundLoad), so a decision explains its own read, not another's.
func (s *Server) withFound(ctx context.Context, repo string, cfg config.Config, off []string) (config.Config, foundLoad) {
	cfg, load, _ := s.withFoundRisky(ctx, repo, cfg, off)
	return cfg, load
}

// withFoundRisky is withFound, also giving the risky entries it joined in
// (with settings.Unknown while the saved ones can't be read), for the
// merge sets of other levels (levels.Effective.WithFound).
func (s *Server) withFoundRisky(ctx context.Context, repo string, cfg config.Config, off []string) (config.Config, foundLoad, []string) {
	ctx, cancel := context.WithTimeout(ctx, s.foundWaitFor())
	defer cancel()
	found := s.foundNow(ctx, repo)
	if s.pickers.foundChanged(repo, foundHash(found)) {
		// Decisions kept from the old entries would be used until they
		// expire: decide again with the new ones.
		s.forgetMerge(repo)
	}
	load := foundLoaded
	switch {
	case !found.CantLoad:
	case found.Busy:
		// The wait ran out before the saved entries were asked for:
		// another read of the repository held its turn, reading the code
		// host. Still unknown (fail closed), but nothing is known wrong
		// with the database.
		load = foundBusy
	default:
		load = foundCantLoad
	}
	// The risky entries joined, as an empty policy takes them (those the
	// presets' list already has are risky for every set anyway).
	risky := settings.JoinFound(config.Config{}, found, off).Merge.Found
	return settings.JoinFound(cfg, found, off), load, risky
}

// foundLoad is whether a read of a repository's found entries (withFound)
// could load the saved ones. Whenever it couldn't, every file counts as
// risky (fail closed); the two reasons differ only in what a decision
// says.
type foundLoad uint8

const (
	// foundLoaded: loaded, or no database keeps them.
	foundLoaded foundLoad = iota
	// foundCantLoad: the database didn't answer (or is off).
	foundCantLoad
	// foundBusy: the wait ran out while another read of the same
	// repository's entries held its turn, before the database was asked.
	foundBusy
)

// foundHash is what of f changes a decision: its entries, and whether the
// saved ones can't be read (then every file counts as risky).
func foundHash(f codehost.FoundNow) [32]byte {
	b, _ := json.Marshal(struct {
		Lists    any
		CantLoad bool
	}{f.Lists, f.CantLoad})
	return sha256.Sum256(b)
}

// foundWait bounds one read of a repository's found entries (withFound):
// a read already under way for the repository (the tree cache reads one at
// a time per repository), then this one's own head, tree, CODEOWNERS and
// .gitattributes reads, which share codehost.ReadTimeout, then the saved
// entries. Shorter than that, a read a slow code host would finish is cut
// short and counted as failed, and only the saved entries apply: looser
// than reading them.
const foundWait = 2*codehost.ReadTimeout + 5*time.Second

// foundWaitFor is foundWait, or the server's own limit (foundWaitTest).
func (s *Server) foundWaitFor() time.Duration {
	if s.foundWaitTest > 0 {
		return s.foundWaitTest
	}
	return foundWait
}

// policyWithFound is p, rules as shown on the Merging page (saved or an
// unsaved preview), with repo's found entries joined in, minus the
// found entries turned off in force (foundOffInForce, withFound): what
// those rules would decide in force.
func (s *Server) policyWithFound(ctx context.Context, repo string, p mergerule.Policy) mergerule.Policy {
	cfg, _ := s.withFound(ctx, repo, config.Config{Merge: p}, s.foundOffInForce(ctx, repo))
	return cfg.Merge
}

// foundOffInForce is the found entries repo turns off as the rules in
// force read them (configLevels): once the switch is on, the value the
// levels put in force (a lock or "only stricter" from above wins over the
// repository's own list), else the repository's own saved
// risky_found_off. When the settings or the levels can't be read, nothing
// is turned off (fail closed).
func (s *Server) foundOffInForce(ctx context.Context, repo string) []string {
	if s.Settings == nil {
		return nil
	}
	rid := s.readRepoID(ctx, repo)
	lv, err := s.readLevels(ctx, repo, rid)
	switch {
	case err != nil:
		return nil
	case lv != nil:
		off, _ := lv.eff.Get(levels.RiskyFoundOff).Value.([]string)
		return slices.Clone(off)
	}
	_, off, err := s.savedConfigAt(repo, rid)
	if settingsStop(err) {
		return nil
	}
	return off
}
