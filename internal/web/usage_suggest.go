package web

// The token report in the server (docs/design/recovery/README.md, "Other
// uses of the helper"; #159). Once a week per repository, when a helper is
// set and the switch is on, one due job reads the saved usage rollups
// (recovery.TokenFacts: numbers only, no title, body, comment or log) and
// asks the helper for at most three suggestions. What comes back is
// checked (recovery.CheckTokenReport: a setting Mergepace knows with a
// value it can take, or one role's text; anything else is dropped) and kept
// waiting by helperuse.Keeper. Mergepace never applies one itself, whatever
// suggestions.apply says: an admin presses Apply, which makes the change
// through the same checks as when the admin makes it by hand (locks from
// above, "Looser:" asked first) or Skip. They show on the Report
// (usage_suggest.html) and as one Needs-you item (needsperson_tokenreport.go).
//
// Nothing here reads the code host: the job reads the database, the page
// reads the saved suggestions. The ask counts against the same monthly
// checks as recovery (askwho.Chooser.Ask).

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"math"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/duework"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/helperuse"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/proposals"
	"github.com/mergepace/mergepace/internal/recovery"
	"github.com/mergepace/mergepace/internal/recovery/askwho"
	"github.com/mergepace/mergepace/internal/safe"
	"github.com/mergepace/mergepace/internal/store"
)

const (
	// tokenReportJob names the job and its saved rows.
	tokenReportJob = "token report"
	// tokenReportWeeks is how many weeks of usage the case covers.
	tokenReportWeeks = 4
	// tokenReportTimeout bounds one run, the helper's answer included.
	tokenReportTimeout = 60 * time.Second
	// tokenReportWaitFor is how long a repository with the switch off, no
	// model to ask or no usage yet waits before it is looked at again: a
	// read of saved settings and rollups only.
	tokenReportWaitFor = 24 * time.Hour
	// tokenReportRetryFor is how long a helper that didn't answer waits.
	tokenReportRetryFor = 6 * time.Hour
	// tokenReportJitter spreads the repositories' weekly runs, so they
	// never all come due in one tick.
	tokenReportJitter = 6 * time.Hour
	// weeklyFirstLook and weeklyLook are when KeepTokenReports looks for
	// weekly runs that are due on a server whose background work is on
	// timers: twice soon after the start (the first look only saves the
	// repositories it finds new; the next one runs them), then at this
	// gap. A look with nothing due is one read of saved rows. weeklyRunBudget is how long a look starts
	// new runs.
	weeklyFirstLook = 2 * time.Minute
	weeklyLook      = 30 * time.Minute
	weeklyRunBudget = 5 * time.Minute
	// tokenShown bounds the suggestions a page lists.
	tokenShown = helperuse.MaxPerRun
	// tokenReadWait bounds a page's read of the saved suggestions.
	tokenReadWait = 2 * time.Second
)

// The words of the token report.
const (
	tokenOff        = "Mergepace can't keep suggestions on this server: it has no database yet."
	tokenReadFailed = "Couldn't read the suggestions just now, so nothing was changed. Try again in a minute."
	tokenGone       = "This suggestion was applied or skipped already."
)

// tokenReportReader is the saved usage the report reads: the Report's
// usage rows and the runs.
type tokenReportReader interface {
	ReportUsageReader
	UsageRuns(ctx context.Context, repos []string, from, to time.Time) ([]store.UsageRun, error)
	StatsPulls(ctx context.Context, repos []string, from, to time.Time) ([]store.StatsPull, error)
}

// registerDue registers name's job on due for the repositories list names,
// with a panic in run kept to that run, and reports whether it could: a
// refusal is logged.
func registerDue(due *duework.Scheduler, log *slog.Logger, name string, list func(context.Context) ([]string, error),
	run func(context.Context, string, time.Time) (time.Time, error)) bool {
	err := due.Register(duework.Job{
		Name:  name,
		Repos: list,
		Run: func(ctx context.Context, repo string, now time.Time) (next time.Time, err error) {
			safe.Step(ctx, name, func() { next, err = run(ctx, repo, now) })
			return next, err
		},
	})
	if err != nil {
		log.Error(name+": couldn't register its job, so it never runs until this is fixed and the server restarts", "err", err)
	}
	return err == nil
}

