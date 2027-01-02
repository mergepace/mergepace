package web

// POST /api/v1/usage (#288, docs/design/usage "Who may report what" and
// "Ways in"): an agent, a reporter or `mergepace work` sends what a run
// used. Saved in the request, before answering.

import (
	"context"
	"errors"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/agentname"
	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/auth"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/runend"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/usage"
	"github.com/mergepace/mergepace/internal/wording"
)

const (
	// usageBody caps a report's request body.
	usageBody = 16 << 10
	// usagePerHour is how many reports one repository may send an hour.
	usagePerHour = 600
	// usageStartAge: a start is reported for while it is in flight or
	// ended less than 6 hours ago. Runs last at most 3 hours, so a start
	// made within the last 9 hours counts.
	usageStartAge = 9 * time.Hour
	usageRepos    = 10000 // repositories counted for the hourly limit
)

// UsageStore saves usage reports. *store.DB is one.
type UsageStore interface {
	AddUsageReport(ctx context.Context, r usage.Report, meta store.UsageMeta) (id int64, isNew bool, err error)
}

// UsageReaders is every reader the pages and jobs look for on
// Server.Usage. Each is looked up by type, so a store without one shows
// nothing and gives no error: the server's own store is checked against
// this list when it is built, and TestUsageReadersListsEveryReader keeps the
// list complete.
type UsageReaders interface {
	AlertStore
	AuditReader
	ExportStore
	FirstCheckCounter
	FirstMergeReader
	MainEventReader
	OrgBudgetReader
	OrgUsageReader
	PreventedCounter
	QuarantineReader
	ReportUsageReader
	RunLimitStore
	RunMedianStore
	StatsStore
	UsageIgnorer
	UsageStore
	alertRunStore
	budgetForecaster
	budgetReader
	checkLineSaver
	teamCheckReader
	teamEventReader
	teamUsageReader
	tokenReportReader
}

type usageLimit struct {
	mu   sync.Mutex
	sent map[string][]time.Time
}

// allow counts one report for repo at now, unless it is over usagePerHour.
func (u *usageLimit) allow(repo string, now time.Time) bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	k := strings.ToLower(repo)
	if u.sent == nil || (len(u.sent) >= usageRepos && u.sent[k] == nil) {
		u.sent = map[string][]time.Time{} // a fresh hour for everyone: never stricter than asked
	}
	keep := u.sent[k][:0]
	for _, t := range u.sent[k] {
		if now.Sub(t) < time.Hour {
			keep = append(keep, t)
		}
	}
	if len(keep) >= usagePerHour {
		u.sent[k] = keep
		return false
	}
	u.sent[k] = append(keep, now)
	return true
}

