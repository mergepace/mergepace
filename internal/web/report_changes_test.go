package web

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/ghapp"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/replay"
	"github.com/mergepace/mergepace/internal/store"
)

// The filter "Changes and actions" (#4065, trust design §6) keeps every
// kind of change and action, and nothing else.
func TestChangesFilterKinds(t *testing.T) {
	t.Parallel()
	in := []string{
		events.PRMerged, events.MergeRecorded, events.PRReverts, events.SettingChanged, events.ModeChanged,
		events.PausedEverything, events.ResumedEverything, events.PauseUntilChanged,
		events.AgentPaused, events.AgentResumed, events.AgentAccepted, events.LaunchPaused, events.LaunchResumed, events.LaunchBudgetChanged,
		events.WorkerKeyMade, events.TokenCancelled, events.TokenCancelledAll,
		events.LauncherAdded, events.LauncherRemoved, events.LauncherPaused, events.LauncherResumed,
		events.LauncherTierChanged, events.LauncherRolesChanged, events.LauncherRunsAsChanged,
	}
	for _, k := range in {
		if !inFilter(events.Event{Kind: k}, "changes") {
			t.Errorf("%s: not in Changes and actions", k)
		}
	}
	for _, k := range []string{events.CIFailed, events.CIPassed, events.ClaimGranted, events.ClaimExpired, events.Approved, events.PROpened} {
		if inFilter(events.Event{Kind: k}, "changes") {
			t.Errorf("%s: in Changes and actions", k)
		}
	}
	last := activityFilters[len(activityFilters)-1]
	if last.Key != "changes" || last.Label != "Changes and actions" || activityFilters[len(activityFilters)-2].Key != "tasks" {
		t.Errorf("the filter comes after Tasks taken: %v", activityFilters)
	}
}

// The filter works as a link and for htmx, and "Show older" keeps it.
func TestChangesFilterPage(t *testing.T) {
	t.Parallel()
	base, app := reportSite(t, readyJob(&replay.Report{DefaultBranch: "main"}))
	at := time.Now().Add(-time.Hour)
	addEvents(app,
		events.Event{At: at, Kind: events.ClaimGranted, Task: "#18", Agent: "b2"},
		events.Event{At: at, Kind: events.PausedEverything, Agent: "octo"},
	)
	for i := 1; i <= 60; i++ {
		addEvents(app, events.Event{At: at.Add(time.Duration(i) * time.Second), Kind: events.PRMerged, PR: i})
	}
	for _, u := range []string{"/r/acme/app/report?days=7&show=changes", "/r/acme/app/report/activity?days=7&show=changes"} {
		_, body := getReport(t, noFollow(), base+u)
		if strings.Contains(body, "took #18") || !strings.Contains(body, "Pull request #60 merged") {
			t.Errorf("%s: wrong list", u)
		}
		if !strings.Contains(body, "limit=100&amp;show=changes") {
			t.Errorf("%s: Show older loses the filter", u)
		}
	}
}

