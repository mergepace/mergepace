package github

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/setupcheck"
)

var setupNow = time.Date(2026, 11, 1, 15, 0, 0, 0, time.UTC)

type listApp []string

func (a listApp) InstalledRepos(context.Context) ([]string, error) { return a, nil }

type fakeHook struct {
	last   time.Time
	failed int
	err    error
	repoID int64
}

func (h *fakeHook) Health(_ context.Context, repoID int64, _ time.Time) (time.Time, int, error) {
	h.repoID = repoID
	return h.last, h.failed, h.err
}

// setupGitHub answers like GitHub for acme/app; override replaces the
// answer for a path. It counts the requests.
func setupGitHub(t *testing.T, override map[string]http.HandlerFunc) (*Client, func() int) {
	t.Helper()
	var mu sync.Mutex
	n := 0
	answers := map[string]string{
		"/repos/acme/app":                       `{"id":42,"full_name":"acme/app","default_branch":"trunk"}`,
		"/repos/acme/app/pulls":                 `[{"number":3,"head":{"sha":"s3"}},{"number":2,"head":{"sha":"s2"}},{"number":1,"head":{"sha":"s1"}}]`,
		"/repos/acme/app/commits/s3/check-runs": `{"check_runs":[{"name":"test","app":{"id":5}},{"name":"Mergepace","app":{"id":99}}]}`,
		"/repos/acme/app/commits/s2/check-runs": `{"check_runs":[{"name":"Mergepace","app":{"id":99}}]}`,
		"/repos/acme/app/commits/s1/check-runs": `{"check_runs":[{"name":"Mergepace","app":{"id":7}}]}`,
		"/repos/acme/app/commits/s3/status":     `{"statuses":[{"context":"test"},{"context":"ci/lint"}]}`,
		"/repos/acme/app/commits/s2/status":     `{"statuses":[{"context":"ci/jenkins"}]}`,
		"/repos/acme/app/commits/s1/status":     `{"statuses":[]}`,
		"/repos/acme/app/pulls/3":               `{"number":3,"mergeable":false}`,
		"/repos/acme/app/pulls/2":               `{"number":2,"mergeable":true}`,
		"/repos/acme/app/pulls/1":               `{"number":1,"mergeable":null}`,
		"/repos/acme/app/dependabot/alerts":     `[{"number":1},{"number":2}]`,
		"/repos/acme/app/labels/agent-ready":    `{"name":"agent-ready"}`,
		"/repos/acme/app/issues":                `[{"number":10},{"number":11},{"number":12,"pull_request":{"url":"x"}}]`,
		"/repos/acme/app/rules/branches/trunk":  `[]`,
		"/repos/acme/app/branches/trunk":        `{"name":"trunk","protected":false}`,
		"/repos/acme/app/rulesets":              `[]`,
	}
	srv := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		n++
		mu.Unlock()
		if h, ok := override[r.URL.Path]; ok {
			h(w, r)
			return
		}
		switch r.URL.Path {
		case "/repos/acme/app/pulls":
			switch q := r.URL.Query(); {
			case q.Get("state") == "open" && q.Get("per_page") == "31" && q.Get("direction") == "desc": // readConflicts
			case q.Get("state") != "all" || q.Get("per_page") != "10" || q.Get("direction") != "desc":
				t.Errorf("pulls asked as %s", r.URL.RawQuery)
			}
		case "/repos/acme/app/issues":
			if q := r.URL.Query(); q.Get("labels") != "agent-ready" || q.Get("state") != "open" {
				t.Errorf("issues asked as %s", r.URL.RawQuery)
			}
		}
		if body, ok := answers[r.URL.Path]; ok {
			io.WriteString(w, body)
			return
		}
		http.NotFound(w, r) // e.g. no classic branch protection
	}))
	return &Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv)}, func() int { mu.Lock(); defer mu.Unlock(); return n }
}

func newFacts() setupcheck.Facts {
	return setupcheck.Facts{Now: setupNow, TaskLabel: "agent-ready", CheckName: "Mergepace"}
}