func (s *Server) apiUsage(w http.ResponseWriter, r *http.Request) {
	if s.Usage == nil {
		writeErr(w, http.StatusServiceUnavailable, "Usage needs a database. Whoever runs this server sets DATABASE_URL.")
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, usageBody))
	if err != nil {
		writeErr(w, http.StatusRequestEntityTooLarge, "A usage report is at most 16 KB.")
		return
	}
	now := s.Now()
	rep, err := usage.Parse(body, now)
	if err != nil {
		writeErr(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	if problems := rep.Validate(now); len(problems) > 0 {
		writeErr(w, http.StatusUnprocessableEntity, strings.Join(problems, " "))
		return
	}
	if !inScope(w, r, rep.Repo) {
		return
	}
	from := usageFrom{login: keyOwner(r)}
	if c, isKey := keyClaims(r); isKey {
		from.id = c.ID
		if c.Kind == agenttoken.KindStart {
			from.start = c.Start
		}
	}
	code, out := s.takeUsage(r.Context(), rep, from, now)
	if code == http.StatusTooManyRequests {
		w.Header().Set("Retry-After", "600")
	} else if code == http.StatusServiceUnavailable {
		w.Header().Set("Retry-After", "60")
	}
	if code >= 400 {
		writeErr(w, code, out)
		return
	}
	answer := map[string]string{"status": out}
	// A run past its limit (#315) is told to stop.
	if why, reason := s.usageRunLimit(r.Context(), rep, rep.Agent); why != "" {
		answer["why"], answer["reason"] = why, reason
	}
	writeJSON(w, code, answer)
}

// usageFrom is who sends a usage report.
type usageFrom struct {
	// login: the access key's maker (API), or the connector session's
	// GitHub login; "" for the server-wide access key.
	login string
	// id: login's account ID (the key's maker's, or the connector
	// session's); 0 when unknown. Over the connector takeUsage fills it in.
	id int64
	// start: a start key's own start ID ("" otherwise).
	start string
	// mcp: the report came through the connector (report_usage).
	mcp bool
}

// takeUsage checks and saves a parsed, valid report whose repository the
// caller may act on: the hourly limit, the start it names, then saving. It
// answers an HTTP status and, below 400, the status word ("saved",
// "already saved"), else the error in words.
//
// A start's reports come from whoever ran it (#486): a start key reports
// for its own start only; a start with an owner (startOwner) takes
// reports only from that account, over the connector or through a key it
// made. Its owner is the account its run called in as through the
// connector (launcher.Start.MCPLogin and MCPID, #796); for a start that
// kept only a login, its launcher's runs_as account, compared by account
// ID when the launcher keeps one and runs as that same login (#1140), and
// nobody's when the launcher runs as another login now (#1159); else the
// launcher's runs_as account. A start without an owner takes reports from
// any key of the repository, and none over the connector. An owner that
// can't be told just now, or at all, takes none (ownerErr: fail closed).
func (s *Server) takeUsage(ctx context.Context, rep usage.Report, from usageFrom, now time.Time) (int, string) {
	if u := mcpUser(ctx); from.mcp && from.id == 0 && u != nil && strings.EqualFold(u.Login, from.login) {
		from.id = u.ID
	}
	// A run a person stopped (#1020) reports nothing more: by its agent
	// name, the start it names, or its start key's start.
	if code, msg := s.stoppedRefusal(ctx, rep.Repo, rep.Agent, from.start); code != 0 {
		return code, msg
	}
	if rep.StartID != "" && !strings.EqualFold(rep.StartID, from.start) {
		if code, msg := s.stoppedRefusal(ctx, rep.Repo, "", rep.StartID); code != 0 {
			return code, msg
		}
	}
	if !s.usageLimit.allow(rep.Repo, now) {
		return http.StatusTooManyRequests, "More than 600 usage reports came for " + rep.Repo + " in the last hour. Send fewer: one final report per run, and a snapshot before each Mergepace call."
	}
	// ownStart: the start the report names, as saved (its ID in the
	// stored letters, #2055), when it is the caller's own run (its start
	// key, or a start owned by the caller's login), so a final report may
	// end that run; "" otherwise.
	ownStart := ""
	switch {
	case from.start != "":
		ownStart = from.start
		// A run's start key reports for its own start only.
		if rep.StartID == "" {
			rep.StartID = from.start
		}
		if !strings.EqualFold(rep.StartID, from.start) {
			return http.StatusForbidden, "This start key reports for its own start (" + from.start + ") only."
		}
		// A start that called in through the connector is its login's,
		// whatever key reports for it.
		st, ok, err := s.findStart(ctx, rep.Repo, from.start, now)
		if err != nil {
			return http.StatusServiceUnavailable, "Couldn't check the start just now. Try again in a minute."
		}
		if ok {
			owner, err := s.startOwner(ctx, st)
			if err != nil {
				return ownerErr(st, err)
			}
			if owner.login != "" && !owner.is(from) {
				return http.StatusForbidden, ownerOnly(st.ID, owner.login)
			}
			ownStart = st.ID
		}
	case rep.StartID != "":
		st, ok, err := s.findStart(ctx, rep.Repo, rep.StartID, now)
		if err != nil {
			return http.StatusServiceUnavailable, "Couldn't check the start just now. Try again in a minute."
		}
		if !ok {
			return http.StatusUnprocessableEntity, "Start " + rep.StartID + " isn't one of " + rep.Repo + "'s starts from the last 9 hours. Send the start ID of this run, or leave start_id out."
		}
		owner, err := s.startOwner(ctx, st)
		if err != nil {
			return ownerErr(st, err)
		}
		if owner.login != "" && from.login != "" {
			ownStart = st.ID
		}
		switch {
		case owner.login != "" && !owner.is(from):
			return http.StatusForbidden, ownerOnly(st.ID, owner.login)
		case from.mcp && owner.login == "":
			return http.StatusForbidden, "Start " + st.ID + "'s launcher doesn't say whose connector sessions its runs use, so its usage can't be reported through the connector: send it with that run's key (POST /api/v1/usage), or whoever runs this server sets the launcher's runs_as."
		case from.mcp && st.MCPLogin == "":
			// The run's own connector session reporting: a call-in too.
			if _, err := s.markCalledIn(ctx, rep.Repo, st.ID, now, from.login, from.id); err != nil {
				return http.StatusServiceUnavailable, "Couldn't check the start just now. Try again in a minute."
			}
		case from.mcp && st.MCPID == 0 && from.id != 0:
			// The start kept a login without its account ID, say from
			// start_info over the API, and the sender matched its owner
			// above: by the launcher's runs_as account when it keeps one
			// (startOwner), so a renamed login's new holder never gets
			// here. Its connector session adds the ID (the store adds it
			// only for the same login).
			if _, err := s.markCalledIn(ctx, rep.Repo, st.ID, now, from.login, from.id); err != nil {
				return http.StatusServiceUnavailable, "Couldn't check the start just now. Try again in a minute."
			}
		}
	}
	// One form for names: the stable name, the login apart.
	name := rep.Agent
	if l, rest, ok := strings.Cut(strings.TrimSpace(name), "/"); ok && strings.EqualFold(l, from.login) {
		name = rest
	}
	// Counted in budgets in the report's own transaction: when the
	// settings that say which budgets there are can't be read, the report
	// isn't saved, so it is counted in full once they can (fail closed).
	count, err := s.budgetCount(ctx, rep.Repo)
	if err != nil {
		s.Log.Warn("usage: couldn't read the repository's usage budgets; the report isn't saved", "repo", rep.Repo, "err", err)
		return http.StatusServiceUnavailable, "Couldn't read " + rep.Repo + "'s usage budgets just now, so the report can't be counted. Send it again in a minute."
	}
	meta := store.UsageMeta{ReceivedAt: now, Agent: wording.Clip(agentname.Stable(name), 100), Login: wording.Clip(from.login, 100), Count: count}
	_, isNew, err := s.Usage.AddUsageReport(ctx, rep, meta)
	if errors.Is(err, ErrNoDatabase) {
		return http.StatusServiceUnavailable, "Usage needs a database. Whoever runs this server sets DATABASE_URL."
	}
	if errors.Is(err, store.ErrReportIDTaken) {
		// Someone else's report under this ID: not a repeat, so it ends
		// no hand-out and holds no launcher (#1644).
		return http.StatusConflict, "Report ID " + rep.ReportID + " was already used in " + rep.Repo + " by another sender or for another start. Send this report again with a new, random report_id."
	}
	if err != nil {
		s.Log.Error("saving a usage report", "repo", rep.Repo, "err", err)
		return http.StatusServiceUnavailable, "Couldn't save the report. Try again in a minute."
	}
	s.usageSeen.forget(rep.Repo)
	if rep.Kind == "final" {
		s.endReportedRun(ctx, rep, from, ownStart, now)
	}
	if until, ok := rep.CodeHostLimitUntil(now); ok && isNew && rep.StartID != "" {
		// The dispatcher reads these reports on its next run and holds the
		// start's launcher until then; a waiting worker's start holds only
		// the worker key that confirmed it (#573): at once on this copy,
		// on the others by their next read of the held keys.
		s.hub.hostLimited(rep.Repo, rep.StartID, until, now)
		s.Log.Info("a run hit the code host's API limit; its launcher or worker key waits", "repo", rep.Repo, "start", rep.StartID, "until", until.UTC().Format(time.RFC3339))
	}
	if !isNew {
		return http.StatusOK, "already saved"
	}
	return http.StatusAccepted, "saved"
}

// budgetCount is how repo's reports count in usage budgets
// (docs/design/usage, "Checking a budget" and "Who may report what"): the
// levels of its chain that have a usage budget, the per-run usage limits by
// role (once any budget is set, a role without one is capped at twice what
// its run reserved) and the server's weights. While settings at levels are
// off there is no budget: reports still fill and release their run's
// reservations. An error when the settings can't be read or used: the
// caller counts nothing rather than counting in too few budgets.
func (s *Server) budgetCount(ctx context.Context, repo string) (*store.BudgetCount, error) {
	cfg := s.Config
	c := &store.BudgetCount{Weights: func(source string) usage.Weights { return usage.WeightsFor(source, cfg) }}
	lv, err := s.readLevels(ctx, repo, s.readRepoID(ctx, repo))
	if err != nil {
		return nil, err
	}
	if lv == nil {
		return c, nil
	}
	for _, b := range lv.eff.Budgets() {
		c.Levels = append(c.Levels, store.BudgetLevel{Kind: string(b.Level.Kind), Key: b.Level.ID})
	}
	l := lv.eff.Limits()
	c.TwiceReserved = l.RunUsageRequired
	for role, n := range l.RunUsage {
		if n > 0 {
			if c.RunLimits == nil {
				c.RunLimits = map[string]int64{}
			}
			c.RunLimits[role] = n
		}
	}
	return c, nil
}

// endReportedRun ends the review hand-outs of the run a final report
// (checked and saved) is about: "A hand-out ends when that reviewer's run
// ends" (docs/design/launch/README.md). Its start ID names the run, and
// ends it only when ownStart is set: the start as saved, when it is the
// caller's own (its start key's start, or a start owned by the caller's
// login). Any key for the
// repository may report usage for a start nobody owns yet, but not end its
// hand-outs. A connector session's report without one names the session's
// run by its login and agent name, and, when that name ends in a start ID,
// that start's run too once the start is found to be the caller's own (its
// owner is the caller's login): its hand-outs are held under the start ID.
// Over the API a report without a start ID ends nothing, as a name alone
// there isn't checked to be the caller's.
//
// A report through the connector is not the end of the run (#1369): the
// same session may only be waiting for something in the background. It ends
// nothing now; endQuietReportedRuns ends the run once it hasn't called
// Mergepace for route.SilentStartAfter after the report, and a later call
// keeps it.
func (s *Server) endReportedRun(ctx context.Context, rep usage.Report, from usageFrom, ownStart string, now time.Time) {
	if from.mcp {
		return
	}
	endRun(s, ctx, rep.Repo, ownStart, "")
}

// endSaid ends the run of st because the run itself said so (runend), at
// once, whatever it was started for: unlike a usage report through the
// connector, this call is made only as the run's last. Only holder, who took
// the start (launcher.Start.BoundTo), may say it, since start IDs show on the
// board. A run that couldn't open the code stops its connection (launcher.
// NoCodeReason): kept on the start first, so a failure to save it ends
// nothing and the run is told to try again.
func endSaid(ctx context.Context, s *Server, st launcher.Start, holder, end string) (runend.Answer, error) {
	switch {
	case !runend.Known(end):
		return runend.Answer{}, &startInfoErr{http.StatusUnprocessableEntity, runend.Unknown}
	case holder == "" || st.BoundTo != holder:
		return runend.Answer{}, &startInfoErr{http.StatusForbidden, runend.NotYours}
	}
	if st.CalledIn.IsZero() {
		// Its call-in is saved in the background, and may still be on its way.
		if _, err := s.markCalledIn(ctx, st.Repo, st.ID, s.Now(), "", 0); err != nil {
			return runend.Answer{}, errStartsOff
		}
	}
	if end == runend.NoCode {
		n, ok := s.Launch.Store.(StartRefusalNoter)
		if !ok {
			return runend.Answer{}, errStartsOff
		}
		if _, err := n.NoteStartRefused(ctx, st.Repo, st.ID, launcher.RefusedNoCode); err != nil {
			s.Log.Warn("a run can't open the code: saving it", "repo", st.Repo, "start", st.ID, "err", err)
			return runend.Answer{}, errStartsOff
		}
		s.Log.Info("a run can't open the repository's code; its connection stops", "repo", st.Repo, "start", st.ID, "launcher", st.LauncherID)
	}
	endRun(s, ctx, st.Repo, st.ID, "")
	if err := s.launcherHealth(ctx, st.Repo, st.ID); err != nil && !errors.Is(err, ErrNoDatabase) {
		s.Log.Warn("a run's end: checking launchers", "repo", st.Repo, "err", err)
	}
	return runend.Said(st.ID, end), nil
}

// reportedRun is the run a connector session's final report is about: its
// start ID (ownStart, or the one its agent name ends in once that start is
// the caller's own) and its session name (login/name), as endRunHandouts
// takes them.
func reportedRun(s *Server, ctx context.Context, rep usage.Report, from usageFrom, ownStart string, now time.Time) (startID, agent string) {
	startID = ownStart
	if from.login == "" || rep.Agent == "" {
		return startID, ""
	}
	name := strings.TrimSpace(rep.Agent)
	if l, rest, ok := strings.Cut(name, "/"); ok && strings.EqualFold(l, from.login) {
		name = rest
	}
	if rep.StartID == "" {
		startID = s.ownNamedStart(ctx, rep.Repo, name, from, now)
	}
	return startID, from.login + "/" + name
}

// endRun ends a run's hand-outs and claims: a start's are held under its
// start ID, a session's under its name: end each.
func endRun(s *Server, ctx context.Context, repo, startID, agent string) {
	if startID != "" && agent != "" {
		s.endRunHandouts(ctx, repo, startID, "")
		s.endRunHandouts(ctx, repo, "", agent)
		return
	}
	s.endRunHandouts(ctx, repo, startID, agent)
}

// ownNamedStart is the start ID at the end of a connector session's agent
// name when that start is one of repo's recent starts owned by login (the
// owner check of a report naming it); "" otherwise, or when it can't be
// checked just now (the hand-outs then lapse on their own).
func (s *Server) ownNamedStart(ctx context.Context, repo, name string, from usageFrom, now time.Time) string {
	_, id, ok := launcher.StartIDFromAgent(name)
	if !ok {
		return ""
	}
	st, found, err := s.findStart(ctx, repo, id, now)
	if err != nil || !found {
		return ""
	}
	owner, err := s.startOwner(ctx, st)
	if err != nil || owner.login == "" || !owner.is(from) {
		return ""
	}
	return st.ID
}

// callInStart is startID among repo's launcher starts for a call-in, at
// any age when the store reads one start (StartReader; else findStart's
// usageStartAge): a long run whose call-in marks were cleared (the map
// filled up, or a restart) is seen again at its next call, and doesn't
// drop out of "running" (#2075). Usage reports keep findStart's limit.
// now is used only by findStart: with a StartReader it is ignored.
func (s *Server) callInStart(ctx context.Context, repo, startID string, now time.Time) (launcher.Start, bool, error) {
	if r, ok := s.Launch.Store.(StartReader); ok {
		return r.Start(ctx, repo, startID)
	}
	return s.findStart(ctx, repo, startID, now)
}

// findStart is startID among repo's launcher starts made within
// usageStartAge.
func (s *Server) findStart(ctx context.Context, repo, startID string, now time.Time) (launcher.Start, bool, error) {
	if s.Launch.Store == nil {
		return launcher.Start{}, false, nil
	}
	starts, err := s.Launch.Store.RecentStarts(ctx, repo, now.Add(-usageStartAge))
	if err != nil {
		return launcher.Start{}, false, err
	}
	for _, st := range starts {
		if strings.EqualFold(st.ID, startID) {
			return st, true, nil
		}
	}
	return launcher.Start{}, false, nil
}

// runOwner is whom a start's usage belongs to: a login (for display, and
// to compare when id is 0) and its account ID.
type runOwner struct {
	login string
	id    int64
}

// is reports whether the report's sender is o. A start that keeps its
// owner's account ID compares only that, so a renamed login keeps the run
// and whoever takes the old login doesn't get it; a sender whose ID isn't
// known then doesn't match (fail closed). A start saved before IDs were
// kept (id 0) compares logins (as agenttoken.Issued.MadeBy).
func (o runOwner) is(from usageFrom) bool {
	if o.id != 0 {
		return from.id != 0 && from.id == o.id
	}
	return from.login != "" && strings.EqualFold(o.login, from.login)
}

// startOwner is whom a start's usage belongs to (#486): the connector
// account its run called in as (launcher.Start.MCPLogin and MCPID), else
// the account its launcher runs as (launcher.Launcher.RunsAs and
// RunsAsID); login "" when neither is known, and then any key of the
// repository may report for it. A start that kept only a login (MCPID 0)
// is its launcher's runs_as account when the launcher keeps that
// account's ID and runs as that same login, compared by ID (#1140):
// whoever takes a renamed login doesn't get the run. When the launcher
// runs as another login now (its runs_as changed after the start), the
// start's account isn't known: errOwnerUnknown, nobody may report for it
// (fail closed, #1159). It compares the start's login only while the
// launcher keeps no ID. A launcher account that can't be read from GitHub
// right now (launcherAccount) is errRunsAsUnread: nobody may report for
// the start until it can; one whose login now belongs to another account
// than its runs called in as is errRunsAsDisputed (fail closed). A start
// that never called in, whose launcher was removed, is errLauncherGone:
// whom it ran as can't be told any more, so nobody may report for it
// (fail closed, #1173).
func (s *Server) startOwner(ctx context.Context, st launcher.Start) (runOwner, error) {
	if st.MCPLogin != "" && st.MCPID != 0 {
		return runOwner{login: st.MCPLogin, id: st.MCPID}, nil
	}
	o, found, err := s.findLauncherRunsAs(ctx, st.Repo, st.LauncherID)
	if err != nil {
		return runOwner{}, err
	}
	return startOwnerFrom(st, o, found)
}

// startOwnerFrom is startOwner from what findLauncherRunsAs read for st's
// launcher (o, found), for a caller that read it already: the launcher
// and its account are read once (#2075).
func startOwnerFrom(st launcher.Start, o runOwner, found bool) (runOwner, error) {
	switch {
	// As in startOwner, which checks it first to skip the launcher read.
	case st.MCPLogin != "" && st.MCPID != 0:
		return runOwner{login: st.MCPLogin, id: st.MCPID}, nil
	case !found && st.LauncherID != "" && st.MCPLogin == "":
		return runOwner{}, errLauncherGone
	case o.id == runsAsUnread:
		return runOwner{}, errRunsAsUnread
	case o.id == runsAsDisputed:
		return runOwner{}, errRunsAsDisputed
	case st.MCPLogin != "" && o.id == 0:
		return runOwner{login: st.MCPLogin}, nil
	case st.MCPLogin != "" && !strings.EqualFold(o.login, st.MCPLogin):
		return runOwner{}, errOwnerUnknown
	}
	return o, nil
}

// startOwner's errors.
var (
	// errRunsAsUnread: the start's launcher's runs_as account can't be
	// read from GitHub right now.
	errRunsAsUnread = errors.New("the launcher's runs_as account can't be read from GitHub right now")
	// errRunsAsDisputed: GitHub gives the launcher's runs_as login to
	// another account than the one its runs called in as (launcherAccount).
	errRunsAsDisputed = errors.New("the launcher's runs_as login belongs to another account than its runs called in as")
	// errOwnerUnknown: the start kept only a login, and its launcher runs
	// as another login now.
	errOwnerUnknown = errors.New("the start's launcher runs as another login than the start called in as")
	// errLauncherGone: the start never called in, and its launcher was
	// removed.
	errLauncherGone = errors.New("the start's launcher was removed before its run called in")
)

// ownerErr is the answer to a report for start st whose owner startOwner
// couldn't give (err).
func ownerErr(st launcher.Start, err error) (int, string) {
	switch {
	case errors.Is(err, errOwnerUnknown):
		return http.StatusForbidden, "Start " + st.ID + " called in as " + st.MCPLogin + ", and its launcher runs as another login now, so Mergepace can't tell whose run it was: its usage can't be reported. Starts made from now on report as usual."
	case errors.Is(err, errRunsAsDisputed):
		return http.StatusForbidden, "Start " + st.ID + "'s launcher runs as a login that GitHub now gives to another account than its runs used, so Mergepace can't tell whose run it is: its usage can't be reported. Whoever runs this server removes the launcher and adds it again with the right runs_as."
	case errors.Is(err, errLauncherGone):
		return http.StatusForbidden, "Start " + st.ID + "'s launcher was removed before its run called in, so Mergepace can't tell whose run it was: its usage can't be reported. Starts made from now on report as usual."
	}
	return http.StatusServiceUnavailable, "Couldn't check the start just now. Try again in a minute."
}

func ownerOnly(id, owner string) string {
	return "Start " + id + "'s runs are " + owner + "'s: only " + owner + " reports its usage, through the connector or a key they made."
}

// findLauncherRunsAs is the account launcher id in repo runs as
// (launcher.Launcher.RunsAs, and its account ID from launcherAccount, so
// a launcher saved without one gets it from GitHub); login "" when
// unknown or not set. Its id is runsAsUnread while the account can't be
// read, and then matches no one. found says whether launcher id is one of
// repo's launchers (false with no launcher store, or id "").
func (s *Server) findLauncherRunsAs(ctx context.Context, repo, id string) (runOwner, bool, error) {
	if s.Launch.Store == nil || id == "" {
		return runOwner{}, false, nil
	}
	ls, err := s.Launch.Store.RepoLaunchers(ctx, repo)
	if err != nil {
		return runOwner{}, false, err
	}
	for _, l := range ls {
		if l.ID == id {
			if l.RunsAs == "" {
				return runOwner{}, true, nil
			}
			return runOwner{login: l.RunsAs, id: s.launcherAccount(ctx, l)}, true, nil
		}
	}
	return runOwner{}, false, nil
}

// UsageIgnorer takes a usage report out of every number and budget
// ("Ignore this report"), count saying which budgets its run counts in.
// *store.DB is one.
type UsageIgnorer interface {
	IgnoreUsageReport(ctx context.Context, repo string, id int64, by string, at time.Time, count *store.BudgetCount) (store.IgnoredReport, error)
}

// peopleOnly refuses requests that carry a key (an agent or worker key,
// the server-wide access key, the connector's token): only a person signed in on
// the pages may go on.
func peopleOnly(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			http.Error(w, "Only a person signed in with GitHub on Mergepace's pages can ignore a usage report: access keys, the server-wide access key and the connector can't. Open the repository's Report page and press \"Ignore this report\" there.", http.StatusForbidden)
			return
		}
		h.ServeHTTP(w, r)
	})
}