// KeepTokenReports gives each installed repository its weekly token report
// and prompt suggestions (agentrules_suggest.go), until ctx ends. It needs the due-work scheduler, the saved
// suggestions and the saved usage; without them it does nothing. In
// requests mode the tick and the requests run what is due; otherwise
// nothing runs the scheduler, so it runs these jobs itself.
func (s *Server) KeepTokenReports(ctx context.Context) {
	ctx = background(ctx, "token report")
	list := s.deployList()
	if s.Due == nil || s.HelperUses.Store == nil || list == nil {
		return
	}
	for _, j := range []struct {
		name string
		run  func(context.Context, string, time.Time) (time.Time, error)
	}{{tokenReportJob, s.tokenReportRun}, {promptSuggestJob, s.promptSuggestRun}} {
		if !registerDue(s.Due, s.Log, j.name, list, j.run) {
			return
		}
	}
	if s.requestsMode() {
		<-ctx.Done()
		return
	}
	t := time.NewTimer(weeklyFirstLook)
	defer t.Stop()
	for gap := weeklyFirstLook; ; gap = weeklyLook {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if _, err := s.Due.RunJobs(ctx, weeklyRunBudget, tokenReportJob, promptSuggestJob); err != nil && ctx.Err() == nil {
			s.Log.Warn("weekly suggestions: some work couldn't be read or saved; it is tried again later", "err", err)
		}
		t.Reset(gap)
	}
}

// tokenReportAt is when repo's next weekly run is due after last: a week
// on, plus a jitter that is the same for the repository every time.
func tokenReportAt(repo string, last time.Time) time.Time {
	var h uint32 = 2166136261
	for _, c := range []byte(strings.ToLower(repo)) {
		h = (h ^ uint32(c)) * 16777619
	}
	return last.Add(helperuse.Week + time.Duration(h)%tokenReportJitter)
}

// tokenReportRun is one run of the job for repo: it says when it is next
// due. Nothing it reads is another service.
func (s *Server) tokenReportRun(ctx context.Context, repo string, now time.Time) (time.Time, error) {
	return s.weeklyHelperRun(ctx, repo, now, helperuse.TokenReport, recovery.TokenInstructions, weeklyAskOf(s.tokenReportFacts, recovery.TokenCase,
		func(raw string, _ recovery.TokenFacts) []helperuse.Change {
			return recovery.CheckTokenReport(raw, tokenSettingOK)
		}))
}

// weeklyAsk is what a weekly use asks the helper ("": nothing to read yet)
// and how its answer is checked.
type weeklyAsk struct {
	text  string
	check func(raw string) []helperuse.Change
}

// weeklyAskOf makes a use's ask from its facts, how they are put to the
// helper and how its answer is checked against them.
func weeklyAskOf[F interface{ Empty() bool }](read func(ctx context.Context, repo string, now time.Time) (F, error), text func(F) string, check func(raw string, f F) []helperuse.Change) func(context.Context, string, time.Time) (weeklyAsk, error) {
	return func(ctx context.Context, repo string, now time.Time) (weeklyAsk, error) {
		facts, err := read(ctx, repo, now)
		if err != nil || facts.Empty() {
			return weeklyAsk{}, err
		}
		return weeklyAsk{text(facts), func(raw string) []helperuse.Change { return check(raw, facts) }}, nil
	}
}