func TestSetupReaderReadsEveryFact(t *testing.T) {
	c, count := setupGitHub(t, nil)
	hook := &fakeHook{last: setupNow.Add(-4 * time.Minute)}
	r := &SetupReader{Client: c, App: listApp{"acme/app"}, Hook: hook, AppID: 99}
	f := newFacts()
	if err := r.Read(context.Background(), "Acme/App", &f); err != nil {
		t.Fatal(err)
	}
	if f.Installed != setupcheck.Yes || f.Branch != "trunk" {
		t.Errorf("installed %v, branch %q", f.Installed, f.Branch)
	}
	if !f.PullsRead || len(f.Pulls) != 3 {
		t.Fatalf("pulls %v %+v", f.PullsRead, f.Pulls)
	}
	// Mergepace's own check is left out; one with its name from another
	// app counts as a test. Commit statuses count as checks: both kinds
	// (s3, the same name once), statuses only (s2), check runs only (s1).
	if got := fmt.Sprint(f.Pulls[0].Checks, f.Pulls[1].Checks, f.Pulls[2].Checks); got != "[test ci/lint] [ci/jenkins] [Mergepace]" {
		t.Errorf("checks per pull %s", got)
	}
	if f.CanPostCheck != setupcheck.Yes {
		t.Errorf("CanPostCheck %v: Mergepace's check was seen", f.CanPostCheck)
	}
	if f.Alerts != setupcheck.Yes || f.OpenAlerts != 2 || f.AlertSource != "Dependabot" {
		t.Errorf("alerts %v %d %q", f.Alerts, f.OpenAlerts, f.AlertSource)
	}
	if f.LabelExists != setupcheck.Yes || f.Labelled != setupcheck.Count(2) {
		t.Errorf("label %v %+v", f.LabelExists, f.Labelled)
	}
	if !f.LastEvent.Equal(hook.last) || f.FailedToday != setupcheck.Count(0) || hook.repoID != 42 {
		t.Errorf("hook: last %v, failed %+v, repo ID %d", f.LastEvent, f.FailedToday, hook.repoID)
	}
	if f.Require != setupcheck.RequireReady {
		t.Errorf("require %q", f.Require)
	}
	if n := count(); n > 21 {
		t.Errorf("%d requests for one repository, want at most 21", n)
	}
	for _, row := range setupcheck.Rows(f) {
		if row.State == setupcheck.Unknown && row.Key != setupcheck.KeyAgent && row.Key != setupcheck.KeyRestart && row.Key != setupcheck.KeyUsageReport {
			t.Errorf("%s row is unknown", row.Key)
		}
	}
}

func TestSetupReaderUnreadableFactIsUnknown(t *testing.T) {
	c, _ := setupGitHub(t, map[string]http.HandlerFunc{
		"/repos/acme/app/dependabot/alerts": func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "boom", http.StatusBadGateway)
		},
		"/repos/acme/app/commits/s2/check-runs": func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "boom", http.StatusInternalServerError)
		},
	})
	hook := &fakeHook{err: errors.New("403")}
	r := &SetupReader{Client: c, App: listApp{"acme/app"}, Hook: hook, AppID: 99}
	f := newFacts()
	err := r.Read(context.Background(), "acme/app", &f)
	if err == nil || !strings.Contains(err.Error(), "alerts") || !strings.Contains(err.Error(), "pull requests") || !strings.Contains(err.Error(), "webhook") {
		t.Fatalf("err = %v, want it to name what couldn't be read", err)
	}
	rows := map[string]setupcheck.Row{}
	for _, row := range setupcheck.Rows(f) {
		rows[row.Key] = row
	}
	for _, k := range []string{setupcheck.KeyTests, setupcheck.KeyAlerts, setupcheck.KeyEvents} {
		if rows[k].State != setupcheck.Unknown {
			t.Errorf("%s row %s, want unknown", k, rows[k].State)
		}
	}
	// The others were still read.
	for _, k := range []string{setupcheck.KeyInstalled, setupcheck.KeyTaskLabel} {
		if rows[k].State != setupcheck.Done {
			t.Errorf("%s row %s, want done", k, rows[k].State)
		}
	}
	if f.Require != setupcheck.RequireReady {
		t.Errorf("require %q", f.Require)
	}
}

