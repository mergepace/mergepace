package web

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/mcp"
	"github.com/mergepace/mergepace/internal/oauth"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/usage"
)

type fakeUsage struct {
	mu   sync.Mutex
	got  []usage.Report
	meta []store.UsageMeta
	ids  map[string]bool
	// by: each stored report_id's index in got, to tell a repeat from
	// another sender's report under the same ID (as the store does).
	by map[string]int
}

func (f *fakeUsage) AddUsageReport(_ context.Context, r usage.Report, m store.UsageMeta) (int64, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	k := strings.ToLower(r.Repo) + " " + r.ReportID
	if f.ids[k] {
		if i, ok := f.by[k]; ok && (!strings.EqualFold(f.got[i].StartID, r.StartID) || !strings.EqualFold(f.meta[i].Login, m.Login)) {
			return 0, false, store.ErrReportIDTaken
		}
		return 1, false, nil
	}
	f.ids[k] = true
	f.got, f.meta = append(f.got, r), append(f.meta, m)
	if f.by == nil {
		f.by = map[string]int{}
	}
	f.by[k] = len(f.got) - 1
	return int64(len(f.got)), true, nil
}

// UsageReports is the saved reports received in [from, to), as the store's.
func (f *fakeUsage) UsageReports(_ context.Context, repo string, from, to time.Time) ([]store.UsageReport, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []store.UsageReport
	for i, r := range f.got {
		if at := f.meta[i].ReceivedAt; strings.EqualFold(r.Repo, repo) && !at.Before(from) && at.Before(to) {
			out = append(out, store.UsageReport{ID: int64(i + 1), Report: r, ReceivedAt: at, Login: f.meta[i].Login})
		}
	}
	return out, nil
}

