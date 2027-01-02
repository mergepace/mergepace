package web

import (
	"context"
	"slices"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/newdefaults"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/setupcheck"
)

// RerunFailedOnMain reports whether repo's own .mergepace.yml on its
// default branch turns ci.rerun_failed_on_main on, for the router
// (route.Router.RerunOn; the server's file is read there through its
// settings). The file is read as StartEventOn reads it: kept per repository
// for statusIssueFresh and read again only when the default branch's head
// moved, so a failing run on main costs no read beyond that cache.
//
// Fail closed: no file, a file that can't be parsed, a value that isn't
// true, or a read that failed (no fresh answer, even if an older one said
// on) count as off, so nothing is re-run.
func (s *Server) RerunFailedOnMain(ctx context.Context, repo string) bool {
	if s == nil || s.RepoFiles == nil {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, startEventRead)
	defer cancel()
	a := s.repoAlertsFor(ctx, repo, statusIssueFresh)
	return a.RerunFailedOnMain && s.Now().Sub(a.at) < statusIssueFresh
}

// RerunStoppedOnPulls is RerunFailedOnMain for ci.rerun_stopped_on_pulls:
// whether repo's own .mergepace.yml turns it on, read the same cached,
// fail-closed way.
func (s *Server) RerunStoppedOnPulls(ctx context.Context, repo string) bool {
	if s == nil || s.RepoFiles == nil {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, startEventRead)
	defer cancel()
	a := s.repoAlertsFor(ctx, repo, statusIssueFresh)
	return a.RerunStoppedOnPulls && s.Now().Sub(a.at) < statusIssueFresh
}

// RerunRefused notes how the re-run of main's failed jobs Mergepace just
// asked for went (route.Router.RerunRefused): refused when the code host
// answered it isn't allowed, accepted otherwise. It is kept with the Setup
// result (setupcheck.Noted), so every server copy and a restart show
// Setup's row; an event, never a read of the permission.
func (s *Server) RerunRefused(ctx context.Context, repo string, refused bool, at time.Time) {
	if s == nil {
		return
	}
	s.note(ctx, repo, setupcheck.Noted{RerunRefused: refused, RerunAt: at})
}

// rerunRow is Setup's "Re-running main's failed jobs isn't allowed" row
// (setupcheck.RerunRow): only while the last re-run was refused and repo
// still has ci.rerun_failed_on_main on. Whether it is on is read only after
// a refusal was noted, so a repository that never had one costs no read.
// Without the router, nothing is re-run: no row.
func (s *Server) rerunRow(ctx context.Context, repo string) (setupcheck.Row, bool) {
	n := s.noted(repo)
	if !n.RerunRefused || n.RerunAt.IsZero() || s.Router == nil {
		return setupcheck.Row{}, false
	}
	return setupcheck.RerunRow(s.Router.RerunOnFor(ctx, repo), n)
}

// rerunAllowed notes, for each of repos whose last re-run was refused,
// that the code host allows re-runs again as of at (the installation event
// that accepted the permission): Setup's "isn't allowed" row goes at once,
// not at the next failing run on main. An event, never a read; a
// repository with no refusal noted gets no write.
func (s *Server) rerunAllowed(ctx context.Context, repos []string, at time.Time) {
	if s == nil {
		return
	}
	for _, repo := range repos {
		if n := s.noted(repo); n.RerunRefused && at.After(n.RerunAt) {
			s.RerunRefused(ctx, repo, false, at)
		}
	}
}

// The three re-runs on by default (#1918; defaults design, sections 1 to
// 3): where nobody chose ci.rerun_failed_on_main, ci.rerun_stopped_on_pulls
// or ci.rerun_reported_flaky_on_pulls, each is on where agents may take
// tasks and the code host already lets Mergepace write to CI
// (route.RerunDefault decides from the facts filled here). The permission
// is what the code host says with its access tokens (codeHost().Access,
// the installation's own lookup) or in its "permissions accepted" event,
// never a read of its own; without it nothing is told, so no notice, Setup
// row or question asks for it. Before the first re-run the repository is
// told (newDefaultTold, one notice line for the three), and nothing is run
// again for newdefaults.Wait, or until Keep them on.

