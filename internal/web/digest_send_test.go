package web

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/digest"
	isign "github.com/mergepace/mergepace/internal/integration/sign"
)

// The digest is sent once a day at its time in its time zone (plus the
// repository's offset), signed; not before, not twice (also after a
// restart: EventOnce), not on a quiet day, and not while the database
// can't say whether it was sent.
func TestSendDigest(t *testing.T) {
	t.Parallel()
	srv, app, db, c, _, recv := digestSite(t)
	if code, body := pressDigest(t, c, srv, srv.URL, url.Values{"action": {"save"}, "option:url": {recv.url}, "option:send_at": {"20:30"}, "option:time_zone": {"America/Toronto"}}); code != http.StatusOK || len(db.rows) != 1 {
		t.Fatalf("save: %d %s", code, body)
	}
	toronto, _ := time.LoadLocation("America/Toronto")
	at := time.Date(2026, 11, 17, 20, 30, 0, 0, toronto).Add(digest.Offset("acme/app"))
	var mu sync.Mutex
	now := at.Add(-time.Minute)
	app.Now = func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	setNow := func(t time.Time) { mu.Lock(); now = t; mu.Unlock() }
	once := &fakeOnce{}
	app.EventOnce = once
	quiet := false
	var gotSince time.Time
	app.digests.facts = func(repo string, since, until time.Time, _ bool) digest.Facts {
		mu.Lock()
		defer mu.Unlock()
		gotSince = since
		if quiet {
			return digest.Facts{Repo: repo, Since: since, Until: until}
		}
		return digest.Facts{Repo: repo, Since: since, Until: until, Merged: []digest.Pull{{Number: 7, Title: "fix"}}}
	}
	hook, _ := app.connectables().Lookup(digest.Name)
	w := hook.(*digest.Webhook)
	send := func() int {
		app.sendDigest(context.Background(), w, "acme/app")
		b, _ := recv.got()
		return len(b)
	}
	if n := send(); n != 0 {
		t.Fatalf("sent %d before its time", n)
	}
	setNow(at)
	if n := send(); n != 1 {
		t.Fatalf("sent %d at its time, want 1", n)
	}
	if want := time.Date(2026, 11, 16, 20, 30, 0, 0, toronto); !gotSince.Equal(want) {
		t.Errorf("covers from %s, want %s", gotSince, want)
	}
	bodies, sigs := recv.got()
	conn := db.only(t)
	plain, _ := app.Launch.Sealer.Open(conn.ID, conn.SealedSecret)
	var secrets map[string]string
	_ = json.Unmarshal([]byte(plain), &secrets)
	if !isign.Verify([]byte(secrets[digest.SecretKey]), bodies[0], sigs[0]) || !strings.Contains(string(bodies[0]), `"merged":{"count":1`) {
		t.Errorf("sent: %s", bodies[0])
	}
	setNow(at.Add(time.Hour))
	if n := send(); n != 1 {
		t.Errorf("sent again the same day: %d", n)
	}
	// After a restart (memory lost), EventOnce still says it was sent.
	app.digests = digestState{facts: app.digests.facts}
	if n := send(); n != 1 {
		t.Errorf("sent again after a restart: %d", n)
	}
	if _, page := get(t, c, srv.URL+"/settings?repo=acme/app&open=told"); !strings.Contains(page, "Nothing happened") && !strings.Contains(page, "Last sent") {
		t.Error("What reaches you doesn't say how the last send went")
	}
	// The next day is quiet: nothing sent, and What reaches you says why.
	mu.Lock()
	quiet = true
	mu.Unlock()
	setNow(at.AddDate(0, 0, 1))
	if n := send(); n != 1 {
		t.Errorf("sent on a quiet day: %d", n)
	}
	if _, page := get(t, c, srv.URL+"/settings?repo=acme/app&open=told"); !strings.Contains(page, "Nothing happened and nothing was stuck on 2026-11-18") {
		t.Error("What reaches you doesn't say the quiet day was skipped")
	}
	// The database can't answer: nothing sent, tried again next round.
	mu.Lock()
	quiet = false
	mu.Unlock()
	once.mu.Lock()
	once.err = io.ErrUnexpectedEOF
	once.mu.Unlock()
	setNow(at.AddDate(0, 0, 2))
	if n := send(); n != 1 {
		t.Errorf("sent without knowing whether it was sent: %d", n)
	}
	once.mu.Lock()
	once.err = nil
	once.mu.Unlock()
	if n := send(); n != 2 {
		t.Errorf("not sent once the database answers: %d", n)
	}
	// Too late (over digest.LateLimit after its time): skipped.
	setNow(at.AddDate(0, 0, 3).Add(digest.LateLimit + time.Minute))
	if n := send(); n != 2 {
		t.Errorf("sent too late: %d", n)
	}
}