// #288: who may report what, and the answers.
func TestUsageReports(t *testing.T) {
	t.Parallel()

	app, u, db := launcherServer(t)
	srv := strings.TrimSuffix(u, "/api/v1/launchers")
	now := time.Now()
	app.Now = func() time.Time { return now }
	report := func(key, body string) (int, map[string]any) { return post(t, srv+"/api/v1/usage", key, body) }
	body := func(id, start string) string {
		b := `{"repo":"acme/app","report_id":"` + id + `","agent":"rev/Builder-A-s-0000abcd","tokens":{"read":10}`
		if start != "" {
			b += `,"start_id":"` + start + `"`
		}
		return b + `}`
	}
	if st, out := report(sharedToken, body("r1", "")); st != http.StatusServiceUnavailable || !strings.Contains(out["error"].(string), "DATABASE_URL") {
		t.Fatalf("no database: %d %v", st, out)
	}
	fu := &fakeUsage{ids: map[string]bool{}}
	app.Usage = fu
	if st, _ := report(sharedToken, body("r1", "")); st != http.StatusAccepted {
		t.Fatalf("accepted: %d", st)
	}
	if st, _ := report(sharedToken, body("r1", "")); st != http.StatusOK {
		t.Fatalf("repeated: %d", st)
	}
	if st, out := report(sharedToken, `{"repo":"acme/app","report_id":"r2","tokens":{"read":1},"prompt":"x"}`); st != http.StatusUnprocessableEntity || !strings.Contains(out["error"].(string), "prompt") {
		t.Fatalf("unknown field: %d %v", st, out)
	}
	// Start IDs: only the repository's recent starts.
	if st, _ := report(sharedToken, body("r3", "s-0000abcd")); st != http.StatusUnprocessableEntity {
		t.Fatalf("unknown start: %d", st)
	}
	db.starts = append(db.starts, launcher.Start{ID: "s-0000abcd", Repo: "acme/app", At: now.Add(-time.Hour)},
		launcher.Start{ID: "s-0000beef", Repo: "acme/other", At: now.Add(-time.Hour)},
		launcher.Start{ID: "s-0000dead", Repo: "acme/app", At: now.Add(-10 * time.Hour)})
	if st, _ := report(sharedToken, body("r3", "s-0000abcd")); st != http.StatusAccepted {
		t.Fatalf("known start: %d", st)
	}
	for _, s := range []string{"s-0000beef", "s-0000dead"} {
		if st, _ := report(sharedToken, body("r4"+s, s)); st != http.StatusUnprocessableEntity {
			t.Fatalf("start %s (another repository's, or too old): %d", s, st)
		}
	}
	// Stored with the stable name.
	if m := fu.meta[0]; m.Agent != "rev/builder-a" {
		t.Fatalf("stored name %q", m.Agent)
	}
	// Keys: an access key of another repository is refused; a start key
	// reports for its own start, filled in when left out.
	app.Tokens, _ = agenttoken.NewSigner(testKey)
	other, oc, _ := app.Tokens.Make("acme/other", "", now)
	app.Issued.Add(oc, now)
	if st, _ := report(other, body("r5", "")); st != http.StatusForbidden {
		t.Fatalf("key of another repository: %d", st)
	}
	_, w, _ := app.Tokens.MakeWorker([]string{"acme/app"}, "builder", "", 0, now)
	app.Issued.Add(w, now)
	sk, sc, _ := app.Tokens.MakeStart(w, "acme/app", "s-00001111", now)
	app.Issued.Add(sc, now)
	if st, _ := report(sk, body("r6", "s-0000abcd")); st != http.StatusForbidden {
		t.Fatalf("start key reporting another start: %d", st)
	}
	if st, _ := report(sk, body("r7", "")); st != http.StatusAccepted || fu.got[len(fu.got)-1].StartID != "s-00001111" {
		t.Fatalf("start key, own start: %d %+v", st, fu.got[len(fu.got)-1])
	}
	// A worker key can't report; a body over 16 KB is refused.
	wk, _, _ := listed(t, app)(app.Tokens.MakeWorker([]string{"acme/app"}, "builder", "", 0, now))
	if st, _ := report(wk, body("r8", "")); st != http.StatusForbidden && st != http.StatusUnauthorized {
		t.Fatalf("access key: %d", st)
	}
	if st, _ := report(sharedToken, `{"repo":"acme/app","report_id":"big","agent":"`+strings.Repeat("a", usageBody)+`","tokens":{"read":1}}`); st != http.StatusRequestEntityTooLarge {
		t.Fatalf("over 16 KB: %d", st)
	}
	// At most 600 an hour per repository.
	for i := len(fu.got) + 1; i < usagePerHour; i++ {
		report(sharedToken, body("x"+time.Duration(i).String(), ""))
	}
	if st, _ := report(sharedToken, body("over", "")); st != http.StatusTooManyRequests {
		t.Fatalf("over the hourly limit: %d", st)
	}
}

// A report that a run hit the code host's API limit is logged once, when
// it is new: not again for a repeat, and not for a report without a start
// (#573, #1405).
func TestCodeHostLimitReportLogged(t *testing.T) {
	t.Parallel()

	app, u, db := launcherServer(t)
	srv := strings.TrimSuffix(u, "/api/v1/launchers")
	now := time.Now()
	app.Now = func() time.Time { return now }
	logs := &lockedLog{}
	app.Log = slog.New(slog.NewTextHandler(logs, nil))
	app.Usage = &fakeUsage{ids: map[string]bool{}}
	db.starts = append(db.starts, launcher.Start{ID: "s-0000abcd", Repo: "acme/app", At: now.Add(-time.Hour)})
	const line = "a run hit the code host's API limit"
	report := func(id, start string) {
		t.Helper()
		b := `{"repo":"acme/app","report_id":"` + id + `","kind":"final","end":"code_host_limit","tokens":{"read":1}`
		if start != "" {
			b += `,"start_id":"` + start + `"`
		}
		if st, out := post(t, srv+"/api/v1/usage", sharedToken, b+`}`); st != http.StatusAccepted && st != http.StatusOK {
			t.Fatalf("report %s: %d %v", id, st, out)
		}
	}
	report("lim1", "s-0000abcd")
	if n := logs.count(line); n != 1 {
		t.Fatalf("logged %d times for a new report, want once", n)
	}
	if logs.count("start=s-0000abcd") != 1 {
		t.Fatal("the line doesn't name the start")
	}
	report("lim1", "s-0000abcd") // the same report again
	report("lim2", "")           // no start: no launcher to hold
	if n := logs.count(line); n != 1 {
		t.Fatalf("logged %d times, want once: not for a repeat or a report without a start", n)
	}
}

