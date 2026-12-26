package web

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/apperrors"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/match"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/notify"
	opcase "github.com/mergepace/mergepace/internal/operator"
	"github.com/mergepace/mergepace/internal/orglimits"
	"github.com/mergepace/mergepace/internal/recovery"
	"github.com/mergepace/mergepace/internal/repoprompt"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/weakspot"
	"github.com/mergepace/mergepace/internal/weakspot/keep"
	"github.com/mergepace/mergepace/internal/web/admin"
	"github.com/mergepace/mergepace/internal/web/operator"
)

// The server admin page, /admin/workspaces, lives in internal/web/admin (#6369): it
// takes adminDeps instead of the Server, and this file is the one place
// that gives it what it needs. The template stays embedded here
// (renderAdmin). Only whoever runs the server opens it (serverAdmin, in
// admin.go); everyone else gets 404.

// OrgListStore lists the organizations using this server; store.DB is
// the PostgreSQL one.
//
// It is spelled out here, not an alias of admin.ListStore, because
// cmd/mergepace's storeparts test reads the methods of each part web looks
// for on Launch.Store from this package's own interface declarations.
type OrgListStore interface {
	AgentsByOrg(ctx context.Context, orgs []string, now time.Time) (map[string]int, error)
	OrgsPage(ctx context.Context, after string, limit int) ([]store.OrgRow, bool, error)
	NewOrgsOn(ctx context.Context, now time.Time) (int, error)
}

var _ admin.ListStore = OrgListStore(nil)

// orgListStore is the database that lists organizations, or nil without
// one.
func (s *Server) orgListStore() OrgListStore {
	if s.Launch.Store != nil {
		if o, ok := s.Launch.Store.(OrgListStore); ok {
			return o
		}
	}
	return nil
}

// registerAdmin adds /admin/workspaces and /admin/remove, and the
// operator's routes (operatorpage.go).
func (s *Server) registerAdmin(mux *http.ServeMux) {
	registerOperator(s, mux)
	admin.Register(mux, admin.Deps{
		IsAdmin: s.serverAdmin,
		Login:   func(r *http.Request) string { l, _ := s.userID(r); return l },
		Now:     func() time.Time { return s.Now() },
		Log:     s.Log,
		List:    func() admin.ListStore { return s.orgListStore() },
		Deletes: func() admin.DeleteStore { return adminDeletes(s) },
		Use:     func() admin.UseReader { return adminUse(s) },
		Owners: func() admin.OwnerReader {
			if o := s.repoOwners(); o != nil {
				return o
			}
			return nil
		},
		Caps: func() orglimits.Limits { return s.orgCaps() },
		Off: func() []admin.Off {
			var out []admin.Off
			for _, f := range s.featuresOff() {
				out = append(out, admin.Off{Name: f.Name, Why: f.Why})
			}
			return out
		},
		Host:        func() string { return adminHost(s) },
		KickDeletes: s.kickOrgDeletes,
		SignedInAt:  func(r *http.Request) time.Time { return operatorSignedIn(s, r) },
		SignInAgain: operatorSignInAgain,
		Acts: func() admin.ActLog {
			if o := operatorStoreOf(s.Launch.Store); o != nil {
				return o
			}
			return nil
		},
		IsHX:   isHX,
		Render: s.renderAdmin,
		Wrap:   s.ui,
	})
}

// operatorSignedIn is when the session on r signed in, zero without
// sign-in or a session.
func operatorSignedIn(s *Server, r *http.Request) time.Time {
	if s.Auth == nil {
		return time.Time{}
	}
	at, _, _ := s.Auth.SignedIn(r)
	return at
}

// operatorSignInAgain is a new sign-in with GitHub, the one a server's
// operators are listed by, coming back to back.
func operatorSignInAgain(back string) string {
	return "/login/github?next=" + url.QueryEscape(back)
}

// adminUse, adminDeletes and adminHost give the admin and operator pages
// what they read, each nil (or "") when this server has none.
func adminUse(s *Server) admin.UseReader {
	if u := s.orgUseReader(); u != nil {
		return u
	}
	return nil
}

func adminDeletes(s *Server) admin.DeleteStore {
	if d := s.orgDeleteStore(); d != nil {
		return d
	}
	return nil
}

func adminHost(s *Server) string {
	if s.GitHub == nil {
		return ""
	}
	return s.GitHub.Host()
}

func (s *Server) renderAdmin(w http.ResponseWriter, r *http.Request, v *admin.View) {
	w.Header().Set("Cache-Control", "no-store")
	d := s.page(r, pageData{Title: "Workspaces on this server", AdminPage: v})
	if s.renderHX(w, r, "admin", "adminblock", d) {
		return
	}
	s.render(w, "admin", "layout.html", d)
}