// #2340: the question label is read with the Setup checks: there,
// missing, couldn't be read (not known, never there, and the error names
// it), with one more request, and none when it is the task label.
func TestSetupReaderQuestionLabel(t *testing.T) {
	t.Parallel()

	plain := func() int {
		c, count := setupGitHub(t, nil)
		f := newFacts()
		if err := (&SetupReader{Client: c, App: listApp{"acme/app"}, AppID: 99}).Read(context.Background(), "acme/app", &f); err != nil {
			t.Fatal(err)
		}
		return count()
	}()
	for _, c := range []struct {
		name   string
		label  string
		answer http.HandlerFunc
		want   setupcheck.Check
		more   int  // requests over a check without a question label
		failed bool // the label's read fails and is retried: at least one request
	}{
		{"there", "needs-answer", func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, `{"name":"needs-answer"}`) }, setupcheck.Yes, 1, false},
		{"missing", "needs-answer", func(w http.ResponseWriter, r *http.Request) { http.NotFound(w, r) }, setupcheck.No, 1, false},
		{"couldn't be read", "needs-answer", func(w http.ResponseWriter, r *http.Request) { http.Error(w, "boom", http.StatusBadGateway) }, setupcheck.NotRead, 1, true},
		{"same as the task label", "Agent-Ready", nil, setupcheck.Yes, 0, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			override := map[string]http.HandlerFunc{}
			if c.answer != nil {
				override["/repos/acme/app/labels/"+c.label] = c.answer
			}
			client, count := setupGitHub(t, override)
			r := &SetupReader{Client: client, App: listApp{"acme/app"}, AppID: 99}
			f := newFacts()
			f.QuestionLabel = c.label
			err := r.Read(context.Background(), "acme/app", &f)
			if fails := c.want == setupcheck.NotRead; fails != (err != nil) || (err != nil && !strings.Contains(err.Error(), "question label")) {
				t.Fatalf("err = %v", err)
			}
			if f.QuestionExists != c.want {
				t.Errorf("question label %v, want %v", f.QuestionExists, c.want)
			}
			// A failing read is retried, so its requests vary: only that it was read.
			if got := count(); (!c.failed && got != plain+c.more) || got < plain+c.more {
				t.Errorf("%d requests, want %d", got, plain+c.more)
			}
		})
	}
}

func TestSetupReaderOffAndMissing(t *testing.T) {
	c, _ := setupGitHub(t, map[string]http.HandlerFunc{
		"/repos/acme/app/dependabot/alerts": func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, `{"message":"Dependabot alerts are disabled for this repository."}`, http.StatusForbidden)
		},
		"/repos/acme/app/labels/agent-ready": func(w http.ResponseWriter, r *http.Request) { http.NotFound(w, r) },
		"/repos/acme/app/issues": func(w http.ResponseWriter, r *http.Request) {
			t.Error("issues read for a label that doesn't exist")
		},
		"/repos/acme/app/rules/branches/trunk": func(w http.ResponseWriter, r *http.Request) {
			io.WriteString(w, `[{"type":"required_status_checks","parameters":{"required_status_checks":[{"context":"Mergepace","integration_id":99}]}}]`)
		},
	})
	r := &SetupReader{Client: c, App: listApp{"acme/app"}, AppID: 99}
	f := newFacts()
	f.CanPostCheck = setupcheck.No // Mergepace's last post was refused: that stands
	if err := r.Read(context.Background(), "acme/app", &f); err != nil {
		t.Fatal(err)
	}
	if f.Alerts != setupcheck.No || f.LabelExists != setupcheck.No || f.Labelled != setupcheck.Count(0) || f.Require != setupcheck.Required {
		t.Fatalf("alerts %v, label %v %+v, require %q", f.Alerts, f.LabelExists, f.Labelled, f.Require)
	}
	if f.CanPostCheck != setupcheck.No {
		t.Fatalf("CanPostCheck %v: a refused post must not be overwritten", f.CanPostCheck)
	}
	if f.FailedToday.Read {
		t.Fatal("no hook reader, yet the failures count as read")
	}
}