// weeklyHelperRun is one run of a weekly use of the helper for repo, shared
// by the token report and the prompt suggestions: when the use is on, a
// week has passed and there is a model to ask, it asks once with what
// build makes (nothing to read yet spends no check), checks the answer and
// keeps what is left waiting for a person. It says when the use is next due.
func (s *Server) weeklyHelperRun(ctx context.Context, repo string, now time.Time, use helperuse.Use, instructions string, build func(context.Context, string, time.Time) (weeklyAsk, error)) (time.Time, error) {
	name := strings.ToLower(use.Title())
	// skip waits a day, and says why: a run that asks nothing is otherwise
	// the same in the log as one that never started.
	skip := func(why string) (time.Time, error) {
		s.Log.Info(name+" skipped; looking again in a day", "repo", repo, "why", why)
		return now.Add(tokenReportWaitFor), nil
	}
	if s.Router == nil || s.Recovery.Store == nil {
		return skip("there is no database for the helper's checks")
	}
	cfg, err := s.Router.ConfigOf(repo)
	if err != nil {
		return time.Time{}, err // settings unreadable: nothing asked (fail closed), tried again with a back-off
	}
	if !cfg.HelperUse(use) {
		return skip("it is off, or no helper is set")
	}
	at, found, err := s.HelperUses.Store.LastRun(ctx, repo, use)
	if err != nil {
		return time.Time{}, err
	}
	if found && now.Before(tokenReportAt(repo, at)) {
		return tokenReportAt(repo, at), nil
	}
	helper, conn := s.asking().Default(cfg).RecoveryHelper()
	picks, why := s.asking().Picks(ctx, repo, helper, conn, cfg)
	picks = picks[:len(picks)-1] // not rules only: a suggestion has no rules' words
	if len(picks) == 0 {
		return skip(cmp.Or(why, "there is no model to ask"))
	}
	ask, err := build(ctx, repo, now)
	if err != nil {
		return time.Time{}, err
	}
	if ask.text == "" {
		return skip("there is no saved usage to read yet")
	}
	actx, cancel := context.WithTimeout(ctx, tokenReportTimeout)
	defer cancel()
	pick, raw, _ := s.asking().Ask(actx, s.Recovery.Store, repo, picks, why, instructions, ask.text)
	if raw == "" {
		return now.Add(tokenReportRetryFor), nil // no answer or no checks left: tried again later
	}
	changes := ask.check(raw)
	if _, err := s.HelperUses.Keep(ctx, repo, use, changes, now); err != nil {
		return time.Time{}, err
	}
	s.Log.Info(name+" made", "repo", repo, "suggestions", len(changes), "by", askwho.PickName(pick))
	return tokenReportAt(repo, now), nil
}

// tokenReportFacts reads repo's usage of the last tokenReportWeeks weeks
// from the saved rollups.
func (s *Server) tokenReportFacts(ctx context.Context, repo string, now time.Time) (recovery.TokenFacts, error) {
	rd, _ := s.Usage.(tokenReportReader)
	if rd == nil {
		return recovery.TokenFacts{}, nil
	}
	to := dayOfUTC(now)
	from := to.AddDate(0, 0, -7*tokenReportWeeks)
	repos := []string{repo}
	days, err := rd.UsageDays(ctx, repos, from, to)
	if err != nil {
		return recovery.TokenFacts{}, err
	}
	tasks, err := rd.UsageTasks(ctx, repos, from.AddDate(0, 0, -reportTierLookback), to)
	if err != nil {
		return recovery.TokenFacts{}, err
	}
	runs, err := rd.UsageRuns(ctx, repos, from, to)
	if err != nil {
		return recovery.TokenFacts{}, err
	}
	pulls, err := rd.StatsPulls(ctx, repos, from, to)
	if err != nil {
		return recovery.TokenFacts{}, err
	}
	merged := mergedIn(pulls, from, to)
	cols, err := usagePullCols(ctx, rd, repo, merged)
	if err != nil {
		return recovery.TokenFacts{}, err
	}
	return tokenFactsOf(days, tasks, runs, merged, cols, from), nil
}

