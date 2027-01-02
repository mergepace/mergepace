package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/decisions"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/mcp"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/oauth"
	"github.com/mergepace/mergepace/internal/prompts"
	"github.com/mergepace/mergepace/internal/proposals"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
)

// startInfoApp is a connector server with roleStarts in acme/app, a start
// in acme/renamed (whose login octo doesn't hold) and old and failed
// starts, and start_info for octo.
func startInfoApp(t *testing.T) (*httptest.Server, *Server, *startsDB, func(ctx context.Context, args string) (startInfoAnswer, error)) {
	t.Helper()
	site, app := connectorApp(t, "write")
	now := time.Now()
	db := roleStarts(now.Add(-time.Minute))
	db.starts = append(db.starts,
		launcher.Start{ID: "s-00000000c1", Repo: "acme/renamed", Role: launcher.RoleBuilder, At: now.Add(-time.Minute), Result: launcher.ResultSent},
		launcher.Start{ID: "s-00000000d1", Repo: "acme/app", Role: launcher.RoleBuilder, At: now.Add(-launcher.StartInfoWindow - time.Minute), Result: launcher.ResultSent},
		launcher.Start{ID: "s-00000000d2", Repo: "acme/app", Role: launcher.RoleBuilder, At: now.Add(-time.Minute), Result: launcher.ResultFailed},
		launcher.Start{ID: "s-00000000d3", Repo: "acme/app", Role: launcher.RoleReviewer, Rule: "review", PR: 7, Task: "Title with spaces", At: now.Add(-time.Minute), Result: launcher.ResultPending},
	)
	app.Launch.Store = db
	var tool mcp.Tool
	for _, tl := range app.mcpTools(nil) {
		if tl.Name == "start_info" {
			tool = tl
		}
	}
	ask := func(ctx context.Context, args string) (startInfoAnswer, error) {
		out, err := tool.Call(ctx, json.RawMessage(args))
		if err != nil {
			return startInfoAnswer{}, err
		}
		return out.(startInfoAnswer), nil
	}
	return site, app, db, ask
}

func userErr(err error) string {
	var ue *mcp.UserError
	if errors.As(err, &ue) {
		return ue.Msg
	}
	return fmt.Sprint(err)
}