// Once the check is required, who may get around Mergepace's own rule is
// read: nobody (No), someone (Yes); no rule of its own leaves it unread.
func TestSetupReaderAdminBypass(t *testing.T) {
	for name, c := range map[string]struct {
		list, ruleset string
		want          setupcheck.Check
	}{
		"nobody":  {`[{"id":5,"name":"Mergepace","source_type":"Repository"}]`, `{"bypass_actors":[]}`, setupcheck.No},
		"admins":  {`[{"id":5,"name":"Mergepace","source_type":"Repository"}]`, `{"bypass_actors":[{"actor_id":5,"actor_type":"RepositoryRole","bypass_mode":"pull_request"}]}`, setupcheck.Yes},
		"hidden":  {`[{"id":5,"name":"Mergepace","source_type":"Repository"}]`, `{}`, setupcheck.NotRead},
		"not own": {`[{"id":6,"name":"Mergepace","source_type":"Organization"}]`, `{}`, setupcheck.NotRead},
	} {
		c := c
		cl, _ := setupGitHub(t, map[string]http.HandlerFunc{
			"/repos/acme/app/rules/branches/trunk": func(w http.ResponseWriter, r *http.Request) {
				io.WriteString(w, `[{"type":"required_status_checks","parameters":{"required_status_checks":[{"context":"Mergepace","integration_id":99}]}}]`)
			},
			"/repos/acme/app/rulesets":   func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, c.list) },
			"/repos/acme/app/rulesets/5": func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, c.ruleset) },
		})
		r := &SetupReader{Client: cl, App: listApp{"acme/app"}, Hook: &fakeHook{}, AppID: 99}
		f := newFacts()
		if err := r.Read(context.Background(), "acme/app", &f); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if f.Require != setupcheck.Required || f.AdminBypass != c.want {
			t.Errorf("%s: require %q, bypass %v, want %v", name, f.Require, f.AdminBypass, c.want)
		}
	}
}

// With no update about the repository, whether any arrives at all is read from
// the same list (#1771).
func TestSetupReaderHookReachesForOthers(t *testing.T) {
	t.Parallel()
	c, _ := setupGitHub(t, nil)
	hook := &othersHook{last: setupNow.Add(-time.Minute)}
	r := &SetupReader{Client: c, App: listApp{"acme/app"}, Hook: hook, AppID: 99}
	f := newFacts()
	if err := r.Read(context.Background(), "acme/app", &f); err != nil {
		t.Fatal(err)
	}
	if !f.LastEvent.IsZero() || !f.Reached.Equal(hook.last) {
		t.Errorf("last %v, reached %v", f.LastEvent, f.Reached)
	}
}

// othersHook delivered updates about other repositories only.
type othersHook struct{ last time.Time }

func (h *othersHook) Health(_ context.Context, repoID int64, _ time.Time) (time.Time, int, error) {
	if repoID != 0 {
		return time.Time{}, 0, nil
	}
	return h.last, 0, nil
}

func TestSetupReaderPlanAndNotInstalled(t *testing.T) {
	c, count := setupGitHub(t, map[string]http.HandlerFunc{
		"/repos/acme/app/rules/branches/trunk": func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, `{"message":"Upgrade to GitHub Pro or make this repository public to enable this feature."}`, http.StatusForbidden)
		},
	})
	r := &SetupReader{Client: c, App: listApp{"acme/app"}, AppID: 99}
	f := newFacts()
	r.Read(context.Background(), "acme/app", &f)
	if f.Require != setupcheck.RequirePlan {
		t.Fatalf("require %q, want plan", f.Require)
	}

	before := count()
	r.App = listApp{"acme/other"}
	f = newFacts()
	if err := r.Read(context.Background(), "acme/app", &f); err != nil {
		t.Fatal(err)
	}
	if f.Installed != setupcheck.No || count() != before {
		t.Fatalf("installed %v after %d requests, want No and none", f.Installed, count()-before)
	}
}

