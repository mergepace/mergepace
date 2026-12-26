package web

import (
	"context"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/setupcheck"
)

func TestStatusIssueLifecycle(t *testing.T) {
	t.Parallel()

	host, c := newFakeIssuesHost(t)
	s := statusIssueServer(c)
	ctx := context.Background()
	// Someone else's issue with the same title is never Mergepace's.
	theirs := host.addIssue("mallory", StatusIssueTitle, "open")
	step := func(name string, lines []waitingLine, want ...string) {
		t.Helper()
		s.putStatusIssue(ctx, "acme/app", lines)
		if got := host.took(); strings.Join(got, ",") != strings.Join(want, ",") {
			t.Fatalf("%s: writes %v, want %v", name, got, want)
		}
	}
	one := []waitingLine{{Text: "#4 needs 1 person."}}
	two := append(one, waitingLine{Text: "Setup: Run your tests on pull requests.", Link: "https://mergepace.example/settings?repo=acme/app&open=setup"})

	step("nothing waits, no issue", nil)
	step("something waits: opened", one, "POST 2")
	step("same list: nothing written", one)
	step("list changed: updated", two, "PATCH 2 open")
	step("nothing waits: closed", nil, "PATCH 2 closed")
	step("still nothing: nothing written", nil)
	step("something again: reopened", one, "PATCH 2 open")

	host.mu.Lock()
	body, mine, other := host.issues[2].Body, host.issues[2].Title, host.issues[theirs]
	host.mu.Unlock()
	if mine != StatusIssueTitle || !strings.Contains(body, "#4 needs 1 person.") || !strings.Contains(body, "[Open Mergepace](https://mergepace.example/r/acme/app)") {
		t.Fatalf("issue: %q\n%s", mine, body)
	}
	if other.Body != "theirs" || other.State != "open" {
		t.Fatalf("someone else's issue was changed: %+v", other)
	}
	if r, _ := s.statusIssue.getSync("acme/app"); r.Number != 2 || r.Refused != nil {
		t.Fatalf("sync: %+v", r)
	}
}

func TestStatusIssueRefused(t *testing.T) {
	t.Parallel()

	host, c := newFakeIssuesHost(t)
	s := statusIssueServer(c)
	ctx := context.Background()
	host.file = config.StatusIssueLines
	if a := s.repoAlertsFor(ctx, "acme/app", 0); a.On != setupcheck.Yes {
		t.Fatalf("alerts: %+v", a)
	}
	for _, c := range []struct {
		status int
		want   error
	}{
		{http.StatusForbidden, route.ErrNotAllowed},
		{http.StatusGone, route.ErrIssuesOff},
	} {
		host.refuse = c.status
		// A plain message, not a crash; the Setup tab counts it.
		s.putStatusIssue(ctx, "acme/app", []waitingLine{{Text: "x"}})
		r, _ := s.statusIssue.getSync("acme/app")
		if !errors.Is(r.Refused, c.want) || !s.statusIssueProblem("acme/app") {
			t.Fatalf("%d: %+v", c.status, r)
		}
	}
	// Once allowed, the next round opens it and the problem clears.
	host.refuse = 0
	s.putStatusIssue(ctx, "acme/app", []waitingLine{{Text: "x"}})
	if s.statusIssueProblem("acme/app") || len(host.took()) != 1 {
		t.Fatal("not opened once allowed")
	}
}

func TestRepoAlertsReadOncePerPush(t *testing.T) {
	t.Parallel()

	host, c := newFakeIssuesHost(t)
	s := statusIssueServer(c)
	ctx := context.Background()
	reads := func() int { host.mu.Lock(); defer host.mu.Unlock(); return host.fileReads }

	a := s.repoAlertsFor(ctx, "acme/app", 0)
	if a.On != setupcheck.No || a.Exists || a.Branch != "main" || reads() != 1 {
		t.Fatalf("no file: %+v, %d reads", a, reads())
	}
	// The file changed, but the branch didn't move: not read again.
	host.mu.Lock()
	host.file = config.StatusIssueLines
	host.mu.Unlock()
	if a = s.repoAlertsFor(ctx, "acme/app", 0); a.On != setupcheck.No || reads() != 1 {
		t.Fatalf("same head: %+v, %d reads", a, reads())
	}
	// A push: read again.
	host.mu.Lock()
	host.head = "h2"
	host.mu.Unlock()
	if a = s.repoAlertsFor(ctx, "acme/app", 0); a.On != setupcheck.Yes || !a.Exists || reads() != 2 {
		t.Fatalf("after a push: %+v, %d reads", a, reads())
	}
	// A recent read is used as it is by the Setup page.
	if a = s.repoAlertsFor(ctx, "acme/app", time.Minute); a.On != setupcheck.Yes || reads() != 2 {
		t.Fatalf("fresh: %+v", a)
	}
	// A file that can't be parsed counts as off (fail closed).
	host.mu.Lock()
	host.head, host.file = "h3", "alerts:\n  issue: maybe\n"
	host.mu.Unlock()
	if a = s.repoAlertsFor(ctx, "acme/app", 0); a.On != setupcheck.No || !a.Exists {
		t.Fatalf("broken file: %+v", a)
	}
}