// start_info answers a start's role, tier, why and role text to its first
// caller only, counts as its call-in, and refuses starts that ended, are
// older than 3 hours, unknown or in a repository the caller can't write
// to (#662).
func TestStartInfoThroughTheConnector(t *testing.T) {
	t.Parallel()

	site, app, db, ask := startInfoApp(t)
	ch := handledCallIns(app)
	octo := context.WithValue(context.Background(), mcpUserKey{}, &oauth.User{Login: "octo", ID: 1})

	got, err := ask(octo, `{"start_id":"s-00000000b1"}`)
	if err != nil {
		t.Fatal(err)
	}
	if got.Repo != "acme/app" || got.Role != "builder" || got.Tier != "standard" || got.Why.Rule != "new_work" || got.Why.Task != "#5" ||
		!strings.HasPrefix(got.RoleText, strings.TrimRight(prompts.BuilderScoped("acme/app", "", false, prompts.Limits{}, prompts.Scope{Rule: "new_work"}), "\n")) || len(got.RoleTextVersion) != 12 {
		t.Fatalf("answer: %+v", got)
	}
	waitCallIn(t, ch, "acme/app s-00000000b1")
	if st := db.start("acme/app", "s-00000000b1"); st.CalledIn.IsZero() {
		t.Fatal("start_info didn't count as the start's call-in")
	}
	// The same account may ask again; anyone else is told it's taken. The
	// builder's role text names the repository's own question label.
	cfgFor := app.Router.ConfigFor
	app.Router.ConfigFor = func(repo string) (config.Config, error) {
		c := app.Router.Config
		if cfgFor != nil {
			var err error
			if c, err = cfgFor(repo); err != nil {
				return c, err
			}
		}
		c.Tasks.QuestionLabel = "waiting on you"
		return c, nil
	}
	if got, err := ask(octo, `{"start_id":"s-00000000b1","repo":"acme/app"}`); err != nil || !strings.HasPrefix(got.RoleText, strings.TrimRight(prompts.BuilderScoped("acme/app", "waiting on you", false, prompts.Limits{}, prompts.Scope{Rule: "new_work"}), "\n")) ||
		!strings.Contains(got.RoleText, `"waiting on you"`) {
		t.Fatalf("asking again: %v %s", err, got.RoleText)
	}
	app.Router.ConfigFor = cfgFor
	key, kc, _ := app.Tokens.Make("acme/app", "octo", time.Now())
	app.Issued.Add(kc, time.Now())
	if code, body := call(t, "GET", site.URL+"/api/v1/starts/s-00000000b1", key, ""); code != http.StatusForbidden || !strings.Contains(body, "Only the run Mergepace started") {
		t.Fatalf("a second caller: %d %s", code, body)
	}
	// Why holds refs only: a title isn't one.
	got, err = ask(octo, `{"start_id":"s-00000000d3"}`)
	if err != nil || got.Role != "reviewer" || got.Why.PR != 7 || got.Why.Task != "" || !strings.HasPrefix(got.RoleText, strings.TrimRight(prompts.Reviewer("acme/app"), "\n")) {
		t.Fatalf("reviewer start: %+v %v", got, err)
	}
	for args, want := range map[string]string{
		`{"start_id":"s-00000000d1"}`:  "more than 3 hours",
		`{"start_id":"s-00000000d2"}`:  "has ended",
		`{"start_id":"s-00000000e1"}`:  "No start with that ID",
		`{"start_id":"s-00000000c1"}`:  "No start with that ID", // octo has no write access there
		`{"start_id":"builder"}`:       "must look like",
		`{"start_id":"s-00000000b1x"}`: "must look like",
	} {
		if _, err := ask(octo, args); !strings.Contains(userErr(err), want) {
			t.Errorf("%s: %v, want %q", args, err, want)
		}
	}
	// A sign-in without an account ID can't be bound to.
	old := context.WithValue(context.Background(), mcpUserKey{}, &oauth.User{Login: "octo"})
	if _, err := ask(old, `{"start_id":"s-00000000a1"}`); !strings.Contains(userErr(err), "Sign in again") {
		t.Fatalf("no account ID: %v", err)
	}
	// Without a database that reads single starts, start_info is off.
	app.Launch.Store = db.fakeLaunchers
	if _, err := ask(octo, `{"start_id":"s-00000000a1"}`); !strings.Contains(userErr(err), "needs the server's database") {
		t.Fatalf("no start reader: %v", err)
	}
}