// At most digestMax digests are kept, the oldest built dropped first, and
// an older build never replaces a newer one.
func TestDigestKeptBounded(t *testing.T) {
	t.Parallel()
	var st digestState
	at := time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC)
	for i := range digestMax {
		st.keep(digest.Digest{Repo: fmt.Sprintf("acme/r%d", i), Until: at.Add(time.Duration(i) * time.Second)})
	}
	// r0 is rebuilt, so r1 is now the oldest.
	st.keep(digest.Digest{Repo: "acme/r0", Until: at.Add(time.Hour)})
	st.keep(digest.Digest{Repo: "acme/new", Until: at.Add(2 * time.Hour)})
	if len(st.built) != digestMax {
		t.Fatalf("%d kept, want %d", len(st.built), digestMax)
	}
	if _, ok := st.kept("acme/r1"); ok {
		t.Error("the oldest should be dropped")
	}
	for _, repo := range []string{"acme/r0", "ACME/New", "acme/r2"} {
		if _, ok := st.kept(repo); !ok {
			t.Errorf("%s dropped", repo)
		}
	}
	st.keep(digest.Digest{Repo: "acme/r0", Until: at, TasksReady: 9})
	if d, _ := st.kept("acme/r0"); d.TasksReady == 9 {
		t.Error("an older build replaced a newer one")
	}
	st.keep(digest.Digest{})
	if len(st.built) != digestMax {
		t.Error("a digest without a repository was kept")
	}
}