// With the status issue off and no issue of Mergepace's, syncing writes
// nothing, looks for the issue once, and then asks nothing more.
func TestStatusIssueOffWritesNothing(t *testing.T) {
	t.Parallel()

	host, c := newFakeIssuesHost(t)
	s := statusIssueServer(c)
	host.file = "alerts:\n  issue: false\n"
	theirs := host.addIssue("mallory", StatusIssueTitle, "open")
	for range 3 {
		s.syncStatusIssue(context.Background(), "acme/app")
	}
	if w := host.took(); len(w) != 0 {
		t.Fatalf("writes: %v", w)
	}
	if n := host.issueReads(); n != 1 {
		t.Fatalf("the issues were read %d times, want once", n)
	}
	if host.issues[theirs].State != "open" {
		t.Fatal("someone else's issue was closed")
	}
}

// Turning the status issue off closes Mergepace's open issue once, with
// one line; later rounds ask the code host nothing while it stays off, and
// turning it on and off again closes it again.
func TestStatusIssueTurnedOffClosesOnce(t *testing.T) {
	t.Parallel()

	for _, c := range []struct{ name, file string }{
		{"issue: false", "alerts:\n  issue: false\n"},
		{"alerts removed", "tasks:\n  create_label: true\n"},
		{"file removed", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			host, gh := newFakeIssuesHost(t)
			s := statusIssueServer(gh)
			ctx := context.Background()
			host.set("h1", config.StatusIssueLines)
			s.syncStatusIssue(ctx, "acme/app") // on: no Router, so nothing written
			s.putStatusIssue(ctx, "acme/app", []waitingLine{{Text: "#4 needs 1 person."}})
			if w := host.took(); strings.Join(w, ",") != "POST 1" {
				t.Fatalf("opened: %v", w)
			}

			host.set("h2", c.file)
			s.syncStatusIssue(ctx, "acme/app")
			if w := host.took(); strings.Join(w, ",") != "PATCH 1 closed" {
				t.Fatalf("turned off: writes %v, want the issue closed", w)
			}
			host.mu.Lock()
			body := host.issues[1].Body
			host.mu.Unlock()
			if body != offIssueBody || !strings.HasPrefix(body, "**Mergepace closed this issue.**") {
				t.Fatalf("body: %q", body)
			}

			reads := host.issueReads()
			for range 3 {
				s.syncStatusIssue(ctx, "acme/app")
			}
			if w := host.took(); len(w) != 0 || host.issueReads() != reads {
				t.Fatalf("still off: writes %v, %d issue reads, want none", w, host.issueReads()-reads)
			}

			// On again, then off again: closed again.
			host.set("h3", config.StatusIssueLines)
			s.syncStatusIssue(ctx, "acme/app")
			s.putStatusIssue(ctx, "acme/app", []waitingLine{{Text: "#5 needs 1 person."}})
			host.took()
			host.set("h4", c.file)
			s.syncStatusIssue(ctx, "acme/app")
			if w := host.took(); strings.Join(w, ",") != "PATCH 1 closed" {
				t.Fatalf("off again: writes %v", w)
			}
		})
	}
}

