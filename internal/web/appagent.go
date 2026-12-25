package web

import (
	"context"
	"slices"
	"strings"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/replay"
)

// Pull requests a machine builder opens with Mergepace's git access (#6510)
// are written by Mergepace's own GitHub App: its account, "<slug>[bot]",
// is their author. They are agents' pull requests the repository asked
// for (a builder Mergepace started, on a task it handed out), so Mergepace
// merges them under the agents' rules as it does a listed agent's, without
// anyone adding the App's account to agents.authors.
//
// The App's account alone isn't enough (owner, 2026-12-13): the tokens a
// builder run gets can push but never open a pull request, and only a pull
// request Mergepace opened itself for a hand-off counts
// (events.HandoffPROpened): a builder pushed the task's own branch
// (handoffBranchOK) and gave its claim back with it, so the pull request is
// that claim's task's. Anything else the App writes (a revert, a setup
// change on a mergepace/ branch) stays a person's to merge, as does any
// other app's pull request.

// appAgentLogin is the account Mergepace's own GitHub App writes as, or ""
// when Mergepace runs without an App or its name can't be read just now:
// then nothing counts as the App's (fail closed).
func (s *Server) appAgentLogin(ctx context.Context) string {
	if s.appLogin != nil {
		return s.appLogin(ctx)
	}
	if s.App == nil {
		return ""
	}
	if slug := s.App.Slug(ctx); slug != "" {
		return slug + "[bot]"
	}
	return ""
}

// listedAgentPull reports whether p comes from an agent the repository
// names (replay.IsListedAgent), or is a hand-off's that Mergepace's own
// App opened itself. Never a fork's.
func (s *Server) listedAgentPull(ctx context.Context, repo string, p codehost.Change, cfg config.Config) bool {
	if replay.IsListedAgent(p, cfg) {
		return true
	}
	return s.handoffAppPull(ctx, repo, p)
}

// handoffAppPull reports whether p is a hand-off's pull request that
// Mergepace's own App opened itself (listedAgentPull's second half), and
// nothing more: the builders and claims (#6643) take this part alone, so
// they don't widen to whatever else listedAgentPull counts.
func (s *Server) handoffAppPull(ctx context.Context, repo string, p codehost.Change) bool {
	return s.appAuthoredPull(ctx, p) && s.handoffPullOpened(repo, p.Number, p.Head)
}

// appAuthoredPull reports whether Mergepace's own App wrote p, from the
// repository itself and not on a mergepace/ setup branch: a hand-off's
// pull request when handoffPullOpened finds it (handoffAppPull), and one no
// builder may own when it doesn't (notOwnedAppPull, #228).
func (s *Server) appAuthoredPull(ctx context.Context, p codehost.Change) bool {
	if p.FromFork || mergerule.SetupBranch(p.Head) || p.AuthorLogin == "" {
		return false
	}
	login := s.appAgentLogin(ctx)
	return login != "" && strings.EqualFold(p.AuthorLogin, login)
}

// notOwnedAppPull reports whether p, a pull request the App wrote, needs a
// builder by its merge decision ans (failing tests, changes asked, a
// conflict or missing checks on its head) that none may own because it
// isn't a hand-off on record: the dispatcher says so (#228).
func (s *Server) notOwnedAppPull(ctx context.Context, repo string, p codehost.Change, ans mergeAnswer) bool {
	return needsBuilder(p, ans) && s.appAuthoredPull(ctx, p) && !s.handoffPullOpened(repo, p.Number, p.Head)
}

// HandoffAppPull is handoffAppPull for the router (route.Router.ListedPull),
// so a builder may claim a hand-off's pull request as its task's own, as
// the dispatcher starts it for (#6643).
func (s *Server) HandoffAppPull(ctx context.Context, repo string, p codehost.Change, _ config.Config) bool {
	return s.handoffAppPull(ctx, repo, p)
}

// handoffPullOpened reports whether Mergepace opened pull request number
// of repo itself, from branch, for a hand-off (events.HandoffPROpened),
// among the repository's recent events or the ones kept longer (so a busy
// repository or a restart doesn't lose it); not known: false (fail closed).
func (s *Server) handoffPullOpened(repo string, number int, branch string) bool {
	if s.Events == nil || repo == "" || number <= 0 {
		return false
	}
	is := func(e events.Event) bool {
		return e.Kind == events.HandoffPROpened && e.PR == number && e.Detail == branch
	}
	return slices.ContainsFunc(s.Events.Recent(repo, maxMergeClaimEvents), is) || slices.ContainsFunc(s.Events.KeptLonger(repo), is)
}

// needsBuilder reports whether merge decision ans for p says it needs a
// builder: failing tests, changes asked, a conflict or missing checks on
// its head.
func needsBuilder(p codehost.Change, ans mergeAnswer) bool {
	if ans.Draft || ans.Head != p.HeadSHA {
		return false
	}
	return ans.CI == github.ChecksFailing || ans.changesAsked || ans.conflict || (ans.testsPass() && checksNotReported(ans))
}

// notOwnedBotPull reports whether p, a pull request some other account
// opened (a "[bot]" account) that no builder may own (the caller checked builderMayOwnPull),
// needs a builder by ans: the dispatcher says so (#927). Mergepace's app's
// is notOwnedAppPull's, a fork's and a setup branch's are not Mergepace's
// to fix.
func notOwnedBotPull(p codehost.Change, ans mergeAnswer, appAuthored bool) bool {
	return needsBuilder(p, ans) && !p.FromFork && !mergerule.SetupBranch(p.Head) && strings.HasSuffix(strings.ToLower(p.AuthorLogin), "[bot]") && !appAuthored
}