// A digest whose reads were cut short (the page left, the wait ran out)
// isn't kept: it would replace a whole one.
func TestDigestNotKeptWhenCutShort(t *testing.T) {
	t.Parallel()
	_, app, _, _, _, _ := digestSite(t)
	app.digests.facts = func(repo string, since, until time.Time, _ bool) digest.Facts {
		return digest.Facts{Repo: repo, Since: since, Until: until}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	app.digestNow(ctx, "acme/app")
	if _, ok := app.digests.kept("acme/app"); ok {
		t.Error("a digest built after its context ended was kept")
	}
	app.digestNow(context.Background(), "acme/app")
	if _, ok := app.digests.kept("acme/app"); !ok {
		t.Error("the digest wasn't kept")
	}
}

// "This week" is on the Monday digest only (in the schedule's time zone),
// and not at all when the weekly summary is off.
func TestSendDigestWeekly(t *testing.T) {
	t.Parallel()
	srv, app, db, c, _, recv := digestSite(t)
	clk := newClock(time.Now()).set(app) // moved per send while a background host read may read it
	save := func(weekly string) {
		t.Helper()
		v := url.Values{"action": {"save"}, "option:url": {recv.url}, "option:send_at": {"08:00"}, "option:time_zone": {"UTC"}}
		if weekly != "" {
			v.Set("option:weekly_summary", weekly)
		}
		if code, body := pressDigest(t, c, srv, srv.URL, v); code != http.StatusOK || len(db.rows) != 1 {
			t.Fatalf("save: %d %s", code, body)
		}
	}
	var mu sync.Mutex
	var asked []bool
	app.digests.facts = func(repo string, since, until time.Time, weekly bool) digest.Facts {
		mu.Lock()
		asked = append(asked, weekly)
		mu.Unlock()
		return digest.Facts{Repo: repo, Since: since, Until: until, Merged: []digest.Pull{{Number: 7, Title: "fix"}}}
	}
	hook, _ := app.connectables().Lookup(digest.Name)
	w := hook.(*digest.Webhook)
	sendOn := func(day int) bool {
		t.Helper()
		app.digests = digestState{facts: app.digests.facts}
		at := time.Date(2026, 11, day, 8, 0, 0, 0, time.UTC).Add(digest.Offset("acme/app")).Add(time.Minute)
		clk.at.Store(at.UnixNano())
		mu.Lock()
		asked = nil
		mu.Unlock()
		app.sendDigest(context.Background(), w, "acme/app")
		mu.Lock()
		defer mu.Unlock()
		if len(asked) != 1 {
			t.Fatalf("day %d: facts read %d times", day, len(asked))
		}
		return asked[0]
	}
	save("")         // nothing picked: on
	if !sendOn(16) { // Monday 2026-11-16
		t.Error("the Monday digest has no This week by default")
	}
	if sendOn(17) {
		t.Error("a Tuesday digest has This week")
	}
	save("off")
	if sendOn(23) { // the next Monday
		t.Error("This week is sent with the weekly summary off")
	}
	save("on")
	if !sendOn(30) {
		t.Error("This week is not sent with the weekly summary on")
	}
}

// #3180: an empty or bad Send to is refused with 422 and says what to do;
// nothing is saved.
func TestDigestSaveRefusesBadAddress(t *testing.T) {
	t.Parallel()
	srv, _, db, c, _, recv := digestSite(t)
	for name, tc := range map[string]struct{ addr, want string }{
		"empty":   {"", "Add an address to send the message to."},
		"spaces":  {"   ", "Add an address to send the message to."},
		"bad":     {"ftp://example.com/x", "give a full https:// address"},
		"private": {"https://10.0.0.1/x", "private or local address"},
	} {
		code, body := pressDigest(t, c, srv, srv.URL, url.Values{"action": {"save"}, "option:url": {tc.addr}, "option:send_at": {"08:00"}, "option:time_zone": {"Europe/Paris"}})
		if code != http.StatusUnprocessableEntity || !strings.Contains(body, tc.want) || strings.Contains(body, "Saved.") || len(db.rows) != 0 {
			t.Errorf("%s: %d, rows %d\n%s", name, code, len(db.rows), body)
		}
	}
	// A saved digest keeps its settings when a later save is refused.
	if code, _ := pressDigest(t, c, srv, srv.URL, url.Values{"action": {"save"}, "option:url": {recv.url}, "option:send_at": {"08:00"}, "option:time_zone": {"Europe/Paris"}}); code != http.StatusOK {
		t.Fatalf("save: %d", code)
	}
	before := fmt.Sprint(db.rows)
	if code, _ := pressDigest(t, c, srv, srv.URL, url.Values{"action": {"save"}, "option:url": {""}, "option:send_at": {"09:00"}}); code != http.StatusUnprocessableEntity || fmt.Sprint(db.rows) != before {
		t.Errorf("refused save changed the saved digest (%d)", code)
	}
}

// A digest with parts it couldn't read never replaces a whole one kept
// already, but is kept when none is kept yet; a whole one replaces it
// later (#3214).
func TestDigestHalfReadNotKeptOverWhole(t *testing.T) {
	t.Parallel()
	var st digestState
	at := time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC)
	st.keep(digest.Digest{Repo: "acme/half", Until: at, TasksReady: 1, Unread: []string{"stuck"}})
	if d, ok := st.kept("acme/half"); !ok || d.TasksReady != 1 {
		t.Fatal("a half-read digest wasn't kept when none was kept yet")
	}
	st.keep(digest.Digest{Repo: "acme/half", Until: at.Add(time.Minute), TasksReady: 2, Unread: []string{"tasks"}})
	if d, _ := st.kept("acme/half"); d.TasksReady != 2 {
		t.Error("a newer half-read digest didn't replace an older half-read one")
	}
	st.keep(digest.Digest{Repo: "acme/half", Until: at.Add(2 * time.Minute), TasksReady: 3})
	if d, _ := st.kept("acme/half"); d.TasksReady != 3 || len(d.Unread) != 0 {
		t.Error("a whole digest didn't replace a half-read one")
	}
	st.keep(digest.Digest{Repo: "acme/half", Until: at.Add(3 * time.Minute), TasksReady: 4, Unread: []string{"merged"}})
	if d, _ := st.kept("acme/half"); d.TasksReady != 3 || len(d.Unread) != 0 {
		t.Errorf("a half-read digest replaced a whole one: %+v", d)
	}

	// Through the pages' build: a read that fails doesn't replace the
	// whole digest the next visit opens with.
	_, app, _, _, _, _ := digestSite(t)
	var mu sync.Mutex
	var unread []string
	tasks := 5
	app.digests.facts = func(repo string, since, until time.Time, _ bool) digest.Facts {
		mu.Lock()
		defer mu.Unlock()
		return digest.Facts{Repo: repo, Since: since, Until: until, TasksReady: tasks, Unread: unread}
	}
	app.digestNow(context.Background(), "acme/app")
	mu.Lock()
	unread, tasks = []string{"stuck"}, 6
	mu.Unlock()
	if d := app.digestNow(context.Background(), "acme/app"); len(d.Unread) == 0 {
		t.Fatalf("the build should say what it couldn't read: %+v", d)
	}
	if d, _ := app.digests.kept("acme/app"); d.TasksReady != 5 || len(d.Unread) != 0 {
		t.Errorf("the half-read build replaced the whole one: %+v", d)
	}
}