// ignoreUsage is POST /r/{owner}/{name}/usage/{id}/ignore (#289, docs/design
// /usage "Who may report what"): someone with write access to the
// repository (asked fresh from GitHub) takes a report out of every number
// and budget. It is recorded in the event log; a second press changes
// nothing. s.ui has already checked sign-in and that the form came from
// this site.
func (s *Server) ignoreUsage(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.pathRepo(w, r)
	if !ok {
		return
	}
	var u *auth.User
	if s.Auth != nil {
		u = s.Auth.Current(r)
	}
	if u == nil || s.App == nil {
		http.Error(w, "Ignoring a usage report needs GitHub sign-in and the GitHub App on this server, so Mergepace can check you have write access to "+repo+". Whoever runs this server sets them up.", http.StatusForbidden)
		return
	}
	ig, ok := s.Usage.(UsageIgnorer)
	if !ok {
		http.Error(w, "Usage needs a database. Whoever runs this server sets DATABASE_URL.", http.StatusServiceUnavailable)
		return
	}
	perm, err := s.permission(r.Context(), u.Login, u.ID, repo, true)
	if err != nil {
		s.Log.Warn("usage: access check", "repo", repo, "err", err)
		http.Error(w, accessProblem(err), http.StatusServiceUnavailable)
		return
	}
	if perm != "admin" && perm != "maintain" && perm != "write" {
		http.Error(w, "Only people with write access to "+repo+" can ignore its usage reports. Ask someone who has it.", http.StatusForbidden)
		return
	}
	// The ID is read only now, so people without write access get the
	// same refusal whatever ID they send.
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		http.Error(w, "There's no usage report "+r.PathValue("id")+" in "+repo+". Open the report from the repository's Report page.", http.StatusNotFound)
		return
	}
	count, err := s.budgetCount(r.Context(), repo)
	if err != nil {
		s.Log.Warn("usage: couldn't read the repository's usage budgets; the report isn't ignored", "repo", repo, "err", err)
		http.Error(w, "Couldn't read "+repo+"'s usage budgets just now, so the report can't be taken out of them. Try again in a minute.", http.StatusServiceUnavailable)
		return
	}
	res, err := ig.IgnoreUsageReport(r.Context(), repo, id, u.Login, s.Now(), count)
	switch {
	case errors.Is(err, ErrNoDatabase):
		http.Error(w, "Usage needs a database. Whoever runs this server sets DATABASE_URL.", http.StatusServiceUnavailable)
		return
	case err != nil:
		s.Log.Error("ignoring a usage report", "repo", repo, "report", id, "err", err)
		http.Error(w, "Couldn't ignore the report. Try again in a minute.", http.StatusServiceUnavailable)
		return
	case !res.Found:
		http.Error(w, "There's no usage report "+strconv.FormatInt(id, 10)+" in "+repo+". Open the report from the repository's Report page.", http.StatusNotFound)
		return
	}
	if res.Now {
		detail := "report " + strconv.FormatInt(id, 10)
		if res.StartID != "" {
			detail += ", start " + res.StartID
		}
		s.Events.Add(events.Event{Repo: repo, Kind: events.UsageReportIgnored, Agent: u.Login, Detail: detail})
		s.Log.Info("usage report ignored", "repo", repo, "report", id, "by", u.Login)
	}
	http.Redirect(w, r, repoPath(repo)+"/report", http.StatusSeeOther)
}

