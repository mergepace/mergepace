package web

import (
	"cmp"
	"container/list"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/safe"

	"github.com/mergepace/mergepace/internal/agentname"
	"github.com/mergepace/mergepace/internal/agentplan"
	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/ghapp"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/hostsignin"
	"github.com/mergepace/mergepace/internal/hostsource"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/listcache"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/notify"
	"github.com/mergepace/mergepace/internal/pace"
	"github.com/mergepace/mergepace/internal/replay"
	"github.com/mergepace/mergepace/internal/route"
	tasksources "github.com/mergepace/mergepace/internal/route/sources"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/setupcheck"
	"github.com/mergepace/mergepace/internal/stats"
	"github.com/mergepace/mergepace/internal/stuck"
	"github.com/mergepace/mergepace/internal/todayline"
	"github.com/mergepace/mergepace/internal/usage"
	"github.com/mergepace/mergepace/internal/web/agentspage"
	"github.com/mergepace/mergepace/internal/web/ui"
	"github.com/mergepace/mergepace/internal/why"
)

// One page per repository: how it is doing now, who is working on what,
// what comes next, and the last few days. Everything else hangs off it.

// agentRecent is how long after an agent last asked for work the
// repository page still counts it as connected: builders give their task
// back once their pull request is open and runs start hourly, so most of
// the time no claim is held.
const agentRecent = 7 * 24 * time.Hour

// repoPath is the page of repo.
func repoPath(repo string) string { return "/r/" + repo }

// todayPath is the repository's Today tab (the old Overview address,
// repoPath itself, redirects to it).
func todayPath(repo string) string { return repoPath(repo) + "/today" }

// overviewRedirect sends the old Overview address to Today, keeping the
// query, so links in notifications, bookmarks and docs keep working.
func (s *Server) overviewRedirect(w http.ResponseWriter, r *http.Request) {
	to := todayPath(r.PathValue("owner") + "/" + r.PathValue("name"))
	if r.URL.RawQuery != "" {
		to += "?" + r.URL.RawQuery
	}
	http.Redirect(w, r, to, http.StatusFound)
}

// pathRepo reads owner/name from a /r/{owner}/{name}/… request and checks
// that the person may see it. On failure it has already answered.
func (s *Server) pathRepo(w http.ResponseWriter, r *http.Request) (string, bool) {
	repo, _, ok := s.pathRepoSaved(w, r)
	return repo, ok
}

// pathRepoSaved is pathRepo; saved says the first paint draws from a
// recent yes, whose live check still runs behind the page (access.go).
func (s *Server) pathRepoSaved(w http.ResponseWriter, r *http.Request) (repo string, saved, ok bool) {
	repo = r.PathValue("owner") + "/" + r.PathValue("name")
	if !validRepo(repo) {
		s.notFound(w, r)
		return "", false, false
	}
	// Without sign-in everyone past the web password may open every
	// page, so its organization's cap of repositories comes first and
	// nothing is read from the code host for a repository refused at the
	// cap. With sign-in the person's access comes first: a cap refusal
	// before it would tell people without access which repository names
	// hold a place in a full organization; takeOnRepo below refuses them
	// once access is known.
	if s.App != nil && s.Auth == nil {
		if code, msg := s.checkOrgRepo(r.Context(), repo); code != 0 {
			s.orgRepoRefused(w, r, repo, code, msg)
			return "", false, false
		}
	}
	var allowed bool
	if tab, first := firstPaint(r); first {
		// A page's first paint: a recent answer, or the frame while the
		// live check runs (#281).
		var checking bool
		if allowed, checking, saved = s.firstPaintAccess(r, repo); checking {
			s.renderChecking(w, r, repo, tab)
			return "", false, false
		}
	} else {
		allowed = s.canSee(r, repo)
	}
	if !allowed {
		if s.removedPage(w, r, repo) {
			return "", false, false
		}
		msg := "You can't open " + repo + " on GitHub, or the Mergepace app isn't installed on it."
		var signIn hostsignin.Button
		if src := sourceElsewhere(s.Router, repo); src != nil && s.Auth != nil {
			back := repoPath(repo)
			if _, page := firstPaint(r); page {
				back = r.URL.Path // the page they wanted
			}
			var err error
			_, user := s.userID(r)
			if msg, signIn, err = hostsource.Refusal(r.Context(), src, s.MoreSignIns.Hosts, repo, s.Auth.SessionHash(r), user, back); err != nil {
				s.Log.Warn("a repository on another code host: reading the sign-in", "err", err)
			}
		}
		switch {
		case isJSONRoute(r):
			writeErr(w, http.StatusNotFound, msg)
		case isPartRoute(r), isHX(r):
			// htmx drops a 4xx: no whole page goes into a card.
			http.Error(w, msg, http.StatusNotFound)
		default:
			w.WriteHeader(http.StatusNotFound)
			s.render(w, "home", "layout.html", s.page(r, pageData{Title: "Not found", Repos: s.myRepos(r), Error: msg, ErrorLink: signIn}))
		}
		return "", false, false
	}
	if s.App != nil && saved {
		// Drawn from a saved yes: the App wasn't asked, so a removal or
		// suspension this copy knows of is neither cleared nor ignored.
		if _, known := s.removedAt(repo); known {
			s.renderRemoved(w, r, repo)
			return "", false, false
		}
	} else if s.App != nil {
		if _, known := s.removedAt(repo); !known || s.Auth != nil {
			// canSee asked the app with sign-in on: it is installed
			// (again), even if this copy missed the delivery, unless
			// it is suspended (a suspended installation is still found).
			if s.stillRemoved(r.Context(), repo) {
				s.renderRemoved(w, r, repo)
				return "", false, false
			}
			// Without sign-in canSee asked the app nothing: before a
			// new repository takes a place, the app must be installed
			// on it, so typed or crawled names take none.
			if known, _ := s.knownTaken(strings.ToLower(repo), s.Now()); s.Auth == nil && !known && s.orgRepos() != nil {
				ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
				_, err := s.App.Installation(ctx, r.PathValue("owner"), r.PathValue("name"))
				cancel()
				switch {
				case errors.Is(err, ghapp.ErrNotInstalled):
					w.WriteHeader(http.StatusNotFound)
					s.render(w, "home", "layout.html", s.page(r, pageData{Title: "Not found", Repos: s.myRepos(r),
						Error: "You can't open " + repo + " on GitHub, or the Mergepace app isn't installed on it."}))
					return "", false, false
				case err != nil:
					s.Log.Warn("repository page: installation check", "repo", repo, "err", err)
					s.orgRepoRefused(w, r, repo, http.StatusServiceUnavailable, "Couldn't check "+repo+" with GitHub just now. Try again in a minute.")
					return "", false, false
				}
			}
		} else {
			// Without sign-in every page is open and canSee asks
			// nothing: ask the app whether it is still removed.
			ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
			_, err := s.App.Installation(ctx, r.PathValue("owner"), r.PathValue("name"))
			removed := errors.Is(err, ghapp.ErrNotInstalled) || err == nil && s.stillRemoved(ctx, repo)
			cancel()
			if removed {
				s.renderRemoved(w, r, repo)
				return "", false, false
			}
		}
	}
	// Taken on only once the app answered for it: without the app, any
	// name opens a page, and visiting names mustn't fill an
	// organization's places.
	if s.App != nil {
		// Only an action takes a freed place back: viewing a page (GET,
		// as "Stop using Mergepace" asks for itself) leaves it free.
		view := r.Method == http.MethodGet || r.Method == http.MethodHead
		if code, msg := s.orgRepoTake(r.Context(), repo, view, 0); code != 0 {
			s.orgRepoRefused(w, r, repo, code, msg)
			return "", false, false
		}
	}
	return repo, saved, true
}

// open goes to the repository typed in the box.
func (s *Server) open(w http.ResponseWriter, r *http.Request) {
	repo := s.cleanRepo(r.URL.Query().Get("repo"))
	if !validRepo(repo) {
		w.WriteHeader(http.StatusUnprocessableEntity)
		s.render(w, "home", "layout.html", s.page(r, pageData{Title: "All repositories", Repos: s.myRepos(r), Repo: repo,
			Error: "Type the repository as owner/name, for example acme/app."}))
		return
	}
	http.Redirect(w, r, repoPath(repo), http.StatusSeeOther)
}

// cleanRepo accepts owner/name or a GitHub link.
func (s *Server) cleanRepo(repo string) string {
	repo = strings.TrimSpace(repo)
	web := s.webBase()
	repo = strings.TrimPrefix(strings.TrimPrefix(repo, web+"/"), strings.TrimPrefix(strings.TrimPrefix(web, "https://"), "http://")+"/")
	return strings.TrimSuffix(strings.TrimSuffix(repo, "/"), ".git")
}

// repoData is what the repository's Overview shows. On the Agents tab it
// carries only Budget (pageData.Budget).
type repoData struct {
	Repo string
	// RunsAsFix is, on the Agents page, the launcher rows (by launcher
	// ID) whose reviewer runs get no approval key only because the
	// launcher runs as no one: they offer "Use my account for the reviewer
	// launchers" (agentStatus.RunsAsFix, #2911).
	RunsAsFix map[string]bool
	// Inherited is, on the Agents page, the launcher rows (by launcher ID)
	// set at the repository's organization or project (#4423).
	Inherited map[string]*inheritedLauncher
	// SetUpAgainAsk is, on the Agents page, the stopped launcher rows set
	// at the organization or project (by launcher ID) whose Set up again
	// the person may not press, with who to ask instead (setUpAgainAsks,
	// #6272).
	SetUpAgainAsk map[string]string
	Days          int
	Live          bool // routing is on, so the live part can load
	// Cards are the live part's cards as last computed, shown at first
	// paint; nil when none have been computed yet (the placeholders show).
	Cards *liveData
	// Line is Right now at first paint (junction.go); nil without Cards.
	Line *junctionView
	// Replaced is the "This repository was replaced" notice, with its one
	// next step, or nil when nothing saved under the name is another
	// repository's.
	Replaced *replacedNotice
	// WouldHave is the Report's "What Mergepace would have done", with its
	// "Turn on", while the repository is in Watch only (the first run
	// ends here); nil otherwise.
	WouldHave *wouldHaveView
	// Seen is the agents seen here and "Only known agents" (#157), folded
	// under the live part, where a refresh doesn't close the fold; nil
	// while routing is off.
	Seen *seenView
	// Limits are the banners about limits holding work back (#883), on
	// the page rather than the live part, so a refresh never closes the
	// choice list while an admin picks.
	Limits []limitBanner
	// Happened is "What happened" and Week is "This week" (#281): on the
	// page rather than the live part, so a refresh never resets the
	// filter the person picked.
	Happened *activityView
	Week     *weekView
	// MoreOpen opens the "More" fold (what happened, agents seen here):
	// when the person picked a filter or came by a link into it.
	MoreOpen bool
	// Budget is the Agents tab's Budget block (agentsbudget.go); nil on
	// the Overview.
	Budget *budgetBlock
	// Since is "Since you were last here" (sincelast.go): in the live
	// cards when they are drawn with the page (liveData.Since), above the
	// placeholders otherwise, until the first refresh moves it under
	// Needs you.
	Since *sinceLastView
}

// limitBanner is one Overview banner about a limit holding work back
// (launch design, part 3, "Limits that hold work back"): the same as the
// admins' notification, like budget_held. Text says what holds and, where
// there's no number to raise, what to do.
type limitBanner struct {
	Text string
	// Change is true for admins where a limit can be raised: the banner
	// then links to Agents › How much agents may do ("Change on
	// Agents"), the one home of limits, and the text leaves out where to
	// raise it.
	Change bool
	// Detail is the long text when Text is the short line (why.HoldLine):
	// shown folded under it, "" when Text is all there is.
	Detail string
}

// limitHold is one hold the Overview shows as a limit banner, with the
// banner's text.
type limitHold struct {
	dispatch.HeldReason
	Text string
}

// limitHolds are repo's holds about limits holding work back, from the
// dispatcher's last run: those notify.FromHeld makes an alert of (with its
// words), and the same for "Most agents at once" (launch design, part 3,
// "Limits that hold work back"). The Overview's banners
// and the status issue both read them, so they list the same. It reads
// memory only; nil when the dispatcher is off or nothing holds.
func (s *Server) limitHolds(repo string, now time.Time) []limitHold {
	if s.Launch.Held == nil {
		return nil
	}
	var out []limitHold
	for _, h := range s.Launch.Held(repo) {
		d, ok := notify.FromHeld(repo, notify.Held{Code: string(h.Code), Role: string(h.Role), Why: h.Why, Since: h.Since,
			Used: h.Used, Limit: h.Limit, Resets: h.Resets}, now, notify.Links{})
		if ok {
			// The banner is on a page with room: it says where to raise
			// the budget (the notification leaves that to its button).
			if h.Code == dispatch.HoldBudget {
				d.Text += notify.RaiseBudgetHint
			}
			out = append(out, limitHold{HeldReason: h, Text: d.Text})
		}
	}
	return out
}

// prAuthorIsPerson is true when open pull request pr was opened by a
// person's account, as the cached open pull requests say (nothing new is
// read here): false when it isn't known, so the words that fit any author
// stay (#2904).
func (s *Server) prAuthorIsPerson(ctx context.Context, repo string, pr int) bool {
	open, _ := s.Router.OpenPulls(ctx, repo)
	for _, o := range open {
		if o.Number == pr {
			return o.AuthorIsPerson()
		}
	}
	return false
}

// limitBanners are repo's banners about limits holding work back, from the
// dispatcher's last run (the same holds and words as notify.FromHeld), with
// "Raise the limit" when admin and the setting has a higher value to pick.
// It reads memory only; nil when the dispatcher is off or nothing holds.
func (s *Server) limitBanners(ctx context.Context, repo string, admin bool) []limitBanner {
	if s.Launch.Held == nil {
		return nil
	}
	now := s.Now()
	var (
		cfg       config.Config
		reviewers int
		known     bool
		read      bool
	)
	var out []limitBanner
	for _, lh := range s.limitHolds(repo, now) {
		h := lh.HeldReason
		b := limitBanner{Text: lh.Text}
		if admin && !read {
			cfg, reviewers, known = s.usageNow(ctx, repo)
			read = true
		}
		if admin && known {
			switch h.Code {
			case dispatch.HoldBudget, dispatch.HeldBudgetNear, dispatch.HeldMostAgents, dispatch.HoldReviewParallel:
				// The one home for limits is Agents (#2996): the banner
				// says what holds and links there.
				b.Change = !atHighest(h.Code, cfg, reviewers)
			}
		}
		switch {
		case b.Change:
			b.Text = strings.TrimSuffix(b.Text, notify.RaiseBudgetHint)
		case admin && known && atHighest(h.Code, cfg, reviewers):
			// Nothing higher to pick: say so, with no button.
			b.Text = strings.TrimSuffix(b.Text, notify.RaiseBudgetHint) + " " + mostReachedText(h.Code)
		case h.Code != dispatch.HoldBudget && h.Code != dispatch.HeldBudgetNear:
			// No number to raise here: Stuck now's fix says what to do.
			hr := stuck.HeldReason{Why: h.Why, Since: h.Since, Code: string(h.Code), Role: string(h.Role), Task: h.Task, Until: h.Resets}
			if h.PR > 0 {
				hr.PR = "#" + strconv.Itoa(h.PR)
				hr.AuthorPerson = s.prAuthorIsPerson(ctx, repo, h.PR)
			}
			b.Text += " " + stuck.HeldFix(hr, now)
		}
		if short := why.HoldLine(string(h.Code), heldLimit(h.Code, cfg, reviewers, admin && known)); short != "" {
			// One short line; the long words and what to do are folded under it.
			b.Detail = b.Text
			b.Text = short
		}
		out = append(out, b)
	}
	return out
}

// heldLimit is the value of the setting a hold's code names, for its short
// line; 0 when it isn't known.
func heldLimit(code dispatch.HoldCode, cfg config.Config, reviewers int, known bool) int {
	if !known {
		return 0
	}
	switch code {
	case dispatch.HeldMostAgents:
		return cfg.Pace.MaxAgents
	case dispatch.HoldReviewParallel:
		return reviewers
	}
	return 0
}

// higherPicks are the choices above now: the picks above it and, past the
// last pick, double now; none above most.
func higherPicks(now int, picks []int, most int) []int {
	var out []int
	for _, n := range picks {
		if n > now && n <= most {
			out = append(out, n)
		}
	}
	if len(out) == 0 && now < most {
		out = append(out, min(max(now*2, now+1), most))
	}
	return out
}

// replacedNotice is the Overview's notice for a replaced repository: what
// is wrong and the one link that fixes it.
type replacedNotice struct {
	Text     string
	Link     string // a tab of the repository: "rules" or "agents"
	LinkText string
}

// The repository's tabs, as pageData.Tab.
const (
	tabToday  = "today" // the repository's first tab, once Overview (the old address redirects here)
	tabRules  = "rules"
	tabAgents = "agents"
	tabSetup  = "setup"
	tabReport = "report"
)

// repoTab is one of a repository's tabs: its name, its address under the
// repository, and what the first run's tour says it is for.
type repoTab struct{ Key, Name, Path, Tour string }

// repoTabs are a repository's tabs, in order: the app bar, the first run's
// tour and the test of the docs' words read them here.
var repoTabs = []repoTab{
	{tabToday, "Today", "/today", "One answer: is everything fine, or what needs you."},
	{"tasks", "Work", "/tasks", "Every task from idea to merged, as a board."},
	{tabAgents, "Agents", "/agents", "Who works here, and how much they may do."},
	{"knowledge", "Knowledge", "/knowledge", "What agents should know: house rules, documents and decisions."},
	{tabRules, "Merging", "/merging", "How careful to be before merging."},
	{tabReport, "Report", "/report", "Whether it helps: what merged, how fast, and what got in the way."},
}