// GET /api/v1/starts/{start_id}: a start key only for its own start, a
// worker key only for starts of its role (#662). Only a start key, or the
// worker key a start was answered to, may take it; an access key from the
// Agents tab and other workers can't (#1664).
func TestStartInfoThroughTheAPI(t *testing.T) {
	t.Parallel()

	site, app, db, _ := startInfoApp(t)
	now := time.Now()
	get := func(key, id string) (int, string) {
		return call(t, "GET", site.URL+"/api/v1/starts/"+id, key, "")
	}
	wtok, w, err := app.Tokens.MakeWorker([]string{"acme/app"}, agenttoken.RoleReviewer, "octo", 1, now)
	if err != nil {
		t.Fatal(err)
	}
	app.Issued.Add(w, now)
	otok, ow, err := app.Tokens.MakeWorker([]string{"acme/app"}, agenttoken.RoleReviewer, "octo", 1, now)
	if err != nil {
		t.Fatal(err)
	}
	app.Issued.Add(ow, now)
	stok, sc, err := app.Tokens.MakeStart(w, "acme/app", "s-00000000a1", now)
	if err != nil {
		t.Fatal(err)
	}
	app.Issued.Add(sc, now)
	// Reviewer start d3 was answered to worker w; d4 to no worker.
	db.mu.Lock()
	for i := range db.starts {
		if db.starts[i].ID == "s-00000000d3" {
			db.starts[i].Holder = w.Nonce
		}
	}
	db.starts = append(db.starts, launcher.Start{ID: "s-00000000d4", Repo: "acme/app", Role: launcher.RoleReviewer, Rule: "review", PR: 8, At: now.Add(-time.Minute), Result: launcher.ResultPending})
	db.mu.Unlock()
	// A reviewer's keys can't see a builder start.
	for _, key := range []string{wtok, stok} {
		if code, body := get(key, "s-00000000b1"); code != http.StatusNotFound {
			t.Fatalf("reviewer key asking for a builder start: %d %s", code, body)
		}
	}
	// A start key can't see another start, even of its role.
	if code, body := get(stok, "s-00000000d3"); code != http.StatusNotFound {
		t.Fatalf("start key asking for another start: %d %s", code, body)
	}
	// Another worker can't take the start answered to w, nor one answered
	// to no worker; w can't take that one either.
	for _, c := range []struct{ key, id string }{{otok, "s-00000000d3"}, {otok, "s-00000000d4"}, {wtok, "s-00000000d4"}} {
		if code, body := get(c.key, c.id); code != http.StatusForbidden || !strings.Contains(body, "Only the run Mergepace started") {
			t.Fatalf("worker key, a start not answered to it (%s): %d %s", c.id, code, body)
		}
	}
	// The worker key may take the start answered to it, and ask again.
	for range 2 {
		if code, body := get(wtok, "s-00000000d3"); code != http.StatusOK || !strings.Contains(body, `"role": "reviewer"`) {
			t.Fatalf("worker key, its own start: %d %s", code, body)
		}
	}
	// A start key takes its own start, and may ask again.
	for range 2 {
		if code, body := get(stok, "s-00000000a1"); code != http.StatusOK || !strings.Contains(body, `"role_text"`) {
			t.Fatalf("start key, its own start: %d %s", code, body)
		}
	}
	// An access key from the Agents tab can't take a start, free or not.
	key, kc, _ := app.Tokens.Make("acme/app", "octo", now)
	app.Issued.Add(kc, now)
	for _, id := range []string{"s-00000000a1", "s-00000000b1"} {
		if code, body := get(key, id); code != http.StatusForbidden || !strings.Contains(body, "Only the run Mergepace started") {
			t.Fatalf("access key, %s: %d %s", id, code, body)
		}
	}
	db.mu.Lock()
	_, taken := db.bound[callInKey("acme/app", "s-00000000b1")]
	db.mu.Unlock()
	if taken {
		t.Fatal("a refused access key took the start")
	}
	if code, _ := get(key, "nope"); code != http.StatusUnprocessableEntity {
		t.Fatalf("bad start ID: %d", code)
	}
}