// While the file can't be read or parsed, or the issue is already closed,
// nothing is written.
func TestStatusIssueOffFailsClosed(t *testing.T) {
	t.Parallel()

	open := func(t *testing.T) (*fakeIssuesHost, *Server, *github.Client) {
		t.Helper()
		host, gh := newFakeIssuesHost(t)
		s := statusIssueServer(gh)
		host.set("h1", config.StatusIssueLines)
		s.putStatusIssue(context.Background(), "acme/app", []waitingLine{{Text: "x"}})
		host.took()
		return host, s, gh
	}
	t.Run("not read", func(t *testing.T) {
		t.Parallel()
		host, _, gh := open(t)
		s := statusIssueServer(gh) // a restart: no good read yet
		host.mu.Lock()
		host.headFails, host.file = true, ""
		host.mu.Unlock()
		reads := host.issueReads()
		s.syncStatusIssue(context.Background(), "acme/app")
		if w := host.took(); len(w) != 0 || host.issueReads() != reads {
			t.Fatalf("writes %v, %d issue reads", w, host.issueReads()-reads)
		}
	})
	t.Run("can't be parsed", func(t *testing.T) {
		t.Parallel()
		host, s, _ := open(t)
		host.set("h2", "alerts:\n  issue: maybe\n")
		reads := host.issueReads()
		s.syncStatusIssue(context.Background(), "acme/app")
		if w := host.took(); len(w) != 0 || host.issueReads() != reads {
			t.Fatalf("writes %v, %d issue reads", w, host.issueReads()-reads)
		}
	})
	t.Run("already closed", func(t *testing.T) {
		t.Parallel()
		host, s, _ := open(t)
		host.mu.Lock()
		host.issues[1].State = "closed"
		host.mu.Unlock()
		host.set("h2", "")
		for range 2 {
			s.syncStatusIssue(context.Background(), "acme/app")
		}
		if w := host.took(); len(w) != 0 || host.issues[1].State != "closed" {
			t.Fatalf("writes %v", w)
		}
	})
}

// A refused close isn't asked again while the issue stays off; an error
// that isn't a refusal is tried again next round.
func TestStatusIssueOffCloseRefused(t *testing.T) {
	t.Parallel()

	for _, c := range []struct {
		status    int
		triedOnce bool
	}{
		{http.StatusForbidden, true},
		{http.StatusInternalServerError, false},
	} {
		t.Run(strconv.Itoa(c.status), func(t *testing.T) {
			t.Parallel()
			host, gh := newFakeIssuesHost(t)
			s := statusIssueServer(gh)
			ctx := context.Background()
			host.set("h1", config.StatusIssueLines)
			s.putStatusIssue(ctx, "acme/app", []waitingLine{{Text: "x"}})
			host.set("h2", "")
			host.mu.Lock()
			host.refuse = c.status
			host.mu.Unlock()
			reads := host.issueReads()
			s.syncStatusIssue(ctx, "acme/app")
			s.syncStatusIssue(ctx, "acme/app")
			want := 2
			if c.triedOnce {
				want = 1
			}
			if got := host.issueReads() - reads; got != want {
				t.Fatalf("issue reads %d, want %d", got, want)
			}
			if host.issues[1].State != "open" {
				t.Fatal("closed despite the refusal")
			}
		})
	}
}

func TestStatusIssueBody(t *testing.T) {
	t.Parallel()

	b := statusIssueBody([]waitingLine{{Text: "Tests are failing on main.", Link: "https://ci.example/run/1", Action: "See what failed"}, {Text: "#3 needs 2 people."}}, "")
	for _, want := range []string{statusIssueMarker, "**2 things need a person.**", "- Tests are failing on main. [See what failed](https://ci.example/run/1)", "- #3 needs 2 people.", "remove `alerts`"} {
		if !strings.Contains(b, want) {
			t.Errorf("missing %q\n%s", want, b)
		}
	}
	if strings.Contains(b, "Open Mergepace") {
		t.Error("a link to Mergepace without a public address")
	}
	if e := statusIssueBody(nil, "https://m.example/r/a/b"); !strings.Contains(e, "**Nothing needs a person now.**") || !sameBody(e, strings.ReplaceAll(e, "\n", "\r\n")) {
		t.Errorf("empty body:\n%s", e)
	}
}