func (s *Server) repoPage(w http.ResponseWriter, r *http.Request) {
	repo, saved, ok := s.pathRepoSaved(w, r)
	if !ok {
		return
	}
	// Opening Today restarts the repository's stopped dispatcher backstop
	// and sets the merge check sweep's pace (#3497, #3533). From a saved
	// yes this waits for the live check's yes (access.go).
	if !saved {
		s.Launch.kickIfLaunchers(repo)
		s.noteRepoActive(repo)
	}
	s.rememberRepo(w, r, repo)
	if r.URL.Query().Has(runsAsSeenParam) {
		// An old link to the item's button (#3786): a GET only goes to
		// where the change is listed and records nothing, since a link
		// from another site carries the sign-in cookie too.
		http.Redirect(w, r, changesAt(repo), http.StatusSeeOther)
		return
	}
	d := s.page(r, pageData{Title: repo, Repo: repo, Repos: s.myRepos(r), Tab: tabToday})
	d.RepoPage = &repoData{Repo: repo, Days: s.days(r, repo), Live: s.Router != nil}
	if s.Router != nil {
		// The last computed cards go into the page, so the first paint has
		// real numbers; the live part then keeps them fresh. Without any
		// yet, the cache starts reading now and the page shows the
		// placeholders until /live answers.
		d.RepoPage.Cards = s.liveFirstPaint(r, repo)
		if c := d.RepoPage.Cards; c != nil {
			d.RepoPage.Line = s.lineView(r, c)
		}
		if c := d.RepoPage.Cards; c != nil && c.pill != nil && d.Head.Bell != nil {
			d.Head.Bell = c.pill // the pill counts the Needs you below (todayPill)
		}
		// Opening Today is the person's visit: it is kept, and the changes
		// since their visit before it are shown (#3273).
		d.RepoPage.Since = s.sinceLastFor(r, repo)
		if d.RepoPage.Cards != nil {
			d.RepoPage.Cards.Since = d.RepoPage.Since
			if d.RepoPage.Since != nil {
				d.RepoPage.Since.Stuck = len(holdingWork(d.RepoPage.Cards.Stuck))
			}
		}
	}
	d.RepoPage.Replaced = s.replaced(r.Context(), repo).notice()
	if v := s.wouldHaveFor(r, repo, d.RepoPage.Days); v != nil && v.Watching {
		d.RepoPage.WouldHave = v
	}
	if s.Router != nil {
		d.RepoPage.Seen = s.seenOn(r, repo)
	}
	if s.Launch.Held != nil {
		d.RepoPage.Limits = s.limitBanners(r.Context(), repo, s.canEdit(r.Context(), r, repo))
	}
	d.FirstNext = s.firstNextFor(r, repo)
	if s.Router != nil {
		d.RepoPage.Happened = s.happenedFor(repo, showFilter(r))
		d.RepoPage.Week = s.weekForViewer(r, repo)
	}
	q := r.URL.Query()
	d.RepoPage.MoreOpen = q.Has("show") || q.Get("agents") == "open" || d.RepoPage.Seen != nil && d.RepoPage.Seen.Open
	s.render(w, "repo", "layout.html", d)
}

// The repository page's notice for a replaced repository starts with
// settings.ErrReplaced's text (wording.RepoReplaced, which launchers say
// too), so the two can't drift apart, and goes on
// with what is true and what to do next, by what is stale:
//   - replacedRulesNext: only its settings: the default rules apply until it
//     has its own (the Rules tab);
//   - replacedAgentsNext: only launchers or tokens: its own rules still
//     apply, so the notice doesn't say the defaults do (the Agents tab);
//   - both: the default rules apply, and connecting agents comes first
//     (nothing works here without them; the defaults are a working start).
const (
	replacedRulesNext  = " The default rules apply. Change them on the Merging page to give this repository its own."
	replacedAgentsNext = " Connect its agents again to work here."
	replacedBothNext   = " The default rules apply. Connect its agents again to work here."
)

// staleParts says which things saved under a repository's name are another
// repository's: its settings, or its launchers or access keys.
type staleParts struct {
	Settings bool
	Agents   bool // a launcher or a live access key
}

// notice is the Overview notice for p, or nil when nothing is stale.
func (p staleParts) notice() *replacedNotice {
	base := settings.ErrReplaced.Error()
	switch {
	case p.Settings && p.Agents:
		return &replacedNotice{Text: base + replacedBothNext, Link: tabAgents + "?open=" + agentspage.Add, LinkText: "Add an agent"}
	case p.Agents:
		return &replacedNotice{Text: base + replacedAgentsNext, Link: tabAgents + "?open=" + agentspage.Add, LinkText: "Add an agent"}
	case p.Settings:
		return &replacedNotice{Text: base + replacedRulesNext, Link: "merging", LinkText: "Open Merging"}
	}
	return nil
}

// replacedWait caps the ID read the repository page waits for: past it
// the page shows without the notice rather than wait.
const replacedWait = 3 * time.Second

// replaced reports which things saved under repo's name (its settings,
// a launcher or a live access key) were for another repository with that
// name before (a different ID than the code host's now). Nothing when the
// current ID can't be read (the page says nothing then; work stops on its
// own, fail closed) or without RepoIDs.
func (s *Server) replaced(ctx context.Context, repo string) staleParts {
	var p staleParts
	if s.RepoIDs == nil {
		return p
	}
	ctx, cancel := context.WithTimeout(ctx, pageWait(replacedWait))
	defer cancel()
	host, id := s.CurrentRepoID(ctx, repo)
	if host == "" || id == "" {
		return p
	}
	if s.Settings != nil {
		_, _, err := s.Settings.CheckedSaved(repo, host, id)
		p.Settings = errors.Is(err, settings.ErrReplaced)
	}
	if s.Launch.Store != nil {
		ls, err := s.Launch.Store.RepoLaunchers(ctx, repo)
		if err == nil {
			for _, l := range ls {
				if errors.Is(l.UsableFor(repo, host, id), launcher.ErrReplaced) {
					p.Agents = true
					return p
				}
			}
		}
	}
	now := s.Now()
	for _, t := range s.Issued.Live(now) {
		if t.Kind == agenttoken.KindStart {
			continue // bound through its worker key, checked there
		}
		c := agenttoken.Claims{Kind: t.Kind, Repo: t.Repo, Repos: t.Repos, Host: t.Host, RepoID: t.RepoID, RepoIDs: t.RepoIDs}
		if errors.Is(c.UsableFor(repo, host, id), agenttoken.ErrReplaced) {
			p.Agents = true
			return p
		}
	}
	return p
}

// reportJSON is "Download the data (JSON)" on the Report: the stored report
// for ?days= as a file, with the same access and period as the page. While
// there is no report yet, its changed files are still being read (their
// numbers would be zeros that look real), or it is old and a newer one is
// being read (downloadWaits), it answers 202 {"status":"reading"} with
// Retry-After, and starts the read when none runs (not for a request
// another site makes: that starts nothing), so a script that asks again
// gets the file (#3062). The page's button waits for the same
// (reportBody.Downloadable).
//
// Its stats and default_branch_failing_hours are the page's: for the period
// that ends today, from the same saved facts.
func (s *Server) reportJSON(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.pathRepo(w, r)
	if !ok {
		return
	}
	n := s.days(r, repo)
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	start := r.Header.Get("Sec-Fetch-Site") != "cross-site"
	c, ok, _ := s.latestOrStart(repo, n, start)
	if !ok || !c.Done || c.Err != "" || c.Report == nil || c.Report.FilesPending || downloadWaits(s, repo, n, c) {
		w.Header().Set("Retry-After", strconv.Itoa(reportRetrySeconds))
		w.WriteHeader(http.StatusAccepted)
		_, _ = io.WriteString(w, `{"status":"reading"}`+"\n")
		return
	}
	facts, _ := s.reportFactsFor(r, repo)
	rep, st := *c.Report, s.reportStats(r, repo, n, s.Now(), facts)
	if st != nil && st.State != statsNoDatabase && st.State != statsFailed && st.State != statsNoDataYet {
		rep.FailingHours = math.Round(st.Wasted.mainTotals().RedAfterMerge.Hours()*100) / 100
	}
	out := struct {
		*replay.Report
		Stats *statsAnswer `json:"stats,omitempty"`
	}{&rep, st}
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=\"%s-report-%dd.json\"", strings.ReplaceAll(repo, "/", "-"), n))
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	_ = enc.Encode(out)
}

// reportRetrySeconds is report.json's Retry-After while its report is
// being read.
const reportRetrySeconds = 5