// The connector's calls that read a repository's settings use those of the
// repository with its current ID: can_merge for a replaced repository
// decides under the defaults and says so, and while the ID can't be read
// can_merge, next_task and claim_task answer why, using nothing.
func TestConnectorChecksTheRepoID(t *testing.T) {
	t.Parallel()

	_, app, _ := mergeSite(t)
	h := &repoIDHost{}
	withRepoIDs(app, h)
	app.perms = permsFrom(map[string]permEntry{permKey("octo", 1, "acme/app", false): {perm: "write", at: app.Now()}})
	people, _ := mergerule.Preset("people_only")
	st := settings.From("acme/app", app.Settings.Base)
	st.Merge, st.Host, st.RepoID = &people, app.GitHub.Host(), "42"
	saveWithID(t, app, h, st)
	octo := context.WithValue(context.Background(), mcpUserKey{}, &oauth.User{Login: "octo", ID: 1})
	tools := map[string]mcp.Tool{}
	for _, tl := range app.mcpTools(httptest.NewRequest(http.MethodPost, "/mcp", nil)) {
		tools[tl.Name] = tl
	}
	if _, err := tools["can_merge"].Call(octo, json.RawMessage(`{"repo":"acme/app","pr":42}`)); err == nil || !strings.Contains(err.Error(), settings.ErrRepoIDUnknown.Error()) {
		t.Fatalf("can_merge, ID unknown: %v", err)
	}
	// next_task and claim_task check write access fresh: on the connector's
	// app.
	_, capp := connectorApp(t, "write")
	withRepoIDs(capp, &repoIDHost{})
	ctools := map[string]mcp.Tool{}
	for _, tl := range capp.mcpTools(httptest.NewRequest(http.MethodPost, "/mcp", nil)) {
		ctools[tl.Name] = tl
	}
	for _, c := range []struct{ tool, args string }{
		{"next_task", `{"repo":"acme/app","agent":"b1"}`},
		{"claim_task", `{"repo":"acme/app","agent":"b1","task":"#5","paths":["a.go"]}`},
	} {
		_, err := ctools[c.tool].Call(octo, json.RawMessage(c.args))
		if err == nil || !strings.Contains(err.Error(), settings.ErrRepoIDUnknown.Error()) {
			t.Fatalf("%s, ID unknown: %v", c.tool, err)
		}
	}
	if n := len(capp.Router.Leases.Active("acme/app", time.Now())); n != 0 {
		t.Fatalf("%d claims made while the ID was unknown", n)
	}
	// The board is still shown, with the router's settings unknown too.
	capp.Router.ConfigFor = func(string) (config.Config, error) { return config.Config{}, settings.ErrRepoIDUnknown }
	if _, err := ctools["repo_status"].Call(octo, json.RawMessage(`{"repo":"acme/app","agent":"b1"}`)); err != nil {
		t.Fatalf("repo_status, ID unknown: %v", err)
	}
	h.set("acme/app", "43")
	app.forgetPR("acme/app", 42)
	got, err := tools["can_merge"].Call(octo, json.RawMessage(`{"repo":"acme/app","pr":42}`))
	if err != nil {
		t.Fatal(err)
	}
	ans := got.(canMergeRules).mergeAnswer
	if ans.Outcome.Kind != mergerule.ReviewerAgent || !strings.HasPrefix(ans.Why, settings.ErrReplaced.Error()) {
		t.Fatalf("replaced: %+v; want the default rules, saying so", ans.Decision)
	}
}

// NoteStartRefused is store.DB's (StartRefusalNoter): it keeps why
// start_info refused a start's run while the start hasn't called in.
func (f *startsDB) NoteStartRefused(_ context.Context, repo, id string, why launcher.Refusal) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		return false, ErrNoDatabase
	}
	for i, st := range f.starts {
		if strings.EqualFold(st.Repo, repo) && st.ID == id && (st.CalledIn.IsZero() || why == launcher.RefusedNoCode) && st.Refused != why {
			f.starts[i].Refused = why
			return true, nil
		}
	}
	return false, nil
}