// The names the list of changes gives the two pull request re-runs
// (settingsaved.go), so an "off" saved as nothing before it was always
// saved is still told from "never chosen" (newdefaults.TurnedOffIn).
const (
	rerunStoppedName = "Run stopped tests again on pull requests"
	rerunFlakyName   = "Run tests that fail at random again on pull requests"
)

// rerunAsk is why the default of a re-run is asked about.
type rerunAsk int

const (
	// rerunRead only reads: nothing is told, and the permission isn't
	// read (only a repository told can have it on).
	rerunRead rerunAsk = iota
	// rerunAct: a re-run is about to be asked for. The permission is
	// read, and the repository is told first when it wasn't.
	rerunAct
	// rerunPage is for a page: only what is saved, never the code host.
	rerunPage
)

// rerunOff is what a repository's own .mergepace.yml keeps off of the
// three re-runs (config.RepoRerunOff).
type rerunOff struct{ main, stopped, flaky bool }

// rerunOffIn is rerunOff for the file b.
func rerunOffIn(b []byte) rerunOff {
	return rerunOff{config.RepoRerunOff(b, config.RerunFailedOnMainKey), config.RepoRerunOff(b, config.RerunStoppedOnPullsKey),
		config.RepoRerunOff(b, config.RerunReportedFlakyOnPullsKey)}
}

// of is whether o keeps key off; a key that isn't a re-run is kept off
// (fail closed).
func (o rerunOff) of(key string) bool {
	switch key {
	case config.RerunFailedOnMainKey:
		return o.main
	case config.RerunStoppedOnPullsKey:
		return o.stopped
	case config.RerunReportedFlakyOnPullsKey:
		return o.flaky
	}
	return true
}

// rerunOn is whether the file a turns the re-run key on.
func (a repoAlerts) rerunOn(key string) bool {
	switch key {
	case config.RerunFailedOnMainKey:
		return a.RerunFailedOnMain
	case config.RerunStoppedOnPullsKey:
		return a.RerunStoppedOnPulls
	case config.RerunReportedFlakyOnPullsKey:
		return a.RerunReportedFlakyOnPulls
	}
	return false
}

// RerunByDefault is the router's RerunByDefault: whether key is on in repo
// only by Mergepace's default. act: a re-run is about to be asked for.
func (s *Server) RerunByDefault(ctx context.Context, repo, key string, act bool) bool {
	if s == nil || s.Router == nil {
		return false
	}
	cfg, err := s.Router.ConfigOf(repo)
	if err != nil {
		return false
	}
	how := rerunRead
	if act {
		how = rerunAct
	}
	return s.rerunDefaultOn(ctx, repo, cfg, key, how)
}

// rerunDefaultOn is whether key is on in repo, whose settings are cfg,
// only by Mergepace's default, asked how: for a re-run, once the
// repository was told (telling it now when it wasn't, which answers no);
// otherwise, reading only what is saved, once it was told and nobody
// turned it off on the notice.
func (s *Server) rerunDefaultOn(ctx context.Context, repo string, cfg config.Config, key string, how rerunAsk) bool {
	if !s.rerunDefaultFacts(ctx, repo, cfg, key, how, false).On() {
		return false
	}
	if how == rerunAct {
		return newDefaultTold(ctx, s, repo, newdefaults.Reruns)
	}
	c, cancel := context.WithTimeout(ctx, pageWait(newDefaultsWait))
	defer cancel()
	return newdefaults.ToldOn(c, newDefaultsOf(s), repo, newdefaults.Reruns)
}