// "Change back" shows on a setting change only to someone who may change
// the repository's rules, and only in this filter.
func TestChangeBackOnlyForAdmins(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		perm string
		want bool
	}{{"admin", true}, {"write", false}, {"read", false}} {
		gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/login/oauth/access_token":
				io.WriteString(w, `{"access_token":"ghu_user","expires_in":28800}`)
			case "/user":
				io.WriteString(w, `{"login":"octo","id":1}`)
			case "/user/installations":
				io.WriteString(w, `{"installations":[{"id":7}]}`)
			case "/user/installations/7/repositories":
				io.WriteString(w, `{"repositories":[{"full_name":"acme/app"}]}`)
			case "/repos/acme/app":
				io.WriteString(w, `{"default_branch":"main"}`)
			default:
				http.NotFound(w, r)
			}
		}))
		site, _, app := signinAppOn(t, gh)
		// The code host says the App is installed and what octo may do.
		host := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/repos/acme/app/installation":
				io.WriteString(w, `{"id":7}`)
			case "/repos/acme/app/collaborators/octo/permission":
				io.WriteString(w, `{"permission":"`+c.perm+`","user":{"id":1}}`)
			case "/repos/acme/app":
				io.WriteString(w, `{"default_branch":"main"}`)
			default:
				http.NotFound(w, r)
			}
		}))
		t.Cleanup(host.Close)
		app.GitHub = &github.Client{BaseURL: host.URL, HTTP: githubtest.HTTP(host)}
		app.App = ghapp.New(1, testAppKey(t), host.URL)
		app.App.HTTP = githubtest.HTTP(host)
		at := time.Now().Add(-time.Hour)
		app.Events.Add(events.Event{Repo: "acme/app", At: at, Kind: events.SettingChanged, Agent: "octo", Detail: events.SettingChangedDetail(false, "Agents at once: 2 → 3")})
		app.Events.Add(events.Event{Repo: "acme/app", At: at.Add(time.Minute), Kind: events.PRMerged, PR: 5})
		browser, _ := signIn(t, site, "good")
		_, page := get(t, browser, site.URL+"/r/acme/app/report/activity?days=7&show=changes")
		if got := strings.Count(page, ">Change back</a>"); got != btoi(c.want) {
			t.Errorf("%s: %d Change back links, want %v\n%s", c.perm, got, c.want, page)
		}
		if c.want && !strings.Contains(page, `href="/r/acme/app/rules?open=recent#recent-changes"`) {
			t.Errorf("%s: link doesn't lead to Recent changes", c.perm)
		}
		_, page = get(t, browser, site.URL+"/r/acme/app/report/activity?days=7")
		if strings.Contains(page, "Change back") {
			t.Errorf("%s: Change back outside the filter", c.perm)
		}
	}
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}

// "Change back" leads to where a change is undone: Recent changes for a
// saved setting, the page that undoes it for one that isn't saved (the
// admin bypass, the files counted as tests) (#4708). The bypass leads to
// the code host's rules page, where it is taken out: Setup shows no row
// for it once it exists (#4908).
func TestChangeBackLeadsToWhereItIsUndone(t *testing.T) {
	t.Parallel()
	app, _ := boardServer(t)
	now := app.Now()
	for i, change := range []string{"Agents at once: 2 → 3", adminBypassName + ": no → yes, on pull requests only", testFilesName + ": a → a, b"} {
		app.Events.Add(events.Event{Repo: "acme/app", At: now.Add(-time.Duration(3-i) * time.Hour), Kind: events.SettingChanged, Agent: "octo", Detail: events.SettingChangedDetail(true, change)})
	}
	got := map[string]string{}
	for _, r := range app.activityRows("acme/app", "changes", now) {
		for name, want := range map[string]string{"Agents at once": "", adminBypassName: "https://github.com/acme/app/settings/rules", testFilesName: "/r/acme/app/rules#no-tests-list"} {
			if strings.Contains(r.Text, name) {
				got[name] = r.UndoAt
				if r.UndoAt != want || !r.Setting {
					t.Errorf("%s: UndoAt %q (setting %v), want %q", name, r.UndoAt, r.Setting, want)
				}
			}
		}
	}
	if len(got) != 3 {
		t.Fatalf("rows found for %v, want all three", got)
	}
}

// A dismissed security finding is gone, so its line has no "Change back";
// a saved setting's line keeps it (#5620).
func TestNoChangeBackOnDismissedFinding(t *testing.T) {
	t.Parallel()
	app, _ := boardServer(t)
	now := app.Now()
	for i, change := range []string{"Agents at once: 2 → 3", securityDismissedName + ": high finding F1"} {
		app.Events.Add(events.Event{Repo: "acme/app", At: now.Add(-time.Duration(2-i) * time.Hour), Kind: events.SettingChanged, Agent: "octo", Detail: events.SettingChangedDetail(false, change)})
	}
	seen := 0
	for _, r := range app.activityRows("acme/app", "changes", now) {
		switch {
		case strings.Contains(r.Text, securityDismissedName):
			seen++
			if r.Setting {
				t.Errorf("dismissed finding row offers Change back")
			}
		case strings.Contains(r.Text, "Agents at once"):
			seen++
			if !r.Setting {
				t.Errorf("a saved setting's row lost Change back")
			}
		}
	}
	if seen != 2 {
		t.Fatalf("found %d of the 2 rows", seen)
	}
}