// #1644: a report ID is only a repeat from the same sender for the same
// start. Someone sending a run's predictable ID first gets that run's own
// report refused with 409, not taken as "already saved": the first report
// is left as it was and holds nothing.
func TestUsageReportIDTakenFirst(t *testing.T) {
	t.Parallel()

	app, u, db := launcherServer(t)
	srv := strings.TrimSuffix(u, "/api/v1/launchers")
	now := time.Now()
	app.Now = func() time.Time { return now }
	logs := &lockedLog{}
	app.Log = slog.New(slog.NewTextHandler(logs, nil))
	fu := &fakeUsage{ids: map[string]bool{}}
	app.Usage = fu
	app.Tokens, _ = agenttoken.NewSigner(testKey)
	db.starts = append(db.starts, launcher.Start{ID: "s-0000abcd", Repo: "acme/app", At: now.Add(-time.Hour)})
	key := func(login string) string {
		k, c, _ := app.Tokens.Make("acme/app", login, now)
		app.Issued.Add(c, now)
		return k
	}
	mallory, octo, octoAgain := key("mallory"), key("octo"), key("OCTO")
	_, w, _ := app.Tokens.MakeWorker([]string{"acme/app"}, "builder", "", 0, now)
	app.Issued.Add(w, now)
	sk, sc, _ := app.Tokens.MakeStart(w, "acme/app", "s-0000abcd", now)
	app.Issued.Add(sc, now)
	body := func(id, start, end string) string {
		return `{"repo":"acme/app","report_id":"` + id + `","start_id":"` + start + `","kind":"final","end":"` + end + `","tokens":{"read":1}}`
	}

	// The attacker sends the run's final report first.
	if st, out := post(t, srv+"/api/v1/usage", mallory, body("s-0000abcd-final", "s-0000abcd", "done")); st != http.StatusAccepted {
		t.Fatalf("first report: %d %v", st, out)
	}
	// The run's own report under that ID: refused, nothing held.
	st, out := post(t, srv+"/api/v1/usage", sk, body("s-0000abcd-final", "s-0000abcd", "code_host_limit"))
	want := "Report ID s-0000abcd-final was already used in acme/app by another sender or for another start. Send this report again with a new, random report_id."
	if st != http.StatusConflict || out["error"] != want {
		t.Fatalf("the run's own report: %d %v", st, out)
	}
	if len(fu.got) != 1 || fu.got[0].End != "done" || fu.meta[0].Login != "mallory" {
		t.Fatalf("stored: %+v %+v", fu.got, fu.meta)
	}
	if n := logs.count("a run hit the code host's API limit"); n != 0 {
		t.Fatalf("a launcher was held (%d log lines) for a refused report", n)
	}
	// Another login with the same start: refused too; the same sender
	// and start (login in any case): a repeat.
	if st, _ := post(t, srv+"/api/v1/usage", octo, body("s-0000abcd-final", "s-0000abcd", "done")); st != http.StatusConflict {
		t.Fatalf("another login, same start: %d", st)
	}
	if st, _ := post(t, srv+"/api/v1/usage", octo, body("rep-octo", "s-0000abcd", "done")); st != http.StatusAccepted {
		t.Fatalf("octo's own report: %d", st)
	}
	if st, out := post(t, srv+"/api/v1/usage", octoAgain, body("rep-octo", "s-0000abcd", "done")); st != http.StatusOK || out["status"] != "already saved" {
		t.Fatalf("the same sender and start again: %d %v", st, out)
	}
}