// BudgetCountFor is how repo's runs count in usage budgets (budgetCount),
// for the stats worker: it turns the reservations of runs that never
// reported into assumed rows in the right budgets.
func (s *Server) BudgetCountFor(ctx context.Context, repo string) (*store.BudgetCount, error) {
	return s.budgetCount(ctx, repo)
}

// DispatchUsageChain reads repo's usage settings in force for the
// dispatcher, fresh for each of its runs (the settings at levels, never a
// page's copy older than the settings version check): the budgets of the
// chain, quiet hours and the plan limit. Chain.Off when settings at levels
// are off. An error when they can't be read or used: the dispatcher starts
// nothing for the repository then (fail closed).
func (s *Server) DispatchUsageChain(ctx context.Context, repo string) (dispatch.UsageChain, error) {
	lv, err := s.readLevels(ctx, repo, s.readRepoID(ctx, repo))
	if err != nil {
		return dispatch.UsageChain{}, err
	}
	if lv == nil {
		return dispatch.UsageChain{Off: true}, nil
	}
	l := lv.eff.Limits()
	c := dispatch.UsageChain{QuietHours: l.QuietHours, PlanPercent: l.PlanLimit.Percent}
	for _, b := range lv.eff.Budgets() {
		c.Budgets = append(c.Budgets, store.ReserveBudget{
			Level:  store.BudgetLevel{Kind: string(b.Level.Kind), Key: b.Level.ID},
			Budget: usage.ChainBudget{Level: b.Level.ID, Budget: b.Budget, Own: b.Level.Kind == levels.Repo, UseLeftover: l.UseLeftover},
		})
	}
	if l.PlanLimit.HoldsAll {
		// The level that holds all, and every level above that does too.
		seen := map[store.BudgetLevel]bool{}
		add := func(r levels.Ref) {
			lvl := store.BudgetLevel{Kind: string(r.Kind), Key: r.ID}
			if r.Kind != levels.Repo && !seen[lvl] {
				seen[lvl] = true
				c.PlanLevels = append(c.PlanLevels, lvl)
			}
		}
		add(lv.eff.Get(levels.PlanLimit).From)
		for _, f := range lv.eff.Get(levels.PlanLimit).Floors {
			if p, ok := f.Value.(settings.PlanLimit); ok && p.HoldsAll {
				add(f.Level)
			}
		}
	}
	return c, nil
}