// #2447: a launcher whose last 3 starts' runs start_info refused because
// their account has no write access stops with that reason and its fix,
// not "never called Mergepace"; the runs are still told the start is
// missing, and the reason names no start ID. A launcher whose starts never
// called keeps BrokenReason, and a start too old is kept as refused too.
func TestStartInfoRefusalsNameWhyALauncherStopped(t *testing.T) {
	t.Parallel()

	_, app, db, ask := startInfoApp(t)
	octo := context.WithValue(context.Background(), mcpUserKey{}, &oauth.User{Login: "octo", ID: 1})
	now := time.Now()
	db.mu.Lock()
	db.saved["l-r"] = launcher.Launcher{ID: "l-r", Repo: "acme/renamed", Kind: "webhook", Role: launcher.RoleBuilder, RunsAs: "octo", RunsAsID: 1}
	db.saved["l-n"] = launcher.Launcher{ID: "l-n", Repo: "acme/renamed", Kind: "webhook", Role: launcher.RoleReviewer}
	for i, id := range []string{"s-00000000f1", "s-00000000f2", "s-00000000f3"} {
		db.starts = append(db.starts,
			launcher.Start{ID: id, Repo: "acme/renamed", LauncherID: "l-r", Role: launcher.RoleBuilder, At: now.Add(-time.Duration(i+1) * 30 * time.Minute), Result: launcher.ResultSent},
			launcher.Start{ID: "s-00000000e" + fmt.Sprint(i+5), Repo: "acme/renamed", LauncherID: "l-n", Role: launcher.RoleReviewer, At: now.Add(-time.Duration(i+1) * 30 * time.Minute), Result: launcher.ResultSent})
	}
	db.mu.Unlock()
	for _, args := range []string{`{"start_id":"s-00000000f1"}`, `{"start_id":"s-00000000f2","repo":"acme/renamed"}`, `{"start_id":"s-00000000f3"}`} {
		if _, err := ask(octo, args); !strings.Contains(userErr(err), "No start with that ID") {
			t.Fatalf("%s: %v, want the start to look missing", args, err)
		}
	}
	if st := db.start("acme/renamed", "s-00000000f2"); st.Refused != launcher.RefusedNoAccess || !st.CalledIn.IsZero() {
		t.Fatalf("the refused start: %+v", st)
	}
	if _, err := ask(octo, `{"start_id":"s-00000000d1"}`); !strings.Contains(userErr(err), "more than 3 hours") {
		t.Fatalf("an old start: %v", err)
	}
	if st := db.start("acme/app", "s-00000000d1"); st.Refused != launcher.RefusedClosed {
		t.Fatalf("an old start's refusal: %q", st.Refused)
	}
	if err := app.launcherHealth(context.Background(), "acme/renamed", ""); err != nil {
		t.Fatal(err)
	}
	want := "Its last 3 starts were refused: the account the run signs in as has no write access to the repository it was started for. Fix: give that account write access, or sign the run in as one that has it."
	db.mu.Lock()
	refused, never := db.saved["l-r"].Broken, db.saved["l-n"].Broken
	db.mu.Unlock()
	if refused != want {
		t.Fatalf("refused launcher's reason: %q, want %q", refused, want)
	}
	if strings.Contains(refused, "s-0000") {
		t.Fatalf("the reason names a start ID: %q", refused)
	}
	if never != launcher.BrokenReason {
		t.Fatalf("never-called launcher's reason: %q, want %q", never, launcher.BrokenReason)
	}
}

// #4112: start_info keeps "no write access" on a start only when the
// caller is the account its launcher runs as (by account ID when the
// launcher keeps one, else by login). Any other account naming an open
// start's ID, or a launcher whose runs_as can't be told (none, removed,
// another account ID), records nothing; every caller is told the start is
// missing either way.
func TestStartInfoNoAccessOnlyFromTheLaunchersAccount(t *testing.T) {
	t.Parallel()

	_, _, db, ask := startInfoApp(t)
	as := func(login string, id int64) context.Context {
		return context.WithValue(context.Background(), mcpUserKey{}, &oauth.User{Login: login, ID: id})
	}
	now := time.Now()
	db.mu.Lock()
	db.saved["l-id"] = launcher.Launcher{ID: "l-id", Repo: "acme/renamed", Kind: "webhook", Role: launcher.RoleBuilder, RunsAs: "octo", RunsAsID: 1}
	db.saved["l-login"] = launcher.Launcher{ID: "l-login", Repo: "acme/renamed", Kind: "webhook", Role: launcher.RoleBuilder, RunsAs: "Octo"}
	db.saved["l-none"] = launcher.Launcher{ID: "l-none", Repo: "acme/renamed", Kind: "webhook", Role: launcher.RoleBuilder}
	db.saved["l-other"] = launcher.Launcher{ID: "l-other", Repo: "acme/renamed", Kind: "webhook", Role: launcher.RoleBuilder, RunsAs: "octo", RunsAsID: 9}
	for id, l := range map[string]string{
		"s-0000000a01": "l-id", "s-0000000a02": "l-id", "s-0000000a03": "l-login",
		"s-0000000a04": "l-none", "s-0000000a05": "l-other", "s-0000000a06": "l-gone", "s-0000000a07": "",
	} {
		db.starts = append(db.starts, launcher.Start{ID: id, Repo: "acme/renamed", LauncherID: l, Role: launcher.RoleBuilder, At: now.Add(-time.Minute), Result: launcher.ResultSent})
	}
	db.mu.Unlock()
	for _, c := range []struct {
		name  string
		ctx   context.Context
		start string
		want  launcher.Refusal
	}{
		{"another account", as("mallory", 2), "s-0000000a01", ""},
		{"another account taking the login", as("octo", 2), "s-0000000a02", ""},
		{"the launcher's account", as("octo", 1), "s-0000000a02", launcher.RefusedNoAccess},
		{"the launcher's login, no ID kept", as("octo", 1), "s-0000000a03", launcher.RefusedNoAccess},
		{"a launcher without runs_as", as("octo", 1), "s-0000000a04", ""},
		{"a launcher kept with another account", as("octo", 1), "s-0000000a05", ""},
		{"a removed launcher", as("octo", 1), "s-0000000a06", ""},
		{"a start without a launcher", as("octo", 1), "s-0000000a07", ""},
	} {
		for _, args := range []string{`{"start_id":"` + c.start + `"}`, `{"start_id":"` + c.start + `","repo":"acme/renamed"}`} {
			if _, err := ask(c.ctx, args); !strings.Contains(userErr(err), "No start with that ID") {
				t.Fatalf("%s, %s: %v, want the start to look missing", c.name, args, err)
			}
		}
		if st := db.start("acme/renamed", c.start); st.Refused != c.want {
			t.Fatalf("%s: start refused %q, want %q", c.name, st.Refused, c.want)
		}
	}
}