// #486: a start whose first call-in came through the connector takes usage
// reports only from that login, over the API through a key it made.
func TestUsageForAConnectorStart(t *testing.T) {
	t.Parallel()

	app, u, db := launcherServer(t)
	srv := strings.TrimSuffix(u, "/api/v1/launchers")
	now := time.Now()
	app.Now = func() time.Time { return now }
	app.Usage = &fakeUsage{ids: map[string]bool{}}
	app.Tokens, _ = agenttoken.NewSigner(testKey)
	db.starts = append(db.starts, launcher.Start{ID: "s-0000abcd", Repo: "acme/app", At: now.Add(-time.Hour), CalledIn: now, MCPLogin: "rev"})
	key := func(login string, id int64) string {
		tok, c, _ := app.Tokens.MakeBy("acme/app", login, id, now)
		app.Issued.Add(c, now)
		return tok
	}
	report := func(k, id string) (int, map[string]any) {
		return post(t, srv+"/api/v1/usage", k, `{"repo":"acme/app","report_id":"`+id+`","start_id":"s-0000abcd","tokens":{"read":1}}`)
	}
	if st, out := report(key("lead", 9), "a"); st != http.StatusForbidden || !strings.Contains(str(out["error"]), "only rev reports") {
		t.Fatalf("lead's key: %d %v", st, out)
	}
	if st, _ := report(sharedToken, "b"); st != http.StatusForbidden {
		t.Fatalf("server-wide access key: %d", st)
	}
	if st, out := report(key("Rev", 5), "c"); st != http.StatusAccepted {
		t.Fatalf("rev's key: %d %v", st, out)
	}
	// A start not called in yet whose launcher runs as rev: only rev's keys.
	db.saved["l-rev"] = launcher.Launcher{ID: "l-rev", Repo: "acme/app", RunsAs: "rev"}
	db.starts = append(db.starts, launcher.Start{ID: "s-0000cafe", Repo: "acme/app", LauncherID: "l-rev", At: now.Add(-time.Hour)})
	cafe := func(k, id string) (int, map[string]any) {
		return post(t, srv+"/api/v1/usage", k, `{"repo":"acme/app","report_id":"`+id+`","start_id":"s-0000cafe","tokens":{"read":1}}`)
	}
	if st, out := cafe(key("lead", 9), "e"); st != http.StatusForbidden || !strings.Contains(str(out["error"]), "runs are rev's") {
		t.Fatalf("lead's key, rev's launcher: %d %v", st, out)
	}
	if st, out := cafe(key("rev", 5), "f"); st != http.StatusAccepted {
		t.Fatalf("rev's key, rev's launcher: %d %v", st, out)
	}
	// A start key made from another login's worker key can't report for it.
	_, w, _ := app.Tokens.MakeWorker([]string{"acme/app"}, "builder", "lead", 9, now)
	app.Issued.Add(w, now)
	sk, sc, _ := app.Tokens.MakeStart(w, "acme/app", "s-0000abcd", now)
	app.Issued.Add(sc, now)
	if st, out := report(sk, "d"); st != http.StatusForbidden {
		t.Fatalf("lead's start key: %d %v", st, out)
	}
}