// Without Commit statuses (read), the check runs still make the tests row.
func TestSetupReaderStatusesRefused(t *testing.T) {
	c, _ := setupGitHub(t, map[string]http.HandlerFunc{
		"/repos/acme/app/commits/s3/status": func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "Resource not accessible by integration", http.StatusForbidden)
		},
	})
	r := &SetupReader{Client: c, App: listApp{"acme/app"}, Hook: &fakeHook{}, AppID: 99}
	f := newFacts()
	if err := r.Read(context.Background(), "Acme/App", &f); err != nil {
		t.Fatal(err)
	}
	if !f.PullsRead || len(f.Pulls) != 3 {
		t.Fatalf("pulls %v %+v", f.PullsRead, f.Pulls)
	}
	if got := fmt.Sprint(f.Pulls[0].Checks); got != "[test]" {
		t.Errorf("checks %s, want the check run only", got)
	}
}

// conflictsFacts reads only the conflicts count from a fake GitHub whose
// open pull requests are given by number: mergeable "true", "false", "null",
// or "boom" for a read that fails.
func conflictsFacts(t *testing.T, open []int, state func(n int) string) (setupcheck.Facts, error) {
	t.Helper()
	pulls := make([]string, len(open))
	for i, n := range open {
		pulls[i] = fmt.Sprintf(`{"number":%d}`, n)
	}
	overrides := map[string]http.HandlerFunc{
		"/repos/acme/app/pulls": func(w http.ResponseWriter, r *http.Request) {
			if q := r.URL.Query(); q.Get("state") != "open" || q.Get("direction") != "desc" || q.Get("sort") != "created" {
				t.Errorf("pulls asked as %s", r.URL.RawQuery)
			}
			io.WriteString(w, "["+strings.Join(pulls, ",")+"]")
		},
	}
	for _, n := range open {
		overrides[fmt.Sprintf("/repos/acme/app/pulls/%d", n)] = func(w http.ResponseWriter, r *http.Request) {
			if s := state(n); s == "boom" {
				http.Error(w, "boom", http.StatusBadGateway)
			} else {
				fmt.Fprintf(w, `{"number":%d,"mergeable":%s}`, n, s)
			}
		}
	}
	c, _ := setupGitHub(t, overrides)
	r := &SetupReader{Client: c, App: listApp{"acme/app"}}
	f := newFacts()
	err := r.readConflicts(context.Background(), "acme", "app", nil, &f)
	return f, err
}

func TestSetupReaderConflicts(t *testing.T) {
	t.Parallel()
	all := func(s string) func(int) string { return func(int) string { return s } }
	t.Run("dirty and clean", func(t *testing.T) {
		f, err := conflictsFacts(t, []int{3, 2, 1}, func(n int) string { return map[int]string{3: "false", 2: "true", 1: "false"}[n] })
		if err != nil || f.Conflicts != setupcheck.Count(2) || f.ConflictsMore {
			t.Errorf("conflicts %+v more %v, err %v", f.Conflicts, f.ConflictsMore, err)
		}
	})
	t.Run("clean", func(t *testing.T) {
		f, err := conflictsFacts(t, []int{2, 1}, all("true"))
		if err != nil || f.Conflicts != setupcheck.Count(0) || f.ConflictsMore {
			t.Errorf("conflicts %+v more %v, err %v", f.Conflicts, f.ConflictsMore, err)
		}
	})
	t.Run("none open", func(t *testing.T) {
		f, err := conflictsFacts(t, nil, all("true"))
		if err != nil || f.Conflicts != setupcheck.Count(0) || f.ConflictsMore {
			t.Errorf("conflicts %+v more %v, err %v", f.Conflicts, f.ConflictsMore, err)
		}
	})
	t.Run("not computed yet is not a conflict", func(t *testing.T) {
		f, err := conflictsFacts(t, []int{2, 1}, func(n int) string { return map[int]string{2: "false", 1: "null"}[n] })
		if err != nil || f.Conflicts != setupcheck.Count(1) || !f.ConflictsMore {
			t.Errorf("conflicts %+v more %v, err %v", f.Conflicts, f.ConflictsMore, err)
		}
	})
	t.Run("the cap", func(t *testing.T) {
		var open []int
		for i := 100; i > 100-setupcheck.ConflictsMax-5; i-- {
			open = append(open, i)
		}
		f, err := conflictsFacts(t, open, all("false"))
		if err != nil || f.Conflicts != setupcheck.Count(setupcheck.ConflictsMax) || !f.ConflictsMore {
			t.Errorf("conflicts %+v more %v, err %v", f.Conflicts, f.ConflictsMore, err)
		}
	})
	t.Run("a read error leaves it unknown", func(t *testing.T) {
		f, err := conflictsFacts(t, []int{2, 1}, func(n int) string { return map[int]string{2: "false", 1: "boom"}[n] })
		if err == nil || f.Conflicts.Read {
			t.Errorf("conflicts %+v, err %v", f.Conflicts, err)
		}
	})
}