// When the newest digest can't be loaded (an error answer, no answer, or
// none in time), the page says so and what to do instead of "Loading…"
// forever, and keeps the last digest kept (#3214).
func TestDigestPartFailureSaysWhatToDo(t *testing.T) {
	t.Parallel()
	srv, app, _, c, _, _ := digestSite(t)
	withMyRepos(t, app)
	app.digests.facts = func(repo string, since, until time.Time, _ bool) digest.Facts {
		return digest.Facts{Repo: repo, Since: since, Until: until, TasksReady: 7}
	}
	const loadingFailed = `<p class="error" role="status" data-load-failed hidden>Couldn't load the newest digest. Reload in a minute.</p>`
	const keptFailed = `<p class="error" role="alert" data-load-failed hidden>Couldn't load the newest digest, so this is the last one kept. Reload in a minute.</p>`
	part := `hx-request='{"timeout":60000}' data-load-part`
	// Nothing kept yet: "Loading…" can give way to the message.
	for _, path := range []string{"/r/acme/app/digest", "/settings?digest=1&open=told"} {
		_, page := get(t, c, srv.URL+path)
		has(t, page, part, `data-loading>Loading…</p>`, loadingFailed)
		if strings.Contains(page, keptFailed) {
			t.Errorf("%s with nothing kept says a kept digest is shown", path)
		}
	}
	// A digest kept: it stays, with the message above it.
	app.digestNow(context.Background(), "acme/app")
	for _, path := range []string{"/r/acme/app/digest", "/settings?digest=1&open=told"} {
		_, page := get(t, c, srv.URL+path)
		has(t, page, part, keptFailed, "Tasks ready: 7")
		if strings.Contains(page, "Loading…") || strings.Contains(page, loadingFailed) {
			t.Errorf("%s with a kept digest: %s", path, page)
		}
	}
	// The newest, once loaded, loads nothing more and has no failure message.
	for _, path := range []string{"/r/acme/app/digest/part", "/account/digest/part"} {
		_, page := getHX(t, c, srv.URL+path)
		if strings.Contains(page, "data-load-part") || strings.Contains(page, "data-load-failed") || !strings.Contains(page, "Tasks ready: 7") {
			t.Errorf("%s: %s", path, page)
		}
	}
	// The page's script shows the message on each kind of failure.
	js, err := os.ReadFile("static/app.js")
	if err != nil {
		t.Fatal(err)
	}
	has(t, string(js), `"htmx:responseError", "htmx:sendError", "htmx:timeout"`, `hasAttribute("data-load-part")`, `[data-loading]`, `[data-load-failed]`)
}