// #2055: a final report over POST /api/v1/usage ends its start's run
// only when the sender owns the start: not for another account's key,
// not for the server-wide key (refused for an owned start, accepted but
// ending nothing for a start nobody owns yet). The owner's report ends
// it, under the start's ID as saved.
func TestFinalUsageReportEndsOnlyOwnStart(t *testing.T) {
	t.Parallel()

	app, u, db := launcherServer(t)
	srv := strings.TrimSuffix(u, "/api/v1/launchers")
	now := time.Now()
	app.Now = func() time.Time { return now }
	app.Usage = &fakeUsage{ids: map[string]bool{}}
	app.Tokens, _ = agenttoken.NewSigner(testKey)
	db.starts = append(db.starts,
		launcher.Start{ID: "s-0000abcd", Repo: "acme/app", At: now.Add(-time.Hour), CalledIn: now, MCPLogin: "rev", MCPID: 5},
		launcher.Start{ID: "s-0000cafe", Repo: "acme/app", At: now.Add(-time.Hour)}) // nobody owns it yet
	key := func(login string, id int64) string {
		tok, c, _ := app.Tokens.MakeBy("acme/app", login, id, now)
		app.Issued.Add(c, now)
		return tok
	}
	final := func(k, id, start string) (int, map[string]any) {
		return post(t, srv+"/api/v1/usage", k, `{"repo":"acme/app","report_id":"`+id+`","start_id":"`+start+`","kind":"final","end":"done","tokens":{"read":1}}`)
	}
	ended := func(id string) bool { return !db.start("acme/app", id).Ended.IsZero() }
	// Each start's run holds a hand-out, so an end is recorded with the
	// start ID it ends (#2115).
	for i, id := range []string{"s-0000abcd", "s-0000cafe"} {
		app.Events.Add(dispatch.HandoutEvent("acme/app", dispatch.Handout{PR: 42 + i, Head: "abc123", StartID: id, At: now.Add(-time.Minute)}))
	}
	handoutEnds := func() []string {
		var out []string
		for _, e := range app.Events.KeptLonger("acme/app") {
			if e.Kind == events.ReviewHandoutEnded {
				out = append(out, e.Detail)
			}
		}
		return out
	}

	if st, out := final(key("lead", 9), "a", "s-0000abcd"); st != http.StatusForbidden {
		t.Fatalf("another account's key: %d %v", st, out)
	}
	if st, out := final(sharedToken, "b", "s-0000abcd"); st != http.StatusForbidden {
		t.Fatalf("the server-wide key, an owned start: %d %v", st, out)
	}
	if ended("s-0000abcd") {
		t.Fatal("a report from someone who doesn't own the start ended it")
	}
	if st, out := final(sharedToken, "c", "s-0000cafe"); st != http.StatusAccepted {
		t.Fatalf("the server-wide key, a start nobody owns: %d %v", st, out)
	}
	if ended("s-0000cafe") {
		t.Fatal("the server-wide key ended a start nobody owns")
	}
	if st, out := final(key("Rev", 5), "d", "s-0000abcd"); st != http.StatusAccepted {
		t.Fatalf("the owner's key: %d %v", st, out)
	}
	if !ended("s-0000abcd") {
		t.Fatal("the owner's final report didn't end its start")
	}
	if got := handoutEnds(); len(got) != 1 || got[0] != "- s-0000abcd run_ended" {
		t.Fatalf("hand-out ends %q, want one for s-0000abcd only", got)
	}
}