// ctxApp remembers the context the reader called it with.
type ctxApp struct {
	listApp
	got *context.Context
}

func (a ctxApp) InstalledRepos(ctx context.Context) ([]string, error) {
	*a.got = ctx
	return a.listApp.InstalledRepos(ctx)
}

// Setup checks' calls are named "setup checks" and run at Background
// priority; a caller that already named itself keeps its own (#3891).
func TestSetupReaderCallsAreNamedAndBackground(t *testing.T) {
	t.Parallel()
	c, _ := setupGitHub(t, nil)
	var got context.Context
	r := &SetupReader{Client: c, App: ctxApp{listApp{"acme/app"}, &got}, AppID: 99}

	f := newFacts()
	if err := r.Read(context.Background(), "acme/app", &f); err != nil {
		t.Fatal(err)
	}
	if n, p := integration.CallerOf(got), integration.PriorityOf(got); n != "setup checks" || p != integration.Background {
		t.Errorf("caller %q priority %v, want setup checks at Background", n, p)
	}

	f = newFacts()
	named := integration.WithCaller(context.Background(), "page")
	if err := r.Read(named, "acme/app", &f); err != nil {
		t.Fatal(err)
	}
	if n, p := integration.CallerOf(got), integration.PriorityOf(got); n != "page" || p != integration.Normal {
		t.Errorf("a named caller became %q at %v, want page at Normal", n, p)
	}
}

// knownPulls answers Known with fixed pull requests.
type knownPulls struct {
	pulls    []KnownPull
	complete bool
}

func (k knownPulls) KnownPulls(string) ([]KnownPull, bool) { return k.pulls, k.complete }

// With fresh answers from the Router and the merge checks, the pull
// request and conflict rows cost no GitHub read: the one list of the last
// pull requests, its 3 pairs of check reads, the open list and its 3 reads
// are all left out.
func TestSetupReaderUsesKnownPullsWithoutReading(t *testing.T) {
	t.Parallel()
	read := func(k KnownPulls) (setupcheck.Facts, int) {
		c, count := setupGitHub(t, nil)
		r := &SetupReader{Client: c, App: listApp{"acme/app"}, AppID: 99, Known: k}
		f := newFacts()
		if err := r.Read(context.Background(), "acme/app", &f); err != nil {
			t.Fatal(err)
		}
		return f, count()
	}
	_, without := read(nil)
	f, with := read(knownPulls{complete: true, pulls: []KnownPull{{Number: 3, Conflict: true, Tests: true}, {Number: 2, Tests: true}, {Number: 1}}})
	if want := without - 11; with != want {
		t.Errorf("%d requests with known pull requests, %d without; want %d", with, without, want)
	}
	if !f.PullsRead || len(f.Pulls) != 3 {
		t.Errorf("pulls %v %+v", f.PullsRead, f.Pulls)
	}
	if f.Conflicts != setupcheck.Count(1) || f.ConflictsMore {
		t.Errorf("conflicts %+v more %v", f.Conflicts, f.ConflictsMore)
	}
	// Not every pull request known, or none showing tests: read as before.
	for name, k := range map[string]knownPulls{
		"incomplete": {pulls: []KnownPull{{Number: 3, Tests: true}}},
		"no tests":   {complete: true, pulls: []KnownPull{{Number: 3}}},
	} {
		if _, n := read(k); n < without-6 {
			t.Errorf("%s: %d requests, want the pull requests read as before (%d)", name, n, without)
		}
	}
}