// The operator's pages on the server admin area (/admin, /admin/case/{id},
// /admin/log) live in internal/web/operator, as the workspaces list lives
// in internal/web/admin: this file gives them what they need.

// OperatorStore is the database that keeps the operator's cases and log, or
// is none here.
//
// It is spelled out here, not an alias of operator.Store, because
// cmd/mergepace's storeparts test reads the methods of each part web looks
// for on Launch.Store from this package's own interface declarations.
type OperatorStore interface {
	OperatorCases(ctx context.Context, open bool, before int64, limit int) ([]store.OperatorCase, error)
	OperatorCaseOf(ctx context.Context, id int64) (store.OperatorCase, bool, error)
	CloseOperatorCase(ctx context.Context, id int64, by, why string, now time.Time) (bool, error)
	LogOperatorAct(ctx context.Context, act store.OperatorAct) (int64, error)
	OperatorLog(ctx context.Context, before int64, limit int) ([]store.OperatorAct, error)
	OperatorRepoOrder(ctx context.Context, owner string) ([]string, error)
	OperatorOpenCount(ctx context.Context, person int64) (int, error)
	OperatorRuns(ctx context.Context, person int64) ([]string, error)
	ReportOfCase(ctx context.Context, caseID int64) (store.SavedReport, bool, error)
	ReportTurns(ctx context.Context, cases []int64) (map[int64]opcase.Turn, error)
	AddReportMessage(ctx context.Context, m store.NewReportMessage) (int64, error)
	SaveOperatorCaseTask(ctx context.Context, caseID int64, issue int, at time.Time) error
	OperatorCaseTask(ctx context.Context, caseID int64) (int, error)
	OperatorCaseAct(ctx context.Context, caseID int64, what string) (store.OperatorAct, bool, error)
	ClaimEventOnce(ctx context.Context, repo, key string, now time.Time) (bool, error)
	ForgetEventOnce(ctx context.Context, repo, key string) error
	WeakDays(ctx context.Context, who store.WeakWho, from, to, now time.Time) ([]weakspot.Day, error)
	WeakSpots(ctx context.Context, since time.Time) ([]weakspot.Watch, error)
	OpenWeakSpot(ctx context.Context, w weakspot.Watch) (bool, error)
}

var _ operator.Store = OperatorStore(nil)

// operatorStoreOf is the operator's database, or nil without one.
func operatorStoreOf(db any) OperatorStore {
	o, _ := db.(OperatorStore)
	return o
}

// operatorCountWait bounds the read of the open cases the bar shows.
const operatorCountWait = time.Second

// operatorOpen is the number of open cases person has to look at (not stuck
// work in a workspace they run), for the bar's "Operator" link:
// 0 for anyone who doesn't run the server, without a database, or when it
// can't be read just now (the link then shows no number).
func operatorOpen(ctx context.Context, db any, admin bool, person int64) int {
	o := operatorStoreOf(db)
	if !admin || o == nil {
		return 0
	}
	ctx, cancel := context.WithTimeout(ctx, pageWait(operatorCountWait))
	defer cancel()
	n, err := o.OperatorOpenCount(ctx, person)
	if err != nil {
		return 0
	}
	return n
}

// registerOperator adds the operator's routes.
func registerOperator(s *Server, mux *http.ServeMux) {
	tasks := operatorTasks(s, os.Getenv)
	operator.Register(mux, operator.Deps{
		IsAdmin: s.serverAdmin,
		Login:   func(r *http.Request) string { l, _ := s.userID(r); return l },
		Person:  func(r *http.Request) int64 { _, id := s.userID(r); return id },
		Now:     func() time.Time { return s.Now() },
		Log:     s.Log,
		Store: func() operator.Store {
			if o := operatorStoreOf(s.Launch.Store); o != nil {
				return o
			}
			return nil
		},
		Use:     func() admin.UseReader { return adminUse(s) },
		Caps:    func() orglimits.Limits { return s.orgCaps() },
		Deletes: func() admin.DeleteStore { return adminDeletes(s) },
		Host:    func() string { return adminHost(s) },
		Mode: func(ctx context.Context, repo string, fresh bool) (recovery.Mode, error) {
			return operatorMode(ctx, s, repo, fresh)
		},
		Wake: func(ctx context.Context, repo string) { s.kickAfter(ctx, repo, 0) },
		SignOut: func(ctx context.Context, p store.OperatorPersonDetail) error {
			return operatorSignOut(ctx, s, p)
		},
		DeleteAccount: func(ctx context.Context, p store.OperatorPersonDetail) string {
			return operatorDeleteAccount(ctx, s, p)
		},
		SignedInAt:  func(r *http.Request) time.Time { return operatorSignedIn(s, r) },
		SignInAgain: operatorSignInAgain,
		Answered: func(ctx context.Context, person, caseID, msg int64) error {
			return reportAnswered(ctx, s, person, caseID, msg)
		},
		Tasks: func() *operator.Tasks {
			if _, ok := s.StatusIssues.(operatorIssues); !ok || tasks == nil {
				return nil
			}
			return tasks
		},
		Weak: func() operator.Weak {
			return operator.Weak{Who: WeakWho(s.Config), Tasks: s.Config.WeakSpots.Tasks, To: WeakTasks(s, os.Getenv)}
		},
		IsHX:   isHX,
		Render: func(w http.ResponseWriter, r *http.Request, v *operator.View) { renderOperator(s, w, r, v) },
		Wrap:   s.ui,
	})
}