// Per-run limits (#315; docs/design/usage/README.md, "Per run" and "What
// agents are told"): a run is checked at its calls (next_task, claim_task,
// renew_claim, a reviewer's can_merge, approve_pr, report_usage) against
// its most minutes per run, its most usage per run (from its reports) and,
// for a reviewer, its most reviews per run. Only while settings at levels
// are on: the limits are settings there.

// RunLimitStore reads what a run used and reserves a reviewer run's review
// hand-outs. *store.DB is one. Without it (no database) a run's usage isn't
// checked and review hand-outs reserve nothing.
type RunLimitStore interface {
	RunUsed(ctx context.Context, repo, start string, c *store.BudgetCount) (store.RunUsed, error)
	ReserveRun(ctx context.Context, chain store.ReserveChain, item store.ReserveItem) (store.Reserved, error)
}

const (
	// runLimitUnread is the answer when a run's limits can't be read:
	// nothing new is handed out until they can (fail closed).
	runLimitUnread = "Mergepace couldn't read this run's limits just now. Try again in a minute."
	// runLimitRead bounds reading a run's limits, so a slow database
	// doesn't hold the call.
	runLimitRead = 5 * time.Second
)

// runCheck is what a run's limits say at one of its calls.
type runCheck struct {
	// over: the run reached its most minutes or its most usage per run.
	over bool
	// minutes and usageLimit are the limits in force, for the sentence
	// (usageLimit 0: none checked).
	minutes    int
	usageLimit int64
	// reviews is the most reviews per run (0: settings at levels off, no
	// limit).
	reviews int
	// startID is the run's start and role its role; "" for a run without
	// a start ID (or one Mergepace doesn't know).
	startID string
	role    launcher.Role
	// claims are the agent's claims, the tasks a hold is recorded on.
	claims []lease.Lease
}