// A pull request the merge check read lately, at the head listed, isn't
// read again for its conflicts; one read at another head, or not at all,
// is. The rest of Setup's facts are read at once.
func TestSetupReaderConflictsPartlyKnown(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	reads := map[string]int{}
	now, most := 0, 0
	together := make(chan struct{}) // closed once two reads are in flight at once
	count := func(w http.ResponseWriter, r *http.Request, body string) {
		mu.Lock()
		reads[r.URL.Path]++
		now++
		most = max(most, now)
		if now >= 2 && most == now {
			select {
			case <-together:
			default:
				close(together)
			}
		}
		mu.Unlock()
		// Hold this read until another one starts, so overlap is certain
		// when the reads run at once (the timeout only ends a hang when
		// they don't, and the test then fails below).
		select {
		case <-together:
		case <-time.After(5 * time.Second):
		}
		mu.Lock()
		now--
		mu.Unlock()
		io.WriteString(w, body)
	}
	overrides := map[string]http.HandlerFunc{}
	for path, body := range map[string]string{
		"/repos/acme/app/pulls/3":              `{"number":3,"mergeable":true}`, // known as a conflict at s3: not read
		"/repos/acme/app/pulls/2":              `{"number":2,"mergeable":false}`,
		"/repos/acme/app/pulls/1":              `{"number":1,"mergeable":true}`,
		"/repos/acme/app/dependabot/alerts":    `[]`,
		"/repos/acme/app/labels/agent-ready":   `{"name":"agent-ready"}`,
		"/repos/acme/app/rules/branches/trunk": `[]`,
	} {
		overrides[path] = func(w http.ResponseWriter, r *http.Request) { count(w, r, body) }
	}
	c, _ := setupGitHub(t, overrides)
	known := knownPulls{pulls: []KnownPull{{Number: 3, Head: "s3", Conflict: true, Tests: true}, {Number: 2, Head: "old"}}}
	r := &SetupReader{Client: c, App: listApp{"acme/app"}, AppID: 99, Known: known}
	f := newFacts()
	if err := r.Read(context.Background(), "acme/app", &f); err != nil {
		t.Fatal(err)
	}
	if f.Conflicts != setupcheck.Count(2) || f.ConflictsMore {
		t.Errorf("conflicts %+v more %v, want 2", f.Conflicts, f.ConflictsMore)
	}
	mu.Lock()
	defer mu.Unlock()
	if reads["/repos/acme/app/pulls/3"] != 0 || reads["/repos/acme/app/pulls/2"] != 1 || reads["/repos/acme/app/pulls/1"] != 1 {
		t.Errorf("pull request reads %v", reads)
	}
	if most < 2 {
		t.Errorf("at most %d read at once", most)
	}
}