// tokenFactsOf sums the rollups into the report's numbers: runs, usage
// and thrown-away usage by role, merged pull requests by tier (the tier of
// the task each one closed), and the runs that did nothing and the tasks
// given back.
func tokenFactsOf(days []store.UsageDay, tasks []store.UsageTask, runs []store.UsageRun, merged []store.StatsPull, cols map[int]store.UsagePull, from time.Time) recovery.TokenFacts {
	f := recovery.TokenFacts{Weeks: tokenReportWeeks}
	byRole := map[string]*recovery.TokenRow{}
	for _, d := range days {
		for _, x := range d.ThrownAway {
			f.ThrownAway += x
		}
		if d.Usage == nil {
			continue
		}
		f.TotalTokens += *d.Usage
		role := strings.ToLower(strings.TrimSpace(d.Role))
		if role == "" {
			continue
		}
		r := byRole[role]
		if r == nil {
			r = &recovery.TokenRow{Name: role}
			byRole[role] = r
		}
		r.Tokens += *d.Usage
		r.Known = true
	}
	for _, r := range runs {
		if r.EndReason == "no_work" {
			f.EmptyRuns++
		}
		if role := strings.ToLower(strings.TrimSpace(r.Role)); role != "" && byRole[role] != nil {
			byRole[role].Merged++ // runs counted, for roles
		}
	}
	tierOf := map[string]string{}
	for _, k := range tasks {
		key := strings.ToLower(strings.TrimSpace(k.Task))
		if k.Tier != "" {
			tierOf[key] = k.Tier
		}
		if k.SetAside && !k.Taken.Before(from) {
			f.GivenBack++
		}
	}
	type sums struct {
		n, rounds int
		usage     []float64
	}
	byTier := map[string]*sums{}
	for _, p := range merged {
		tier := tierOf[strings.ToLower(strings.TrimSpace(p.Task))]
		if tier == "" {
			continue
		}
		x := byTier[tier]
		if x == nil {
			x = &sums{}
			byTier[tier] = x
		}
		x.n++
		c := cols[p.PR]
		x.rounds += c.ReviewRounds
		if c.Usage != nil {
			x.usage = append(x.usage, *c.Usage)
		}
	}
	for _, t := range reportTiers {
		x := byTier[string(t)]
		if x == nil {
			continue
		}
		row := recovery.TokenRow{Name: string(t), Merged: x.n, Rounds: float64(x.rounds) / float64(x.n)}
		if len(x.usage) > 0 {
			row.Tokens, row.Known = meanOf(x.usage), true
		}
		f.Tiers = append(f.Tiers, row)
	}
	for _, role := range []string{"builder", "reviewer", "planner", "improver"} {
		if r := byRole[role]; r != nil {
			f.Roles = append(f.Roles, *r)
		}
	}
	return f
}

// tokenSettingOK says whether a setting and a value from the helper's
// answer may be kept as a suggestion (recovery.CheckTokenReport's list of
// settings).
func tokenSettingOK(setting string, value any) bool {
	_, _, ok := tokenSetting(setting, value)
	return ok
}

// tokenSetting is the setting named by the helper and its value as the
// setting takes it. Only a setting Mergepace knows, other than a role's
// instructions (those are role-text suggestions), a number, a text or a
// yes/no whose value passes the setting's own validation: a value that was
// read from JSON as a number becomes the setting's whole-number kind.
func tokenSetting(setting string, value any) (levels.Setting, any, bool) {
	name := levels.Setting(strings.TrimSpace(setting))
	d, ok := levels.Lookup(name)
	if !ok || name == levels.Instructions {
		return "", nil, false
	}
	t := d.Type()
	v := reflect.ValueOf(value)
	if !v.IsValid() {
		return "", nil, false
	}
	switch t.Kind() {
	case reflect.Bool:
		if v.Kind() != reflect.Bool {
			return "", nil, false
		}
	case reflect.String:
		if v.Kind() != reflect.String {
			return "", nil, false
		}
	case reflect.Int, reflect.Int32, reflect.Int64:
		var f float64
		switch {
		case v.CanFloat():
			f = v.Float()
		case v.CanInt():
			f = float64(v.Int())
		default:
			return "", nil, false
		}
		if f != math.Trunc(f) || math.Abs(f) > 1e9 {
			return "", nil, false
		}
		v = reflect.ValueOf(int64(f))
	case reflect.Float64:
		if !v.CanFloat() || math.IsNaN(v.Float()) || math.IsInf(v.Float(), 0) {
			return "", nil, false
		}
	default:
		return "", nil, false
	}
	if !v.CanConvert(t) {
		return "", nil, false
	}
	value = v.Convert(t).Interface()
	lvl := levels.Level{Ref: levels.Ref{Kind: levels.Repo, Name: "check/check"}, Settings: map[levels.Setting]levels.Entry{name: {Value: value}}}
	if lvl.Validate() != nil {
		return "", nil, false
	}
	return name, value, true
}

// tokenProposal is the suggestion as a proposal that was never kept
// (ID 0), so Apply makes its change through the proposals' own setting and
// instructions paths. ok is false for a suggestion that can't be read now.
func tokenProposal(sg helperuse.Suggestion) (proposals.Proposal, bool) {
	p := proposals.Proposal{Repo: sg.Repo, Title: tokenTitle(sg)}
	switch sg.Change.Kind {
	case helperuse.KindSetting:
		name, value, ok := tokenSetting(sg.Change.Setting, sg.Change.Value)
		if !ok {
			return proposals.Proposal{}, false
		}
		p.Change = proposals.Change{Kind: proposals.KindSetting, Setting: name, Value: value}
	case helperuse.KindRoleText:
		if !slices.Contains(proposals.Roles, sg.Change.Role) {
			return proposals.Proposal{}, false
		}
		p.Change = proposals.Change{Kind: proposals.KindInstructions, Role: sg.Change.Role, Text: sg.Change.Text}
	default:
		return proposals.Proposal{}, false
	}
	return p, true
}