// reason is the run_limit sentence for the run: a reviewer's says to
// finish the review it is on.
func (c runCheck) reason() string {
	if c.role == launcher.RoleReviewer {
		return route.ReviewRunLimit
	}
	return route.RunLimitSentence(c.minutes, c.usageLimit)
}

// runLimits reads the limits of agent's run in repo now. A name ending in
// a start ID of the repository is that start's run: its minutes count
// from the start, and its usage (its reports, read fresh) from the most
// usage per run of its role, or, while a usage budget is set and no limit
// is, twice what it reserved (usage.RunCap, as budgets cap it). A run
// without a start ID counts its minutes from each claim (claim when given,
// else every claim agent holds), and its usage isn't checked. startID,
// when not "", names the run's start instead of agent's name (a usage
// report's start_id). Nothing is over while settings at levels are off. An
// error when anything can't be read: the caller decides how to fail
// closed.
func (s *Server) runLimits(ctx context.Context, repo, agent, startID string, claim *lease.Lease) (runCheck, error) {
	ctx, cancel := context.WithTimeout(ctx, runLimitRead)
	defer cancel()
	lv, err := s.readLevels(ctx, repo, s.readRepoID(ctx, repo))
	if err != nil {
		return runCheck{}, &runLevelsError{err}
	}
	if lv == nil {
		return runCheck{}, nil
	}
	l := lv.eff.Limits()
	now := s.Now()
	agent = strings.TrimSpace(agent)
	c := runCheck{minutes: l.RunMinutes, reviews: l.RunReviews}
	limit := time.Duration(l.RunMinutes) * time.Minute
	if claim != nil {
		c.claims = []lease.Lease{*claim}
	} else if s.Router != nil && s.Router.Leases != nil {
		for _, x := range s.Router.Leases.Active(repo, now) {
			if strings.EqualFold(strings.TrimSpace(x.Agent), agent) {
				c.claims = append(c.claims, x)
			}
		}
	}
	if startID == "" {
		_, startID, _ = launcher.StartIDFromAgent(agent)
	}
	if startID != "" {
		st, found, err := s.readStart(ctx, repo, startID)
		if err != nil {
			return runCheck{}, err
		}
		if found {
			c.startID, c.role = st.ID, st.Role
			c.over = !st.At.IsZero() && now.Sub(st.At) >= limit
			over, capped, err := s.runUsageOver(ctx, repo, st.ID, l)
			if err != nil {
				return runCheck{}, err
			}
			c.over, c.usageLimit = c.over || over, capped
			return c, nil
		}
	}
	for _, x := range c.claims {
		if !x.Granted.IsZero() && now.Sub(x.Granted) >= limit {
			c.over = true
		}
	}
	return c, nil
}

// runLevelsError is runLimits' error when the settings at levels can't be
// read (rather than the run's start or usage).
type runLevelsError struct{ err error }

func (e *runLevelsError) Error() string { return e.err.Error() }
func (e *runLevelsError) Unwrap() error { return e.err }

// RunMedianStore reads the median usage of a run's role and tier's past
// runs (store.DB.RunUsageMedian), for the default most usage per run
// without a budget (#2868). Without it, that default is off.
type RunMedianStore interface {
	RunUsageMedian(ctx context.Context, repo, start string, limit int) (median float64, runs int, err error)
}

// runUsageOver says whether start's run in repo used its most usage per
// run, and that limit (0 when none applies). l are the limits in force:
// with no budget and no limit set for the run's role, the limit is 5 times
// the median of that role and tier's past runs once 10 reported
// (levels.DefaultRunUsage), and off before that.
func (s *Server) runUsageOver(ctx context.Context, repo, start string, l levels.Limits) (bool, int64, error) {
	rs, ok := s.Usage.(RunLimitStore)
	if !ok {
		return false, 0, nil
	}
	count, err := s.budgetCount(ctx, repo)
	if err != nil {
		return false, 0, err
	}
	used, err := rs.RunUsed(ctx, repo, start, count)
	if err != nil {
		return false, 0, err
	}
	capped := usage.RunCap(count.RunLimits[used.Role], count.TwiceReserved, used.Reserved)
	if ms, ok := s.Usage.(RunMedianStore); ok && capped == usage.NoCap && l.MedianDefault(used.Role) {
		med, runs, err := ms.RunUsageMedian(ctx, repo, start, levels.RunUsageDefaultSample)
		if err != nil {
			return false, 0, err // the caller fails closed
		}
		if n := levels.DefaultRunUsage(med, runs); n > 0 {
			capped = float64(n)
		}
	}
	if capped == usage.NoCap || capped <= 0 {
		return false, 0, nil
	}
	return used.Used >= capped, int64(capped), nil
}

// runHeld is next_task's and claim_task's answer when agent's run reached
// its limit (wait, run_limit and its sentence), recorded as task_held
// run_limit on each task it holds; or, when its start or usage can't be
// read, a wait with no code (nothing is handed out: fail closed). False
// when neither, and when the settings themselves can't be read: the router
// reads them too, and hands nothing out then with its own answer
// (settings_unavailable or the usage limits' wait).
func (s *Server) runHeld(ctx context.Context, repo, agent string) (route.Result, bool) {
	c, err := s.runLimits(ctx, repo, agent, "", nil)
	var lerr *runLevelsError
	if errors.As(err, &lerr) {
		return route.Result{}, false
	}
	if err != nil {
		s.Log.Warn("couldn't read a run's limits; nothing is handed out to it until they can be", "repo", repo, "agent", agent, "err", err)
		return route.Result{Status: route.Wait, Reason: runLimitUnread}, true
	}
	if !c.over {
		return route.Result{}, false
	}
	s.noteRunHeld(repo, agent, c)
	return route.Result{Status: route.Wait, Why: route.RunLimit, Reason: c.reason()}, true
}