// fakeAudit is the database's audit log: list is newest first, and a page
// starts after the index its cursor holds.
type fakeAudit struct {
	*fakeReportUsage
	list  []events.Event
	err   error
	reads []int // the limit of each read
}

func (f *fakeAudit) AuditEvents(_ context.Context, _ string, before store.AuditCursor, limit int, _ time.Time) ([]events.Event, store.AuditCursor, error) {
	f.reads = append(f.reads, limit)
	if f.err != nil {
		return nil, "", f.err
	}
	from, _ := strconv.Atoi(string(before))
	to := min(from+limit, len(f.list))
	next := store.AuditCursor("")
	if to < len(f.list) {
		next = store.AuditCursor(strconv.Itoa(to))
	}
	return f.list[from:to], next, nil
}

// changesPage is the sentences of one page of "Changes and actions" and
// the cursor of the next ("" at the end).
func changesPage(t *testing.T, app *Server, before string) ([]string, string, *activityView) {
	t.Helper()
	v := app.activityList(context.Background(), app.auditReader(), "acme/app", 7, "changes", activityStep, before, false)
	var texts []string
	for _, r := range v.Rows {
		texts = append(texts, r.Text)
	}
	next := ""
	if v.MoreHref != "" {
		u, err := url.Parse(v.MoreHref)
		if err != nil {
			t.Fatal(err)
		}
		next = u.Query().Get("before")
		if next == "" || u.Query().Get("limit") != "" {
			t.Fatalf("Show older %q carries the cursor, not a limit", v.MoreHref)
		}
	}
	return texts, next, v
}

// A setting changed 60 days ago, behind 300 newer events of other kinds,
// shows under "Changes and actions", and "Show older" pages 50 at a time
// with no row twice or missing.
func TestChangesReadFromDatabase(t *testing.T) {
	t.Parallel()
	_, app := reportSite(t, nil)
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	app.Now = func() time.Time { return now }
	db := &fakeAudit{fakeReportUsage: usageRows()}
	for i := 1; i <= 120; i++ { // newest first, an hour apart
		db.list = append(db.list, events.Event{Repo: "acme/app", At: now.Add(-time.Duration(i) * time.Hour), Kind: events.PRMerged, PR: i})
	}
	db.list = append(db.list, events.Event{Repo: "acme/app", At: now.Add(-60 * 24 * time.Hour), Kind: events.SettingChanged, Agent: "octo", Detail: events.SettingChangedDetail(true, "Agents at once: 2 → 3")})
	app.Usage = db
	for i := 0; i < 300; i++ { // the newest 200 of memory are all of another kind
		app.Events.Add(events.Event{Repo: "acme/app", At: now.Add(-time.Duration(i) * time.Minute), Kind: events.ClaimGranted, Task: "#" + strconv.Itoa(i), Agent: "b" + strconv.Itoa(i)})
	}
	seen := map[string]bool{}
	pages, before := 0, ""
	for {
		texts, next, v := changesPage(t, app, before)
		pages++
		if v.Intro != "Changes and actions from the last 400 days, newest first." || v.Notice != "" {
			t.Errorf("page %d: intro %q, notice %q", pages, v.Intro, v.Notice)
		}
		if len(texts) > activityStep {
			t.Errorf("page %d has %d rows, want at most %d", pages, len(texts), activityStep)
		}
		for _, x := range texts {
			if seen[x] {
				t.Errorf("%q shows twice", x)
			}
			seen[x] = true
		}
		if next == "" {
			break
		}
		before = next
	}
	if pages != 3 || len(seen) != 121 {
		t.Errorf("%d pages with %d rows, want 3 with 121", pages, len(seen))
	}
	found := false
	for x := range seen {
		found = found || strings.Contains(x, "Agents at once")
	}
	if !found {
		t.Error("the 60-day-old setting change is missing")
	}
	for _, n := range db.reads {
		if n != activityStep {
			t.Errorf("a read asked for %d rows, want %d", n, activityStep)
		}
	}
}