// tokenTitle is the suggestion in one plain sentence.
func tokenTitle(sg helperuse.Suggestion) string {
	switch sg.Change.Kind {
	case helperuse.KindSetting:
		if name, value, ok := tokenSetting(sg.Change.Setting, sg.Change.Value); ok {
			d, _ := levels.Lookup(name)
			return "Change " + strings.ToLower(settingName(d)) + " to " + settingWords(d, value)
		}
		return "Change a setting"
	case helperuse.KindRoleText:
		if slices.Contains(proposals.Roles, sg.Change.Role) {
			return "Change what " + roleTold(sg.Change.Role) + " are told"
		}
	}
	return "A suggestion"
}

// tokenNumbers are the numbers behind a suggestion, one line each.
func tokenNumbers(sg helperuse.Suggestion) []string {
	var out []string
	for _, n := range sg.Change.Numbers {
		out = append(out, n.Label+": "+strconv.FormatFloat(n.Value, 'f', -1, 64))
	}
	return out
}

// tokenWaiting is repo's waiting suggestions in the order they were made
// (a run's first is the helper's most important), at most tokenShown; nil
// when none are kept here or they can't be read.
func (s *Server) tokenWaiting(ctx context.Context, repo string) []helperuse.Suggestion {
	return s.helperWaiting(ctx, repo, helperuse.TokenReport)
}

// helperWaiting is tokenWaiting for any weekly use of the helper.
func (s *Server) helperWaiting(ctx context.Context, repo string, use helperuse.Use) []helperuse.Suggestion {
	if s.HelperUses.Store == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, tokenReadWait)
	defer cancel()
	list, err := s.HelperUses.Waiting(ctx, repo, use)
	if err != nil {
		s.Log.Warn("helper: reading the waiting suggestions", "repo", repo, "use", use, "err", err)
		return nil
	}
	slices.SortFunc(list, func(a, b helperuse.Suggestion) int { return cmp.Compare(a.ID, b.ID) })
	return list[:min(len(list), tokenShown)]
}

// tokenReportRoutes adds Apply and Skip. Only people on the pages
// (settingsUI refuses a token), same-site.
func (s *Server) tokenReportRoutes(mux *http.ServeMux) {
	mux.Handle("POST /r/{owner}/{name}/usage-suggestions/{id}/apply", s.settingsUI(s.applyTokenSuggestion))
	mux.Handle("POST /r/{owner}/{name}/usage-suggestions/{id}/skip", s.settingsUI(s.skipTokenSuggestion))
}

// tokenPress is the checks every press makes first, and the waiting
// suggestion it names. ok is false after answering why there is none.
func (s *Server) tokenPress(w http.ResponseWriter, r *http.Request) (repo string, sg helperuse.Suggestion, ok bool) {
	repo, ok = s.pressFor(w, r, s.HelperUses.Store != nil, tokenOff)
	if !ok {
		return "", sg, false
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		s.liveFail(w, r, repo, tokenGone, http.StatusNotFound)
		return "", sg, false
	}
	ctx, cancel := context.WithTimeout(r.Context(), tokenReadWait)
	defer cancel()
	list, err := s.HelperUses.Waiting(ctx, repo, helperuse.TokenReport)
	if err != nil {
		s.Log.Warn("token report: reading a suggestion to decide", "repo", repo, "err", err)
		s.liveFail(w, r, repo, tokenReadFailed, http.StatusServiceUnavailable)
		return "", sg, false
	}
	i := slices.IndexFunc(list, func(x helperuse.Suggestion) bool { return x.ID == id })
	if i < 0 {
		s.liveFail(w, r, repo, tokenGone, http.StatusConflict)
		return "", sg, false
	}
	return repo, list[i], true
}