// #486: report_usage over the connector.
func TestReportUsageOverTheConnector(t *testing.T) {
	t.Parallel()

	_, app := connectorApp(t, "write")
	db := &fakeLaunchers{saved: map[string]launcher.Launcher{}}
	app.Launch.Store = db
	fu := &fakeUsage{ids: map[string]bool{}}
	now := time.Now()
	app.Now = func() time.Time { return now }
	handled := handledCallIns(app)
	var tool mcp.Tool
	for _, tl := range app.mcpTools(nil) {
		if tl.Name == "report_usage" {
			tool = tl
		}
	}
	if tool.Call == nil || !strings.Contains(tool.Description, "numbers only") {
		t.Fatalf("report_usage tool: %+v", tool)
	}
	octo := context.WithValue(context.Background(), mcpUserKey{}, &oauth.User{Login: "octo", ID: 1})
	call := func(body string) (any, error) { return tool.Call(octo, json.RawMessage(body)) }
	body := func(id, start string) string {
		agent := "b1"
		if start != "" {
			agent += "-" + start
		}
		b := `{"repo":"acme/app","report_id":"` + id + `","agent":"` + agent + `","tokens":{"read":3}`
		if start != "" {
			b += `,"start_id":"` + start + `"`
		}
		return b + `}`
	}
	if _, err := call(body("r0", "")); err == nil || !strings.Contains(err.Error(), "DATABASE_URL") {
		t.Fatalf("no database: %v", err)
	}
	app.Usage = fu
	if out, err := call(body("r1", "")); err != nil || out.(map[string]string)["status"] != "saved" {
		t.Fatalf("no start: %v %v", out, err)
	}
	if m := fu.meta[0]; m.Login != "octo" || m.Agent != "b1" {
		t.Fatalf("stored as %+v", m)
	}
	if _, err := call(`{"repo":"acme/app","report_id":"r2","tokens":{"read":1},"prompt":"x"}`); err == nil || !strings.Contains(err.Error(), "prompt") {
		t.Fatalf("a field that isn't a number: %v", err)
	}
	db.saved["l-octo"] = launcher.Launcher{ID: "l-octo", Repo: "acme/app", RunsAs: "octo"}
	db.saved["l-rival"] = launcher.Launcher{ID: "l-rival", Repo: "acme/app", RunsAs: "rival"}
	db.starts = []launcher.Start{
		{ID: "s-000000aa", Repo: "acme/app", LauncherID: "l-octo", At: now.Add(-time.Hour)},                // no call-in yet
		{ID: "s-000000dd", Repo: "acme/app", LauncherID: "l-rival", At: now.Add(-time.Hour)},               // no call-in, runs as rival
		{ID: "s-000000ee", Repo: "acme/app", LauncherID: "l-octo", At: now.Add(-time.Hour), CalledIn: now}, // a key's call came first
		{ID: "s-000000dd", Repo: "acme/app", LauncherID: "l-rival", At: now.Add(-time.Hour)},               // no call-in, rival's launcher
		{ID: "s-000000bb", Repo: "acme/app", At: now.Add(-time.Hour), CalledIn: now, MCPLogin: "rival"},    // another login's
		{ID: "s-000000cc", Repo: "acme/app", At: now.Add(-time.Hour), CalledIn: now},                       // called in with a key
	}
	// The report is the start's first call-in: octo's from now on.
	if _, err := call(body("r3", "s-000000aa")); err != nil {
		t.Fatalf("own start: %v", err)
	}
	if db.starts[0].MCPLogin != "octo" {
		t.Fatalf("call-in login: %+v", db.starts[0])
	}
	if _, err := call(body("r4", "s-000000bb")); err == nil || !strings.Contains(err.Error(), "only rival reports") {
		t.Fatalf("another login's start: %v", err)
	}
	if _, err := call(body("r5", "s-000000cc")); err == nil || !strings.Contains(err.Error(), "doesn't say whose connector sessions") {
		t.Fatalf("a start that called in with a key: %v", err)
	}
	// Naming a start whose launcher runs as someone else doesn't make it
	// octo's. The call still marks it called in (launcher health, #490),
	// without a login, once the call-in worker has handled it.
	if _, err := call(body("r7", "s-000000dd")); err == nil || !strings.Contains(err.Error(), "runs are rival's") {
		t.Fatalf("a start of rival's launcher: %v", err)
	}
	waitCallIn(t, handled, "acme/app s-000000dd")
	if st := db.start("acme/app", "s-000000dd"); st.MCPLogin != "" {
		t.Fatalf("rival's start was taken: %+v", st)
	}
	// Someone's access-key call naming octo's start first doesn't lock
	// octo out: the launcher runs as octo.
	if _, err := call(body("r9", "s-000000ee")); err != nil {
		t.Fatalf("octo's start after a key's call-in: %v", err)
	}
	if st := db.start("acme/app", "s-000000ee"); st.MCPLogin != "octo" {
		t.Fatalf("octo's report didn't tie the start: %+v", st)
	}
	// A long agent name is fine: the login doesn't count toward its length.
	if _, err := call(`{"repo":"acme/app","report_id":"r8","agent":"` + strings.Repeat("a", 58) + `","tokens":{"read":1}}`); err != nil {
		t.Fatalf("58-character agent name: %v", err)
	}
	// Write access is needed.
	_, reader := connectorApp(t, "read")
	reader.Usage = fu
	for _, tl := range reader.mcpTools(nil) {
		if tl.Name == "report_usage" {
			if _, err := tl.Call(octo, json.RawMessage(body("r6", ""))); err == nil {
				t.Fatal("read access reported usage")
			}
		}
	}
}

// fakeIgnore is fakeUsage that can also ignore reports (UsageIgnorer).
type fakeIgnore struct {
	*fakeUsage
	reports map[int64]string // id → start ID, all in acme/app
	ignored map[int64]string // id → who ignored it
	counts  []*store.BudgetCount
}

var _ UsageIgnorer = (*fakeIgnore)(nil)

func (f *fakeIgnore) IgnoreUsageReport(_ context.Context, repo string, id int64, by string, _ time.Time, count *store.BudgetCount) (store.IgnoredReport, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.counts = append(f.counts, count)
	start, ok := f.reports[id]
	if !ok || !strings.EqualFold(repo, "acme/app") {
		return store.IgnoredReport{}, nil
	}
	_, already := f.ignored[id]
	if !already {
		f.ignored[id] = by
	}
	return store.IgnoredReport{Found: true, Now: !already, StartID: start}, nil
}