// Changes held in memory and not saved yet join the newest page, once;
// one that is saved shows once.
func TestChangesJoinMemoryOnce(t *testing.T) {
	t.Parallel()
	_, app := reportSite(t, nil)
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	app.Now = func() time.Time { return now }
	saved := events.Event{Repo: "acme/app", At: now.Add(-2 * time.Hour).Add(123 * time.Nanosecond), Kind: events.PRMerged, PR: 7}
	db := &fakeAudit{fakeReportUsage: usageRows(), list: []events.Event{{Repo: "acme/app", At: saved.At.Truncate(time.Microsecond), Kind: events.PRMerged, PR: 7}}}
	app.Usage = db
	app.Events.Add(saved)
	app.Events.Add(events.Event{Repo: "acme/app", At: now.Add(-time.Hour), Kind: events.PRMerged, PR: 8})
	texts, next, _ := changesPage(t, app, "")
	if next != "" || len(texts) != 2 || !strings.Contains(texts[0], "#8") || !strings.Contains(texts[1], "#7") {
		t.Errorf("rows %q (next %q), want #8 then #7, once each", texts, next)
	}
}

// A read that fails says so in plain words and the newest rows in memory
// still show.
func TestChangesReadFails(t *testing.T) {
	t.Parallel()
	_, app := reportSite(t, nil)
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	app.Now = func() time.Time { return now }
	app.Usage = &fakeAudit{fakeReportUsage: usageRows(), err: errors.New("db down")}
	app.Events.Add(events.Event{Repo: "acme/app", At: now.Add(-time.Hour), Kind: events.PRMerged, PR: 8})
	texts, next, v := changesPage(t, app, "")
	if v.Notice != "Older changes can't be read just now. Try again in a minute." || next != "" || len(texts) != 1 || !strings.Contains(texts[0], "#8") {
		t.Errorf("notice %q, rows %q, next %q", v.Notice, texts, next)
	}
	// An older page has nothing in memory to show.
	if texts, _, v := changesPage(t, app, "50"); len(texts) != 0 || v.Notice == "" {
		t.Errorf("older page: rows %q, notice %q", texts, v.Notice)
	}
}

// Without a database the list is the events in memory, as before, with no
// 400-day line.
func TestChangesWithoutDatabase(t *testing.T) {
	t.Parallel()
	_, app := reportSite(t, nil)
	app.Usage = nil
	now := app.Now()
	app.Events.Add(events.Event{Repo: "acme/app", At: now.Add(-time.Hour), Kind: events.PRMerged, PR: 8})
	texts, _, v := changesPage(t, app, "")
	if v.Intro != "" || v.Notice != "" || len(texts) != 1 {
		t.Errorf("intro %q, notice %q, rows %q", v.Intro, v.Notice, texts)
	}
}

// A server with the reader but no database connected yet (ErrNoDatabase)
// shows the events in memory, with no 400-day line and no notice.
func TestChangesDatabaseNotConnected(t *testing.T) {
	t.Parallel()
	_, app := reportSite(t, nil)
	app.Usage = &fakeAudit{fakeReportUsage: usageRows(), err: ErrNoDatabase}
	app.Events.Add(events.Event{Repo: "acme/app", At: app.Now().Add(-time.Hour), Kind: events.PRMerged, PR: 8})
	texts, _, v := changesPage(t, app, "")
	if v.Intro != "" || v.Notice != "" || len(texts) != 1 {
		t.Errorf("intro %q, notice %q, rows %q", v.Intro, v.Notice, texts)
	}
}