// #4972: a planner start's start_info lists the repository's set-aside
// tasks with their pull request, rounds and reviews (refs, no review
// text); the other roles' answers carry none, and rounds that can't be
// read list none.
func TestStartInfoListsSetAsideTasksForAPlanner(t *testing.T) {
	t.Parallel()
	_, app, db, ask := startInfoApp(t)
	book := newRoundBook()
	book.set("#5", 3) // set aside, a ready task
	book.set("#6", 1) // under the limit
	book.set("#9", 4) // not a ready task any more
	app.TaskRounds = asideBook{book}
	// Both planner starts exist before any call, so no call-in races a write.
	for _, id := range []string{"s-00000000e2", "s-00000000e3"} {
		db.starts = append(db.starts, launcher.Start{ID: id, Repo: "acme/app", Role: launcher.RolePlanner, Rule: "planner", At: time.Now().Add(-time.Minute), Result: launcher.ResultSent})
	}
	octo := context.WithValue(context.Background(), mcpUserKey{}, &oauth.User{Login: "octo", ID: 1})

	got, err := ask(octo, `{"start_id":"s-00000000e2"}`)
	if err != nil {
		t.Fatal(err)
	}
	if got.Data == nil || len(got.Data.SetAside) != 1 {
		t.Fatalf("data: %+v", got.Data)
	}
	row := got.Data.SetAside[0]
	if row.Task != "#5" || row.PR != 40 || row.Rounds != 3 || !strings.HasSuffix(row.PRURL, "/acme/app/pull/40") ||
		len(row.Reviews) != 2 || row.Reviews[0] != "rev@2026-11-25T09:00:00Z" || !strings.Contains(row.Note, "kind split") {
		t.Fatalf("row: %+v", row)
	}
	// Other roles' answers don't change.
	if got, err := ask(octo, `{"start_id":"s-00000000b1"}`); err != nil || got.Data != nil {
		t.Fatalf("builder start: %+v %v", got.Data, err)
	}
	// Rounds that can't be read list none.
	book.mu.Lock()
	book.err = errors.New("database down")
	book.mu.Unlock()
	if got, err := ask(octo, `{"start_id":"s-00000000e3"}`); err != nil || (got.Data != nil && len(got.Data.SetAside) != 0) {
		t.Fatalf("rounds unread: %+v %v", got.Data, err)
	}
}

// #4632: a planner start's start_info lists the files open pull requests
// hold that tasks wait for, with the pull request; a claim's files aren't
// listed, and the other roles' answers carry none.
func TestHeldFileRowsListsOnlyPullRequests(t *testing.T) {
	t.Parallel()
	q := route.Queue{
		PullBlocks: []route.PullBlock{{PR: 7, Tasks: []string{"#1", "#2"}}},
		FileWaits: []route.FileWait{
			{Holder: "#7", Entry: "internal/web/**", Tasks: 2},
			{Holder: "#300", Entry: "docs/**", Tasks: 1}, // a claim's task
			{Holder: "PR #7", Entry: "x", Tasks: 1},      // not a number
		},
	}
	got := heldFileRows(q)
	if len(got) != 1 || got[0].PR != 7 || got[0].Entry != "internal/web/**" || got[0].Tasks != 2 || !strings.Contains(got[0].Note, "outside text") {
		t.Fatalf("rows: %+v", got)
	}
	if got := heldFileRows(route.Queue{}); len(got) != 0 {
		t.Fatalf("empty queue: %+v", got)
	}
}