// noteRunHeld records that agent's run reached its limit as task_held
// run_limit on each task it holds, once per task and agent (Server.heldNoted).
func (s *Server) noteRunHeld(repo, agent string, c runCheck) {
	for _, x := range c.claims {
		k := strings.ToLower(repo) + "|" + x.Task + "|" + route.RunLimit + " " + strings.ToLower(strings.TrimSpace(agent))
		if _, seen := s.remember(&s.heldNoted, k, func(string, bool) (string, bool) { return "held", true }); !seen {
			s.Events.Add(events.Event{Repo: repo, Kind: events.TaskHeld, Task: x.Task, Agent: agent, Detail: route.RunLimit})
		}
	}
}

// runReviews is the pull requests the run of start (a start ID) was
// handed to review or approved through Mergepace in repo, by the events
// kept: "most reviews per run" counts them. Runs without a start ID have
// no count (a connector session isn't one run).
func (s *Server) runReviews(repo, start string) map[int]bool {
	out := map[int]bool{}
	if start == "" {
		return out
	}
	for _, e := range s.Events.KeptLonger(repo) {
		if e.PR <= 0 {
			continue
		}
		switch e.Kind {
		case dispatch.EventReviewHandedOut:
			if _, id, ok := strings.Cut(e.Detail, " "); ok && strings.EqualFold(id, start) {
				out[e.PR] = true
			}
		case events.Approved:
			if _, id, ok := launcher.StartIDFromAgent(strings.TrimSpace(e.Agent)); ok && strings.EqualFold(id, start) {
				out[e.PR] = true
			}
		}
	}
	return out
}

// reviewsReached says whether a run that has reviewed done may not take
// pull request pr: it reached its most reviews per run (max, 0: no limit)
// and pr isn't one of them.
func reviewsReached(done map[int]bool, pr, max int) bool {
	return max > 0 && !done[pr] && len(done) >= max
}

// errRunUnread refuses an approval while the run's limits can't be read.
var errRunUnread = errors.New(runLimitUnread)

// runLimitError refuses an approval of a run past its most reviews per
// run: the approval isn't recorded.
type runLimitError struct{ reason string }

func (e *runLimitError) Error() string { return e.reason }

// approveRunCheck is approve_pr's check of agent's run before pr is
// approved: refused (runLimitError) when the run reached its most reviews
// per run and pr isn't one of them, refused (errRunUnread) when its limits
// can't be read. Otherwise the check, whose over says to add run_limit to
// the answer: the approval is the review the run was on.
func (s *Server) approveRunCheck(ctx context.Context, repo, agent string, pr int) (runCheck, error) {
	c, err := s.runLimits(ctx, repo, agent, "", nil)
	if err != nil {
		s.Log.Warn("couldn't read a run's limits; its approval isn't taken", "repo", repo, "agent", agent, "err", err)
		return runCheck{}, errRunUnread
	}
	if reviewsReached(s.runReviews(repo, c.startID), pr, c.reviews) {
		return c, &runLimitError{route.ReviewsRunLimit(c.reviews)}
	}
	return c, nil
}

// notApproved is approve_pr's answer to a run past its most reviews per
// run: status not_approved with run_limit, nothing recorded.
func notApproved(repo string, pr int, agent, head string, e *runLimitError) map[string]any {
	return map[string]any{"status": "not_approved", "why": route.RunLimit, "reason": e.reason, "repo": repo, "pr": pr, "head": head, "agent": agent}
}

// withRunLimit adds run_limit and the reviewer's sentence to an approval's
// answer when the run reached its minutes or usage: the approval counts,
// and the run stops after it.
func withRunLimit(out map[string]any, c runCheck) map[string]any {
	if c.over {
		out["why"], out["reason"] = route.RunLimit, route.ReviewRunLimit
	}
	return out
}

// renewAnswer is renew_claim's answer: the claim, whether it was renewed
// and, when not, why (run_limit) and the sentence.
type renewAnswer struct {
	lease.Lease
	Renewed bool   `json:"renewed"`
	Why     string `json:"why,omitempty"`
	Reason  string `json:"reason,omitempty"`
}

// stopWhy is the why of a renew_claim answer whose claim ended while its
// run may still be working (#2752): stop, with the reason (stopAnswer).
const stopWhy = "stop"

// stopNext is what a run told to stop does next, after the reason.
const stopNext = "Stop: push what you have, if anything, give back any claim you hold (release_claim) and end this run."

// stopSentence is the plain reason for a stop (a lease.End reason) about
// task, followed by what to do next.
func stopSentence(reason, task string) string {
	var why string
	switch reason {
	case lease.EndPRMerged:
		why = "The pull request for " + task + " was merged, so this work is done."
	case lease.EndPRClosed:
		why = "The pull request for " + task + " was closed without merging, so this work is no longer needed."
	case lease.EndStalled:
		why = "The claim on " + task + " was given back because this run stopped calling Mergepace for a while."
	case lease.EndComputerQuiet:
		why = "The claim on " + task + " was given back because this run's computer went quiet."
	case lease.EndTakenOver:
		why = "Another session took over " + task + ", so this run's work on it is no longer needed."
	default: // lease.EndTaskClosed
		why = "Task " + task + " is closed or finished, so this work is no longer needed."
	}
	return why + " " + stopNext
}

// stopAnswer is renew_claim's answer for a claim that ended while its run
// may still be working (lease.End, #2752): not renewed, why stop, the
// reason's code (stop) and its sentence. Only the claim's own holder gets
// it; anyone else is told there is no such claim, as before.
type stopAnswer struct {
	ID      string `json:"id"`
	Repo    string `json:"repo"`
	Task    string `json:"task"`
	Renewed bool   `json:"renewed"`
	Why     string `json:"why"`
	Stop    string `json:"stop"`
	Reason  string `json:"reason"`
}

func stopOf(e lease.End) stopAnswer {
	return stopAnswer{ID: e.ID, Repo: e.Repo, Task: e.Task, Why: stopWhy, Stop: e.Reason, Reason: stopSentence(e.Reason, e.Task)}
}

// endedRelease is release_claim's answer for a claim that had already
// ended (lease.End): nothing to give back, and why.
func endedRelease(e lease.End) map[string]string {
	return map[string]string{"status": "released", "task": e.Task, "stop": e.Reason,
		"reason": "This claim had already ended: " + stopSentence(e.Reason, e.Task)}
}