// rerunDefaultShown is whether key is on in repo only by Mergepace's
// default, for a page: from what is saved only (the settings, the file as
// last read, the mode as pages read it and the notice), never the code
// host. What can't be read shows off.
func (s *Server) rerunDefaultShown(ctx context.Context, repo, key string) bool {
	if s == nil || s.Router == nil {
		return false
	}
	cfg, err := s.repoConfigSaved(ctx, repo)
	return err == nil && s.rerunDefaultOn(ctx, repo, cfg, key, rerunPage)
}

// rerunDefaultFacts fills route.RerunDefault for key in repo, whose
// settings are cfg (the repository's page, levels and the server's file).
// granted: the code host's event just said Mergepace may write to CI.
// Anything that can't be read leaves the default off.
func (s *Server) rerunDefaultFacts(ctx context.Context, repo string, cfg config.Config, key string, how rerunAsk, granted bool) route.RerunDefault {
	f := route.RerunDefault{Left: cfg.RerunDefault(key)}
	if !f.Left {
		return f
	}
	switch key {
	case config.RerunStoppedOnPullsKey:
		f.OffBefore = newdefaults.TurnedOffIn(settingChangeLines(s.Events, repo), newdefaults.Def{Line: rerunStoppedName})
	case config.RerunReportedFlakyOnPullsKey:
		f.OffBefore = newdefaults.TurnedOffIn(settingChangeLines(s.Events, repo), newdefaults.Def{Line: rerunFlakyName})
	}
	mode, known := s.modeOf(repo)
	if how == rerunPage {
		mode, known = s.modeShown(ctx, repo)
	}
	f.TakesTasks = known && (mode == settings.ModeHandOut || mode == settings.ModeFull)
	if s.RepoFiles != nil {
		// No file reader: this server reads no repository's file, so none
		// keeps it off. Otherwise the file must have been read.
		f.FileOff = true
		var a repoAlerts
		read := false
		if how == rerunPage {
			a, read = s.statusIssue.getAlerts(repo)
		} else {
			c, cancel := context.WithTimeout(ctx, startEventRead)
			a = s.repoAlertsFor(c, repo, statusIssueFresh)
			cancel()
			read = s.Now().Sub(a.at) < statusIssueFresh
		}
		if read {
			// A true there is a person's on, not the default.
			f.FileOff = a.RerunOff.of(key)
			f.Left = !a.rerunOn(key)
		}
	}
	// Read last, and only for a re-run the other facts allow. Without the
	// read (rerunRead, rerunPage) only a repository that was told can have
	// it on, and it is told only with the permission.
	f.CIWrite = true
	if how == rerunAct && !granted && f.On() {
		f.CIWrite = s.ciWriteAllowed(ctx, repo)
	}
	return f
}

// ciWriteAllowed reports whether the code host lets Mergepace write to
// CI in repo (on GitHub: Actions, read and write, the permission that
// also starts agents in CI), as it says with its access tokens: the
// installation's lookup, reused as long as a token. What can't be read
// is no.
func (s *Server) ciWriteAllowed(ctx context.Context, repo string) bool {
	h := s.codeHost()
	if h == nil {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, startEventRead)
	defer cancel()
	acc, err := h.Access(ctx, repo)
	return err == nil && acc.Allowed[codehost.CIAgents]
}

// rerunGranted tells each of repos, for which the code host just accepted
// Mergepace writing to CI (an event), about the re-runs where one of them
// is now on by default, so they start newdefaults.Wait later. Each
// repository is told once (newdefaults.Gate keeps it); one with nothing
// left to the default, or in Watch only, is told nothing.
func (s *Server) rerunGranted(repos []string) {
	if s == nil || s.Router == nil || len(repos) == 0 {
		return
	}
	s.goBackground("re-runs on by default", func() {
		ctx := context.Background()
		for _, repo := range repos {
			cfg, err := s.Router.ConfigOf(repo)
			if err != nil {
				continue
			}
			if slices.ContainsFunc(config.RerunKeys, func(key string) bool { return s.rerunDefaultFacts(ctx, repo, cfg, key, rerunAct, true).On() }) {
				newDefaultTold(ctx, s, repo, newdefaults.Reruns)
			}
		}
	})
}