func TestSetupStatusIssueRow(t *testing.T) {
	t.Parallel()

	t.Run("off: one button opens the pull request, no copy box", func(t *testing.T) {
		body := statusIssueSetupBody(t, fakeRepoFiles{file: "merge:\n  preset: careful\n", found: true}, "admin", nil)
		inOrder(t, body, "Tell me on GitHub when something needs me", `action="/r/acme/app/settings-change?change=status-issue&amp;back=%2Fsettings%3Frepo%3Dacme%2Fapp%26open%3Dsetup"`, "Open the pull request")
		if strings.Contains(body, `data-copy="copy-status-issue"`) || strings.Contains(body, "Turn it on") {
			t.Errorf("copy steps shown by default:\n%s", body)
		}
	})
	t.Run("a press that opened nothing: why, then the copy steps", func(t *testing.T) {
		body := statusIssueSetupBodyAt(t, fakeRepoFiles{file: "merge:\n  preset: careful\n", found: true}, "admin", nil, "&change=status-issue&why=set&now=false")
		inOrder(t, body, "Already set to false: alerts.issue in .mergepace.yml", "Add these lines to .mergepace.yml, then commit:", `data-copy="copy-status-issue"`)
	})
	t.Run("off, no file: pre-filled new file", func(t *testing.T) {
		body := statusIssueSetupBodyAt(t, fakeRepoFiles{}, "admin", nil, "&change=status-issue&why=retry")
		inOrder(t, body, "Optional", "Tell me on GitHub when something needs me", "It writes to the repository",
			`href="https://github.com/acme/app/new/main?filename=.mergepace.yml&amp;value=alerts%3A%0A&#43;&#43;issue%3A&#43;true%0A"`, "Turn it on ↗")
		if strings.Contains(body, `data-copy="copy-status-issue"`) {
			t.Error("a Copy fallback while the new-file page can do it")
		}
	})
	t.Run("off, file exists: edit it with Copy", func(t *testing.T) {
		body := statusIssueSetupBodyAt(t, fakeRepoFiles{file: "merge:\n  preset: careful\n", found: true}, "admin", nil, "&change=status-issue&why=retry")
		inOrder(t, body, "Tell me on GitHub when something needs me", "Add these lines to .mergepace.yml, then commit:",
			"alerts:\n  issue: true", `data-copy="copy-status-issue"`, `href="https://github.com/acme/app/edit/main/.mergepace.yml"`)
	})
	t.Run("off, not an admin: no buttons", func(t *testing.T) {
		body := statusIssueSetupBody(t, fakeRepoFiles{}, "write", nil)
		if !strings.Contains(body, "Tell me on GitHub when something needs me") || strings.Contains(body, "Turn it on") {
			t.Fatalf("body:\n%s", body)
		}
	})
	t.Run("on", func(t *testing.T) {
		body := statusIssueSetupBody(t, fakeRepoFiles{file: config.StatusIssueLines, found: true}, "admin", &statusIssueSync{Number: 9})
		inOrder(t, body, "Other checks", "Mergepace tells you on GitHub when something needs you", `href="https://github.com/acme/app/issues/9"`)
	})
	t.Run("on, permission refused", func(t *testing.T) {
		body := statusIssueSetupBody(t, fakeRepoFiles{file: config.StatusIssueLines, found: true}, "admin", &statusIssueSync{Refused: route.ErrNotAllowed})
		inOrder(t, body, "Waiting for you", "The status issue needs a permission", "Accept the Issues permission", "I accepted it, check again")
	})
	t.Run("on, issues off", func(t *testing.T) {
		body := statusIssueSetupBody(t, fakeRepoFiles{file: config.StatusIssueLines, found: true}, "admin", &statusIssueSync{Refused: route.ErrIssuesOff})
		inOrder(t, body, "Waiting for you", "Issues are off in this repository", `href="https://github.com/acme/app/settings"`)
	})
}

// A server that keeps no status issues shows no row.
func TestSetupStatusIssueRowNeedsTheWriter(t *testing.T) {
	t.Parallel()

	body := setupBody(t, &fakeSetup{ok: true, checked: setupChecked, rows: []setupcheck.Row{row(setupcheck.KeyInstalled, setupcheck.Done, "Installed")}}, "admin")
	if strings.Contains(body, "Tell me on GitHub") {
		t.Fatal("row shown without a writer")
	}
}

