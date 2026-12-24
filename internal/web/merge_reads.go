package web

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/par"
	"github.com/mergepace/mergepace/internal/store"
)

// factReads are the reads of one pull request's facts that need only the
// pull request itself (prFactsWith), started together by startFactReads.
// A cold read of the Rules page or a merge check used to make them one
// after another; now they are under way at once, and prFactsWith takes
// each answer where it read it before, so what fails still fails there.
type factReads struct {
	changes  *par.Later[github.PullChanges]
	accounts *par.Later[headAccounts]
	people   *par.Later[*commitPeopleRead]
	ci       *par.Later[github.CI]
	alerts   *par.Later[int]
	reviews  *par.Later[[]codehost.Review]
	stop     context.CancelFunc
}

// headAccounts is who wrote and who committed the head commit.
type headAccounts struct{ author, committer github.CommitPerson }

// startFactReads starts pr's reads (factReads) under ctx; stop ends those
// still under way once the caller has what it needs. kept is an earlier
// decision's read of who made pr's commits, used when it still stands
// (commitPeopleRead.reusableFor). agentAuthors are the agent accounts in
// force: CI leaves out a success they made, as it does the pull request's
// author's and that of anyone who made one of its commits, so CI is read
// as soon as those are. trusted are the ci.trusted_statuses in force
// (#5884): a success of one of those pairs counts all the same.
func (s *Server) startFactReads(ctx context.Context, owner, name string, number int, pr *github.PullDetail, kept *commitPeopleRead, agentAuthors []string, trusted []config.TrustedStatus) *factReads {
	ctx, stop := context.WithCancel(ctx)
	head, base, baseSHA := pr.Head.SHA, pr.Base.Ref, pr.Base.SHA
	r := &factReads{stop: stop}
	r.changes = par.Go(ctx, func(ctx context.Context) (github.PullChanges, error) {
		return s.GitHub.PullChangesAt(ctx, owner, name, number, head, baseSHA)
	})
	r.accounts = par.Go(ctx, func(ctx context.Context) (headAccounts, error) {
		a, c, err := s.GitHub.CommitAccounts(ctx, owner, name, head)
		return headAccounts{a, c}, err
	})
	// Who wrote or committed any commit in the pull request (#1652): past
	// GitHub's list (250 commits), the people of the commits listed
	// (tooMany); any other error fails the decision.
	if kept.reusableFor(pr, s.Now()) {
		r.people = par.Done(kept, nil)
	} else {
		r.people = par.Go(ctx, func(ctx context.Context) (*commitPeopleRead, error) {
			at := s.Now()
			people, err := s.GitHub.PullCommitPeople(ctx, owner, name, number)
			tooMany := errors.Is(err, github.ErrTooManyCommits)
			if err != nil && !tooMany {
				return nil, err
			}
			return &commitPeopleRead{head: head, base: base, baseSHA: baseSHA, at: at, people: people, tooMany: tooMany}, nil
		})
	}
	var app int64
	if s.App != nil {
		app = s.App.ID
	}
	opener := pr.User.Login
	agents := append([]string(nil), agentAuthors...)
	trusted = slices.Clone(trusted)
	r.ci = par.Go(ctx, func(ctx context.Context) (github.CI, error) {
		a, err := r.accounts.Wait()
		if err != nil {
			return github.CI{}, err
		}
		people, err := r.people.Wait()
		if err != nil {
			return github.CI{}, err
		}
		untrusted := append([]string{opener, a.author.Login, a.committer.Login}, agents...)
		untrusted = append(untrusted, people.logins()...)
		ci, err := s.GitHub.CommitCIFor(ctx, owner, name, head, CheckName, app, base, untrusted, trusted)
		if err == nil {
			s.noteDroppedStatuses(ctx, owner+"/"+name, number, ci)
		}
		return ci, err
	})
	// The security alerts and the reviews are read once the first reads
	// came back fine, alongside CI: a pull request whose files or people
	// can't be read fails before them, and doesn't spend those reads.
	firstOK := func() error {
		if _, err := r.changes.Wait(); err != nil {
			return err
		}
		if _, err := r.accounts.Wait(); err != nil {
			return err
		}
		_, err := r.people.Wait()
		return err
	}
	r.alerts = par.Go(ctx, func(ctx context.Context) (int, error) {
		if err := firstOK(); err != nil {
			return 0, err
		}
		return s.GitHub.OpenSecurityAlerts(ctx, owner, name)
	})
	r.reviews = par.Go(ctx, func(ctx context.Context) ([]codehost.Review, error) {
		if err := firstOK(); err != nil {
			return nil, err
		}
		return s.GitHub.ChangeReviews(ctx, owner, name, number)
	})
	return r
}

// DroppedStatusStore keeps the green commit statuses a merge decision's CI
// read left out only for who posted them (Server.DroppedStatuses, #5963):
// *store.DB in production.
type DroppedStatusStore interface {
	// NoteDroppedStatuses saves what one read of a pull request saw
	// (store.DB.NoteDroppedStatuses).
	NoteDroppedStatuses(ctx context.Context, repo string, read store.DroppedRead, now time.Time) error
}

// droppedSaveFor bounds saving one read's dropped statuses.
const droppedSaveFor = 5 * time.Second

// noteDroppedStatuses saves, in the background, the statuses ci (read for
// pull request pr of repo) dropped or let count only for a trusted pair,
// from what the read already saw: no other call to the code host. The
// decision doesn't wait for it, and a save that fails only logs: the
// saved list is what the Setup row offers, never what a merge decides on.
func (s *Server) noteDroppedStatuses(ctx context.Context, repo string, pr int, ci github.CI) {
	if s.DroppedStatuses == nil {
		return
	}
	read := store.DroppedRead{PR: pr, Complete: ci.StatusesAllRead,
		Dropped: droppedFrom(ci.DroppedStatuses), Trusted: droppedFrom(ci.TrustedStatuses)}
	if len(read.Dropped) == 0 && len(read.Trusted) == 0 && !read.Complete {
		return // nothing it could save or clear
	}
	now := s.Now()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), droppedSaveFor)
	s.goBackground("save dropped statuses", func() {
		defer cancel()
		if err := s.DroppedStatuses.NoteDroppedStatuses(ctx, repo, read, now); err != nil {
			s.Log.Warn("merge check: couldn't save the statuses left out for who posted them", "repo", repo, "pr", pr, "err", err)
		}
	})
}

// droppedFrom is list as the store keeps it.
func droppedFrom(list []github.StatusAccount) []store.DroppedStatus {
	if len(list) == 0 {
		return nil
	}
	out := make([]store.DroppedStatus, 0, len(list))
	for _, a := range list {
		out = append(out, store.DroppedStatus{Name: a.Name, Login: a.Login, AccountID: a.ID})
	}
	return out
}