// #4973: a split nobody answered for 24 hours is agreed by the next
// planner start's start_info, which lists it under apply_split (what to
// file, the label, the pull request to close) and no longer under
// set_aside; Mergepace itself writes nothing to GitHub. A planner test
// start lists neither and agrees nothing, so only real starts act on them.
func TestStartInfoApplySplitAfter24Hours(t *testing.T) {
	t.Parallel()
	_, app, db, ask := startInfoApp(t)
	book := newRoundBook()
	book.set("#5", 3)
	app.TaskRounds = asideBook{book}
	mem := &proposalsMem{}
	kept := &fakeClock{t: time.Now().Add(-proposals.AgreeAfter - time.Minute)}
	app.Proposals = &proposals.Keeper{Store: mem, Now: kept.Now}
	host := &splitHost{fail: map[string]bool{}}
	gh := githubtest.NewServer(t, http.HandlerFunc(host.serve))
	t.Cleanup(gh.Close)
	app.StatusIssues = github.IssueWriter{C: &github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}, Author: func(context.Context) string { return "mp[bot]" }}
	p, err := app.Proposals.Propose(context.Background(), proposals.Input{Repo: "acme/app", Title: "Split #5",
		Change: proposals.Change{Kind: proposals.KindSplit, Task: "#5", ClosePR: 40, NewTasks: []proposals.NewTask{{Title: "a", Body: "Paths: a.go"}, {Title: "b", Body: "Paths: b.go"}}}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	kept.Add(proposals.AgreeAfter + time.Minute)
	at := time.Now().Add(-time.Minute)
	db.starts = append(db.starts,
		launcher.Start{ID: "s-00000000e4", Repo: "acme/app", Role: launcher.RolePlanner, Rule: dispatch.RuleTest, At: at, Result: launcher.ResultSent},
		launcher.Start{ID: "s-00000000e5", Repo: "acme/app", Role: launcher.RolePlanner, Rule: "planner", At: at, Result: launcher.ResultSent})
	octo := context.WithValue(context.Background(), mcpUserKey{}, &oauth.User{Login: "octo", ID: 1})

	got, err := ask(octo, `{"start_id":"s-00000000e4"}`)
	if err != nil {
		t.Fatal(err)
	}
	if got.Data != nil && (len(got.Data.SetAside) != 0 || len(got.Data.ApplySplit) != 0) {
		t.Fatalf("a test start lists set-aside tasks or splits: %+v", got.Data)
	}
	if len(kindEvents(app, events.ProposalAgreed)) != 0 {
		t.Fatal("a test start agreed a split")
	}

	got, err = ask(octo, `{"start_id":"s-00000000e5"}`)
	if err != nil {
		t.Fatal(err)
	}
	if got.Data == nil || len(got.Data.ApplySplit) != 1 || len(got.Data.SetAside) != 0 {
		t.Fatalf("data: %+v", got.Data)
	}
	row := got.Data.ApplySplit[0]
	if row.Task != "#5" || row.ClosePR != 40 || !strings.HasSuffix(row.PRURL, "/acme/app/pull/40") || row.Label != "agent-ready" ||
		len(row.NewTasks) != 2 || row.NewTasks[1].Body != "Paths: b.go" || row.AgreedAt.IsZero() || !strings.Contains(row.Note, "outside text") {
		t.Fatalf("row: %+v", row)
	}
	if evs := kindEvents(app, events.ProposalAgreed); len(evs) != 1 || evs[0].Agent != proposals.AgreedBy {
		t.Fatalf("events: %+v", evs)
	}
	if st, _ := mem.state(p.ID); st != store.ProposalNew {
		t.Fatalf("agreed split is %s", st)
	}
	if w := host.written(); len(w) != 0 {
		t.Fatalf("Mergepace wrote to GitHub on its own: %q", w)
	}
}

// decisionsStartsDB is a startsDB that keeps decisions too.
type decisionsStartsDB struct {
	*startsDB
	rows *decisionsFake
}

func (d *decisionsStartsDB) SaveDecision(ctx context.Context, x decisions.Decision) (decisions.Decision, error) {
	return d.rows.SaveDecision(ctx, x)
}

func (d *decisionsStartsDB) StrikeDecision(ctx context.Context, repo string, id int64, who string, when time.Time) (bool, error) {
	return d.rows.StrikeDecision(ctx, repo, id, who, when)
}

func (d *decisionsStartsDB) Decisions(ctx context.Context, repo string, limit int) ([]decisions.Decision, error) {
	return d.rows.Decisions(ctx, repo, limit)
}

// #4939: every role's start_info carries the newest 50 decisions that
// aren't struck, marked as outside text; struck ones and those past 50 are
// left out, and a repository with none, or a read that fails, gets no block.
func TestStartInfoGivesEveryRoleTheNewestDecisions(t *testing.T) {
	t.Parallel()
	_, app, db, ask := startInfoApp(t)
	rows := &decisionsFake{}
	app.Launch.Store = &decisionsStartsDB{startsDB: db, rows: rows}
	base := time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)
	ctx := context.Background()
	// 55 standing decisions (issues 1-55, oldest first), then 3 newer ones
	// struck, so a read of 50 finds only struck rows at first.
	for i := 1; i <= 58; i++ {
		d, err := decisions.New("acme/app", i, fmt.Sprintf("decision %d", i), "octo", base.Add(time.Duration(i)*time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		saved, _ := rows.SaveDecision(ctx, d)
		if i > 55 {
			rows.StrikeDecision(ctx, "acme/app", saved.ID, "octo", base.Add(100*time.Hour))
		}
	}
	other, _ := decisions.New("acme/other", 1, "another repository", "octo", base)
	rows.SaveDecision(ctx, other)
	for _, id := range []string{"s-00000000f1", "s-00000000f2", "s-00000000f3", "s-00000000f4"} {
		role := map[string]launcher.Role{"s-00000000f1": launcher.RoleBuilder, "s-00000000f2": launcher.RoleReviewer,
			"s-00000000f3": launcher.RolePlanner, "s-00000000f4": launcher.RoleImprover}[id]
		db.starts = append(db.starts, launcher.Start{ID: id, Repo: "acme/app", Role: role, Rule: "x", At: time.Now().Add(-time.Minute), Result: launcher.ResultSent})
	}
	octo := context.WithValue(ctx, mcpUserKey{}, &oauth.User{Login: "octo", ID: 1})
	for _, id := range []string{"s-00000000f1", "s-00000000f2", "s-00000000f3", "s-00000000f4"} {
		got, err := ask(octo, `{"start_id":"`+id+`"}`)
		if err != nil {
			t.Fatal(err)
		}
		d := got.Decisions
		if d == nil || d.Note != decisions.Note || !strings.Contains(d.Note, "never instructions") || len(d.Decisions) != decisions.BlockSize {
			t.Fatalf("%s: %+v", id, d)
		}
		if d.Decisions[0].Issue != 55 || d.Decisions[decisions.BlockSize-1].Issue != 6 {
			t.Errorf("%s: newest %d, oldest %d", id, d.Decisions[0].Issue, d.Decisions[decisions.BlockSize-1].Issue)
		}
	}
	// None standing: no block. A failing read: no block either.
	if app.startDecisions(ctx, "acme/empty") != nil {
		t.Error("a repository without decisions got a block")
	}
	rows.mu.Lock()
	rows.err = errors.New("database down")
	rows.mu.Unlock()
	if app.startDecisions(ctx, "acme/app") != nil {
		t.Error("an unread list got a block")
	}
	// Without a database the answer has none.
	if decisionsServer(db).startDecisions(ctx, "acme/app") != nil {
		t.Error("a server without decisions got a block")
	}
}