// With nobody able to bypass Mergepace's own rule, another rule that also
// requires the check (an organization's ruleset, classic protection) is
// read: Yes when one does, NotRead when none does or it can't be told; it
// isn't read at all when the check isn't required.
func TestSetupReaderOtherRule(t *testing.T) {
	own := `{"type":"required_status_checks","ruleset_id":5,"ruleset_source_type":"Repository","parameters":{"required_status_checks":[{"context":"Mergepace","integration_id":99}]}}`
	org := `{"type":"required_status_checks","ruleset_id":8,"ruleset_source_type":"Organization","parameters":{"required_status_checks":[{"context":"Mergepace"}]}}`
	otherCheck := `{"type":"required_status_checks","ruleset_id":8,"ruleset_source_type":"Organization","parameters":{"required_status_checks":[{"context":"lint"}]}}`
	for name, c := range map[string]struct {
		rules, branch string
		want          setupcheck.Check
	}{
		"org ruleset":        {"[" + own + "," + org + "]", `{"protected":false}`, setupcheck.Yes},
		"only own":           {"[" + own + "]", `{"protected":false}`, setupcheck.NotRead},
		"other check":        {"[" + own + "," + otherCheck + "]", `{"protected":false}`, setupcheck.NotRead},
		"classic":            {"[" + own + "]", `{"protected":true,"protection":{"required_status_checks":{"contexts":["Mergepace"],"enforcement_level":"everyone"}}}`, setupcheck.Yes},
		"classic non-admins": {"[" + own + "]", `{"protected":true,"protection":{"required_status_checks":{"contexts":["Mergepace"],"enforcement_level":"non_admins"}}}`, setupcheck.NotRead},
		"classic other":      {"[" + own + "]", `{"protected":true,"protection":{"required_status_checks":{"contexts":["lint"],"enforcement_level":"everyone"}}}`, setupcheck.NotRead},
	} {
		c := c
		cl, _ := setupGitHub(t, map[string]http.HandlerFunc{
			"/repos/acme/app/rules/branches/trunk": func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, c.rules) },
			"/repos/acme/app/branches/trunk":       func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, c.branch) },
			"/repos/acme/app/rulesets": func(w http.ResponseWriter, r *http.Request) {
				io.WriteString(w, `[{"id":5,"name":"Mergepace","source_type":"Repository"}]`)
			},
			"/repos/acme/app/rulesets/5": func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, `{"bypass_actors":[]}`) },
		})
		r := &SetupReader{Client: cl, App: listApp{"acme/app"}, Hook: &fakeHook{}, AppID: 99}
		f := newFacts()
		if err := r.Read(context.Background(), "acme/app", &f); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if f.AdminBypass != setupcheck.No || f.OtherRuleRequires != c.want {
			t.Errorf("%s: bypass %v, other rule %v, want %v", name, f.AdminBypass, f.OtherRuleRequires, c.want)
		}
	}
}

// With a merge queue set, the Setup check reads whether CI runs on its
// event once per head and saves it; with none set it reads no workflow
// file (#4790).
func TestSetupReaderQueueCI(t *testing.T) {
	t.Parallel()
	files := 0
	var mu sync.Mutex
	c, _ := setupGitHub(t, map[string]http.HandlerFunc{
		"/repos/acme/app/contents/.github/workflows/ci.yml": func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			files++
			mu.Unlock()
			if r.URL.Query().Get("ref") != "h1" {
				t.Errorf("read at %q, want the head h1", r.URL.Query().Get("ref"))
			}
			io.WriteString(w, `{"type":"file","encoding":"base64","size":28,"content":"b246IFtwdWxsX3JlcXVlc3QsIG1lcmdlX2dyb3VwXQo="}`)
		},
	})
	head := treeAt("h1", ".github/workflows/ci.yml")
	db := &memEvents{}
	queue := ""
	r := &SetupReader{Client: c, App: listApp{"acme/app"}, AppID: 99,
		QueueCI: &WorkflowEvents{Client: c, Saved: db,
			Kept: func(string) (*codehost.Tree, bool) { return head, true },
			Tree: func(context.Context, string) (*codehost.Tree, bool) { return head, true }},
		QueueEvent: func(repo string) (string, bool) {
			if repo != "acme/app" {
				t.Errorf("asked for %q", repo)
			}
			return queue, queue != ""
		}}
	read := func() int {
		f := newFacts()
		if err := r.Read(context.Background(), "acme/app", &f); err != nil {
			t.Fatal(err)
		}
		mu.Lock()
		defer mu.Unlock()
		return files
	}
	if n := read(); n != 0 || len(db.rows) != 0 {
		t.Fatalf("merge.queue off: %d workflow reads, saved %v", n, db.rows)
	}
	queue = "merge_group"
	if n := read(); n != 1 {
		t.Fatalf("merge.queue on: %d workflow reads, want 1", n)
	}
	if n := read(); n != 1 {
		t.Fatalf("second check on the same head: %d workflow reads, want 1", n)
	}
	if got := r.QueueCI.Known(context.Background(), "acme/app", "merge_group"); got != setupcheck.Yes {
		t.Fatalf("saved answer %v", got)
	}
}
