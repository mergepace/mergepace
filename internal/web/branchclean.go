package web

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/branchclean"
	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/duework"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/levels"
)

// Agents' leftover branches (#1647): the wiring of internal/branchclean.
// The logic is there; this file only hands it the code host, the facts
// Mergepace keeps and the setting in force.

// LeftoverJobName is the due-work job that looks at each repository's
// branches; keep it the same between versions (its saved rows).
const LeftoverJobName = "leftover branches"

// leftoverStore is the database's part for leftover branches
// (*store.DB). It is read from BranchPushes, the same database, so the
// Server needs no field of its own; without a database it is nil and
// nothing is looked at or deleted.
type leftoverStore interface {
	branchclean.Store
	LeftoverLook(ctx context.Context, repo string) (branchclean.Look, bool, error)
}

func (s *Server) leftovers() leftoverStore {
	st, _ := s.BranchPushes.(leftoverStore)
	return st
}

// LeftoverJob is the per-repository job that looks at repos' branches on
// the due-work schedule (never on a page view) and, where the setting is
// on, deletes agents' leftovers, a few each round. It follows each
// repository's pace: none while it is quiet (a visit or an event starts it
// again).
func (s *Server) LeftoverJob(repos func(context.Context) ([]string, error)) duework.Job {
	return duework.Job{Name: LeftoverJobName, Repos: repos, Loop: true, Run: func(ctx context.Context, repo string, now time.Time) (time.Time, error) {
		if s.leftovers() == nil {
			return time.Time{}, nil // no database: nothing to save a look in
		}
		if _, stopped := s.SetupPace(repo); stopped {
			return time.Time{}, nil
		}
		wait := s.leftoverWait(ctx, repo)
		if last := duework.LastRun(ctx); !last.IsZero() && now.Before(branchclean.Next(wait > 0, last)) {
			return branchclean.Next(wait > 0, last), nil // saved: a cold start doesn't look again
		}
		ctx = integration.WithPriority(integration.WithCaller(ctx, "leftover branches"), integration.Background)
		if _, err := s.leftoverSweeper(ctx, repo).Look(ctx, branchclean.Round{Repo: repo, RepoID: s.leftoverRepoID(ctx, repo), Pattern: s.leftoverPattern(ctx, repo), Wait: wait, Now: now}); err != nil && !errors.Is(err, branchclean.ErrNoHost) {
			s.Log.Warn("leftover branches: couldn't look at the branches; Mergepace tries again later, and deletes nothing it couldn't check", "repo", repo, "err", err)
		}
		return branchclean.Next(wait > 0, now), nil
	}}
}

// leftoverWait is the setting in force for repo: 0 (off) when it can't
// be read.
func (s *Server) leftoverWait(ctx context.Context, repo string) time.Duration {
	if s.Router == nil {
		return 0
	}
	cfg, err := s.Router.ConfigOf(repo)
	if err != nil {
		return 0
	}
	if s.Settings == nil {
		return config.LeftoverWait(cfg.LeftoverBranches)
	}
	lv, err := s.readLevels(ctx, repo, s.readRepoID(ctx, repo))
	switch {
	case err != nil:
		return 0
	case lv == nil:
		return config.LeftoverWait(cfg.LeftoverBranches)
	}
	return levels.LeftoverWait(lv.eff, cfg)
}

// leftoverPattern is repo's branch name pattern in force (namingAt).
func (s *Server) leftoverPattern(ctx context.Context, repo string) string {
	return s.namingAt(ctx, repo, s.readRepoID(ctx, repo)).Pattern
}

// leftoverRepoID is repo's stable ID on the main code host, "" when it
// can't be read (the host's reads then fail, and nothing is deleted).
func (s *Server) leftoverRepoID(ctx context.Context, repo string) string {
	id, _ := s.checkRepoID(ctx, repo, false)
	return id
}