// operatorIssues opens an issue: the status issue writer does, once the
// GitHub App is set up.
type operatorIssues interface {
	OpenIssue(ctx context.Context, owner, name, title, body string, labels []string) (int, error)
}

// ProblemsRepo is operator.ProblemsRepoEnv as getenv has it: repo is ""
// when it isn't set (set false) or isn't a repository as owner/name (set
// true).
func ProblemsRepo(getenv func(string) string) (repo string, set bool) {
	repo = strings.TrimSpace(getenv(operator.ProblemsRepoEnv))
	if repo == "" {
		return "", false
	}
	if owner, name, ok := strings.Cut(repo, "/"); !ok || !github.ValidRepo(owner, name) {
		return "", true
	}
	return repo, true
}

// operatorTasks is where Make it a Mergepace task opens its issues: the
// repository of operator.ProblemsRepoEnv, read from getenv, with the
// labels of the server's own error issues; nil when it isn't set or isn't
// a repository. It reads the server's issue writer, task texts and
// repository reads when it is used, since they are set after the routes.
func operatorTasks(s *Server, getenv func(string) string) *operator.Tasks {
	repo, _ := ProblemsRepo(getenv)
	if repo == "" {
		return nil
	}
	owner, name, _ := strings.Cut(repo, "/")
	return &operator.Tasks{
		Repo: repo,
		Open: func(ctx context.Context, title, body string) (int, error) {
			w, ok := s.StatusIssues.(operatorIssues)
			if !ok {
				return 0, errors.New("operator: no GitHub App to open issues with")
			}
			return w.OpenIssue(ctx, owner, name, title, body, opcase.TaskLabels(s.Config.Tasks.Label))
		},
		Approve: func(ctx context.Context, n int, body, by string) error {
			if s.Router == nil || s.Router.TaskTexts == nil {
				return nil
			}
			return s.Router.TaskTexts.ApproveTaskText(ctx, repo, "#"+strconv.Itoa(n), route.TextKey(body), by, s.Now(), time.Time{})
		},
		Public: func(ctx context.Context) (bool, error) {
			if s.RepoPublic == nil {
				return true, nil // can't be read: it counts as public
			}
			return s.RepoPublic(ctx, repo)
		},
		URL: func(n int) string { return issueURL(linksOf(s), repo, n) },
		Go:  func(name string, f func()) { s.goBackground(name, f) },
	}
}

// WeakWho is whose work the server's file c says to count weak spots in
// (docs/design/weakspots, "Settings").
func WeakWho(c config.Config) store.WeakWho {
	return store.WeakWho{Own: c.WeakSpots.Own, Everyone: c.WeakSpots.Everyone}
}

// WeakTasks is where the tasks of weak spots go: the repository of
// operator.ProblemsRepoEnv, through the issue writer of the server's own
// errors; nil when it isn't set or no GitHub App can write there.
func WeakTasks(s *Server, getenv func(string) string) *keep.Tasks {
	repo, _ := ProblemsRepo(getenv)
	host, ok := s.StatusIssues.(apperrors.IssueHost)
	if repo == "" || !ok {
		return nil
	}
	t := &keep.Tasks{Repo: repo, Host: host, Label: s.Config.Tasks.Label}
	if s.GitHub != nil {
		t.Labels = s.GitHub
	}
	t.Approve = func(ctx context.Context, repo string, n int, body string) error {
		if s.Router == nil || s.Router.TaskTexts == nil {
			return errors.New("weak spots: there is nowhere to keep the issue's text")
		}
		return s.Router.TaskTexts.ApproveTaskText(ctx, repo, "#"+strconv.Itoa(n), route.TextKey(body), route.OwnTaskText, s.Now(), time.Time{})
	}
	return t
}