// days is the period asked for in ?days=: one the page offers (3, 7, 14 or
// 30), or the period of a replay of repo that is running now (a replay
// started from the old replay form may have any); 7 otherwise.
func (s *Server) days(r *http.Request, repo string) int {
	d, err := strconv.Atoi(r.URL.Query().Get("days"))
	if err != nil {
		return 7
	}
	switch d {
	case 3, 7, 14, 30:
		return d
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, j := range s.jobs {
		if !j.Done && j.Days == d && strings.EqualFold(j.Repo, repo) {
			return d
		}
	}
	return 7
}

// liveData is the part of the repository page that refreshes.
type liveData struct {
	Repo string
	// pill is the app bar's pill as Today counts it (todayPill), for the
	// person who looks; never saved.
	pill *bell
	// host is what the repository's own code host calls things, nil on the
	// main one (hostInfo); never saved.
	host *codehost.Info
	Err  string
	// Updated is "Updated 30 minutes ago · updating": the cards shown are
	// older and a read is running behind them (#4692).
	Updated string
	// Older: the cards were saved before an update that added to them
	// (decodeOlderLive), and a read runs behind them. What was added is
	// empty, so they never say all is well (Answer) and their buttons are
	// off until the new cards are in.
	Older bool
	// Limit is the git host's used-up API limit, in one sentence; it
	// replaces the page's limit banner (out of band), so it is said once.
	// Limited: the live numbers couldn't be read because of it (no other
	// error is shown).
	Limit   string
	Limited bool
	Status  route.Status
	Working []working
	// Started is the agents Mergepace started that run without a claim
	// (reviewers, fixers, builders not yet on a task), listed under
	// Working now after the claims, so the list matches the "agents
	// working" tile (#2377).
	Started []startedRow
	// Next says, in one line, why nothing is happening or what comes next
	// (#2377); nil while agents work and nothing is held.
	Next  *nextLine
	Queue []route.Queued
	// NoSource: every task source is off for the repository, so Up next
	// says where to turn one on. BuiltinOn: Mergepace's list is on.
	NoSource, BuiltinOn bool
	// Estimates is each Queue task's estimate, in the same order; nil
	// entries (or none) when no estimates are kept.
	Estimates []*route.Estimate
	// Suggested is each Queue task's suggested files (pathsuggest.go), in
	// the same order; nil entries (or none) for tasks with a Paths line or
	// nothing found. CanUseFiles: the viewer may press "Use these".
	Suggested [][]string
	// SuggestedBy is who suggested each (SuggestedFilesBy), in the same order.
	SuggestedBy []string
	// Problems is each Queue task's "Needs a look" lines (taskproblems.go).
	Problems    [][]*uiNotice
	CanUseFiles bool
	// BiggestTask is the repository's Biggest task setting in tokens, 0
	// while it's off: only a task whose estimate is over it shows a size.
	BiggestTask int64
	Ready       int
	Label       string
	Connect     bool // show how to add an agent
	Most        int  // Agents at once as set; 0 while it isn't known
	// Starters is whether a connection can start an agent now (readyFor), read
	// for each viewer: a pause shows at once.
	Starters agentspage.Ready
	startFix *ui.Action // resumes the paused connection
	// LastAgent is the agent that last asked for work here, and LastAgo how
	// long ago in words ("5 minutes ago"); both empty when none is known.
	LastAgent string
	LastAgo   string
	// LastAt is when that agent last asked. The cards are saved and shown
	// later, so the words are made from it each time the page or /live
	// answer is built (agoWords), not when the cards were read (#4708).
	LastAt time.Time
	// Stuck is what isn't moving, most urgent first (the "Stuck now"
	// card); nil when the repository couldn't be read.
	Stuck []stuckLine
	// RunningLine names the agents working, for the "agents working"
	// tile ("1 reviewing #655 · 1 starting"); empty when none.
	RunningLine string
	// Brake says why Mergepace's merges wait here now (the stop after a
	// bad merge, or the merges per hour cap); nil when they don't.
	Brake *brakeLine
	// Seen is the agents seen here (#157): new ones in Stuck now, the
	// list and "Only known agents" folded under Working now.
	Seen seenView
	// Top is the status card; Over has the pull requests on their way and
	// those that wait for people; SetupTodo is the Setup steps left.
	// Removed: Mergepace was removed from the repository, and the live part
	// is only the status card saying so.
	Removed bool
	Top     *overviewCard
	Over    overview
	// PullBlocks is how many tasks wait only for each open pull request's
	// files, by its number, from the queue's PullBlocks (#4632): the PR
	// card says "Blocks 5 tasks".
	PullBlocks map[int]int
	// Trains are the running merge trains, one line each (#5872).
	Trains    []trainView
	Waiting   int
	SetupTodo int
	// SetupOptional is how many of SetupTodo are optional steps: they
	// only suggest, and don't count as needing a person.
	SetupOptional int
	// Held are the tasks held for a person (needsperson.go), listed under
	// "Needs you". CanAllow: the viewer may press "Allow"; when not,
	// AllowNote says who can.
	Held []heldRow
	// Reached are the "only tell me" budgets that are full now (needsperson.go).
	Reached  []reachedRow
	CanAllow bool
	// CanHandOut: the viewer may press "Hand it out again" on a task set
	// aside (a person with write access, signed in; #321).
	CanHandOut bool
	// CanRunAgain: the viewer sees "Run again" on a check from another
	// app that never finished (a person with write access; #4176).
	CanRunAgain bool
	// CanAnswer: the viewer sees a question's option buttons (a person
	// with write access, signed in, on a server that keeps decisions; #5269).
	CanAnswer bool
	// CanStartBuilder: the viewer sees "Start a builder on this pull
	// request now" on a stuck agent pull request (an admin, on a server
	// that starts agents; the press asks GitHub again, #5721).
	CanStartBuilder bool
	// CanStartAgain: the viewer sees "Start an agent again" on a change
	// whose agent gave up (write access, or an admin; #1809).
	CanStartAgain bool
	// CanResume: the viewer may press "Resume merging" on the stop's line,
	// and Resume on the row of a pause
	// (an admin, as on Rules; the change itself asks GitHub again).
	// Resumed: the page right after that press, once the stop ended.
	CanResume, Resumed bool
	AllowNote          string
	// PullsUnread: the pull requests couldn't be read (overviewFor
	// failed), so the page says so instead of "none on their way" and
	// doesn't suggest nothing waits for people.
	PullsUnread bool
	// Saved are the open pull requests Mergepace saw last (the ones
	// repo_status returns), shown when the live read failed; SavedAsOf says
	// when ("as of 12:41 UTC"), SavedLimit why, when the limit is low.
	Saved      []lastSeenPull
	SavedAsOf  string
	SavedLimit string
	// MainAgo says when main's tests were last checked.
	MainAgo string
	// Quiet is when quiet hours end ("07:00 UTC"), "" outside them.
	Quiet string
	// State is Today's state card under the answer (todayState): Watch
	// only, no agent, budget reached, quiet hours, read-only. TurnOn is
	// Watch only's Needs you item, for a viewer who may change the
	// repository.
	State  *overviewCard
	TurnOn *turnOnNeed
	// Paused: everything is, so the page's paused card is the answer and
	// "Nothing needs you" doesn't show.
	Paused bool
	// Land is the label Mergepace merges pull requests with no task by, set for
	// the page while no agent is connected (landingNow); "" for none.
	Land string
	// IssuesURL lists the open tasks on the code host.
	IssuesURL string
	// RepoAsk is the Needs you item for a required license or security
	// file that waits for an answer (needsperson.go).
	RepoAsk *repoAskNeed
	// FilesOffer is the suggestion to have an agent add the files every
	// repository should have (filesOffer).
	FilesOffer *uiRow
	// RunsAs is the Needs you item about a reviewer launcher set to run as
	// an account, which makes approvals count (#3661), for admins until one
	// of them opens it; nil when there is none.
	RunsAs *runsAsNeed
	// FlakyClose are the "Looks fixed: close?" items of flaky tests, for
	// people who may press Close it (flakyclose_item.go, #332).
	FlakyClose []flakyCloseItem
	// DoneClose are the tasks a reviewer agreed are already done that a
	// person closes (alreadydone.go, #64), for a viewer who may.
	DoneClose []doneCloseItem
	// NewDefaults is the notice of what became on by default here and
	// nobody answered yet (newdefaults.go, #1916), for a viewer who may
	// change the settings.
	NewDefaults *newDefaultsNeed
	// APILimit is the Needs you item about the GitHub limit (#3763), for
	// admins, from 70% of the hour's limit used until it resets.
	APILimit *apiLimitNeed
	// Rotation names the setting to remove after a finished rotation of a
	// server secret (MERGEPACE_TOKEN_KEY_OLD, #4547), for server admins
	// only (rotationNeedFor); "" when none.
	Rotation string
	// TestFiles is the Needs you item about new test files waiting for an
	// admin to accept or ignore them (#3677), for every viewer, with
	// Accept and Ignore for admins; nil when none waits.
	TestFiles *testFilesNeed
	// RiskyNew is the Needs you item about risky-file patterns the rules
	// don't cover yet (needsperson.go, #5656), for every viewer, with Add
	// them and Not these for admins; nil when none waits.
	RiskyNew *riskyNewNeed
	// Recovery is the Needs you item of the repository's told recovery
	// check (needsperson_recovery.go, #140), for every viewer, with Undo for
	// admins; nil when none.
	Recovery *recoveryNeed
	// TokenReport is the Needs you item of the token report's waiting
	// suggestions (needsperson_tokenreport.go, #159), for every viewer,
	// with Apply and Skip for admins; nil when none waits.
	TokenReport *tokenNeed
	// Joined are the Needs you items about tasks joined into a new one
	// that Mergepace couldn't close (needsperson_joined.go, #34), for
	// every viewer, newest first; nil when none waits.
	Joined []joinedNeed
	// Triage are the triage notes that wait for a person (triageneeds.go,
	// #5833), read from the database for each viewer, with Add the task
	// label and Dismiss for those who may; nil when none waits.
	Triage *triageNeed
	// Waivable are the Let it merge rows (principlewaive.go, #3741), the
	// same for every viewer and never drawn as they are; Waive are those
	// the viewer may let merge (liveForViewer), the only ones shown.
	Waivable []waiveRow
	Waive    []waiveRow
	// Findings are the items for pull requests with conflicts and open
	// security alerts (needsperson_repo.go), for who may see them. Never
	// saved: liveForViewer adds them.
	Findings repoFindings
	// Looser are the viewer's own unconfirmed "Looser:" changes of this
	// repository, the same lines /notifications lists under Needs you
	// (looserNeedRows). Never saved: liveForViewer adds them.
	Looser []noteRow
	// Skills are the repository's skills waiting for its admins
	// (needsperson_skills.go, #179): Keep or Remove. Only for its admins;
	// never saved: liveForViewer adds them.
	Skills []skillNeed
	// Refused are the workspace's document connections whose source
	// refuses Mergepace's sign-in (needsperson_refused.go, #1260): one each,
	// for a viewer who may change the repository's rules; never saved:
	// liveForViewer adds them.
	Refused []refusedNeed
	// Unread are the documents that can't be read
	// (unreadNeedsFor, #1228), for a viewer who may change the
	// repository's rules; never saved: liveForViewer adds them.
	Unread []unreadRef
	// Proposals are the improvement proposals waiting for an admin
	// (proposalsui.go, #3409), for every viewer, with Apply and Skip for
	// admins; nil when there are none.
	Proposals *proposalsNeed
	// MakeRule is "Make this a rule?" (suggestion_rows.go, #1550), for a
	// viewer who may add a rule; never saved: itemsForViewer adds it.
	MakeRule *makeRuleOffer
	// Merged was the newest merge before Merges. Nothing sets or shows it;
	// it stays so cards saved before an update still show after it
	// (decodeOlderLive refuses cards that had a field this one lacks).
	Merged int
	// Merges are the merges of the last day, newest first (mergesSeen);
	// MergesKnown is false when some may be missing.
	Merges      []mergeSeen
	MergesKnown bool
	// Waits counts the tasks that haven't started by why (route.Queue), and
	// Folders are the busy folders some of them wait for.
	Waits   route.WaitCounts
	Folders []route.FolderLoad
	// Since is Today's "Since you were last here" (sincelast.go), drawn
	// under Needs you on the page load only: a refresh of the live part
	// keeps the one shown (hx-preserve), so the list never changes or
	// goes while the person reads it.
	Since *sinceLastView
}

// seenInclude is what a Today post sends along: whether the "Agents seen
// here" card is open, so the answer keeps it as it was.
const seenInclude = "#agents-seen[open] input[name=seen_open]"

// lastSeenPull is an open pull request as Mergepace last saw it, for Today
// when the live read failed.
type lastSeenPull struct {
	Number int
	Link   string
	Branch string
}

// lastSeenPulls fills d with the open pull requests st already holds (from
// the router's last read, so no call to the git host), when the live read
// of them failed. lim is the API limit in force, if that is why.
func (s *Server) lastSeenPulls(d *liveData, st route.Status, lim integration.Limit) {
	now := s.Now()
	for _, fl := range st.InFlight {
		if fl.PR > 0 {
			d.Saved = append(d.Saved, lastSeenPull{Number: fl.PR, Link: pullURL(linksOf(s), d.Repo, fl.PR), Branch: fl.Branch})
		}
	}
	slices.SortFunc(d.Saved, func(a, b lastSeenPull) int { return a.Number - b.Number })
	if len(d.Saved) > overviewMax {
		d.Saved = d.Saved[:overviewMax]
	}
	if !st.At.IsZero() {
		d.SavedAsOf = "as of " + clockText(st.At, now)
	}
	if lim != nil {
		d.SavedLimit = fmt.Sprintf("%s's limit for this hour is nearly used up (resets at %s). Showing what Mergepace saw last.", hostName, clockText(lim.LimitedUntil(), now))
	}
}

// brakeLine is the Overview's line about the brake on merging (trust
// design, section 3). A stop names the pull request whose merge was
// followed by red main (PR, with its address) between Before and After.
type brakeLine struct {
	Before, After string
	PR            int
	URL           string
	// Rules links to the Rules tab, where the stop is shown and resumed.
	Rules bool
}

// brakeLineFor is repo's brake line under its merge rules, or nil (also
// while the rules can't be read: can_merge says so), with repo's open
// pull requests read from the router (brakeLineOn).
func (s *Server) brakeLineFor(ctx context.Context, repo string) *brakeLine {
	var inFlight []route.InFlight
	if s.Router != nil {
		if st, err := s.Router.Status(ctx, repo); err == nil {
			inFlight = st.InFlight
		}
	}
	return s.brakeLineOn(ctx, repo, inFlight)
}

// brakeLineOn is repo's brake line under its merge rules, or nil (also
// while the rules can't be read: can_merge says so). It reads the stop
// without saving it (mergeStopShown). The cap's line shows only while it
// holds pull requests back (mergesWaiting over inFlight, the repository's
// open pull requests), not whenever the hour is full.
func (s *Server) brakeLineOn(ctx context.Context, repo string, inFlight []route.InFlight) *brakeLine {
	policy, err := s.policyChecked(ctx, repo)
	if settingsStop(err) {
		return nil
	}
	stop, known := s.mergeStopShown(repo, policy)
	switch {
	case !known:
		return &brakeLine{Before: "Saved settings are still loading, so Mergepace can't tell yet whether merging is stopped here. Merges wait until it can; reload in a minute."}
	case stop != nil:
		return s.stopLine(repo, stop, policy)
	}
	until, held, herr := s.deliveryHoldRead(repo)
	if herr != nil && s.mergesWaiting(repo, inFlight) > 0 {
		// The saved holds can't be read, so no time is known: say what
		// can_merge says, not a made-up one.
		return &brakeLine{Before: "Mergepace can't read right now whether an update from GitHub it was too busy to take holds merging here, so merges wait until it can. Reload in a few minutes."}
	}
	if held && herr == nil && s.mergesWaiting(repo, inFlight) > 0 {
		// The count isn't known, so don't show one: say what can_merge says.
		return &brakeLine{Before: fmt.Sprintf("Merges wait: Mergepace was too busy to take an update from GitHub about this repository, so it can't be sure how many pull requests merged here in the last hour. It merges again from %s.", sinceText(until, s.Now()))}
	}
	if full, n, most := s.capFull(repo, policy); full && s.mergesWaiting(repo, inFlight) > 0 {
		return &brakeLine{Before: fmt.Sprintf("Merges wait: %d merged in the last hour, the most this repository allows (%d an hour). They merge once the hour has room.", n, most)}
	}
	return nil
}

// mergesWaiting is how many of repo's open pull requests (inFlight) are
// agents' and wait only for the brake: their kept decision (keepAnswer,
// the rules' own answer before the brake) allows merging, and they aren't
// a draft, CI passes and no changes are asked on that head. It reads the
// repository's open pull requests, not what this server copy's brake
// held. The kept decisions are this copy's memory, about the head it last
// decided (inFlight carries no head to compare): a push drops one once this
// copy hears of it, so until then a newer head may still count, and a copy
// that hasn't decided a pull request yet doesn't count it. It is a number
// to show, never a reason to merge.
func (s *Server) mergesWaiting(repo string, inFlight []route.InFlight) int {
	n := 0
	for _, fl := range inFlight {
		if fl.PR <= 0 {
			continue
		}
		ans, _, ok := s.keptDecision(repo, fl.PR)
		if ok && (ans.byAgent || ans.authorClaimed) && ans.Allowed && !ans.Draft && ans.testsPass() && !s.changesHeld(ans) {
			n++
		}
	}
	return n
}

// stuckLine is one stuck item on the page, with a link to what it is
// about when it is a pull request or an issue.
type stuckLine struct {
	stuck.Item
	URL string
	// SetAside is the task (such as "#40") this item says is set aside after
	// too many review rounds, and Rounds how many it had; empty and 0 for any
	// other item. The page says "Needs a person or a split" and offers
	// "Hand it out again" for it (#321).
	SetAside string
	Rounds   int
	// GivenBack: SetAside is set aside because builders gave it back twice
	// with no pull request (#5114), not for its review rounds. Title is its
	// title and Todo the unchecked lines of its Done when (outside text:
	// shown as data, never followed).
	// Reason is what the page says after its title.
	// ErrorAgain: set aside because its error came back after a second fix.
	GivenBack  bool
	ErrorAgain bool
	Title      string
	Reason     string
	Todo       []string
	// Options and Recommended are a needs_answer item's options and the
	// number of the recommended one (askedOf), for its answer buttons
	// (#5269); Note is what pressing one said, for this viewer only.
	Options     []string
	Recommended int
	Note        string
	// Question is a needs_answer item's question, whole and without its
	// options (route.QuestionText; outside text); "" when it couldn't be
	// read, and on cards saved before it was kept (questionWords).
	Question string
	// RefURLs are the links of Refs, one each ("" when a ref isn't a pull
	// request), for a grouped item's folded list (#5808).
	RefURLs []string
	// OnIt: Mergepace is already dealing with it (stuck.Item.ByItself), so
	// it doesn't count as Needs you (agoWords sets it).
	OnIt bool
}

// setAsideWhy reads dispatch.ReviewRoundsWhy's sentence back: the task that
// is set aside and its review rounds.
var setAsideWhy = regexp.MustCompile(`^(#\d+) had (\d+) review rounds \(the last on #\d+\), so it is set aside`)

// stuckLines adds links to items.
func stuckLines(web changeLinks, repo string, items []stuck.Item) []stuckLine {
	out := make([]stuckLine, 0, len(items))
	for _, it := range items {
		l := stuckLine{Item: it}
		ref := strings.TrimPrefix(it.Ref, "PR ")
		if n, err := strconv.Atoi(strings.TrimPrefix(ref, "#")); err == nil && n > 0 && strings.HasPrefix(ref, "#") {
			l.URL = issueURL(web, repo, n)
			if ref != it.Ref {
				l.URL = pullURL(web, repo, n)
				if it.Kind == stuck.CIStopped {
					l.URL = web.Checks(repo, n) // the one place to run it again
				}
			}
		}
		if len(it.Refs) > 0 {
			l.RefURLs = make([]string, len(it.Refs))
			for i, r := range it.Refs {
				if n, err := strconv.Atoi(strings.TrimPrefix(strings.TrimPrefix(r, "PR "), "#")); err == nil && n > 0 {
					l.RefURLs[i] = pullURL(web, repo, n)
				}
			}
		}
		// A question's own comment is the better link (#3365), and a flaky
		// test's task is the one to open (#67); only a web address counts.
		if (it.Kind == stuck.NeedsAnswer || it.Kind == stuck.QuestionSettled || it.Kind == stuck.FlakyTest) && (strings.HasPrefix(it.Link, "https://") || strings.HasPrefix(it.Link, "http://")) {
			l.URL = it.Link
		}
		if it.Kind == stuck.Held {
			if m := setAsideWhy.FindStringSubmatch(it.Why); m != nil {
				l.SetAside = m[1]
				l.Rounds, _ = strconv.Atoi(m[2])
				l.URL = issueURL(web, repo, issueOf(m[1]))
			}
		}
		out = append(out, l)
	}
	return out
}

// activity is one line of the repository's recent activity.
type activity struct {
	At   time.Time
	Text string
	URL  string
	// Title is what the sentence leaves out (account, start ID, branch,
	// launcher address), shown on hover.
	Title string
}

func (s *Server) repoLive(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.pathRepo(w, r)
	if !ok || s.Router == nil {
		if ok {
			http.NotFound(w, r)
		}
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	e, ok := s.liveEntryFor(r, repo)
	if !ok {
		// No cards yet: answer at once with a loading row; the read runs in
		// the background and the row asks again in a few seconds (#4692).
		s.render(w, "repo", "liveloading", liveData{Repo: repo})
		return
	}
	if e.unreadable {
		// Trying again won't help: say what to check, and stop the
		// page's polling (htmx stops on status 286).
		msg := "Mergepace can't read " + repo + ". Check the name, and that the GitHub App has access to it."
		if host := hostInfo(s.Router, repo); host != nil {
			msg = "Mergepace can't read " + repo + ". Check the name, and that Mergepace still has access to it on " + host.Title + "."
		} else if s.App == nil {
			// The token is a server setting: name it only to whoever
			// runs the server.
			if s.serverAdmin(r) {
				msg = "Mergepace can't read " + repo + ". Check the name, and that the GITHUB_TOKEN has access to it."
			} else {
				msg = "Mergepace can't read " + repo + ". Check the name, and ask whoever runs this server to give it access to " + repo + "."
			}
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(286)
		fmt.Fprintf(w, `<p class="error card error-card" role="alert">%s</p>`, template.HTMLEscapeString(msg))
		return
	}
	d := e.d
	s.liveForViewer(ctx, r, &d)
	if e.updating && e.age >= time.Minute {
		d.Updated = "Updated " + agoText(e.age) + " · updating"
	}
	s.render(w, "repo", "live", d)
}

// computeLive reads everything the Overview's live cards show for repo,
// the same for every viewer (what depends on who looks is added by
// liveForViewer). unreadable is the message for a repository Mergepace
// can't read at all (unreadable). The cache's refresh runs it, not a page request.
func (s *Server) computeLive(ctx context.Context, repo string) (d liveData, unreadable bool) {
	d = liveData{Repo: repo}
	d.Merges, d.MergesKnown = mergesSeen(ctx, s.Events, s.statsStore(), repo, s.Now()) // for Right now (junction.go)
	if s.Router == nil {
	} else if cfg, err := s.Router.ConfigOf(repo); err == nil {
		d.Label = cfg.Tasks.Label
		d.NoSource = s.Router.NoSourceOn(ctx, repo, cfg)
		d.BuiltinOn = cfg.SourceOn(config.SourceBuiltin)
	}
	st, err := s.Router.Status(ctx, repo)
	if err == nil {
		st = s.withRunning(ctx, repo, st)
	}
	var q route.Queue
	if err == nil {
		q, err = s.Router.Queue(ctx, repo)
	}
	d.Queue, d.Ready = q.Tasks, q.Ready
	d.Waits, d.Folders = q.Waits, q.Folders
	d.Suggested, d.SuggestedBy = s.suggestFiles(ctx, repo, q.Tasks)
	d.Problems = s.taskProblems(repo, q.Tasks, d.Suggested)
	if len(q.Tasks) > 0 {
		tasks := make([]route.Task, len(q.Tasks))
		for i, t := range q.Tasks {
			tasks[i] = t.Task
		}
		d.Estimates = s.Router.TaskEstimates(ctx, repo, tasks)
		d.BiggestTask = s.biggestTask(ctx, repo)
	}
	var lim integration.Limit
	if l, ok := integration.AsLimit(err); ok {
		d.Limit, d.Limited, lim = s.limitBanner(repo, l), true, l
		err = nil // said once, in the banner
	} else if l := s.hostLimit(repo); l != nil {
		d.Limit, lim = s.limitBanner(repo, l), l // numbers from Mergepace's own cache
	}
	if err != nil {
		s.Log.Warn("repository page", "repo", repo, "err", err)
		if cantRead(err) && s.repoUnreadable(ctx, repo) {
			return d, true
		}
		d.Err = inWordsOf(hostInfo(s.Router, repo), "Couldn't read this repository from GitHub just now. It will try again in a few seconds.")
		if settingsUnknown(err) {
			// Not GitHub: the settings in force can't be told just now,
			// and the error says why and what to do.
			d.Err = err.Error()
		}
	}
	d.Status = st
	d.RunningLine = runningLine(st.Running)
	if cfg, err := s.Router.ConfigOf(repo); err == nil {
		d.Most = cfg.Pace.MaxAgents
	}
	if err == nil && !d.Limited {
		d.Stuck = stuckLines(linksOf(s), repo, s.stuckNow(ctx, repo, st, &q))
		s.questionOptions(ctx, repo, d.Stuck)
	}
	now := s.Now()
	for _, l := range s.Router.Leases.Active(repo, now) {
		wk := working{Lease: l, Left: left(l.Expires.Sub(now)), Title: q.Titles[l.Task], Quiet: quietText(l.LastNews(), now)}
		_, wk.Maker = s.holderMaker(l)
		if !l.Granted.IsZero() {
			wk.Since = agoMark(l.Granted, now)
		}
		if n, err := strconv.Atoi(strings.TrimPrefix(l.Task, "#")); err == nil && strings.HasPrefix(l.Task, "#") && n > 0 {
			wk.URL = issueURL(linksOf(s), repo, n)
		}
		d.Working = append(d.Working, wk)
	}
	// "Add an agent" only when no agent has asked for work here for
	// agentRecent: between hourly runs no claim is held, and that's fine.
	d.Connect = len(d.Working) == 0 && st.Agents == 0
	if who, at := (setupcheck.LogEvents{Log: s.Events}).LastAgent(repo); who != "" && !at.IsZero() {
		d.LastAgent, d.LastAt, d.LastAgo = who, at, agoMark(at, now)
		if now.Sub(at) <= agentRecent {
			d.Connect = false
		}
	}
	d.Started = startedRows(linksOf(s), repo, st.Running, now)
	if err == nil && !d.Limited {
		d.Next = s.nextFor(ctx, repo, st, q, d.Label, d.Connect, now)
	}
	d.Brake = s.brakeLineOn(ctx, repo, st.InFlight)
	if err == nil && !d.Limited {
		s.fillOverview(ctx, &d, st, q, lim)
	} else {
		s.lastSeenPulls(&d, st, lim)
	}
	return d, false
}

// agoWords turns the times a cached d holds into words at now ("5 minutes
// ago", "12 min left"), so cards saved earlier never show the words of
// the time they were read. The lists are copied before they change: the
// cached d is shared.
func (d *liveData) agoWords(now time.Time) {
	d.Stuck = markOnIt(d.Stuck, now)
	if !d.LastAt.IsZero() {
		d.LastAgo = agoMark(d.LastAt, now)
	}
	if len(d.Working) > 0 {
		w := slices.Clone(d.Working)
		for i := range w {
			if !w[i].Granted.IsZero() {
				w[i].Since = agoMark(w[i].Granted, now)
			}
			w[i].Left, w[i].Quiet = left(w[i].Expires.Sub(now)), quietText(w[i].LastNews(), now)
		}
		d.Working = w
	}
	if len(d.Started) > 0 {
		st := slices.Clone(d.Started)
		for i := range st {
			st[i].When = st[i].words(now)
		}
		d.Started = st
	}
}

// needsMore counts n more things that need a person, and makes the answer
// card say so. The card is copied: the cached one is shared.
func (d *liveData) needsMore(n int) {
	if n == 0 {
		return
	}
	d.Waiting += n
	if d.Top != nil && (d.Top.Facts == factsNeeds || d.Top.Tone == "ok") {
		top := needsYouCard(d.Waiting, "/r/"+d.Repo+"/agents?open=atonce")
		d.Top = &top
	}
}

// HostTitle is what d's repository's own code host is called on screen.
func (d liveData) HostTitle() string { return inWordsOf(d.host, hostName) }

// Elsewhere is whether the page's repository is on another code host than the
// main one: what it needs isn't the app on that one.
func (d pageData) Elsewhere() bool { return hostWords(d.Repo, "from GitHub") != "from GitHub" }

// noAgent reports whether work waits for an agent to be connected: none has
// asked for work lately, and no connection can start one.
func (d liveData) noAgent() bool {
	if !d.Starters.Known {
		return d.Connect
	}
	return d.Starters.Stuck()
}

// askedSince is since when no agent has asked for work here while a task is
// ready for one (agentspage.AskedSince), "" otherwise. The events say when one
// last asked, as the cards may be from before it.
func (s *Server) askedSince(d *liveData) string {
	if len(d.Working) > 0 || d.Status.Agents > 0 || max(d.Ready, d.Waits.Ready) == 0 {
		return ""
	}
	at := d.LastAt
	if s.Events != nil {
		if _, last := (setupcheck.LogEvents{Log: s.Events}).LastAgent(d.Repo); last.After(at) {
			at = last
		}
	}
	return agentspage.AskedSince(at, s.Now())
}

// startersOf is whether Mergepace can start an agent in d's repository
// (readyFor), and whether one comes by itself.
func (s *Server) startersOf(ctx context.Context, d *liveData) agentspage.Ready {
	r := s.readyFor(ctx, d.Repo)
	r.ByHand = !d.Connect
	if since := s.askedSince(d); since != "" && r.Nobody() && !r.Held() {
		r.ByHand, r.Since = false, since
	}
	return r
}

// Unconnected reports whether the way on is to connect an agent.
func (d liveData) Unconnected() bool { return d.noAgent() && !d.Starters.Held() }

// ToldToConnect reports whether the page already says so above its lists.
func (d liveData) ToldToConnect() bool {
	return d.State != nil || d.Over.SetupNeed != nil && d.Over.SetupNeed.Agents
}

// dropPaused leaves out the row for what only the repository's pause holds,
// once the pause is over (#1575). The rows are copied: the cached ones are
// shared.
func (d *liveData) dropPaused() {
	before := d.stuckNeedsYou()
	d.Stuck = slices.DeleteFunc(slices.Clone(d.Stuck), func(l stuckLine) bool { return l.Kind == stuck.PausedWork && l.Fix != stuck.ResumeStartsFix })
	d.needsMore(d.stuckNeedsYou() - before)
}

// liveForViewer adds to a cached d what depends on who looks: the agents
// seen (and whether their fold is open) and whether "Allow" shows.
func (s *Server) liveForViewer(ctx context.Context, r *http.Request, d *liveData) {
	s.itemsForViewer(ctx, r, d, false)
	if d.Older {
		// Shown only: no button, and no pill, whose count could miss what
		// an update added.
		d.CanAllow, d.CanHandOut, d.CanRunAgain, d.CanAnswer = false, false, false, false
		d.CanStartBuilder, d.CanStartAgain, d.CanUseFiles, d.CanResume = false, false, false, false
		return
	}
	d.pill = s.todayPill(ctx, r, d)
}

// itemsForViewer is liveForViewer without the pill. With count, only what
// counts as Needs you matters (needLines): the improvement proposals, which
// are suggestions, aren't read.
func (s *Server) itemsForViewer(ctx context.Context, r *http.Request, d *liveData, count bool) {
	d.host = hostInfo(s.Router, d.Repo)
	d.agoWords(s.Now())
	// Agents not accepted yet and Watching only are Needs you items that
	// depend on the viewer, so the count, the answer card and the state card
	// add them here (#4498): FirstNeed can name either, and "and N more"
	// counts the rest. The agents come first: the state card counts them.
	d.Seen = *s.seenOn(r, d.Repo)
	d.needsMore(len(d.Seen.Waiting) + d.Seen.WaitingMore)
	d.Paused = s.Settings != nil && s.pauseShown(ctx, d.Repo) != nil
	if !d.Paused {
		// Right after "Resume": the cards may be from before it.
		d.dropPaused()
	}
	d.Starters = s.startersOf(ctx, d)
	d.State, d.TurnOn = s.todayStateFor(ctx, r, d)
	if d.TurnOn != nil {
		d.needsMore(1)
	}
	if len(d.Held) > 0 || d.Over.allowAsked() {
		d.CanAllow, d.AllowNote = s.allowShown(ctx, r, d.Repo)
	}
	if d.setAsideShown() {
		may, _ := s.allowShown(ctx, r, d.Repo)
		d.CanHandOut = may && (s.TaskRounds != nil || s.keepsGiveBacks() || s.ownList() != nil)
	}
	if d.hasOptions() {
		d.CanAnswer = s.mayAnswer(ctx, r, d.Repo)
	}
	if d.runAgainShown() {
		d.CanRunAgain = s.mayRunAgain(ctx, r, d.Repo)
	}
	if d.startBuilderShown() {
		d.CanStartBuilder = s.mayStartBuilder(ctx, r, d.Repo)
		d.CanStartAgain = d.CanStartBuilder || mayStartAgain(s, ctx, r, d.Repo)
	}
	if !count {
		s.pressNotes(ctx, d)
	}
	if d.Suggested != nil {
		d.CanUseFiles = s.mayUseFiles(ctx, r, d.Repo)
	}
	if d.Brake != nil && d.Brake.Rules && resumedAsked(r) && !s.savedStop(d.Repo).On() {
		// Right after "Resume merging": the cards may be from before it
		// (they are read again in the background), the saved stop isn't.
		d.Brake = nil
	}
	if s.Settings != nil && (d.Brake != nil && d.Brake.Rules || slices.ContainsFunc(d.Stuck, func(l stuckLine) bool { return l.Kind == stuck.PausedWork })) {
		ok, err := s.editAccess(ctx, r, d.Repo, false)
		d.CanResume = err == nil && ok
	}
	if d.Brake == nil && d.Top != nil && d.Top.Brake {
		// The stop ended just now: the cached card still says it.
		d.Top = &overviewCard{Tone: "ok", Title: "Nothing needs you", Facts: factsYes, Change: "/r/" + d.Repo + "/agents?open=atonce"}
	}
	d.Resumed = (d.Brake == nil || !d.Brake.Rules) && resumedAsked(r)
	if n := s.runsAsNeedFor(d.Repo); n != nil {
		if ok, err := s.editAccess(ctx, r, d.Repo, false); err == nil && ok {
			d.RunsAs = n
			d.Waiting++
		}
	}
	if items := s.flakyCloseNeedFor(ctx, r, d.Repo); len(items) > 0 {
		d.FlakyClose = items
		d.Waiting += len(items)
	}
	if items := doneCloseNeedFor(ctx, s, r, d.Repo); len(items) > 0 {
		d.DoneClose = items
		d.Waiting += len(items)
	}
	if n := newDefaultsNeedFor(ctx, s, r, d.Repo); n != nil {
		d.NewDefaults = n
		d.Waiting++
	}
	if n := s.repoAskNeedFor(ctx, r, d.Repo); n != nil {
		d.RepoAsk = n
		d.Waiting += len(n.Rows)
	} else if !count {
		d.FilesOffer = filesOffer(ctx, s, r, d.Repo)
	}
	if n := s.apiLimitNeedFor(ctx, d.Repo); n != nil {
		if limitShown(ctx, s, r, d.Repo) {
			d.APILimit = n
			d.Waiting++
		}
	}
	if name := s.rotationNeedFor(r); name != "" {
		d.Rotation = name
		d.needsMore(1)
	}
	if !count {
		if n := s.proposalsNeedFor(ctx, r, d); n != nil {
			d.Proposals = n
			d.Waiting += len(n.Rows)
		}
		d.MakeRule = makeRuleFor(ctx, s, r, d.Repo) // a suggestion: waits for no one
	}
	if n := s.testFilesNeedFor(ctx, r, d.Repo); n != nil {
		d.TestFiles = n
		d.Waiting += len(n.Patterns)
	}
	if n := s.riskyNewNeedFor(ctx, r, d.Repo); n != nil {
		d.RiskyNew = n
		d.Waiting++
	}
	if n := s.recoveryNeedForViewer(ctx, r, d.Repo); n != nil && n.settle(d) {
		d.Recovery = n
		d.Waiting += n.Items()
		if n.onIt(d.Stuck) {
			d.Waiting--
		}
	}
	if n := s.tokenNeedFor(ctx, r, d.Repo); n != nil {
		d.TokenReport = n
		d.Waiting += n.Items()
	}
	if n := s.skillNeedsFor(ctx, r, d.Repo); len(n) > 0 {
		d.Skills = n
		d.Waiting += len(n)
	}
	if n := refusedNeedsFor(ctx, s, r, d.Repo); len(n) > 0 {
		d.Refused = n
		d.Waiting += len(n)
	}
	if n := unreadNeedsFor(ctx, s, r, d.Repo); len(n) > 0 {
		d.Unread = n
		d.Waiting += len(n)
	}
	if n := s.joinedNeedsFor(ctx, r, d.Repo); len(n) > 0 {
		d.Joined = n
		d.Waiting += len(n)
	}
	if n := s.triageNeedFor(ctx, r, d.Repo); n != nil {
		d.Triage = n
		d.Waiting += len(n.Notes) + n.More
	}
	s.waiveForViewer(ctx, r, d)
	d.Findings = s.repoFindingsFor(r, d.Repo)
	d.needsMore(d.Findings.count())
	if !count { // counted once for all repositories (personNeeds)
		d.Looser = s.looserNeedRows(ctx, r, d.Repo)
		d.Waiting += len(d.Looser)
	}
}

// withRunning adds the builder and reviewer runs Mergepace started that
// still run to st.Running (route.Status.AddStarts, #680), so a run without
// a claim counts as working. Display only: the dispatcher reads its own
// Status, which counts claims. A run's last call is the newest of the one
// saved and the one this server copy saw (callIns). Without a database, or
// when the starts can't be read, st keeps its claims only. While no agent
// may start (paused, Watch only), st's pace reason says so (pacePaused).
func (s *Server) withRunning(ctx context.Context, repo string, st route.Status) route.Status {
	return s.withStarts(ctx, repo, s.pacePaused(repo, st))
}

// withStarts is withRunning without the pause: the runs Mergepace started
// that still run added to st.Running, and nothing else read (Your
// repositories counts the same agents as the Overview with it, #1879).
func (s *Server) withStarts(ctx context.Context, repo string, st route.Status) route.Status {
	if _, starts, ok := s.recentStarts(ctx, repo); ok {
		st.AddStarts(starts, s.Now())
	}
	return st
}

// recentStarts is repo's recent starts, from the cached read withStarts
// uses, both as saved (with their launcher) and as the dispatcher counts
// them (starts[i] is recent[i]). A run's last call is the newest of the
// one saved and the one this server copy saw (callIns). ok is false
// without a database, or while the starts can't be read (logged).
func (s *Server) recentStarts(ctx context.Context, repo string) (recent []launcher.Start, starts []dispatch.Start, ok bool) {
	if s.Launch.Store == nil {
		return nil, nil, false
	}
	now := s.Now()
	recent, err := s.Launch.running.get(ctx, repo, s.Now, func(ctx context.Context) ([]launcher.Start, error) {
		return s.Launch.Store.RecentStarts(ctx, repo, now.Add(-startRunLimit))
	})
	if errors.Is(err, errRunningLoading) {
		// Once per repository's cache: every request that ends during a
		// slow first read would otherwise log it again.
		if s.Launch.running.firstLoading(repo) {
			s.Log.Warn("status: the starts are still loading, so only agents holding a claim count as working until the next refresh", "repo", repo)
		}
		return nil, nil, false
	}
	if err != nil {
		// A failed read ends the loading: log the next slow one again.
		s.Launch.running.loadingDone(repo)
		s.Log.Warn("status: couldn't read the starts, so only agents holding a claim count as working", "repo", repo, "err", err)
		return nil, nil, false
	}
	starts = make([]dispatch.Start, 0, len(recent))
	for _, r := range recent {
		d := dispatch.Start{ID: r.ID, Role: dispatch.Role(r.Role), Rule: dispatch.Rule(r.Rule), PR: r.PR, Head: r.Head,
			ReviewID: r.ReviewID, Task: r.Task, At: r.At, CalledIn: !r.CalledIn.IsZero(), LastSeen: r.CalledIn, Ended: !r.Ended.IsZero(),
			HeldBy: r.HeldBy, HeldFile: r.HeldFile, HeldMain: r.HeldMain, HeldClaim: r.HeldClaim, HeldPerson: r.HeldPerson, ClaimGranted: r.ClaimGranted, Tier: dispatch.StartTier(r.WorkTier)}
		if at, ok := s.Launch.callIns.lastSeen(repo, r.ID); ok && at.After(d.LastSeen) {
			d.LastSeen = at
		}
		starts = append(starts, d)
	}
	return recent, starts, true
}

// pacePaused is st with its pace reason saying that no agent starts, while
// starting agents is paused for repo or it is in Watch only (StartsHold),
// instead of the pace's own reason ("… so one more agent can work"), which
// counts no pause (#1517).
func (s *Server) pacePaused(repo string, st route.Status) route.Status {
	why, code := s.StartsHold(repo)
	switch {
	case why == "":
	case code == dispatch.HoldWatchOnly:
		st.PaceReason = "Mergepace is in Watch only here, so it starts no agents"
		st.Target = 0
	default:
		st.PaceReason = "starting agents is paused, so no agent starts until it's resumed"
		st.Target = 0
	}
	return st
}

// pauseNow is repo's pause for Stuck now (stuck.Facts.Paused): everything
// paused, only starts paused (the older switch), or none. In Watch only
// it is none: the watch_only hold says that. A pause that can't be read
// is none too, so the paused hold's fix says to wait.
func (s *Server) pauseNow(repo string) string {
	p, st, err := s.pauseChecked(repo)
	switch {
	case err != nil:
		return stuck.PauseNone
	case p != nil:
		return stuck.PauseAll
	case st.ModeNow() == settings.ModeWatch:
		return stuck.PauseNone
	case st.StartsPaused:
		return stuck.PauseStarts
	}
	return stuck.PauseNone
}

// StartLastSeen is the newest call to Mergepace with start startID in
// repo that this server copy saw, for the dispatcher (dispatch.Runner's
// LastSeen): the start's record keeps only its first call-in.
func (s *Server) StartLastSeen(repo, startID string) (time.Time, bool) {
	return s.Launch.callIns.lastSeen(repo, startID)
}

const (
	// runningCacheTTL is how long one repository's starts are reused: live
	// tiles and status calls inside it share one database read.
	runningCacheTTL = 5 * time.Second
	// maxRunningCaches caps how many repositories keep a cache; past it
	// the one used longest ago is dropped for each new repository, in
	// constant time (runningCache.order).
	maxRunningCaches = 1000
)

// errRunningLoading is runningCache.get's answer when the request ended
// before the first read of a repository's starts finished: the list isn't
// known yet (an empty list would read as "no agents running").
var errRunningLoading = errors.New("the starts are still loading")

// runningCache keeps, per repository, the recent starts that count as
// running work (withRunning), as one listcache list each. The zero value
// works. A run's call-in is still merged in from memory on every read, so
// only a call-in another server copy saved waits up to runningCacheTTL;
// a start this server copy makes resets its repository (reset).
type runningCache struct {
	mu     sync.Mutex
	byRepo map[string]*list.Element // of *runningEntry, in order
	// order holds the entries in use order, the one used last in front,
	// so the cap drops the back one without a scan.
	order list.List
}

// runningEntry is one repository's cache.
type runningEntry struct {
	key string
	lc  *listcache.Cache
	// loadingLogged is set once withRunning logged that this cache's
	// first read is still loading (firstLoading).
	loadingLogged bool
}

// reset drops repo's cached starts, so the next read sees a start this
// server copy just made or answered. It drops the whole entry rather than
// emptying it: a request already waiting on a read of the old cache still
// gets that read's answer, and the next request builds a fresh cache.
func (c *runningCache) reset(repo string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	key := strings.ToLower(repo)
	if el := c.byRepo[key]; el != nil {
		c.order.Remove(el)
		delete(c.byRepo, key)
	}
}

// firstLoading says whether this is the first time repo's cache answered
// errRunningLoading to be logged: true once per cache (a reset or an
// eviction makes a new one).
func (c *runningCache) firstLoading(repo string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	el := c.byRepo[strings.ToLower(repo)]
	if el == nil {
		return true
	}
	e := el.Value.(*runningEntry)
	if e.loadingLogged {
		return false
	}
	e.loadingLogged = true
	return true
}

// loadingDone clears repo's "still loading was logged" flag (after a failed
// read), so the next read that is still loading is logged again.
func (c *runningCache) loadingDone(repo string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if el := c.byRepo[strings.ToLower(repo)]; el != nil {
		el.Value.(*runningEntry).loadingLogged = false
	}
}

// runningStart is the part of a start withRunning needs, saved as the
// list's text.
type runningStart struct {
	ID       string    `json:"id"`
	Role     string    `json:"role"`
	Rule     string    `json:"rule"`
	Task     string    `json:"task,omitempty"`
	PR       int       `json:"pr,omitempty"`
	Head     string    `json:"head,omitempty"`
	ReviewID string    `json:"review_id,omitempty"`
	At       time.Time `json:"at"`
	CalledIn time.Time `json:"called_in"`
	// Ended is when the run sent its final report (zero: not known).
	Ended time.Time `json:"ended,omitzero"`
	// LauncherID ties a run to the agent seen it is (startedRuns).
	LauncherID string `json:"launcher,omitempty"`
	// WorkTier is the tier of the work it was started for (#4089): the
	// dispatcher's count of builders on their way is per tier.
	WorkTier string `json:"work_tier,omitempty"`
	// HeldBy, HeldFile, HeldMain and ClaimGranted say why a start was held
	// (launcher.Start, #3481): the dispatcher's counts read them, so the
	// page's counts need them too (#4235).
	HeldBy   int    `json:"held_by,omitempty"`
	HeldFile string `json:"held_file,omitempty"`
	HeldMain bool   `json:"held_main,omitempty"`
	// HeldClaim and HeldPerson are the other two refusals (#4393): another
	// agent's claim held the file, or the task was held for a person.
	HeldClaim    string `json:"held_claim,omitempty"`
	HeldPerson   bool   `json:"held_person,omitempty"`
	ClaimGranted bool   `json:"claim_granted,omitempty"`
}

// get returns repo's starts that started something (a refused or limited
// start didn't; a launcher test isn't work), reading with fetch at most
// once per runningCacheTTL by clock (the server's, so tests can move it).
// When ctx ends before the first read finishes it gives errRunningLoading.
func (c *runningCache) get(ctx context.Context, repo string, clock func() time.Time, fetch func(context.Context) ([]launcher.Start, error)) ([]launcher.Start, error) {
	key := strings.ToLower(repo)
	c.mu.Lock()
	el := c.byRepo[key]
	if el == nil {
		if c.byRepo == nil {
			c.byRepo = map[string]*list.Element{}
		}
		if len(c.byRepo) >= maxRunningCaches {
			c.evictLocked()
		}
		// Each cache keeps the clock it was made with: a server whose Now
		// changes later (tests) sees it in caches made after the change.
		e := &runningEntry{key: key, lc: &listcache.Cache{TTL: runningCacheTTL, FailTTL: runningCacheTTL, Timeout: 10 * time.Second, Now: clock}}
		el = c.order.PushFront(e)
		c.byRepo[key] = el
	} else {
		c.order.MoveToFront(el)
	}
	lc := el.Value.(*runningEntry).lc
	c.mu.Unlock()
	lines, loaded, err := lc.GetLoaded(ctx, func(ctx context.Context) ([]string, error) {
		recent, err := fetch(ctx)
		if err != nil {
			return nil, err
		}
		out := []string{}
		for _, r := range recent {
			if r.Result == launcher.ResultFailed || r.Result == launcher.ResultLimited || r.Rule == testRule {
				continue
			}
			b, err := json.Marshal(runningStart{ID: r.ID, Role: string(r.Role), Rule: r.Rule, Task: r.Task, PR: r.PR,
				Head: r.Head, ReviewID: r.ReviewID, At: r.At, CalledIn: r.CalledIn, Ended: r.Ended, LauncherID: r.LauncherID, WorkTier: r.WorkTier,
				HeldBy: r.HeldBy, HeldFile: r.HeldFile, HeldMain: r.HeldMain, HeldClaim: r.HeldClaim, HeldPerson: r.HeldPerson, ClaimGranted: r.ClaimGranted})
			if err != nil {
				return nil, err
			}
			out = append(out, string(b))
		}
		return out, nil
	})
	if err != nil {
		return nil, err
	}
	if !loaded {
		// GetLoaded stopped waiting before the first read finished.
		return nil, errRunningLoading
	}
	starts := make([]launcher.Start, 0, len(lines))
	for _, l := range lines {
		var r runningStart
		if json.Unmarshal([]byte(l), &r) != nil {
			continue
		}
		starts = append(starts, launcher.Start{ID: r.ID, Repo: repo, Role: launcher.Role(r.Role), Rule: r.Rule, Task: r.Task,
			PR: r.PR, Head: r.Head, ReviewID: r.ReviewID, At: r.At, CalledIn: r.CalledIn, Ended: r.Ended, LauncherID: r.LauncherID, WorkTier: r.WorkTier,
			HeldBy: r.HeldBy, HeldFile: r.HeldFile, HeldMain: r.HeldMain, HeldClaim: r.HeldClaim, HeldPerson: r.HeldPerson, ClaimGranted: r.ClaimGranted})
	}
	return starts, nil
}

// runningLine names the agents working, grouped in the order they are
// listed: "1 reviewing #655 · 1 starting".
func runningLine(running []route.RunningAgent) string {
	var order []string
	n := map[string]int{}
	for _, a := range running {
		what := runningWhat(a)
		if n[what] == 0 {
			order = append(order, what)
		}
		n[what]++
	}
	parts := make([]string, 0, len(order))
	for _, w := range order {
		parts = append(parts, strconv.Itoa(n[w])+" "+w)
	}
	return strings.Join(parts, " · ")
}

// startedRow is one agent Mergepace started that runs without a claim,
// as Working now lists it: its role and work in words, never its start ID
// (kept in StartID for the row's tooltip only).
type startedRow struct {
	Who, What string
	URL       string // the pull request or issue it works on, if any
	When      string
	StartID   string
	// Since and Starting are what When is worked out from, so a saved card
	// gets words for the time it is shown, not the time it was read
	// (liveForViewer, #4908).
	Since    time.Time
	Starting bool
}

// words is When at now: "starting", or "started 5 minutes ago".
func (r startedRow) words(now time.Time) string {
	if r.Starting {
		return "starting"
	}
	return "started " + agoMark(r.Since, now)
}

// startedRows is the agents in running that hold no claim (a start whose
// run has claimed nothing is named by its start ID, route.RunningAgents),
// oldest first, as running lists them.
func startedRows(base changeLinks, repo string, running []route.RunningAgent, now time.Time) []startedRow {
	var out []startedRow
	for _, a := range running {
		if a.StartID == "" || !strings.EqualFold(a.Name, a.StartID) {
			continue // holds a claim: listed with it
		}
		r := startedRow{StartID: a.StartID, Since: a.Since, Starting: a.State == route.AgentStarting}
		switch {
		case a.Role == route.RoleReviewer:
			r.Who, r.What = "Reviewer", "reviewing"
		case a.Role == route.RoleFixer:
			r.Who, r.What = "Fixer", "fixing"
		default:
			r.Who, r.What = "Builder", "building"
		}
		switch {
		case a.PR > 0:
			r.What += " #" + strconv.Itoa(a.PR)
			r.URL = whyPRPath(repo, a.PR)
		case a.Task != "":
			r.What += " " + a.Task
			r.URL = whyTaskPath(repo, a.Task)
		}
		r.What = strings.ToUpper(r.What[:1]) + r.What[1:]
		r.When = r.words(now)
		out = append(out, r)
	}
	return out
}

// nextLine is the Overview's "Next:" line under Working now (#2377): Lead
// ("Next:" or "Waiting:") and a sentence, with a link to act on when one
// helps, and After, the text after the link.
type nextLine struct {
	Lead, Text     string
	Link, LinkText string
	After          string
}

// nextFor is repo's "Next:" line from facts only (no AI): the newest
// reason the dispatcher's last run held work back, with what to do about
// it; else the pause or Watch only (StartsHold); else, while no agent works, what comes next: tests running on an
// agent's pull request, an agent the repository lacks (the agent plan's
// gap that has lasted, as on Setup), main to fix, or tasks to add or hand
// out. nil while agents work and nothing is held.
func (s *Server) nextFor(ctx context.Context, repo string, st route.Status, q route.Queue, label string, connect bool, now time.Time) *nextLine {
	dispatcherOn := s.Launch.Held != nil
	if dispatcherOn {
		var newest *dispatch.HeldReason
		for _, h := range s.Launch.Held(repo) {
			if h.Code == dispatch.HeldBudgetNear {
				continue // a notice: nothing is held back yet
			}
			if newest == nil || h.Since.After(newest.Since) {
				newest = &h
			}
		}
		if newest != nil {
			text := strings.TrimSpace(newest.Why)
			if newest.Code != "" {
				hr := stuck.HeldReason{Why: newest.Why, Since: newest.Since, Code: string(newest.Code), Role: string(newest.Role), Task: newest.Task, Until: newest.Resets}
				if newest.PR > 0 {
					hr.PR = "#" + strconv.Itoa(newest.PR)
					hr.AuthorPerson = s.prAuthorIsPerson(ctx, repo, newest.PR)
				}
				// A reason without a fix of its own gets none here: the
				// default ("See the dispatcher's log.") names internals.
				if fix := stuck.HeldFix(hr, now); fix != stuck.HeldFix(stuck.HeldReason{}, now) {
					text += " " + fix
				}
			}
			return &nextLine{Lead: "Waiting:", Text: text}
		}
	}
	// Paused or in Watch only (or that can't be told: fail closed), even
	// before the dispatcher's first run holds anything: say so, never that
	// an agent starts.
	if why, _ := s.StartsHold(repo); why != "" {
		// Watch only's words say what to do already; a pause gets the
		// Resume it names (Stuck now's); a pause that can't be read, none.
		text := strings.TrimSpace(why)
		switch s.pauseNow(repo) {
		case stuck.PauseAll:
			text += " " + stuck.ResumeFix
		case stuck.PauseStarts:
			text += " " + stuck.ResumeStartsFix
		}
		return &nextLine{Lead: "Waiting:", Text: text}
	}
	// Agents stopped with work saved (#1469): one line for all of them. It
	// comes after the held reasons and the pause, which say no agent starts.
	// Agents stopped with work saved (#1469): one line for all of them.
	if line := s.interruptedLine(ctx, repo, now); line != "" {
		return &nextLine{Lead: "Waiting:", Text: line}
	}
	if st.Agents > 0 {
		return nil
	}
	if pr, outcome, ok := s.testsRunningOn(ctx, repo, st); ok {
		n := &nextLine{Lead: "Next:", Link: whyPRPath(repo, pr), LinkText: "#" + strconv.Itoa(pr), After: "."}
		switch {
		case outcome == mergerule.ReviewerAgent && dispatcherOn:
			n.Text = "a reviewer starts when tests pass on"
		default:
			n.Text = "Mergepace checks the merge rules again when tests finish on"
		}
		return n
	}
	if p, roles, ok := s.plans.Lasting(repo, now); ok && len(roles) > 0 {
		if why := strings.TrimPrefix(p.Sentence(roles...), "Agents: "); why != "" {
			n := &nextLine{Lead: "Next:", Text: "nothing starts until you add an agent: " + why + "."}
			if p.OnlyPaused(roles...) {
				n.Text, n.Link, n.LinkText = "nothing starts until you resume a connection: "+why+".", agentsAt(repo, agentspage.Connections), "Open Connections"
				return n
			}
			if !connect {
				n.Link, n.LinkText = agentsAt(repo, agentspage.Add), "Add an agent"
			}
			return n
		}
	}
	if st.MainRed {
		return &nextLine{Lead: "Next:", Text: "the next agent fixes main first; merges wait for the fix."}
	}
	if q.Ready == 0 {
		if cfg, err := s.Router.ConfigOf(repo); err == nil && s.Router.NoSourceOn(ctx, repo, cfg) {
			// The same words as Up next says for no source on.
			return &nextLine{Lead: "Next:", Text: "nothing until you turn on a task source.", Link: "/r/" + repo + "/tasks", LinkText: "Work"}
		}
		return &nextLine{Lead: "Next:", Text: "nothing until you add a task. Label an issue " + label + " to give it to an agent."}
	}
	if s.startsAgentsFor(repo) {
		return &nextLine{Lead: "Next:", Text: "Mergepace starts an agent on a ready task at its next run, in a few minutes."}
	}
	return &nextLine{Lead: "Next:", Text: "the next agent that asks for work gets a ready task."}
}

// testsRunningOn is the lowest-numbered open agent pull request in st
// whose tests still run on its head, by the kept merge decisions (memory
// only, as Stuck now reads them), with the outcome its rule asks for. The
// open pull requests come from the router's cached snapshot; ok is false
// when none is known.
func (s *Server) testsRunningOn(ctx context.Context, repo string, st route.Status) (pr int, outcome string, ok bool) {
	cfg, err := s.Router.ConfigOf(repo)
	if err != nil {
		return 0, "", false
	}
	open, err := s.Router.OpenPulls(ctx, repo)
	if err != nil {
		return 0, "", false
	}
	agent := map[int]bool{}
	for _, p := range open {
		if s.agentPull(ctx, repo, p, cfg) {
			agent[p.Number] = true
		}
	}
	for _, fl := range st.InFlight {
		if fl.PR <= 0 || !agent[fl.PR] || (ok && fl.PR > pr) {
			continue
		}
		ans, _, kept := s.keptDecision(repo, fl.PR)
		if !kept || ans.Head == "" || ans.Draft || ans.CI != github.ChecksPending {
			continue
		}
		pr, outcome, ok = fl.PR, ans.Outcome.Kind, true
	}
	return pr, outcome, ok
}

// handHeldTasks counts the tasks held by a person's own chats (HandGuided).
func handHeldTasks(running []route.RunningAgent) int {
	n := 0
	for _, a := range running {
		if a.HandGuided && a.Task != "" {
			n++
		}
	}
	return n
}

// AgentsLine is the status line's agents part: how many work now and,
// said with it, how many may take new tasks at once, so one cap reads the
// same everywhere (#2928). The number counts every agent working
// (reviewers and fixers too) and the target builders on new tasks only, so
// it is never "8 of 3" (#1879). Where the cap is set is the link after it.
func (d liveData) AgentsLine() string {
	var line string
	switch n := d.Status.Agents; {
	case n == 0 && d.LastAgo != "":
		line = "No agent working (last asked for work " + d.LastAgo + ")"
	case n == 0:
		line = "No agent working"
	case n == 1:
		line = "1 agent working"
	default:
		line = strconv.Itoa(n) + " agents working"
	}
	if d.Status.Agents > 0 {
		var parts []string
		if d.RunningLine != "" {
			parts = append(parts, d.RunningLine)
		}
		// A person's own chats share one name, so they count as one agent:
		// say how many tasks they hold by hand (#724). The count is unchanged.
		if n := handHeldTasks(d.Status.Running); n >= 2 {
			parts = append(parts, strconv.Itoa(n)+" tasks by hand")
		}
		if len(parts) > 0 {
			line += " (" + strings.Join(parts, ", ") + ")"
		}
	}
	switch {
	case d.Status.TargetUnknown:
		line += ", how many may take new tasks is unknown for now"
	case d.idleNoTask():
		return line + ": no task is ready to start."
	case d.Status.Target > 0:
		line += ", up to " + strconv.Itoa(d.Status.Target) + " at once on new tasks"
		if why := agentspage.Fewer(d.Status.Target, d.Most, d.Status.PaceReason); why != "" {
			// Why the limit in use may be below Most agents at once (#5856).
			line += " for now: " + why
		}
	case d.Status.PaceReason != "":
		// Why no new task is handed out.
		r := d.Status.PaceReason
		return line + ". " + strings.ToUpper(r[:1]) + strings.TrimSuffix(r[1:], ".") + "."
	}
	return line + "."
}

// idleNoTask says that no agent works because no task is ready: then the
// reason for the limit on agents is not why nothing moves.
func (d liveData) idleNoTask() bool {
	return d.Status.Agents == 0 && d.Ready == 0 && !d.Status.MainRed && d.Status.Target > 0 &&
		d.Status.PaceReason != "" && !pace.Raises(d.Status.PaceReason)
}

// runningWhat says what one running agent does, in a few words.
func runningWhat(a route.RunningAgent) string {
	switch {
	case a.State == route.AgentStarting:
		return "starting"
	case a.Role == route.RoleReviewer && a.PR != 0:
		return "reviewing #" + strconv.Itoa(a.PR)
	case a.Role == route.RoleReviewer:
		return "reviewing"
	case a.Role == route.RoleFixer && a.PR != 0:
		return "fixing #" + strconv.Itoa(a.PR)
	case a.Task != "":
		return "on " + a.Task
	}
	return "building"
}

// repoUnreadable confirms, with one read of the repository itself, that
// the git host refuses or doesn't know repo. A 404 or 403 from another read
// (its issues, a pull request's files) doesn't mean the repository can't
// be read, so the page keeps trying.
func (s *Server) repoUnreadable(ctx context.Context, repo string) bool {
	owner, name, _ := strings.Cut(repo, "/")
	_, err := s.Router.SrcOf(repo).DefaultBranch(ctx, owner, name)
	return cantRead(err)
}

// cantRead reports whether the git host refused or doesn't know the
// repository (404, or 403 that isn't a rate limit), as opposed to failing
// for a moment. With the GitHub App on, a repository it isn't installed on
// counts as unreadable too.
func cantRead(err error) bool {
	if errors.Is(err, ghapp.ErrNotInstalled) {
		return true
	}
	var ge *github.Error
	if !errors.As(err, &ge) {
		return false
	}
	return ge.Status == http.StatusNotFound ||
		ge.Status == http.StatusForbidden && !strings.Contains(strings.ToLower(ge.Body), "rate limit")
}

// agoText says how long ago d was, in the same words as the Setup checker.
func agoText(d time.Duration) string { return setupcheck.Ago(d) }

// left says how long is left, in words.
func left(d time.Duration) string {
	switch {
	case d < time.Minute:
		return "under a minute left"
	case d < time.Hour:
		return strconv.Itoa(int(d/time.Minute)) + " min left"
	}
	h, m := int(d/time.Hour), int(d%time.Hour/time.Minute)
	if m == 0 {
		return strconv.Itoa(h) + " h left"
	}
	return strconv.Itoa(h) + " h " + strconv.Itoa(m) + " min left"
}

// historyData is the "last N days" part of the Overview (the summary).
// It holds the Overview's one time to merge (#3223), with the repository's
// goal for it (Goal, in hours; 0 when it can't be read).
type historyData struct {
	Repo string
	Days int
	Job  *job
	Busy bool // couldn't start a replay now; try again shortly
	Goal float64
	// CanChange: the viewer may change the setup (shows the button that
	// opens a pull request).
	CanChange bool
}

// reportPart shows the latest replay of the repository for the period,
// starting one when there is none recent. While it runs, the part reloads
// itself. ?full=1 is the Report page's body (reportBodyPart); otherwise
// the summary (the Overview).
func (s *Server) reportPart(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.pathRepo(w, r)
	if !ok {
		return
	}
	n := s.days(r, repo)
	if r.URL.Query().Get("full") == "1" {
		s.reportBodyPart(w, r, repo, n)
		return
	}
	d := historyData{Repo: repo, Days: n, CanChange: s.canEdit(r.Context(), r, repo)}
	if s.Router != nil {
		if cfg, err := s.Router.ConfigOf(repo); err == nil {
			d.Goal = cfg.Pace.TargetMergeHours
		}
	}
	// Only the page itself starts reading: htmx sends HX-Request, which
	// another site can't add to a plain link or redirect.
	start := r.Header.Get("HX-Request") == "true" && r.Header.Get("Sec-Fetch-Site") != "cross-site"
	c, ok, busy := s.latestOrStart(repo, n, start)
	if ok {
		d.Job = &c
	}
	d.Busy = busy
	s.render(w, "repo", "history", d)
}

// latestOrStart returns a copy of the latest replay of repo over n days,
// starting a new one (when start is set) if there is none recent. Looking
// and starting happen under one lock, so two page loads start one replay;
// with a database, the read other server copies share comes in first
// (syncShared), and a new one is claimed there (run, claimShared), so
// polls landing on any copy see one read (#3062).
func (s *Server) latestOrStart(repo string, n int, start bool) (c job, ok, busy bool) {
	rid := s.reportRepoID(repo)
	s.syncShared(repo, rid, n)
	now := s.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	var latest, good, full *job
	for _, j := range s.jobs {
		if !sameRepoRead(j, repo, rid) || j.Days != n {
			continue
		}
		if reportOutdated(j, n, now) {
			continue // never current: read again
		}
		if latest == nil || j.Started.After(latest.Started) {
			latest = j
		}
		if j.Done && j.Err == "" && j.Report != nil && (good == nil || j.Started.After(good.Started)) {
			good = j
		}
		// A report whose files failed (FilesFailed) counts as full too: it
		// has no files pending, so a newer one beats an older report with a
		// files table. That is meant: the newest numbers show, and the
		// failed table is read again with the hourly refresh (#3452).
		if j.Done && j.Err == "" && j.Report != nil && !j.Report.FilesPending && (full == nil || j.Started.After(full.Started)) {
			full = j
		}
	}
	// What to show is the newest good report; a running or failed read
	// shows only when there is no good one. A good report whose files are
	// still loading would show "Loading" where the previous full report has
	// its table, so the newest one without pending files wins when there is
	// one. Whether to start a read is decided from the latest job.
	shown := latest
	if good != nil {
		shown = good
	}
	if full != nil {
		shown = full
	}
	if shown != nil {
		c, ok = *shown, true
	}
	var last job
	if latest != nil {
		last = *latest
	}
	// A visit shows the stored report however old it is, and reads again
	// behind it when there is none, or the last read failed a while ago, or
	// the last read is older than refreshAge (#3504: the timer reads only
	// what a visit and a merge asked for, RefreshReplays).
	stale := latest == nil || (last.Done && last.Err != "" && now.Sub(last.Started) > 5*time.Minute) ||
		(last.Done && now.Sub(last.Started) > refreshAge)
	if start && n <= maxRefreshDays {
		s.noteViewLocked(repo, n, now)
	}
	if !stale || !start {
		return c, ok, false
	}
	delete(s.dirty, keyOf(repo, n))
	j := &job{ID: newID(), Repo: repo, Days: n, Started: now, Progress: "Starting", basis: last.Started, rid: rid}
	if !s.addJobLocked(j) {
		return c, ok, true
	}
	if s.runReport != nil {
		s.runReport(j)
	} else {
		safe.Go("replay run", func() { s.run(j) })
	}
	if good != nil {
		return c, true, false
	}
	return *j, true, false
}

// legacy pages lead to the repository page.
func (s *Server) legacy(w http.ResponseWriter, r *http.Request) {
	repo := s.cleanRepo(r.URL.Query().Get("repo"))
	to := "/"
	if validRepo(repo) {
		to = repoPath(repo)
		if strings.HasPrefix(r.URL.Path, "/settings") {
			to += "/merging"
		}
	}
	http.Redirect(w, r, to, http.StatusFound)
}

// historyMoved leads the old history address to the Report, query and all.
func (s *Server) historyMoved(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.pathRepo(w, r)
	if !ok {
		return
	}
	to := repoPath(repo) + "/report"
	if r.Header.Get("HX-Request") == "true" {
		// An Overview left open across a deploy still polls this address:
		// give it the report part, not the whole page.
		to += "/part"
	}
	if r.URL.RawQuery != "" {
		to += "?" + r.URL.RawQuery
	}
	http.Redirect(w, r, to, http.StatusFound)
}

// connectMoved leads the old Add agents page to the repository's
// Agents tab, or to the list of repositories when none is named.
func (s *Server) connectMoved(w http.ResponseWriter, r *http.Request) {
	if repo := s.cleanRepo(r.URL.Query().Get("repo")); validRepo(repo) {
		http.Redirect(w, r, repoPath(repo)+"/agents", http.StatusFound)
		return
	}
	http.Redirect(w, r, "/", http.StatusFound)
}

// renderAgents shows the Agents page, with state when a form of the page as it
// was before answers (usageForm).
func (s *Server) renderAgents(w http.ResponseWriter, r *http.Request, repo string, state *usageState) {
	s.rememberRepo(w, r, repo)
	w.Header().Set("Cache-Control", "no-store")
	d := pageData{Repo: repo, Tab: tabAgents}
	if state == nil && r.Method == http.MethodGet {
		// A visit answers from the last saved facts, never waiting for the
		// git host (teamsnap.go); an action shows fresh ones.
		var facts *teamFactsView
		facts, d.TeamUpdated = s.teamFactsFor(r, repo)
		r = r.WithContext(context.WithValue(r.Context(), teamFactsKey{}, facts))
	}
	if s.Tokens != nil && s.Router != nil {
		k, ok, gone, err := s.takeNewKey(w, r, repo)
		if ok {
			d.NewToken, d.TokenExpires = k.Token, k.Expires
		}
		d.KeyGone = gone
		if err != nil {
			d.Error = "Couldn't read the key you just made. Reload in a minute."
		}
	}
	if r.URL.Query().Get("tested") == "1" {
		d.Notice = testedNotice // the Test button's answer (launchertrial.go)
	}
	if r.URL.Query().Get("stopped") == "1" {
		d.Notice = stoppedNotice // "Stop this run"'s answer (stoprun.go)
	}
	switch r.URL.Query().Get("launcher") { // a launcher row's Pause and Resume (agents.go)
	case "paused":
		d.Notice = launcherPausedNotice
	case "resumed":
		d.Notice = launcherResumedNotice
	case "removed":
		d.Notice = launcherRemovedNotice("")
	}
	if t := rowFailText(r.URL.Query().Get("rowfail")); t != "" {
		d.Error, d.Notice = t, "" // a row button whose row was gone (agents.go rowHX)
	}
	if kept, _ := r.Context().Value(keptOldKey{}).(bool); kept || r.URL.Query().Get(keptOldQuery) == "1" {
		d.Error = setUpAgainKeptOld // Set up again couldn't remove the old launcher (handover.go)
	}
	if id := r.URL.Query().Get(setUpAgainQuery); id != "" && r.Context().Value(routineStateKey{}) == nil {
		// A stopped launcher's Set up again: its kind's form filled in.
		if st, problem := s.setUpAgainState(r, repo, id); st != nil {
			r = r.WithContext(context.WithValue(r.Context(), routineStateKey{}, st))
		} else {
			d.Error = problem
		}
	}
	d.FirstNext = s.firstNextFor(r, repo)
	open := agentsOpen(r)
	switch {
	case d.NewToken != "" || d.KeyGone:
		open = agentspage.Keys
	case state != nil:
		d.Usage = s.usageForm(r, repo, usageBackAgents, usageStateOf(r, state))
		if state.Team != nil {
			open = agentspage.ReadyMade
		}
	}
	drawAgents(s, w, r, d, open)
}

// agentsData fills the Agents page's own parts: the agents with their
// status, whether this person may pause agents and make keys (write access,
// as the POSTs check again), and the name a new key starts with.
// agentsIdleDays is the period of the "Runs that did nothing" count on the
// Agents page: the Report's default, so the two agree.
const agentsIdleDays = 7

// agentsListData fills what "Your agents" shows (the list part,
// agentsListPart, is only that card): the rows, the counts above them and
// whether this person may pause agents and test launchers.
func (s *Server) agentsListData(r *http.Request, d *pageData, withIdle bool) {
	d.AgentRows, d.AgentsErr, d.AgentsTesting = nil, "", false
	rows, starting, err := s.agentsView(r.Context(), d.Repo, s.Now())
	if err != nil {
		d.AgentsErr = "Couldn't read the agents just now. Reload in a minute."
	}
	var runsAsFix map[string]bool
	var inherited map[string]*inheritedLauncher
	var atLevel []string // stopped rows at a level offering Set up again
	for _, a := range rows {
		if a.Inherited != nil {
			if inherited == nil {
				inherited = map[string]*inheritedLauncher{}
			}
			inherited[a.Name] = a.Inherited
			if a.SetUpAgain != "" {
				atLevel = append(atLevel, a.Name)
			}
		}
		if a.RunsAsFix {
			if runsAsFix == nil {
				runsAsFix = map[string]bool{}
			}
			runsAsFix[a.Name] = true
		}
		if a.KeyUnread && d.AgentsErr == "" {
			d.AgentsErr = keysUnreadText
		}
		d.AgentRows = append(d.AgentRows, agentRow{Name: a.Name, Status: a.Status, Class: statusClass(a.Status), Detail: a.Detail, Now: a.Now, Paused: a.Paused, Runs: a.Runs, Also: a.Also, StillRuns: a.StillRuns, Slot: slotText(a.Role, a.Tier), IsLauncher: a.IsLauncher,
			CanTest: a.IsLauncher && a.Inherited == nil, SetUpAgain: a.SetUpAgain, StopStart: a.RunStart, MoreStarts: a.MoreStarts, LastSeen: a.LastSeen, Label: launcherLabel(a), Same: a.Same, SkillsTold: a.SkillsTold,
			Older: agentOlder(a, s.Now()), Past: agentPast(a, s.Now()), Connector: a.Connector, RanAs: a.RanAs, Where: agentWhere(a)})
		if a.Status == statusTesting {
			d.AgentsTesting = true
		}
	}
	d.AgentGroups = groupAgents(rows, d.AgentRows)
	d.AgentsStarting = starting
	may, _, _ := s.pageAccess(r.Context(), r, d.Repo, false)
	d.CanWrite = may
	d.CanAdmin = s.canEdit(r.Context(), r, d.Repo)
	d.RepoPage = &repoData{Repo: d.Repo, RunsAsFix: runsAsFix, Inherited: inherited, SetUpAgainAsk: s.setUpAgainAsks(r, d.Repo, atLevel)}
	if !withIdle { // a row's answer (agentSlotData) needs no Report numbers
		return
	}
	d.AgentsIdleShow, d.AgentsIdle, d.AgentsIdleDays, d.AgentsIdleLink = false, 0, agentsIdleDays, ""
	if st, err := s.readStatsAt(r, []string{d.Repo}, agentsIdleDays, s.Now()); err == nil && st.State == statsReady {
		d.AgentsIdleShow = true
		d.AgentsIdle, _ = idleRunsOfAgents(st.Agents)
		for _, sg := range st.Suggestions {
			if sg.ID == stats.SuggestIdleRuns && sg.Action == string(stats.ActionOpen) && sg.Link != "" {
				d.AgentsIdleLink = sg.Link
			}
		}
	}
}

// How long the Agents page waits for a fresh "What this repository needs"
// (#3173) before it shows the last one known: agentsPlanWait when there is
// one, agentsPlanFirstWait when there is none yet (a placeholder then). The
// plan comes from the router's snapshot of the repository; one it keeps
// takes no time, but after Pause, Resume or a webhook
// (route.Router.Invalidate) the router reads the git host again, which can
// take seconds. That read goes on after the page stops waiting (the router
// shares it), and the needs part waits up to agentsNeedsWait for it.
const (
	agentsPlanWait      = 500 * time.Millisecond
	agentsPlanFirstWait = 3 * time.Second
	agentsNeedsWait     = 15 * time.Second
)

// maxAgentsPlans bounds agentsPlans: the repositories whose last plan is
// kept, the one used longest ago dropped first.
const maxAgentsPlans = 1000

// agentsPlans keeps each repository's last plan made for the Agents page,
// so the page shows it while a fresh read runs. It is lost on a restart
// (the next load waits as a first one does) and each server copy keeps its
// own: it only shows, never decides. The zero value works.
type agentsPlans struct {
	mu     sync.Mutex
	byRepo map[string]*list.Element // of *agentsPlanEntry
	// order holds the entries in use order, the one used last in front.
	order list.List
}

type agentsPlanEntry struct {
	key  string
	plan agentplan.Plan
	at   time.Time // when it was made
}

// last is repo's last plan kept, and when it was made.
func (c *agentsPlans) last(repo string) (agentplan.Plan, time.Time, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	el := c.byRepo[strings.ToLower(repo)]
	if el == nil {
		return agentplan.Plan{}, time.Time{}, false
	}
	c.order.MoveToFront(el)
	e := el.Value.(*agentsPlanEntry)
	return e.plan, e.at, true
}

// put keeps plan, made at at, as repo's last, dropping the one used
// longest ago past maxAgentsPlans.
func (c *agentsPlans) put(repo string, plan agentplan.Plan, at time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	key := strings.ToLower(repo)
	if el := c.byRepo[key]; el != nil {
		e := el.Value.(*agentsPlanEntry)
		e.plan, e.at = plan, at
		c.order.MoveToFront(el)
		return
	}
	if c.byRepo == nil {
		c.byRepo = map[string]*list.Element{}
	}
	for len(c.byRepo) >= maxAgentsPlans {
		back := c.order.Back()
		c.order.Remove(back)
		delete(c.byRepo, back.Value.(*agentsPlanEntry).key)
	}
	c.byRepo[key] = c.order.PushFront(&agentsPlanEntry{key: key, plan: plan, at: at})
}

// len is how many repositories have a plan kept.
func (c *agentsPlans) len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.byRepo)
}

// agentsPlanCache is s's agentsPlans.
func (s *Server) agentsPlanCache() *agentsPlans {
	return s.per.agentsPlans.get(func() *agentsPlans { return &agentsPlans{} })
}

// agentsPlan is repo's "What this repository needs" (planNow). It waits
// for a fresh one up to wait, or on a page (wait 0) up to agentsPlanWait
// (agentsPlanFirstWait while none is kept). ok is false when there is no
// plan to show. loading is true on a page when the read is still under
// way: the card shows the last plan kept (or a placeholder) and asks the
// needs part for the fresh one. A status that can't be read, rather than
// takes long, shows nothing, as before.
func (s *Server) agentsPlan(ctx context.Context, repo string, wait time.Duration) (plan agentplan.Plan, ok, loading bool) {
	if v := teamFactsOf(ctx); v != nil && wait <= 0 {
		// A Team visit: the saved plan at once; the needs part asks for a
		// fresh one while the facts are old or none are saved.
		return v.Plan, v.Has && v.PlanOK, !v.Has || v.Updating
	}
	c := s.agentsPlanCache()
	last, _, has := c.last(repo)
	page := wait <= 0
	if page {
		wait = agentsPlanWait
		if !has {
			wait = agentsPlanFirstWait
		}
	}
	wctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	st, err := s.Router.Status(wctx, repo)
	if err == nil {
		plan = s.planNow(wctx, repo, st)
	}
	if wctx.Err() != nil && ctx.Err() == nil {
		// Out of time (the plan's own reads too: a plan made with them cut
		// short would count no tasks or pull requests): the last one kept.
		return last, has, page
	}
	if err != nil {
		return agentplan.Plan{}, false, false
	}
	c.put(repo, plan, s.Now())
	return plan, true, false
}

// connectPage shows how to add an agent: the connector for Claude and
// other MCP clients, and access keys for command-line agents.
func (s *Server) connectPage(r *http.Request, d pageData) pageData {
	d.Title, d.Nav = "Add agents", "connect"
	if d.Tab == tabAgents {
		d.Title = "Agents for " + d.Repo
	}
	d.APIOn = s.apiOn()
	d.TokensOn = s.Tokens != nil && s.Router != nil
	if s.mcpOn() {
		d.ConnectorURL = s.OAuth.Resource()
	}
	d.Repos = s.myRepos(r)
	if d.Tab == tabAgents && d.Repo != "" {
		d.CanWrite, _, _ = s.pageAccess(r.Context(), r, d.Repo, false)
		d.CanAdmin = s.canEdit(r.Context(), r, d.Repo)
	}
	if d.Repo == "" && d.NewToken == "" {
		if q := s.cleanRepo(r.URL.Query().Get("repo")); validRepo(q) {
			d.Repo = q
		} else {
			d.Repo = s.lastRepo(r, d.Repos)
		}
	}
	if d.Tab == "" && d.Repo != "" && s.canEdit(r.Context(), r, d.Repo) {
		d.Workers = s.waitingWorkers(d.Repo)
	}
	return s.page(r, d)
}

// evictLocked drops the cache used longest ago (the back of c.order);
// c.mu is held.
func (c *runningCache) evictLocked() {
	if el := c.order.Back(); el != nil {
		c.order.Remove(el)
		delete(c.byRepo, el.Value.(*runningEntry).key)
	}
}

// agentGroup is the Agents page's rows under one heading: a machine with
// its slots, a launcher, the agents that came in through the connector, or
// (no heading) agents on their own.
type agentGroup struct {
	Title string
	Rows  []agentRow
}

// AgentCount is the agents under the heading, not counting launchers' rows.
func (g agentGroup) AgentCount() int {
	n := 0
	for _, r := range g.Rows {
		if !r.IsLauncher {
			n++
		}
	}
	return n
}

// slotText is "builder · standard" from what is known, "" when nothing is.
func slotText(role, tier string) string {
	return strings.Join(slices.DeleteFunc([]string{role, tier}, func(s string) bool { return s == "" }), " · ")
}

// Agent group headings: the Agents page groups by what the agent does, not
// by where it runs (#2931).
const (
	buildersGroupTitle  = "Builders"
	reviewersGroupTitle = "Reviewers"
	plannerGroupTitle   = "Planner"
	otherGroupTitle     = "Other"
)

// agentGroupTitles is the headings in the order the page shows them.
var agentGroupTitles = []string{buildersGroupTitle, reviewersGroupTitle, plannerGroupTitle, otherGroupTitle}

// agentGroupTitle is the heading over an agent with this role ("" or an
// unknown role goes under Other).
func agentGroupTitle(role string) string {
	switch role {
	case "builder":
		return buildersGroupTitle
	case "reviewer":
		return reviewersGroupTitle
	case "planner":
		return plannerGroupTitle
	}
	return otherGroupTitle
}

// agentWhere says in a row where its agent runs, so a heading by role
// doesn't lose it: "Launcher: Webhook", "Machine: laptop", "Scheduled task
// or session" (it came in through the connector), "" when unknown.
func agentWhere(a agentStatus) string {
	switch {
	case a.Machine != "":
		if a.MachineName != "" {
			return "Machine: " + a.MachineName
		}
		return "A machine"
	case a.Launcher != "":
		if a.LauncherName != "" {
			return "Launcher: " + a.LauncherName
		}
		return "Launcher"
	case a.Connector && !a.IsLauncher:
		return "Scheduled task or session"
	}
	return ""
}

// groupAgents puts rows (one per st, same order) under Builders, Reviewers,
// Planner or Other by the agent's role (a launcher's too), keeping the
// urgent-first order inside each group. Empty groups are left out. It reads only st
// and rows, so another page listing agents can reuse it.
func groupAgents(st []agentStatus, rows []agentRow) []agentGroup {
	by := map[string]*agentGroup{}
	for i, a := range st {
		title := agentGroupTitle(a.Role)
		g := by[title]
		if g == nil {
			g = &agentGroup{Title: title}
			by[title] = g
		}
		g.Rows = append(g.Rows, rows[i])
	}
	var out []agentGroup
	for _, t := range agentGroupTitles {
		if g := by[t]; g != nil {
			out = append(out, *g)
		}
	}
	return out
}

// agentsOlderAfter is how long an agent has no activity before the Agents
// page folds it under "Older (N)" (#2931).
const agentsOlderAfter = 7 * 24 * time.Hour

// agentOlder says whether a belongs under "Older (N)": an agent (not a
// launcher) that isn't working and whose access key is cancelled, or that
// was last seen over agentsOlderAfter before now, whatever else its state:
// a paused one keeps its Resume there.
func agentOlder(a agentStatus, now time.Time) bool {
	if a.IsLauncher || a.Status == statusWorking || a.RunStart != "" {
		return false
	}
	if a.Status == statusKeyCancelled {
		return true
	}
	return !a.LastSeen.IsZero() && now.Sub(a.LastSeen) > agentsOlderAfter
}

// agentsPastAfter is how long a session that came in through the connector
// has been quiet before the Agents page lists it under "Past sessions".
const agentsPastAfter = 24 * time.Hour

// agentPast says whether a belongs under "Past sessions" (#1508): a session
// that came in through the connector, that no connection started, that isn't
// working, holds no task, isn't paused and was last seen over agentsPastAfter
// before now. Nothing can start it again. Every other row keeps agentOlder's
// rule, and which jobs count as having an agent doesn't change (it still
// reads Older, so a reviewer on a weekly schedule counts for 7 days).
func agentPast(a agentStatus, now time.Time) bool {
	if !a.Connector || a.IsLauncher || a.Launcher != "" || a.Paused || a.Status == statusWorking || a.Status == statusPaused ||
		a.Runs > 0 || a.Now != "" || a.RunStart != "" || len(a.MoreStarts) > 0 {
		return false
	}
	return !a.LastSeen.IsZero() && now.Sub(a.LastSeen) > agentsPastAfter
}

// launcherLabel is a launcher row's name by role and task size, "Builder ·
// standard"; "" for an agent, or when its role isn't known (the
// row then shows its ID).
func launcherLabel(a agentStatus) string {
	if a.IsLauncher && a.Title != "" {
		return a.Title
	}
	if !a.IsLauncher || a.Role == "" {
		return ""
	}
	l := strings.ToUpper(a.Role[:1]) + a.Role[1:]
	if a.Tier != "" {
		l += " · " + a.Tier
	}
	return l
}

// agentRowCtx is one row with what the row's template needs of the page.
type agentRowCtx struct {
	agentRow
	Repo               string
	CanWrite, CanAdmin bool
	// Usage is a launcher row's "Reports usage" line (#337); nil on other
	// rows, and while the reports can't be read.
	Usage *launcherUsage
	// RunsAsFix: the launcher row offers "Use my account for the reviewer
	// launchers" (repoData.RunsAsFix).
	RunsAsFix bool
	// Inherited is a launcher row set at the organization or project: it
	// says where it comes from and offers Pause here, not Test or Change.
	Inherited *inheritedLauncher
	// SetUpAgainAsk is, on a row offering Set up again, who to ask when
	// the person may not press it: a repository admin for the
	// repository's own launcher, an admin of the organization or project
	// for one set there; "" when they may.
	SetUpAgainAsk string
}

// agentRowOf is row r with the page's repository and access, for the
// "agentrow" template.
func agentRowOf(d pageData, r agentRow) agentRowCtx {
	c := agentRowCtx{agentRow: r, Repo: d.Repo, CanWrite: d.CanWrite, CanAdmin: d.CanAdmin}
	if r.IsLauncher {
		c.Usage = d.Budget().launcherUsageOf(d.Repo, r.Name)
		c.RunsAsFix = d.RepoPage != nil && d.RepoPage.RunsAsFix[r.Name]
		if d.RepoPage != nil {
			c.Inherited = d.RepoPage.Inherited[r.Name]
		}
		if r.SetUpAgain != "" {
			if c.Inherited != nil && d.RepoPage != nil {
				c.SetUpAgainAsk = d.RepoPage.SetUpAgainAsk[r.Name]
			}
			if c.SetUpAgainAsk == "" && !d.CanAdmin {
				c.SetUpAgainAsk = setUpAgainAskRepo
			}
		}
	}
	return c
}

// Groups is the Agents page's rows under their headings, without the older
// ones; rows no one grouped (AgentGroups unset) each stand
// alone.
func (d pageData) Groups() []agentGroup {
	var out []agentGroup
	if d.AgentGroups != nil {
		for _, g := range d.AgentGroups {
			g.Rows = slices.DeleteFunc(slices.Clone(g.Rows), func(r agentRow) bool { return r.Older })
			if len(g.Rows) > 0 {
				out = append(out, g)
			}
		}
		return out
	}
	for _, r := range d.AgentRows {
		if !r.Older {
			out = append(out, agentGroup{Rows: []agentRow{r}})
		}
	}
	return out
}

// atHighest is whether the setting a hold's code names is already at the
// highest value allowed, so there is nothing to raise.
func atHighest(code dispatch.HoldCode, cfg config.Config, reviewers int) bool {
	switch code {
	case dispatch.HoldBudget, dispatch.HeldBudgetNear:
		return cfg.Pace.DailyStarts >= settings.MaxDailyStarts
	case dispatch.HeldMostAgents:
		return cfg.Pace.MaxAgents >= settings.MaxAgents
	case dispatch.HoldReviewParallel:
		return reviewers >= settings.MaxReviewParallel
	}
	return false
}

// mostReachedText says the most a setting allows is reached.
func mostReachedText(code dispatch.HoldCode) string {
	switch code {
	case dispatch.HoldBudget, dispatch.HeldBudgetNear:
		return "“Agent starts a day” is already at its most: wait until the oldest start is a day old."
	case dispatch.HeldMostAgents:
		return "“Most agents at once” is already at its most: wait for an agent to finish."
	}
	return "“Reviewers at once” is already at its most: wait for a reviewer to finish."
}

// withFlaky adds the flaky events kept longer that the newest events no
// longer hold, so a busy repository's flaky tests of the last 7 days still
// show in Stuck now.
func withFlaky(recent, kept []events.Event) []events.Event {
	have := map[events.Event]bool{}
	for _, e := range recent {
		if e.Kind == events.Flaky {
			have[e] = true
		}
	}
	// out gets its own array, copied once on the first addition, so recent
	// is never written to and each addition doesn't copy the whole list.
	out := recent
	copied := false
	for _, e := range kept {
		if e.Kind == events.Flaky && !have[e] {
			if !copied {
				out = append(make([]events.Event, 0, len(recent)+len(kept)), recent...)
				copied = true
			}
			out = append(out, e)
		}
	}
	return out
}

// fillOverview adds the Overview's status card, what waits for people and
// the pull requests on their way to d.
func (s *Server) fillOverview(ctx context.Context, d *liveData, st route.Status, q route.Queue, lim integration.Limit) {
	repo := d.Repo
	if ov, err := s.overviewFor(ctx, repo); err == nil {
		s.markShort(ctx, repo, &ov)
		d.Over = ov
	} else {
		d.PullsUnread = true
		s.lastSeenPulls(d, st, lim)
	}
	d.PullBlocks = pullBlockCounts(q.PullBlocks)
	d.Trains = s.trainViews(repo)
	// The overview couldn't be read, but the router's status says main is
	// red: the card must not say "All good" over a "Failing" tile.
	if st.MainRed && d.Over.MainRed == nil {
		d.Over.MainRed = &overviewMainRed{RunLink: st.MainFailingLink, Failing: st.MainFailing}
	}
	d.SetupTodo, d.SetupOptional = d.Over.SetupTodo, d.Over.SetupTodo-d.Over.SetupReq
	// Tasks held for a person come from the queue, so they show even
	// before any agent asks for work.
	// Tasks set aside after builders gave them back show as set aside,
	// with the same Hand it out again as review rounds (#5114).
	d.Held = s.heldRowsFor(ctx, repo, q.Tasks)
	d.Stuck = append(d.Stuck, setAsideLines(d.Held, q.Tasks, d.Stuck)...)
	d.Stuck = markOnIt(d.Stuck, s.Now())
	d.Held = heldForAllow(append(d.Held, heldInWork(ctx, s, repo, q.HeldInWork, d.Over)...))
	d.Stuck = d.Over.withoutCauses(d.Stuck)
	d.Waivable = s.waivableRows(ctx, repo, d.Stuck)
	d.Reached = s.budgetReachedRows(ctx, repo)
	if chain, err := s.DispatchUsageChain(ctx, repo); err == nil {
		if until := dispatch.QuietUntil(chain.QuietHours, s.Now()); !until.IsZero() {
			d.Quiet = clockText(until, s.Now())
		}
	}
	d.Waiting = len(d.Over.ForYou) + d.heldItem() + len(d.Reached) + d.stuckNeedsYou()
	if d.SetupReq() > 0 {
		d.Waiting++
	}
	if d.Over.CouldntTry != nil {
		d.Waiting++ // Try the app's row for the repository (#1524)
	}
	if !st.At.IsZero() {
		d.MainAgo = agoMark(st.At, s.Now())
	}
	host := hostInfo(s.Router, repo)
	if host == nil { // the main host's issues; another host's aren't read
		d.IssuesURL = s.webBase() + "/" + repo + "/issues"
		if d.Label != "" {
			d.IssuesURL += "?q=" + url.QueryEscape("is:open label:"+d.Label)
		}
	}
	top := overviewStatus(overviewIn{Over: d.Over, Waiting: d.Waiting,
		NoTasks: len(d.Queue) == 0 && len(d.Working) == 0 && len(d.Started) == 0,
		Change:  "/r/" + repo + "/agents?open=atonce",
		Repo:    repo, Web: s.webBase(), Host: host, BuiltinOn: d.BuiltinOn,
		// The database is away only where one is set up (DatabaseReady
		// set); agents get no tasks without access keys or the shared key.
		NoDatabase: s.DatabaseReady != nil && !s.DatabaseReady(),
		AgentsOff:  s.Tokens == nil && s.APIToken == "",
		Paused:     s.pauseShown(ctx, repo)})
	// Without the pull requests, "All good" (or "No tasks yet") would
	// claim nothing waits for people, which may be untrue.
	if d.PullsUnread && top.Tone == "ok" {
		top = overviewCard{Tone: "warn", Title: pullsUnreadTitle, Text: pullsUnreadText}
	}
	// "Nothing needs you" never shows while merging waits: the stop is the answer,
	// in the same card.
	if d.Brake != nil && top.Facts == factsYes {
		top = brakeCard(d.Brake)
	}
	d.Top = &top
}

// brakeCard is the status card while merging waits (a stop after a bad
// merge, or a cap), instead of "Nothing needs you". The card shows the brake's
// line in its body (statuscard).
func brakeCard(b *brakeLine) overviewCard {
	title := "Merges wait"
	if b.Rules {
		title = "Merging is stopped"
	}
	return overviewCard{Tone: "warn", Title: title, Brake: true}
}

// agentsBeforeLimit is the agents line up to its " on new tasks" part,
// leaving out the pace's reason that can follow it.
func agentsBeforeLimit(agents string) string {
	before, _, _ := strings.Cut(agents, " on new tasks")
	return before
}

// AnswerText is the sentence under Today's answer when it says what runs.
// After "N things need you" it is "Everything else carries on without you."
// only while an agent works or a change is worked on now; else, and after "Nothing needs
// you", it says how main and the agents are (AgentsLine). It never says that
// tests pass where none ran, or where their runs can't be read.
func (d liveData) AnswerText() string {
	agents := strings.TrimSuffix(d.AgentsLine(), ".")
	if d.Paused {
		return "Nothing merges or starts while it is paused."
	}
	if d.Top != nil && d.Top.Facts == factsNeeds {
		if d.Status.Agents > 0 || d.changes(time.Time{}).Active > 0 {
			return "Everything else carries on without you."
		}
	} else {
		agents = agentsBeforeLimit(agents)
	}
	tests := cmp.Or(todayline.MainUnknown(d.Status.MainUnread, d.Status.MainUntested), "Tests pass on main")
	return tests + ". " + upperFirst(agents) + "."
}

// stuckNeedsYou counts the "Stuck now" rows that are things for a person
// and not already a row of Needs you (a pull request or a held task listed
// there): the answer card counts the one list it sits above.
func (d liveData) stuckNeedsYou() int { return len(d.stuckForYou()) }

// stuckForYou is the "Stuck now" items that count as Needs you (see
// stuckNeedsYou); the digest lists the same ones, so it never counts twice.
func (d liveData) stuckForYou() []stuckLine {
	listed := map[string]bool{}
	for _, p := range d.Over.ForYou {
		listed["#"+strconv.Itoa(p.Number)] = true
	}
	for _, h := range d.Held {
		listed[h.Ref] = true
	}
	var out []stuckLine
	for _, it := range d.Stuck {
		if it.Kind == stuck.MainRed || it.OnIt || it.NoRush() || listed[strings.TrimPrefix(it.Ref, "PR ")] {
			continue
		}
		out = append(out, it)
	}
	return out
}

// What the Overview says when it couldn't read the pull requests. The
// page reads them again by itself (every 10 seconds), so it asks for
// nothing.
const (
	pullsUnreadTitle = "Couldn't read pull requests right now"
	pullsUnreadText  = "Some may be waiting for you. This page tries again by itself in a few seconds."
)

// TaskSourceName is the name an Up next task's source shows under, empty
// when it has none.
func (d liveData) TaskSourceName(i int) string {
	if i < 0 || i >= len(d.Queue) {
		return ""
	}
	return sourceShown(d.Queue[i].SourceName)
}

// sourceShown is what a task source's name shows as.
func sourceShown(n string) string {
	switch n {
	case config.SourceGitHub:
		return "GitHub"
	case config.SourceBuiltin:
		return "Mergepace's list"
	case config.SourceHook:
		return "Webhook"
	case "mergepace":
		return "Mergepace"
	default:
		if k, ok := tasksources.Default.Lookup(n); ok {
			return k.Spec.Title // a connected tracker
		}
		return n
	}
}

// TaskLink is where Up next task i links to: its URL when it is http or
// https, otherwise nothing (task text from a source is data: a javascript:
// URL is never linked).
func (d liveData) TaskLink(i int) string {
	if i < 0 || i >= len(d.Queue) {
		return ""
	}
	u, err := url.Parse(d.Queue[i].URL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return ""
	}
	return u.String()
}

// TaskFiles is the files Up next task i asks for, as one line; empty when
// it names none.
func (d liveData) TaskFiles(i int) string {
	if i < 0 || i >= len(d.Queue) || len(d.Queue[i].Paths) == 0 {
		return ""
	}
	return strings.Join(d.Queue[i].Paths, ", ")
}

// WaitText says what an Up next task waits for: "After #12 merges" for a
// pull request, "Waits for <x>" for anything else.
func (d liveData) WaitText(w string) string {
	if rest, ok := strings.CutPrefix(w, "PR "); ok && strings.HasPrefix(rest, "#") {
		return "After " + rest + " merges"
	}
	// "<agent> on #12" (an agent holds the files): show the agent's name,
	// not its session name or start ID.
	if i := strings.LastIndex(w, " on #"); i > 0 && !strings.ContainsAny(w[:i], " \t") {
		w = shownName(w[:i]) + w[i:]
	}
	// A busy folder is held as "folder_busy: internal/web (2 open): …",
	// words for agents: a person reads which work it waits behind.
	if rest, ok := strings.CutPrefix(w, route.SkipFolderBusy+": "); ok {
		folder, _, _ := strings.Cut(rest, " (")
		return "Waits for other work in " + folder + " to merge"
	}
	// An edited-after-label wait already reads as a sentence.
	if strings.HasPrefix(w, "Edited by ") && strings.Contains(w, " after it was labelled") {
		return w
	}
	// A reason that already reads as a sentence ("Waits on more than 10
	// tasks: …") is shown once, as it is.
	if strings.HasPrefix(w, "Waits on ") {
		return w
	}
	return "Waits for " + w
}

// EstimateText is the line under Up next task i: its tier and estimate, as
// "Standard task · about 200k tokens (a guess: no history yet)"; empty when
// no estimate is kept.
func (d liveData) EstimateText(i int) string {
	if i < 0 || i >= len(d.Estimates) || d.Estimates[i] == nil || i >= len(d.Queue) {
		return ""
	}
	tier := cmp.Or(d.Queue[i].Tier, route.TierStandard)
	return strings.ToUpper(tier[:1]) + tier[1:] + " task · " + estimateRange(d.Estimates[i])
}

// estimateRange is a task's estimate as people read it on Up next: the
// usual range, each end rounded to two significant digits ("usually 270k to
// 900k tokens"), "usually about 270k tokens" when both ends round alike, and
// a guess, or an estimate with no range, as its own sentence.
func estimateRange(e *route.Estimate) string {
	if e.Confidence == usage.ConfidenceGuess || e.Low <= 0 || e.High <= 0 {
		return e.Sentence
	}
	lo, hi := round2(e.Low), round2(e.High)
	if lo == hi {
		return "usually about " + usage.Short(lo) + " tokens"
	}
	return "usually " + usage.Short(lo) + " to " + usage.Short(hi) + " tokens"
}

// round2 rounds n to two significant digits.
func round2(n int64) int64 {
	step := int64(1)
	for n/step >= 100 {
		step *= 10
	}
	return (n + step/2) / step * step
}

// OverLimit says whether Up next task i's estimate is over the
// repository's Biggest task setting. With the setting off, none is.
func (d liveData) OverLimit(i int) bool {
	return d.BiggestTask > 0 && i >= 0 && i < len(d.Estimates) && d.Estimates[i] != nil && d.Estimates[i].Median > d.BiggestTask
}

// LimitText is the one line under Up next task i when it is over the limit,
// before its "Split it" link: "Big task: about 900k tokens. " (the usage
// design, Screens › Overview).
func (d liveData) LimitText(i int) string {
	if i < 0 || i >= len(d.Estimates) || d.Estimates[i] == nil {
		return ""
	}
	return "Big task: about " + usage.Short(d.Estimates[i].Median) + " tokens. "
}

// setAsideShown says whether Needs you lists a task set aside.
func (d liveData) setAsideShown() bool {
	for _, l := range d.Stuck {
		if l.SetAside != "" {
			return true
		}
	}
	return false
}

// People says "1 person" or "N people" (for the templates).
func (d liveData) People(n int) string { return people(n) }

// approvalRefusedSince says whether a reviewer run's approval of pull
// request pr was refused for the account rule (events.ApproveRefused with
// an account) at or after since, when tests passed on its current head
// (#2949). A refusal on an earlier head is older and doesn't count; so
// does one of a base change (no account) or when since isn't known.
// reviewed says one of them was a run's own approval (refusedReviewed), so
// a reviewer did look; false when all were refused at the hand-out, before
// any review (#3216). unanswered says every one was recorded while GitHub
// didn't answer (refusedGitHubUnanswered, #3144).
func approvalRefusedSince(evs []events.Event, pr int, since time.Time) (refused, reviewed, unanswered bool) {
	if since.IsZero() {
		return false, false, false
	}
	unanswered = true
	for _, e := range evs {
		if e.Kind == events.ApproveRefused && e.PR == pr && e.MakerID != 0 && !e.At.Before(since) {
			refused = true
			if e.Detail == refusedReviewed {
				reviewed = true
			}
			if e.Holder != refusedGitHubUnanswered {
				unanswered = false
			}
		}
	}
	return refused, reviewed, refused && unanswered
}

// settledQuestions is the refs carrying the question label whose questions
// are all answered (#3365): nobody is waited on there, so they aren't
// counted as waiting for a person. Read from the cached list; a source that
// can't tell settles none.
func (s *Server) settledQuestions(ctx context.Context, repo string) map[string]bool {
	out := map[string]bool{}
	if s.Router == nil {
		return out
	}
	list, _ := questionsOf(s).Asked(ctx, repo)
	for _, q := range list {
		if q.Settled {
			out[q.Ref] = true
		}
	}
	return out
}

// todayIn is what Today's state card is told from.
type todayIn struct {
	Repo string
	// Watch: the repository is in Watch only; WouldMerge is how many pull
	// requests it would have merged in the last 24 hours.
	Watch      bool
	WouldMerge int
	// NoAgent: no agent has asked for work here lately, and none can start.
	// Ready says why, and Fix is the press that helps while they are paused. Land is the label
	// Mergepace merges pull requests with no task by, "" while it merges none
	// so (landingNow); Landing: an open one has it.
	NoAgent bool
	Ready   agentspage.Ready
	Fix     *ui.Action
	Land    string
	Landing bool
	// Reached: a usage budget is used up, so nothing new starts.
	Reached bool
	// Quiet is when quiet hours end, "" outside them.
	Quiet string
	// Tasks wait for an agent; Waiting is what needs a person.
	Tasks, Waiting int
	// ReadOnly: the viewer can't change this repository.
	ReadOnly bool
}

// todayState is the state card under Today's answer (design, "After
// launch" › Today, States), the first that applies: Watch only, no agent,
// budget reached, quiet hours, then read-only. nil when none does. Each has
// its answer sentence and at most one button; Watch only's "Turn on" is a
// Needs-you item (todayStateFor), not a header line.
func todayState(in todayIn) *overviewCard {
	wait := ""
	if in.Tasks > 0 {
		wait = " " + plural(in.Tasks, "task waits.", "tasks wait.")
	}
	switch {
	case in.Watch:
		text := "Mergepace's check holds nothing."
		if in.WouldMerge > 0 {
			text = "In the last 24 hours it would have merged " + plural(in.WouldMerge, "pull request.", "pull requests.") + " " + text
		}
		return &overviewCard{Tone: "warn", Title: "Watching only: agents get no tasks", Text: text}
	case in.Ready.Held():
		return &overviewCard{Tone: "warn", Title: in.Ready.Title(), Text: in.Ready.Line() + wait, Press: in.Fix}
	case in.NoAgent && in.Land != "" && in.Landing:
		return nil // the line under it shows how far it is
	case in.NoAgent && in.Land != "":
		return &overviewCard{Tone: "ok", Title: "No pull request has the label " + in.Land + " yet",
			Text:   "Add it to one that is ready, or tell your agents to. Mergepace merges it once your rules allow it.",
			Action: "Get the line for your agents", ActionHref: repoPath(in.Repo) + "/merging?open=z_land"}
	case in.NoAgent:
		title, text := "No agent is connected", agentspage.ConnectLine
		if in.Ready.Since != "" {
			title, text, wait = in.Ready.Title(), in.Ready.Line(), "" // it says that tasks wait
		}
		return &overviewCard{Tone: "warn", Title: title, Text: text + wait,
			Action: "Connect an agent", ActionHref: agentsAt(in.Repo, agentspage.Add)}
	case in.Reached:
		return &overviewCard{Tone: "warn", Title: "No new agents start: a usage budget is used up",
			Text:   "Agents at work finish. New ones start when the budget has room again." + wait,
			Action: "Change the budget", ActionHref: agentsAt(in.Repo, "budget")}
	case in.Quiet != "":
		return &overviewCard{Tone: "warn", Title: "Quiet hours until " + in.Quiet,
			Text:   "No agent starts at these hours, as set on Agents." + wait,
			Action: "Change quiet hours", ActionHref: agentsAt(in.Repo, "hours")}
	case in.ReadOnly && in.Waiting > 0:
		return &overviewCard{Tone: "warn", Instead: true, Title: plural(in.Waiting, "thing needs", "things need") + " an admin",
			Text: "You can see this repository but not change it. Ask an admin of this repository."}
	}
	return nil
}

// todayStateFor is d's state card for the viewer, and Watch only's Needs you
// item (only for someone who may change the repository). A paused
// repository has none: its paused card says it.
func (s *Server) todayStateFor(ctx context.Context, r *http.Request, d *liveData) (*overviewCard, *turnOnNeed) {
	if d.Removed || d.Err != "" || d.Limited || d.Top == nil {
		return nil, nil
	}
	if d.Paused {
		return nil, nil
	}
	in := todayIn{Repo: d.Repo, NoAgent: d.noAgent(), Ready: d.Starters, Reached: len(d.Reached) > 0, Quiet: d.Quiet,
		Tasks: len(d.Queue), Waiting: d.Waiting}
	if mode, known := s.modeShown(ctx, d.Repo); known && mode == settings.ModeWatch {
		in.Watch = true
		if v := s.wouldHaveFor(r, d.Repo, 1); v != nil {
			in.WouldMerge = v.Merges
		}
	}
	if in.NoAgent && !in.Watch {
		in.Land = s.landingNow(ctx, d.Repo)
		in.Landing = in.Land != "" && slices.ContainsFunc(d.Over.Pulls, func(p overviewPull) bool {
			ans, _, ok := s.keptDecision(d.Repo, p.Number)
			return ok && ans.landLabel != ""
		})
	}
	if may, _, _ := s.pageAccess(ctx, r, d.Repo, false); !may {
		in.ReadOnly = true
	}
	if in.Ready.Held() {
		d.startFix = in.Ready.Action(repoPath(d.Repo), s.canEdit(ctx, r, d.Repo))
		in.Fix = d.startFix
	}
	if n := d.Over.SetupNeed; n != nil && n.Agents && in.Ready.Stuck() {
		in.NoAgent, in.Ready = false, agentspage.Ready{} // its Needs you item says it
	}
	var turnOn *turnOnNeed
	if in.Watch && !in.ReadOnly {
		turnOn = &turnOnNeed{}
		if s.canEdit(ctx, r, d.Repo) {
			turnOn.Mode = turnOnMode(s.Config, s.Events.KeptLonger(d.Repo))
		}
	}
	return todayState(in), turnOn
}

// TopShown says the answer card (Answer) shows: a state card stands in
// for "Nothing needs you" and "No tasks yet", and, when it says so (Instead), for
// "N things need you"; a problem (main broken, the database away) always
// shows.
func (d liveData) TopShown() bool {
	top := d.Answer()
	if d.Paused && top != nil && top.Facts == factsYes {
		return false // its paused card is the answer
	}
	return top != nil && (d.Older || d.State == nil || top.Tone == "bad" || top.Tone == "warn" && !d.State.Instead)
}

// runsAsSeenParam is the query the Needs you item's button once was
// (#3661): Today with it now only goes to Rules › Recent changes and
// records nothing (#3786); the button posts to runsAsSeenPath instead.
const runsAsSeenParam = "runs-as-seen"

// runsAsSeenPath is, under a repository's path, where the Needs you item's
// See the change button posts (#3786).
const runsAsSeenPath = "/today/runs-as-seen"

// runsAsNeed is the Needs you item: reviewer launchers that now run as an
// account, so their approvals count (a looser change), until an admin
// opens it. Text is the line; Action is where its button posts.
type runsAsNeed struct {
	Text, Action string
}

// runsAsNeedFor is repo's item: the looser runs_as changes made after the
// last time an admin opened it; nil when there are none. Whether the
// viewer is an admin is the caller's.
func (s *Server) runsAsNeedFor(repo string) *runsAsNeed {
	changes, seen := s.runsAsChanges(repo)
	var open []runsAsChange
	for _, c := range changes {
		if c.Looser && c.At.After(seen) {
			open = append(open, c)
		}
	}
	if len(open) == 0 {
		return nil
	}
	c := open[0]
	text, check := runsAsNeedText(c)
	if len(open) > 1 {
		text += " " + plural(len(open)-1, "other change", "other changes") + " too."
	}
	return &runsAsNeed{Text: text + " " + check, Action: repoPath(repo) + runsAsSeenPath}
}

// runsAsNeedText is the Needs you line for c, a looser change, and what
// to check.
func runsAsNeedText(c runsAsChange) (text, check string) {
	if c.Roles {
		// A roles change (#4496): the launcher stopped building, so a
		// reviewer on its account now counts, or it now reviews on an
		// account no builder uses.
		did := c.Who + " changed what the " + c.noun() + " starts"
		switch {
		case c.Removed:
			did = c.Who + " removed the " + c.noun()
			if c.WasRoles != "" {
				did = c.Who + " removed the " + c.WasRoles + " launcher"
			}
		case startsRole(c.WasRoles, "builder") && !startsRole(c.Role, "builder"):
			did = c.Who + " stopped the builder launcher building"
		}
		if c.Counts == "" {
			return did + ", so reviewer approvals may now count.", "Check that it is the change you want."
		}
		return did + ", so " + c.Counts + " now count.", "Check that it is the change you want."
	}
	// A builder's move changes whose approvals count: the reviewer's, now
	// that the builder's account isn't the one that wrote the code (#3932).
	counts := "its approvals"
	if c.Role == "builder" {
		counts = "the reviewer's approvals of its pull requests"
	}
	text = c.Who + " set the " + c.noun() + " to run as " + c.To + ", so " + counts + " now count."
	if c.To == "" {
		text = c.Who + " changed the account a " + c.noun() + " runs as, so " + counts + " may now count."
	}
	return text, "Check that it is the account you want."
}

// openRunsAs is POST /r/{owner}/{name}/today/runs-as-seen, the Needs you
// item's See the change: an admin's press ends the item for every admin,
// then shows Settings › What changed here. Anyone else is only sent there, and
// so is an access key: only a person on the pages counts as having looked.
func (s *Server) openRunsAs(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.pathRepo(w, r)
	if !ok {
		return
	}
	recent := changesAt(repo)
	if r.Header.Get("Authorization") != "" {
		goTo(w, r, recent)
		return
	}
	if ok, err := s.editAccess(r.Context(), r, repo, true); err == nil && ok {
		login, _ := s.userID(r)
		s.Events.Add(events.Event{Repo: repo, Kind: events.LauncherRunsAsSeen, Agent: login})
	}
	goTo(w, r, recent)
}

// resumedAsked says whether r is Today right after "Resume merging" was
// pressed there (#3927): the page's own address carries resumed=, and the
// live part's requests carry it in the page address htmx sends along.
func resumedAsked(r *http.Request) bool {
	if r == nil {
		return false
	}
	if r.URL.Query().Get("resumed") != "" {
		return true
	}
	u, err := url.Parse(r.Header.Get("HX-Current-URL"))
	return err == nil && u.Query().Get("resumed") != ""
}

// shownName is an agent's name as a person reads it on screen: without the
// launcher and the start ID (agentname.Plain, agentname.Base), so
// "octo/reviewer@l-2-s-7f3c" shows as "octo/reviewer". Display only.
func shownName(name string) string {
	return agentname.Base(agentname.Plain(name))
}

// handOutNoDatabase is what a person sees when this server keeps no review
// rounds, so none can be started over.
const handOutNoDatabase = "This server keeps no database, so no task is set aside and none can be handed out again here. Whoever runs it sets DATABASE_URL."

// handOutAgain is POST /r/{owner}/{name}/tasks/hand-out-again, "Hand it out
// again" on a task set aside after too many review rounds (form field
// task, its reference such as "#12"; #316, docs/design/usage/README.md,
// "Per task"). Only a person signed in with GitHub on the pages, with write
// access asked fresh from GitHub, may press it (the pages' same-site check
// comes first, s.ui): no access key or agent can, and editing the task
// doesn't. A person's own connector session does the same through
// hand_out_again (#6458). handOutTask does the work, which says what
// changes; the next next_task hands it out.
func (s *Server) handOutAgain(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "" {
		http.Error(w, "Only a person on Mergepace's pages can hand a task out again: access keys, the server-wide access key and the connector can't. Open the repository's Today page and press Hand it out again.", http.StatusForbidden)
		return
	}
	repo, ok := s.pathRepo(w, r)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	if err := r.ParseForm(); err != nil {
		s.liveFail(w, r, repo, formTooLarge, http.StatusRequestEntityTooLarge)
		return
	}
	who, ok := s.personWith(w, r, repo, personAct{doing: "Handing a task out again", do: "hand a task out again"})
	if !ok {
		return
	}
	ref := strings.TrimSpace(r.PostFormValue("task"))
	if ref == "" || len(ref) > 200 {
		s.liveFail(w, r, repo, "Say which task to hand out again. Reload Today and press Hand it out again on the task.", http.StatusUnprocessableEntity)
		return
	}
	if err := s.handOutTask(r.Context(), repo, ref, who.Login, who.AccountID); err != nil {
		s.liveFail(w, r, repo, err.msg, err.code)
		return
	}
	if s.liveApply(w, r, repo, handedOutCards(ref)) {
		return
	}
	http.Redirect(w, r, workBackTo(r, repo), http.StatusSeeOther) // the Work board when pressed there
}

// keepsGiveBacks says whether this server keeps the claims given back per
// task, so a task can be set aside for them (#5114).
func (s *Server) keepsGiveBacks() bool { return s.Router != nil && s.Router.GiveBacks != nil }

// handedOutCards is the change a "Hand it out again" makes to the cards:
// task ref is no longer set aside, so its Stuck now row is gone.
func handedOutCards(ref string) func(*liveData) {
	return func(d *liveData) {
		d.afterChange(func(d *liveData) {
			d.Stuck = slices.DeleteFunc(slices.Clone(d.Stuck), func(l stuckLine) bool { return l.SetAside == ref })
			d.Queue = goesOn(d.Queue, []string{ref}, func(q route.Queued) bool {
				return q.WaitsFor == route.ReviewRoundsWaits || q.WaitsFor == route.GivenBackWaits
			})
		})
	}
}

// unlabelSetAside takes NeedsPersonLabel, which Mergepace added, off task's
// issue once a person handed it out again. A refusal is only logged: the
// task goes out either way.
func (s *Server) unlabelSetAside(ctx context.Context, repo, task string) {
	n := issueOf(task)
	if n == 0 || s.GitHub == nil {
		return
	}
	owner, name, _ := strings.Cut(repo, "/")
	if err := s.GitHub.RemoveIssueLabel(ctx, owner, name, n, NeedsPersonLabel); err != nil {
		s.Log.Warn("hand a task out again: couldn't take the needs-a-person label off", "repo", repo, "task", task, "err", err)
	}
}

// pullBlockCounts is how many tasks wait only for each pull request's files,
// by its number, from the queue's own view (no call to the code host).
// Pull requests that block nothing are left out.
func pullBlockCounts(blocks []route.PullBlock) map[int]int {
	var out map[int]int
	for _, b := range blocks {
		if len(b.Tasks) == 0 {
			continue
		}
		if out == nil {
			out = make(map[int]int, len(blocks))
		}
		out[b.PR] = len(b.Tasks)
	}
	return out
}

// BlocksText is what a pull request's card says about the tasks that wait
// for its files ("Blocks 5 tasks"), "" when none do. Free text from outside
// is never in it: only a number.
func (d liveData) BlocksText(pr int) string {
	switch n := d.PullBlocks[pr]; {
	case n <= 0:
		return ""
	case n == 1:
		return "Blocks 1 task"
	default:
		return fmt.Sprintf("Blocks %d tasks", n)
	}
}

// WorkingRows is Working now as shared rows: the task (or what an agent
// Mergepace started works on) and one short line; the agent's session name
// and its files are folded under Details.
func (d liveData) WorkingRows() []uiRow {
	var out []uiRow
	for _, w := range d.Working {
		line := w.Left
		if w.Quiet != "" {
			line = "○ " + w.Quiet
		}
		if w.Since != "" {
			line = "Started " + w.Since + " · " + line
		}
		detail := w.Agent
		if len(w.Paths) > 0 {
			detail += " · " + strings.Join(w.Paths, ", ")
		}
		out = append(out, uiRow{Title: todayline.TaskTitle(w.Title, w.Task), Href: whyTaskPath(d.Repo, w.Task), Line: w.Task + " · " + line, Details: []string{detail}})
	}
	for _, s := range d.Started {
		out = append(out, uiRow{Title: s.What, Href: s.URL, Line: s.When, Details: []string{s.Who}})
	}
	for _, t := range d.Status.Taken {
		by := t.HeldBy
		if t.Label {
			by = "the \"" + by + "\" label"
		}
		out = append(out, uiRow{Title: todayline.TaskTitle(t.Title, t.Task), Href: whyTaskPath(d.Repo, t.Task), Line: t.Task + " · taken by " + by})
	}
	return d.lookOnly(out)
}

// PullRows is Pull requests on their way as shared rows: title, one line
// of state and what comes next, and a pill for the tasks it holds back.
func (d liveData) PullRows() []uiRow {
	out := d.trainRows()
	for _, p := range d.Over.Pulls {
		line := p.State
		if p.Next != "" {
			line += ": " + p.Next
		}
		r := uiRow{Title: todayline.PullTitle(p.Title, p.Number), Href: whyPRPath(d.Repo, p.Number), Line: "#" + strconv.Itoa(p.Number) + " · " + line}
		if t := d.BlocksText(p.Number); t != "" {
			r.Pill = &uiPill{Text: t, Tone: toneWarn}
		}
		if p.NextHref != "" {
			r.Action = &uiAction{Label: p.NextLinkText, Href: p.NextHref}
		}
		d.markInTrain(&r, p.Number)
		out = append(out, r)
	}
	return d.lookOnly(out)
}

// QueueRows is Up next as shared rows: the task and one line (ready, or
// what it waits for), and the files suggested for it; its source, files and
// size are folded under Details.
func (d liveData) QueueRows() []uiRow {
	var out []uiRow
	for i, t := range d.Queue {
		line := "Ready"
		if t.WaitsFor != "" {
			line = d.WaitText(t.WaitsFor)
		}
		if d.OverLimit(i) {
			line += " · " + strings.TrimSpace(d.LimitText(i))
		}
		r := uiRow{Title: todayline.TaskTitle(t.Title, t.Ref), Href: whyTaskPath(d.Repo, t.Ref), Line: t.Ref + " · " + line, Include: seenInclude}
		if t.Urgent() {
			r.Pill = &uiPill{Text: "Urgent", Tone: toneWarn}
		}
		if t.PathsNeedLook {
			r.Pill = &uiPill{Text: "Paths need a look", Tone: toneWarn}
		}
		if r.Pill == nil && d.OverLimit(i) {
			r.Pill = &uiPill{Text: "Over the size limit", Tone: toneWarn}
		}
		if files := d.TaskFiles(i); files != "" {
			r.Details = []string{"Files: " + files, d.TaskSourceName(i), d.EstimateText(i)}
		} else {
			r.Details = []string{d.TaskSourceName(i), d.EstimateText(i)}
		}
		if p := d.TaskProblems(i); len(p) > 0 {
			r.Note = p[0]
		}
		if sf := d.SuggestedFiles(i); len(sf) > 0 {
			// On the row itself, not under Details: nobody should press Use
			// these without seeing which files (#632).
			r.Extra = template.HTML(`<span class="ui-row-line">` + template.HTMLEscapeString(d.suggestedLine(i)) + `</span>`)
			if d.UseFilesShown(i) {
				fields := []uiField{{Name: "task", Value: t.Ref}}
				for _, f := range sf {
					fields = append(fields, uiField{Name: "file", Value: f})
				}
				r.Action = &uiAction{Label: "Use these", Post: d.UseFilesAction(), Fields: fields, Target: "#live", Swap: "innerHTML"}
				r.Also = d.skipFilesAction(i)
			}
		}
		if r.Action == nil {
			if u := d.TaskLink(i); u != "" && d.OverLimit(i) {
				r.Action = &uiAction{Label: "Split it", Href: u}
			}
		}
		out = append(out, r)
	}
	return d.lookOnly(out)
}
