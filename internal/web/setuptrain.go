package web

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/mergepace/mergepace/internal/mergequeue"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/setupcheck"
)

// trainCIExample is the example the train's Setup row gives for making CI
// run on pushes to the train's branches, in the words of the workflow reader
// wired today (SetupMergeQueueCI reads GitHub Actions files).
const trainCIExample = "on: push: branches: ['" + mergequeue.TrainPrefix + "**']"

// trainUpToDate keeps whether the code host wants branches up to date, per
// repository, so a Setup round never reads it more than once in 10 minutes
// for one repository (mergequeue.UpToDate).
var trainUpToDate = &mergequeue.UpToDate{}

// trainReadUpToDate is how the up-to-date rule is read for a train: the
// server's own read, swapped only by tests.
var trainReadUpToDate = (*Server).readUpToDate

// ensureUpToDate starts the background read of the up-to-date rule for repo
// when the kept answer is older than 10 minutes. It never waits.
func (s *Server) ensureUpToDate(repo string) {
	trainUpToDate.Ensure(repo, func(ctx context.Context, repo string) (bool, bool, error) {
		return trainReadUpToDate(s, ctx, repo)
	})
}

// trainPossible says whether a merge train could run for repo: merge.train
// isn't off and the code host's queue isn't on (no queue, or one the server
// doesn't have, counts as off). ok is false while the settings can't be
// read: no row and nothing read then, as Mergepace doesn't know.
func (s *Server) trainPossible(repo string) (possible, ok bool) {
	cfg, ok := s.plannerSettingOf(repo)
	if !ok {
		return false, false
	}
	if !cfg.TrainOn() {
		return false, true
	}
	if q := strings.TrimSpace(cfg.Merge.Queue); q != "" && q != mergerule.QueueOff {
		if _, found := s.queues().Lookup(q); found {
			return false, true
		}
	}
	return true, true
}

// trainEvent is the event the Setup check reads whether CI runs on for repo,
// while a train could run (mergequeue.TrainCIEvent); on is false otherwise,
// so nothing is read. It also starts the background read of the up-to-date
// rule, when the kept answer is older than 10 minutes.
func (s *Server) trainEvent(repo string) (event string, on bool) {
	if possible, _ := s.trainPossible(repo); !possible {
		return "", false
	}
	s.ensureUpToDate(repo)
	return mergequeue.TrainCIEvent, true
}

// readUpToDate reads whether the code host makes pull requests be up to date
// with repo's default branch, through the router's source.
func (s *Server) readUpToDate(ctx context.Context, repo string) (required, known bool, err error) {
	if s.Router == nil {
		return false, false, errors.New("no code host")
	}
	rd, ok := s.Router.SrcOf(repo).(route.UpToDateReader)
	if !ok {
		return false, false, errors.New("this code host can't tell")
	}
	st, err := s.Router.Status(ctx, repo)
	if err != nil || st.DefaultBranch == "" {
		return false, false, errors.New("the default branch isn't known")
	}
	owner, name, _ := strings.Cut(repo, "/")
	return rd.RequiresUpToDate(ctx, owner, name, st.DefaultBranch)
}

// trainFacts are the two facts a train reads before it builds anything, as
// saved: no read here, so a page view makes no call. A fact that isn't known
// is NotRead, and keeps the train off.
func (s *Server) trainFacts(ctx context.Context, repo string) mergequeue.TrainFacts {
	f := mergequeue.TrainFacts{UpToDate: trainUpToDate.Known(repo)}
	if ci, ok := s.Setup.(SetupMergeQueueCI); ok {
		f.CI = ci.MergeQueueCI(ctx, repo, mergequeue.TrainCIEvent)
	}
	return f
}

// SetupTrainCI keeps whether CI runs on train branches known while main
// moves, so the train doesn't wait for the next Setup round after every
// merge. A SetupSource without it leaves that to the Setup round.
type SetupTrainCI interface {
	// EnsureCI starts the read of whether repo's CI runs on event in the
	// background, when it isn't known at the default branch's head. It
	// never waits.
	EnsureCI(ctx context.Context, repo, event string)
	// CarryCI keeps the answer known at commit before for commit after
	// when none of files, all that changed between them, can change it;
	// carried is false when it didn't.
	CarryCI(ctx context.Context, repo, event, before, after string, files []string) (carried bool)
	// CICommit is the commit the known answer stands for (read there, or
	// carried to it); "" when none is known.
	CICommit(ctx context.Context, repo, event string) string
}

// trainCIAfterPush keeps the train's CI fact through a push to repo's
// default branch that changed no CI file, with no read. A forced push, or
// one whose commits may be cut short, may have changed more than it lists:
// the next merge decision reads the fact then (TrainAllowed).
func (s *Server) trainCIAfterPush(ctx context.Context, repo string, p *webhookPayload) {
	ci, ok := s.Setup.(SetupTrainCI)
	if !ok || p.Forced || len(p.Commits) == 0 || len(p.Commits) >= webhookCommitsCap {
		return
	}
	if possible, _ := s.trainPossible(repo); !possible {
		return
	}
	var files []string
	for _, c := range p.Commits {
		files = slices.Concat(files, c.Added, c.Modified, c.Removed)
	}
	if ci.CarryCI(ctx, repo, mergequeue.TrainCIEvent, p.Before, p.After, files) {
		s.trainPauseCarried(ctx, repo, p.Before, p.After)
	}
}

// TrainAllowed says whether a train may be built for repo now: merge.train
// is on, the host's queue is off, CI runs on train branches and the host
// doesn't ask for branches up to date. Anything not known says no. Like the
// Setup round, it starts the background read of the up-to-date rule when the
// kept answer is older than 10 minutes, and of the CI fact when it isn't
// known at main's head, so the train doesn't wait for someone to open Setup
// after a restart or a merge. It never waits on those reads.
func (s *Server) TrainAllowed(ctx context.Context, repo string) bool {
	if possible, _ := s.trainPossible(repo); !possible {
		return false
	}
	s.ensureUpToDate(repo)
	f := s.trainFacts(ctx, repo)
	if ci, ok := s.Setup.(SetupTrainCI); ok && f.CI == setupcheck.NotRead {
		ci.EnsureCI(ctx, repo, mergequeue.TrainCIEvent)
	}
	return f.Allowed()
}

// trainRow is the train's Setup row, only while a train could run and this
// server has a Setup check that reads workflow files (without one the row
// could never say more than "couldn't check").
func (s *Server) trainRow(ctx context.Context, repo string) (setupcheck.Row, bool) {
	if possible, _ := s.trainPossible(repo); !possible {
		return setupcheck.Row{}, false
	}
	if _, ok := s.Setup.(SetupMergeQueueCI); !ok {
		return setupcheck.Row{}, false // nothing here can read workflow files: no row to act on
	}
	f := s.trainFacts(ctx, repo)
	return setupcheck.TrainRow(setupcheck.Train{
		Host: hostName, Prefix: mergequeue.TrainPrefix, Example: trainCIExample,
		CI: f.CI, UpToDate: f.UpToDate, Paused: s.trainPauseShown(ctx, repo),
	}), true
}