// WeakLook is one look at repo's settings and shape for weak spots, from
// what this server keeps: it reads nothing more from the code host.
func WeakLook(ctx context.Context, s *Server, repo string) (keep.Settings, error) {
	var out keep.Settings
	cfg, err := s.savedInForce(ctx, repo)
	if err != nil {
		return out, err
	}
	out.Shape = weakspot.Shape{Settings: true, Queue: cfg.Merge.Queue != "" && cfg.Merge.Queue != mergerule.QueueOff, Host: hostName}
	if t, ok := s.trees().Cached(repo); ok && t != nil {
		f := repoprompt.FactsOf(t.Files, nil)
		out.Shape.Files, out.Shape.Tests = len(t.Files), f.Tests != "" || slices.ContainsFunc(t.Files, match.IsTestFile)
		if len(f.Languages) > 0 {
			out.Shape.Language = f.Languages[0].Name
		}
	}
	lv, err := s.readLevels(ctx, repo, s.readRepoID(ctx, repo))
	if err != nil || lv == nil {
		return out, err
	}
	out.Moved = map[string]string{}
	for name, way := range levels.Moves(s.Config, lv.eff) {
		out.Moved[string(name)] = way
	}
	differ, compared := levels.NoEffect(lv.eff, cfg)
	for _, name := range differ {
		out.Differ = append(out.Differ, string(name))
	}
	for _, name := range compared {
		out.Compared = append(out.Compared, string(name))
	}
	return out, nil
}

// WeakDaysStore is where the counts of weak spots are read (store.DB).
type WeakDaysStore interface {
	WeakDays(ctx context.Context, who store.WeakWho, from, to, now time.Time) ([]weakspot.Day, error)
}

// weakList is the weak spots an improver start on the server's own
// repository gets, once a week ("Problems no rule expects"): the first
// improver start of a UTC week, however often it asks. Any other start,
// and one on any other repository, gets none.
func weakList(ctx context.Context, s *Server, st launcher.Start, problemsRepo string) []weakspot.Item {
	who := WeakWho(s.Config)
	db, _ := s.Launch.Store.(WeakDaysStore)
	if who.None() || db == nil || problemsRepo == "" || !strings.EqualFold(st.Repo, problemsRepo) {
		return nil
	}
	today := weakspot.Today(st.At)
	monday := today.AddDate(0, 0, -(int(today.Weekday())+6)%7)
	starts, err := s.Launch.Store.RecentStarts(ctx, st.Repo, monday)
	if err != nil || slices.ContainsFunc(starts, func(x launcher.Start) bool {
		return x.Role == launcher.RoleImprover && !strings.EqualFold(x.ID, st.ID) && x.At.Before(st.At)
	}) {
		return nil
	}
	days, err := db.WeakDays(ctx, who, today.AddDate(0, 0, -weakspot.Window), today, st.At)
	if err != nil {
		s.Log.Warn("improver: couldn't read the weak spots for its start", "err", err)
		return nil
	}
	return weakspot.List(weakspot.Decide(days, st.At))
}

// reportAnswered tells the sender of the report on case caseID, in the
// app, that Mergepace's team answered it (message msg): once per message,
// however many server copies tell it. Nothing without notifications. The
// answer's email (#864) goes behind it, so a slow or failed one never
// holds up or loses the answer.
func reportAnswered(ctx context.Context, s *Server, person, caseID, msg int64) error {
	if s.Notify == nil || person <= 0 {
		return nil
	}
	base := ""
	if s.Auth != nil {
		base = s.Auth.PublicURL()
	}
	d := notify.ReportAnswerDraft(caseID, msg, base)
	_, err := notify.DeliverToOperators(ctx, s.Notify, d, []int64{person}, 1, s.Now())
	bg := context.WithoutCancel(ctx)
	s.goBackground("report answer email", func() { emailReportAnswer(bg, s, person, caseID, msg, d.Link) })
	return err
}

// operatorMode is repo's recovery mode from its saved settings, read fresh
// first when fresh: another server copy may have changed it.
func operatorMode(ctx context.Context, s *Server, repo string, fresh bool) (recovery.Mode, error) {
	if fresh && s.Settings != nil {
		s.Settings.ReadFresh(repo)
	}
	cfg, err := s.repoConfigSaved(ctx, repo)
	if err != nil {
		return "", err
	}
	return recovery.ParseMode(cfg.RecoveryMode()), nil
}

func renderOperator(s *Server, w http.ResponseWriter, r *http.Request, v *operator.View) {
	w.Header().Set("Cache-Control", "no-store")
	d := s.page(r, pageData{Title: "Operator", OperatorPage: v})
	if s.renderHX(w, r, "operator", "operatorblock", d) {
		return
	}
	s.render(w, "operator", "layout.html", d)
}