// leftoverSweeper is the sweeper for repo: on the main code host only, and
// only when it lists branches (codehost.BranchLister); otherwise its look
// says the host can't.
func (s *Server) leftoverSweeper(ctx context.Context, repo string) branchclean.Sweeper {
	sw := branchclean.Sweeper{Store: s.leftovers(), Record: s.recordLeftover}
	h := s.revertHost()
	if h == nil || sourceElsewhere(s.Router, repo) != nil {
		return sw
	}
	lister, ok := h.(codehost.BranchLister)
	if !ok || !h.Caps().Has(codehost.CapTrain) {
		return sw
	}
	sw.Host = leftoverHost{BranchLister: lister, Host: h}
	sw.Reader = leftoverReader{s: s, h: h}
	return sw
}

// leftoverHost is the code host's branch reads and its DeleteBranch.
type leftoverHost struct {
	codehost.BranchLister
	codehost.Host
}

func (h leftoverHost) DeleteBranch(ctx context.Context, repoID, branch string) error {
	return h.Host.DeleteBranch(ctx, repoID, branch)
}

// recordLeftover puts a delete in the history.
func (s *Server) recordLeftover(d branchclean.Deleted) {
	if s.Events == nil {
		return
	}
	mark := events.BranchMergeUnread
	switch d.NeverMerged {
	case branchclean.Yes:
		mark = events.BranchNeverMerged
	case branchclean.No:
		mark = events.BranchMerged
	}
	s.Events.Add(events.Event{At: d.At, Repo: d.Repo, Kind: events.BranchDeleted, Agent: "Mergepace", Task: "#" + strconv.Itoa(d.Task),
		Detail: events.BranchDeletedDetail(d.Head, mark, d.Branch)})
}

// leftoverReader is the facts a look reads besides the branches: from the
// code host (the default branch, open pull requests), the task source (the
// issue), the claims and the saved pushes.
type leftoverReader struct {
	s *Server
	h codehost.Host
}

func (r leftoverReader) DefaultBranch(ctx context.Context, repo string) (string, error) {
	info, err := r.h.Repo(ctx, repo)
	return info.DefaultBranch, err
}

func (r leftoverReader) OpenChanges(ctx context.Context, repo string) ([]codehost.Change, error) {
	id, err := r.s.checkRepoID(ctx, repo, false)
	if err != nil {
		return nil, err
	}
	return r.h.OpenChanges(ctx, id)
}

// issueStater is the task source's read of one issue's state.
type issueStater interface {
	IssueState(ctx context.Context, owner, name string, number int) (string, error)
}

func (r leftoverReader) IssueState(ctx context.Context, repo string, n int) (string, error) {
	if r.s.Router == nil {
		return "", codehost.ErrUnsupported
	}
	src, ok := r.s.Router.SrcOf(repo).(issueStater)
	owner, name, found := strings.Cut(repo, "/")
	if !ok || !found {
		return "", codehost.ErrUnsupported
	}
	return src.IssueState(ctx, owner, name, n)
}

func (r leftoverReader) Claimed(_ context.Context, repo, task, branch string) (bool, error) {
	if r.s.Router == nil || r.s.Router.Leases == nil {
		return false, codehost.ErrUnsupported
	}
	live, err := r.s.Router.Leases.ReadActive(repo, r.s.Now())
	if err != nil {
		return false, err
	}
	for _, l := range live {
		if strings.EqualFold(l.Task, task) || l.Task == branch {
			return true, nil
		}
	}
	return false, nil
}

func (r leftoverReader) LastPush(ctx context.Context, repo, branch string) (time.Time, bool, error) {
	if r.s.BranchPushes == nil {
		return time.Time{}, false, codehost.ErrUnsupported
	}
	pushes, err := r.s.BranchPushes.BranchPushes(ctx, repo, branch)
	if err != nil {
		return time.Time{}, false, err
	}
	at, ok := pushes[branch]
	return at, ok, nil
}

// leftoverLines are the lines a change of the setting at repo's level adds
// to its confirmation when it deletes more than before: from the saved
// look, never a read of the code host.
func (s *Server) leftoverLines(ctx context.Context, repo string) []string {
	st := s.leftovers()
	if st == nil || repo == "" {
		return nil
	}
	l, found, err := st.LeftoverLook(ctx, repo)
	if err != nil {
		return []string{"Looser: Mergepace couldn't read which branches it would delete just now."}
	}
	return branchclean.Lines(l, found, s.Now())
}