// At the cap, only idle locks are dropped: a held one keeps its mutex, so
// a second caller for the same repository waits instead of getting a new one.
func TestStatusIssueLockKeepsHeldLocks(t *testing.T) {
	t.Parallel()

	var st statusIssueState
	release := st.lock("acme/held")
	for i := 0; i < statusIssueMax+5; i++ {
		st.lock(fmt.Sprintf("acme/idle-%d", i))()
	}
	got := make(chan struct{})
	go func() { st.lock("acme/held")(); close(got) }()
	// Let the second caller reach the lock (it can't pass it).
	for range 1000 {
		runtime.Gosched()
		select {
		case <-got:
			t.Fatal("a second caller got the held repository's lock")
		default:
		}
	}
	release()
	<-got // the lock was given back (the test's own deadline ends a hang)
	if n := len(st.locks); n > statusIssueMax {
		t.Fatalf("%d locks kept, want at most %d", n, statusIssueMax)
	}
}

// Links use the code host's own web address, so they are right on an
// Enterprise server.
func TestStatusIssueLinksUseTheHostsAddress(t *testing.T) {
	t.Parallel()

	v := &statusIssueView{Web: "https://ghe.example.com", Repo: "acme/app", Number: 7}
	if _, href := v.doneLink(); href != "https://ghe.example.com/acme/app/issues/7" {
		t.Fatalf("done link: %s", href)
	}
	if got := pullURL(changeLinks{Web: "https://ghe.example.com"}, "acme/app", 3); got != "https://ghe.example.com/acme/app/pull/3" {
		t.Fatalf("pull link: %s", got)
	}
}

// #2353: with no issue yet, the done row links to the issues in the
// adapter's words; "Turn it on" without the file adds it on the host's
// address.
func TestStatusIssueHostLinksFromAdapter(t *testing.T) {
	t.Parallel()

	for _, web := range []string{"https://github.com", "https://ghe.example.com"} {
		v := &statusIssueView{Web: web, Repo: "acme/app", Branch: "release/1", CanEdit: true, Why: changeFailed}
		if text, href := v.doneLink(); text != "Open issues on GitHub ↗" || href != web+"/acme/app/issues" {
			t.Errorf("%s: done link %q %q", web, text, href)
		}
		out, _, _ := v.links(setupcheck.Row{State: setupcheck.Optional})
		want := web + "/acme/app/new/release/1?filename=.mergepace.yml&value=" + url.QueryEscape(config.StatusIssueLines)
		if len(out) == 0 || out[len(out)-1].Href != want {
			t.Errorf("%s: links %+v, want %s", web, out, want)
		}
	}
}

// #1280: the permission card's review link is the code host's own
// install page (codehost.PageInstall), on the host's address.
func TestStatusIssuePermissionLinkFromHost(t *testing.T) {
	t.Parallel()

	v := &statusIssueView{Web: "https://ghe.example.com", Repo: "acme/app"}
	out, _, _ := v.links(setupcheck.Row{State: setupcheck.Problem, Problem: "status_issue_permission"})
	if len(out) == 0 || out[0].Text != "Review on GitHub ↗" || out[0].Href != "https://ghe.example.com/settings/installations" {
		t.Fatalf("links: %+v", out)
	}
}

// #4591: when the status issue's permission is missing and nothing is left
// to ask for, the card links to the install's own page as the code host
// gives it (an organization's repository's is on that organization's
// installations), read with the card.
func TestStatusIssuePermissionLinkFollowsOwner(t *testing.T) {
	t.Parallel()
	_, c := newFakeIssuesHost(t)
	ctx := context.Background()
	for _, page := range []string{"https://ghe.example.com/organizations/acme/settings/installations/7", "https://ghe.example.com/settings/installations/7"} {
		s := statusIssueServer(c)
		s.App = installPageApp(t, page).App
		_, v, ok := s.statusIssueSetup(ctx, "acme/app", true)
		if !ok || v.Install.URL != page {
			t.Fatalf("%s: view %+v", page, v)
		}
		out, _, _ := v.links(setupcheck.Row{State: setupcheck.Problem, Problem: "status_issue_permission"})
		if len(out) == 0 || out[0].Text != "Review on GitHub ↗" || out[0].Href != page {
			t.Errorf("%s: links %+v", page, out)
		}
	}
}

