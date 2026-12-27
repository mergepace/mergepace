package dispatch

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/reviewkinds"
)

// RepoIDReader is a Store that reads a repository's current code host and
// ID (kept for a while, so most runs read nothing new): both "" when they
// can't be read now. The dispatcher's store in cmd/mergepace is one.
type RepoIDReader interface {
	RepoIDOf(ctx context.Context, repo string) (host, id string)
}

// ReplacedWhy is the hold's words for a launcher saved for an earlier
// repository of the same name (launcher.ErrReplaced, #56): it starts
// nothing until an admin presses "Use for this repository" on its row.
const ReplacedWhy = "from the replaced repository, so it starts nothing: an admin presses Use for this repository on its row on the Agents page"

// replacedLaunchers is gone (Runner.AddersGone's answer, may be nil) with
// each of repo's own launchers that belongs to an earlier repository of
// the same name (launcher.Launcher.UsableFor gives launcher.ErrReplaced)
// added with ReplacedWhy (#56): the Today page already says such
// launchers aren't used, so they start nothing either, and their reviewer
// runs never get approval keys bound to the old repository. Launchers at
// an organization or a project are found by the repository's ID already
// (store.LaunchersInForce) and aren't checked here.
//
// Only a known current ID that differs counts. While the ID can't be read
// (both ""), or the store can't read it, nothing is added: that is no sign
// of a replaced repository, and the run reads the repository's facts from
// the code host next, which stops it when the code host can't be reached.
func (r *Runner) replacedLaunchers(ctx context.Context, repo string, launchers []launcher.Launcher, gone map[string]string) map[string]string {
	ids, ok := r.Store.(RepoIDReader)
	if !ok {
		return gone
	}
	var host, id string
	read := false
	for _, l := range launchers {
		if l.Shared() || l.RepoID == "" || gone[l.ID] != "" {
			continue
		}
		if !read {
			host, id = ids.RepoIDOf(ctx, repo)
			read = true
			if host == "" || id == "" {
				return gone
			}
		}
		if !errors.Is(l.UsableFor(repo, host, id), launcher.ErrReplaced) {
			continue
		}
		if gone == nil {
			gone = map[string]string{}
		}
		gone[l.ID] = ReplacedWhy
	}
	return gone
}

// KindConnection is the connection a kind of work names for its builders
// to try first, and that kind's name.
type KindConnection struct {
	Kind       string
	Connection string
}

// FreeTask is what FirstConnections reads of one free task: its tier, and
// the paths and labels that call the kinds of work. Files and labels only:
// never the task's text.
type FreeTask struct {
	Tier   Tier
	Paths  []string
	Labels []string
}

// FirstConnections is, per tier, the connection named by the first free
// task of that tier (free, in hand-out order: the one a builder of that
// tier takes first): the first of the kinds it calls (reviewkinds.ForTask,
// the same kinds its builder is told) that names a connection. A tier whose
// first task names none has no entry, nor does a task with no tier (the
// fix-main task). Nil when no kind in force names a connection.
func FirstConnections(ks []reviewkinds.Kind, free []FreeTask) map[Tier]KindConnection {
	named := false
	for _, k := range ks {
		named = named || (k.Builders != nil && strings.TrimSpace(k.Builders.Connection) != "")
	}
	if !named {
		return nil
	}
	var out map[Tier]KindConnection
	seen := map[Tier]bool{}
	for _, t := range free {
		if t.Tier == "" || seen[t.Tier] {
			continue
		}
		seen[t.Tier] = true
		for _, k := range reviewkinds.ForTask(ks, reviewkinds.Task{Paths: t.Paths, Labels: t.Labels}) {
			if c := strings.TrimSpace(k.Builders.Connection); c != "" {
				if out == nil {
					out = map[Tier]KindConnection{}
				}
				out[t.Tier] = KindConnection{Kind: k.Name, Connection: c}
				break
			}
		}
	}
	return out
}

// connectionFirst starts new work s through the connection its first free
// task's kind of work names (RepoFacts.FirstConnection), while that one has
// a free place: usable now (BuilderLaunchers: not paused, broken, gone or
// at its limits), of the task's tier or stronger, and not already starting
// someone this run. Otherwise s is left as it was, so any other connection
// takes the task at once: an order, not a condition, and the same when its
// place is gone by the time the run starts it (Preferred, pickFor). The
// start counts in
// the same limits and budgets as any other (start), and its line says why
// this connection was picked.
func (d *decider) connectionFirst(s *StartRequest) {
	kc, ok := d.f.FirstConnection[ParseTier(string(s.Tier))]
	if !ok || kc.Connection == "" {
		return
	}
	for _, st := range d.out.Starts {
		if strings.EqualFold(st.Launcher, kc.Connection) {
			return // its place is taken this run
		}
	}
	for _, l := range d.f.BuilderLaunchers {
		if !strings.EqualFold(l.ID, kc.Connection) || !TierAtMost(s.Tier, l.Tier) {
			continue
		}
		s.Launcher, s.LauncherTier = l.ID, ParseTier(string(l.Tier))
		s.Preferred = fmt.Sprintf(" Started through %s: the first free task is %s work, which goes to that connection first.", l.ID, kc.Kind)
		s.Reason += s.Preferred
		return
	}
}

// Through is s as started through launcher id: a launcher s only preferred
// (Preferred) that isn't id leaves s naming none, without the sentence that
// said it was picked.
func (s StartRequest) Through(id string) StartRequest {
	if s.Preferred == "" || s.Launcher == id {
		return s
	}
	s.Reason = strings.Replace(s.Reason, s.Preferred, "", 1)
	s.Launcher, s.LauncherTier, s.Preferred = "", ParseTier(string(s.Tier)), ""
	return s
}