// applyTokenSuggestion is POST /r/{owner}/{name}/usage-suggestions/{id}/apply:
// the change is made through the proposals' own paths (locks from above,
// "Looser:" asked first, "Use it" to go on), and only when it was saved is
// the suggestion marked applied, so a change that fails or waits for
// "Use it" leaves it waiting.
func (s *Server) applyTokenSuggestion(w http.ResponseWriter, r *http.Request) {
	repo, sg, ok := s.tokenPress(w, r)
	if !ok {
		return
	}
	p, ok := tokenProposal(sg)
	if !ok {
		s.liveFail(w, r, repo, "Mergepace can't read this suggestion any more, so nothing was changed. Skip it.", http.StatusConflict)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), pageWait(heldSaveWait))
	defer cancel()
	var note *proposalNote
	var code int
	if p.Change.Kind == proposals.KindSetting {
		note, code = s.applySetting(ctx, r, repo, p)
	} else {
		note, code = s.applyInstructions(ctx, w, r, repo, p)
	}
	if code == http.StatusOK && note.Saved != "" && note.Ask == nil {
		s.tokenDecided(ctx, r, repo, sg, true)
	}
	s.proposalAnswer(w, r, repo, note, code)
}

// skipTokenSuggestion is POST /r/{owner}/{name}/usage-suggestions/{id}/skip.
func (s *Server) skipTokenSuggestion(w http.ResponseWriter, r *http.Request) {
	repo, sg, ok := s.tokenPress(w, r)
	if !ok {
		return
	}
	if err := s.tokenDecided(r.Context(), r, repo, sg, false); err != nil {
		if errors.Is(err, helperuse.ErrDecided) {
			s.liveFail(w, r, repo, tokenGone, http.StatusConflict)
			return
		}
		s.liveFail(w, r, repo, "Couldn't skip the suggestion just now. Try again in a minute.", http.StatusServiceUnavailable)
		return
	}
	s.proposalAnswer(w, r, repo, &proposalNote{Saved: "Skipped “" + tokenTitle(sg) + "”."}, http.StatusOK)
}

// tokenDecided marks sg applied or skipped by the person on r, once, and
// adds the What happened line.
func (s *Server) tokenDecided(ctx context.Context, r *http.Request, repo string, sg helperuse.Suggestion, applied bool) error {
	return s.helperDecided(ctx, r, repo, sg, tokenTitle(sg), applied)
}

// helperDecided is tokenDecided for a suggestion of any weekly use, named
// title in What happened.
func (s *Server) helperDecided(ctx context.Context, r *http.Request, repo string, sg helperuse.Suggestion, title string, applied bool) error {
	login, id := s.userID(r)
	by := pagePauseBy(login)
	var err error
	kind := events.ProposalSkipped
	if applied {
		kind = events.ProposalApplied
		_, err = s.HelperUses.Apply(ctx, repo, sg.ID, by, s.Now())
	} else {
		_, err = s.HelperUses.Skip(ctx, repo, sg.ID, by, s.Now())
	}
	if err != nil {
		// Applied: the change is made either way (another admin pressed
		// meanwhile), so only log it.
		s.Log.Warn("helper: marking a suggestion decided", "repo", repo, "suggestion", sg.ID, "applied", applied, "err", err)
		return err
	}
	s.Log.Info("helper suggestion decided", "use", sg.Use, "repo", repo, "suggestion", sg.ID, "applied", applied, "by", by)
	if s.Events != nil {
		s.Events.Add(events.Event{At: s.now(), Repo: repo, Kind: kind, Agent: by, AccountID: id,
			Detail: events.ProposalDetail(sg.ID, sg.Use.Title()+": "+title)})
	}
	return nil
}

// tokenReportCard is the Report's card: the waiting suggestions as the
// shared rows, who made them.
type tokenReportCard struct {
	By   string
	Rows []uiRow
}

// tokenReportCardFor is repo's card, from the saved suggestions only; nil
// when none waits. Each row's one action opens Today, where Apply and Skip
// are.
func (s *Server) tokenReportCardFor(ctx context.Context, repo string) *tokenReportCard {
	list := s.tokenWaiting(ctx, repo)
	if len(list) == 0 {
		return nil
	}
	c := &tokenReportCard{By: s.tokenBy(ctx, repo)}
	for _, sg := range list {
		row := uiRow{Title: tokenTitle(sg), LineHTML: "Made " + when(sg.Made), Details: tokenNumbers(sg),
			Action: needLink("Apply or skip it on Today", repoPath(repo)+"#token-report")}
		if x := tokenSuggestText(sg); x != "" {
			row.Fold = &uiFold{Summary: "The text", Extra: x}
		}
		c.Rows = append(c.Rows, row)
	}
	return c
}