// A refusal of the status issue is noted where every server copy reads it
// (#1297): only the copy that keeps the issues writes them, yet another
// copy's Setup counts and shows the refusal, and stops once a write
// worked. An unknown note leaves the answer "not read".
func TestStatusIssueRefusalSharedAcrossCopies(t *testing.T) {
	t.Parallel()

	host, c := newFakeIssuesHost(t)
	ctx := context.Background()
	host.file = config.StatusIssueLines
	db := &notedSaved{}
	now := time.Now()
	clock := func() time.Time { return now }
	keeper := statusIssueServer(c)
	keeper.Now = clock
	keeper.Setup = &setupcheck.Runner{Saved: db, Now: clock}
	other := statusIssueServer(c)
	other.Now = clock
	other.Setup = &setupcheck.Runner{Saved: db, Now: clock}
	other.repoAlertsFor(ctx, "acme/app", 0) // as its Setup page reads the file

	if other.statusIssueProblem("acme/app") {
		t.Fatal("nothing written yet: no problem")
	}
	host.refuse = http.StatusGone
	keeper.putStatusIssue(ctx, "acme/app", []waitingLine{{Text: "x"}})
	if db.noted("acme/app").IssueRefused != setupcheck.IssueIssuesOff {
		t.Fatalf("noted %+v", db.noted("acme/app"))
	}
	now = now.Add(time.Minute) // past the other copy's fresh read
	if !other.statusIssueProblem("acme/app") {
		t.Fatal("the other copy doesn't count the refusal")
	}
	if row, _, ok := other.statusIssueSetup(ctx, "acme/app", true); !ok || row.State != setupcheck.Problem {
		t.Fatalf("the other copy's row: %+v", row)
	}
	host.refuse = 0
	keeper.putStatusIssue(ctx, "acme/app", []waitingLine{{Text: "x"}})
	now = now.Add(time.Minute)
	if other.statusIssueProblem("acme/app") {
		t.Fatal("the other copy still counts the refusal once a write worked")
	}
	// A refusal this version doesn't know: not read, so not counted.
	db.SaveSetup(ctx, setupcheck.Result{Repo: "acme/app", Noted: setupcheck.Noted{IssueRefused: "from_the_future", IssueAt: now}})
	now = now.Add(time.Minute)
	if r, ok := other.issueSync("acme/app"); ok || r.Refused != nil {
		t.Fatalf("an unknown note was read: %+v %v", r, ok)
	}
}

// #963: app_errors.orgs in a repository's own file is refused: the read
// says why, the files' panel on Knowledge shows it in plain words, and
// it never offers the organization the choice.
func TestRepoFileAppErrorsOrgsRefusedOnKnowledge(t *testing.T) {
	t.Parallel()
	body0 := "app_errors:\n  act: ask\n  orgs: [acme]\n"
	site, app := connectorApp(t, "admin")
	app.Setup = &fakeSetup{ok: true, checked: setupChecked, rows: []setupcheck.Row{
		row(setupcheck.KeyInstalled, setupcheck.Done, "Installed"), filesRow(file("readme", "present"))}}
	app.RepoFiles, app.StatusIssues = fakeRepoFiles{file: body0, found: true}, fakeIssueWriter{}
	if a := app.repoAlertsFor(context.Background(), "acme/app", 0); a.AppErrorsRefused != config.RepoAppErrorsOrgsRefused {
		t.Fatalf("read %+v", a)
	}
	if app.Config.AppErrorsOffered("acme") {
		t.Fatal("a repository's file offered its organization the choice")
	}
	browser, _ := signIn(t, site, "good")
	code, body := get(t, browser, site.URL+"/r/acme/app/knowledge?open=files")
	if code != http.StatusOK {
		t.Fatalf("got %d\n%s", code, body)
	}
	if want := template.HTMLEscapeString(config.RepoAppErrorsOrgsRefused); !strings.Contains(body, want) {
		t.Errorf("The files' panel doesn't say app_errors.orgs is refused:\n%s", body)
	}

	// Without orgs, nothing is said. The page's background work may still
	// read the server's fields, so it finishes before they change.
	settleBackground(t, app)
	app.RepoFiles = fakeRepoFiles{file: "app_errors:\n  act: ask\n", found: true}
	app.statusIssue.forgetAlerts("acme/app")
	if a := app.repoAlertsFor(context.Background(), "acme/app", 0); a.AppErrorsRefused != "" {
		t.Fatalf("refused without orgs: %+v", a)
	}
	if _, body = get(t, browser, site.URL+"/r/acme/app/knowledge?open=files"); strings.Contains(body, "app_errors.orgs") {
		t.Error("It names app_errors.orgs when the file doesn't")
	}
}