// #289: "Ignore this report", for people with write access.
func TestIgnoreUsageReport(t *testing.T) {
	t.Parallel()

	srv, app, h, browser := signedInMergeSite(t)
	// Settings at levels, off until the test turns them on (and their
	// reads fail), set before any request so nothing reads them meanwhile.
	var levelsOn atomic.Bool
	app.UseLevels(func(context.Context) bool { return levelsOn.Load() }, func() LevelsStore { return &fakeLevels{fail: true} })
	// One fake clock for every path in the test: a minute boundary on the
	// real clock never changes an answer (#6622).
	clock := newClock(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)).set(app)
	f := &fakeIgnore{fakeUsage: &fakeUsage{ids: map[string]bool{}}, reports: map[int64]string{7: "s-7f3c01a9b2", 8: ""}, ignored: map[int64]string{}}
	app.Usage = f
	ignore := func(c *http.Client, id, origin, key string) (int, string) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/r/acme/app/usage/"+id+"/ignore", nil)
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		if key != "" {
			req.Header.Set("Authorization", "Bearer "+key)
		}
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	// logged is the usage_report_ignored events, newest first.
	logged := func() []events.Event {
		var out []events.Event
		for _, e := range app.Events.Recent("acme/app", 100) {
			if e.Kind == events.UsageReportIgnored {
				out = append(out, e)
			}
		}
		return out
	}
	setPerm := func(p string) { h.mu.Lock(); h.octo = p; h.mu.Unlock() }

	// Keys never ignore a report, even next to a signed-in session.
	for _, key := range []string{"tok", "mpt_agentkey", "mcp-connector-token"} {
		if st, b := ignore(http.DefaultClient, "7", srv.URL, key); st != http.StatusForbidden || !strings.Contains(b, "access keys, the server-wide access key and the connector can't") {
			t.Fatalf("key %s: %d %s", key, st, b)
		}
		if st, b := ignore(browser, "7", srv.URL, key); st != http.StatusForbidden {
			t.Fatalf("signed in with key %s: %d %s", key, st, b)
		}
	}
	// Not signed in, or sent from another site.
	if st, b := ignore(noFollow(), "7", srv.URL, ""); st != http.StatusUnauthorized {
		t.Fatalf("signed out: %d %s", st, b)
	}
	if st, b := ignore(browser, "7", "https://evil.example", ""); st != http.StatusForbidden || !strings.Contains(b, "another site") {
		t.Fatalf("cross-origin: %d %s", st, b)
	}
	// Read access is refused, asked fresh: a cached "admin" from a page
	// doesn't count.
	get(t, browser, srv.URL+"/r/acme/app/today")
	setPerm("read")
	if st, b := ignore(browser, "7", srv.URL, ""); st != http.StatusForbidden || !strings.Contains(b, "Only people with write access to acme/app") {
		t.Fatalf("read access: %d %s", st, b)
	}
	// Any ID, well formed or not, gets the same refusal without write access.
	for _, id := range []string{"9", "x", "0"} {
		if st, b := ignore(browser, id, srv.URL, ""); st != http.StatusForbidden || !strings.Contains(b, "Only people with write access to acme/app") {
			t.Fatalf("read access, report %s: %d %s", id, st, b)
		}
	}
	// Within the minute the kept refusal answers; after it GitHub is asked
	// again (#1643).
	setPerm("outage")
	if st, b := ignore(browser, "7", srv.URL, ""); st != http.StatusForbidden || !strings.Contains(b, "Only people with write access to acme/app") {
		t.Fatalf("kept refusal: %d %s", st, b)
	}
	clock.add(time.Minute)
	if st, b := ignore(browser, "7", srv.URL, ""); st != http.StatusServiceUnavailable || !strings.Contains(b, "Try again in a minute") {
		t.Fatalf("GitHub can't answer: %d %s", st, b)
	}
	// Held for too many refused changes: told so, with when to try again
	// (#1785).
	setPerm("write")
	at := holdForRefusals(app, "octo", 1)
	want := (&refusedTooOften{login: "octo", until: at.Add(refusedWindow)}).Msg()
	if st, b := ignore(browser, "7", srv.URL, ""); st != http.StatusServiceUnavailable || strings.TrimSpace(b) != want {
		t.Fatalf("held: %d %q, want %q", st, b, want)
	}
	forgetPerms(app)
	if len(f.ignored) != 0 || len(logged()) != 0 {
		t.Fatalf("refused presses changed something: %v %v", f.ignored, logged())
	}
	// Write access ignores it, logged with who, report and start, no numbers.
	setPerm("write")
	if st, b := ignore(browser, "7", srv.URL, ""); st != http.StatusSeeOther {
		t.Fatalf("write access: %d %s", st, b)
	}
	if f.ignored[7] != "octo" {
		t.Fatalf("ignored = %v", f.ignored)
	}
	if n := len(f.counts); n == 0 || f.counts[n-1] == nil {
		t.Fatal("the report was ignored without the budgets it counts in, so it stays in them")
	}
	if ev := logged(); len(ev) != 1 || ev[0].Agent != "octo" || ev[0].Detail != "report 7, start s-7f3c01a9b2" {
		t.Fatalf("logged %+v", ev)
	}
	// A second press changes nothing and logs nothing.
	if st, b := ignore(browser, "7", srv.URL, ""); st != http.StatusSeeOther || len(logged()) != 1 {
		t.Fatalf("second press: %d %s, %d events", st, b, len(logged()))
	}
	// A report without a start; no such report; not a number.
	if st, b := ignore(browser, "8", srv.URL, ""); st != http.StatusSeeOther || logged()[0].Detail != "report 8" {
		t.Fatalf("no start: %d %s %+v", st, b, logged())
	}
	for _, id := range []string{"9", "x", "0"} {
		if st, b := ignore(browser, id, srv.URL, ""); st != http.StatusNotFound || !strings.Contains(b, "There's no usage report") {
			t.Fatalf("report %s: %d %s", id, st, b)
		}
	}
	// When the repository's settings can't be read, nothing is ignored:
	// the report would stay in its budgets.
	levelsOn.Store(true)
	f.mu.Lock()
	f.reports[10] = ""
	f.mu.Unlock()
	if st, b := ignore(browser, "10", srv.URL, ""); st != http.StatusServiceUnavailable || !strings.Contains(b, "usage budgets just now") {
		t.Fatalf("settings can't be read: %d %s", st, b)
	}
	f.mu.Lock()
	_, ok := f.ignored[10]
	f.mu.Unlock()
	if ok {
		t.Fatal("ignored while its budgets couldn't be read")
	}
	// Without a database it says so. The repository page's background read
	// of its cards (started by an earlier request) reads app.Usage: wait for
	// it before changing the field, or the race detector fails the test.
	app.live.WG.Wait()
	app.Usage = nil
	if st, b := ignore(browser, "7", srv.URL, ""); st != http.StatusServiceUnavailable || !strings.Contains(b, "DATABASE_URL") {
		t.Fatalf("no database: %d %s", st, b)
	}
}

// idLaunchers is fakeLaunchers that keeps the connector session's account
// ID with a start's call-in, as the store does (MarkCalledInBy).
type idLaunchers struct{ *fakeLaunchers }

func (f idLaunchers) MarkCalledInBy(_ context.Context, repo, startID string, at time.Time, login string, id int64) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if login == "" {
		id = 0
	}
	for i, s := range f.starts {
		if !strings.EqualFold(s.Repo, repo) || s.ID != startID {
			continue
		}
		changed := false
		if s.CalledIn.IsZero() {
			f.starts[i].CalledIn, changed = at, true
		}
		switch {
		case s.MCPLogin == "" && login != "":
			f.starts[i].MCPLogin, f.starts[i].MCPID, changed = login, id, true
		case s.MCPID == 0 && id != 0 && strings.EqualFold(s.MCPLogin, login):
			f.starts[i].MCPID, changed = id, true
		}
		return changed, nil
	}
	return false, nil
}