// endedFor is the end record (lease.End) telling agent, as the caller that
// owns(e), to stop working on pull request ans: a claim of agent on one of
// the tasks ans does (ans.tasks) ended a moment ago (or was marked, see
// lease.Store.MarkEnded), and agent holds no other claim on that task now
// (it may have claimed it again). Records or claims
// that can't be read count as none: the answer is as before (no stop),
// never looser.
func (s *Server) endedFor(ans mergeAnswer, agent string, owns func(e lease.End) bool) (lease.End, bool) {
	if s.Router == nil || s.Router.Leases == nil || strings.TrimSpace(agent) == "" || len(ans.tasks) == 0 {
		return lease.End{}, false
	}
	now := s.Now()
	ends, err := s.Router.Leases.ReadEnds(ans.Repo, now)
	if err != nil {
		s.Log.Warn("couldn't read why claims ended; can_merge answers without it", "repo", ans.Repo, "err", err)
		return lease.End{}, false
	}
	for i := len(ends) - 1; i >= 0; i-- { // newest first
		e := ends[i]
		if !lease.SameAgent(e.Agent, agent) || !slices.Contains(ans.tasks, e.Task) || !owns(e) {
			continue
		}
		active, err := s.Router.Leases.ReadActive(ans.Repo, now)
		if err != nil {
			return lease.End{}, false
		}
		// A claim of agent on the task now that isn't the one marked: it
		// took the task again, and works on.
		if l, held := lease.HeldIn(active, agent, e.Task, e.Holder); held && l.ID != e.ID {
			return lease.End{}, false
		}
		return e, true
	}
	return lease.End{}, false
}

// renewHeld is renew_claim's answer when the run holding l reached its
// limit: not renewed, so the claim ends at its time, with run_limit and
// the sentence (recorded as task_held run_limit on its task). False
// otherwise. Other holds (quiet hours, budgets, plan limits) don't affect
// a claim already held, and neither do limits that can't be read just
// now: the claim is renewed and the next next_task answers.
func (s *Server) renewHeld(ctx context.Context, l lease.Lease) (renewAnswer, bool) {
	c, err := s.runLimits(ctx, l.Repo, l.Agent, "", &l)
	if err != nil {
		s.Log.Warn("couldn't read a run's limits; its claim is renewed", "repo", l.Repo, "agent", l.Agent, "err", err)
		return renewAnswer{}, false
	}
	if !c.over {
		return renewAnswer{}, false
	}
	s.noteRunHeld(l.Repo, l.Agent, c)
	return renewAnswer{Lease: l, Renewed: false, Why: route.RunLimit, Reason: c.reason()}, true
}

// usageRunLimit is what a saved snapshot report adds to report_usage's
// answer when its run reached its limit: run_limit and the sentence. The
// run is the report's start, else the agent name (agent: as its claims
// hold it). A final report, or limits that can't be read, add nothing.
func (s *Server) usageRunLimit(ctx context.Context, rep usage.Report, agent string) (why, reason string) {
	if rep.Kind == "final" {
		return "", ""
	}
	c, err := s.runLimits(ctx, rep.Repo, agent, rep.StartID, nil)
	if err != nil || !c.over {
		return "", ""
	}
	s.noteRunHeld(rep.Repo, agent, c)
	return route.RunLimit, c.reason()
}

// OrgBudgetReader reads usage budgets for pages, fresh from the database:
// each budget's state, what is set aside and its forecast
// (store.DB.BudgetForecasts) for All repositories, and the budgets' state
// and the plan reports for the Agents tab's Budget block (budgetReader).
// The store of usage reports (Server.Usage) implements it when the server
// has a database; without one, no budget shows. Pages never decide from it: the dispatcher reads its own.
type OrgBudgetReader interface {
	BudgetForecasts(ctx context.Context, chain store.ReserveChain) ([]store.BudgetForecast, error)
	budgetReaderMethods
}

// budgetReaderMethods are budgetReader's, so a store that is an
// OrgBudgetReader is a budgetReader too.
type budgetReaderMethods interface {
	BudgetStates(ctx context.Context, chain store.ReserveChain) ([]usage.BudgetState, error)
	PlanReports(ctx context.Context, repo string, levels []store.BudgetLevel, since time.Time) ([]store.UsageReport, error)
}

var _ budgetReader = OrgBudgetReader(nil)

// orgBudgetReader is the store reading budgets for pages (the store of
// usage reports, as for the Budget block), or nil.
func (s *Server) orgBudgetReader() OrgBudgetReader {
	r, _ := s.Usage.(OrgBudgetReader)
	return r
}

// Per-task limits (docs/design/usage/README.md, "Per task"; #316): "Most
// review rounds" and "Biggest task".

// TaskRoundStore keeps each task's review rounds (*store.DB, #316): the
// dispatcher saves each request for changes it acts on, with the head it
// was asked on, next_task and the dispatcher read how many a task had (one
// per head, #4701), and "Hand it out again" starts the count over.
type TaskRoundStore interface {
	RecordTaskRounds(ctx context.Context, repo string, rounds []store.TaskRound) error
	TaskRounds(ctx context.Context, repo string, tasks []string) (map[string]store.TaskRoundState, error)
	TasksSetAside(ctx context.Context, repo string, most, limit int) ([]store.TaskRoundState, error)
	ResetTaskRounds(ctx context.Context, repo, task, by string, at time.Time) error
	MarkTaskRoundsLabelled(ctx context.Context, repo, task string, at time.Time) error
}

// TaskLimits reads repo's per-task limits in force (route.TaskHolds):
// "Most review rounds" (its default while settings at levels are off) and
// "Biggest task" with "Also hold big tasks". An error when the settings
// can't be read: nothing new is handed out then (fail closed).
func (s *Server) TaskLimits(ctx context.Context, repo string) (route.TaskLimits, error) {
	lv, err := s.readLevels(ctx, repo, s.readRepoID(ctx, repo))
	if err != nil {
		return route.TaskLimits{}, err
	}
	out := route.TaskLimits{ReviewRounds: settings.DefaultReviewRounds}
	if lv == nil {
		return out, nil
	}
	l := lv.eff.Limits()
	out.ReviewRounds = l.ReviewRounds
	if b := l.BiggestTask; b != nil && b.Amount > 0 {
		out.Biggest, out.HoldBig = b.Amount, b.HoldBig
	}
	return out, nil
}

// Holds is the server's route.TaskHolds (#316): the per-task limits in
// force (TaskLimits) and each task's review rounds since it was last
// handed out again (TaskRounds; none counted on a server that keeps none).
func (s *Server) Holds() route.TaskHolds { return serverHolds{s} }

type serverHolds struct{ s *Server }

func (h serverHolds) TaskLimits(ctx context.Context, repo string) (route.TaskLimits, error) {
	return h.s.TaskLimits(ctx, repo)
}

func (h serverHolds) TaskRounds(ctx context.Context, repo string, tasks []string) (map[string]int, error) {
	if h.s.TaskRounds == nil {
		return nil, nil
	}
	got, err := h.s.TaskRounds.TaskRounds(ctx, repo, tasks)
	if err != nil {
		return nil, err
	}
	out := make(map[string]int, len(got))
	for task, st := range got {
		out[task] = st.Rounds
	}
	return out, nil
}
