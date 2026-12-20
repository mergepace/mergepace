package web

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/github"
)

// #573: pull requests, issues, comments and reviews that webhooks report
// count per account, and an account at github.WriteHoldShare of GitHub's
// per-minute secondary limit is held; other events and other accounts
// aren't.
func TestWebhookCountsWritesPerAccount(t *testing.T) {
	t.Parallel()

	app, url, done := issuesApp(t)
	defer done()
	c := newClock(time.Now()).set(app)
	send := func(event, action, login string) {
		t.Helper()
		issue := ""
		if event == "issues" {
			issue = `,"issue":{"number":1,"updated_at":"` + c.now().UTC().Format(time.RFC3339) + `"}`
		}
		body := `{"action":"` + action + `","repository":{"full_name":"acme/app","default_branch":"main"},"sender":{"login":"` + login + `"}` + issue + `}`
		if code := deliver(t, url, event, body, sign("s3cret", body)); code != http.StatusNoContent {
			t.Fatalf("%s.%s: got %d", event, action, code)
		}
	}
	perMin := int(github.WriteHoldShare * github.SecondaryPerMinute)
	kinds := [][2]string{
		{"pull_request", "opened"}, {"issues", "opened"}, {"issue_comment", "created"},
		{"pull_request_review", "submitted"}, {"pull_request_review_comment", "created"},
	}
	for i := 0; i < perMin-1; i++ {
		k := kinds[i%len(kinds)]
		send(k[0], k[1], "Busy-Bot")
	}
	// Not content-creating: not counted.
	send("issue_comment", "edited", "busy-bot")
	send("pull_request", "synchronize", "busy-bot")
	send("issues", "labeled", "busy-bot")
	if _, held := app.AccountWritesHeld("busy-bot"); held {
		t.Fatalf("held under %d writes a minute (or edits were counted)", perMin)
	}
	send("issue_comment", "created", "busy-bot")
	until, held := app.AccountWritesHeld("BUSY-BOT")
	if !held || !until.After(c.now()) {
		t.Fatalf("not held at %d writes a minute: %v %v", perMin, until, held)
	}
	if _, held := app.AccountWritesHeld("someone-else"); held {
		t.Error("another account is held")
	}
	c.add(2 * time.Minute)
	if _, held := app.AccountWritesHeld("busy-bot"); held {
		t.Error("still held after the minute")
	}
}

// accountKeysStarts is stateLaunchers that also says which worker keys'
// starts called in as which accounts (store.DB.KeysCalledInAs).
type accountKeysStarts struct {
	*stateLaunchers
	keys   map[string][]string
	asked  []string
	since  time.Time
	called int
}

func (f *accountKeysStarts) KeysCalledInAs(_ context.Context, logins []string, since time.Time) (map[string][]string, error) {
	f.called++
	f.asked, f.since = logins, since
	return f.keys, nil
}

// #573: a worker key whose starts called in as an account near GitHub's
// limits on new content gets no offers until the account's hold ends;
// another key does, and the database is read only while an account is
// held.
func TestAccountWritesHoldTheirWorkerKeys(t *testing.T) {
	var store *accountKeysStarts
	app, srv, _ := workHubServerWith(t, func(db *stateLaunchers) LauncherStore {
		store = &accountKeysStarts{stateLaunchers: db}
		return store
	})
	app.WaitLength = 2 * time.Second
	c := newClock(time.Now()).set(app)
	tok, w := worker(t, app, "builder")
	other, o := worker(t, app, "builder")
	waitFor(srv.URL+"/api/v1/work/wait?tiers=standard", tok)
	waitFor(srv.URL+"/api/v1/work/wait?tiers=standard", other)
	waiting(app, 2)

	// No account held: the database isn't asked.
	app.readAccountHeld(context.Background(), c.now())
	if store.called != 0 {
		t.Fatal("asked the database with no account held")
	}

	start := c.now()
	for i := 0; i < int(github.WriteHoldShare*github.SecondaryPerMinute); i++ {
		app.hub.writes.Note("Busy-Bot", start)
	}
	store.keys = map[string][]string{w.Nonce: {"busy-bot"}}
	app.readAccountHeld(context.Background(), c.now())
	if strings.Join(store.asked, ",") != "busy-bot" {
		t.Errorf("asked about %q, want busy-bot", store.asked)
	}
	if want := c.now().Add(-24 * time.Hour); !store.since.Equal(want) {
		t.Errorf("read starts since %v, want %v", store.since, want)
	}
	app.hub.mu.Lock()
	got := app.hub.pickLocked("acme/app", "builder", "standard", "", c.now())
	held, heldOther := app.hub.hostWaits(w.Nonce, c.now()), app.hub.hostWaits(o.Nonce, c.now())
	app.hub.mu.Unlock()
	if !held || heldOther {
		t.Fatalf("key held %v, other held %v", held, heldOther)
	}
	if got == nil || got.key.Nonce != o.Nonce {
		t.Fatalf("picked %+v, want the other key", got)
	}

	// Once the account's writes leave the minute, the next read lifts it.
	c.add(time.Minute + time.Second)
	app.readAccountHeld(context.Background(), c.now())
	app.hub.mu.Lock()
	held = app.hub.hostWaits(w.Nonce, c.now())
	n := len(app.hub.acctHeld)
	app.hub.mu.Unlock()
	if held || n != 0 {
		t.Fatalf("after the hold: key held %v, %d kept", held, n)
	}
}

// #1449: a redelivered webhook (the same X-GitHub-Delivery) counts once
// toward its account's writes.
func TestWebhookRedeliveryCountsOnce(t *testing.T) {
	t.Parallel()

	app, url, done := issuesApp(t)
	defer done()
	newClock(time.Now()).set(app)
	body := `{"action":"opened","repository":{"full_name":"acme/app","default_branch":"main"},"sender":{"login":"busy-bot"}}`
	for i := 0; i < int(github.WriteHoldShare*github.SecondaryPerMinute)+5; i++ {
		if code := deliverAs(t, url, "d-again", "pull_request", body, sign("s3cret", body)); code != http.StatusNoContent {
			t.Fatalf("redelivery %d: got %d", i, code)
		}
	}
	if _, held := app.AccountWritesHeld("busy-bot"); held {
		t.Fatal("one delivery, sent again, held its account")
	}
}

// The counted deliveries are bounded: past countedMax, the oldest is
// forgotten first. A delivery without an ID counts each time.
func TestDeliveriesBounded(t *testing.T) {
	t.Parallel()

	var d deliveries
	for i := 0; i < countedMax+10; i++ {
		if !d.first(fmt.Sprint(i)) {
			t.Fatalf("%d: counted before", i)
		}
	}
	if len(d.seen) != countedMax || len(d.order) != countedMax {
		t.Fatalf("kept %d IDs (%d in order), want %d", len(d.seen), len(d.order), countedMax)
	}
	if !d.first("0") {
		t.Error("the oldest ID wasn't forgotten")
	}
	if d.first(fmt.Sprint(countedMax + 9)) {
		t.Error("the newest ID was forgotten")
	}
	if !d.first("") || !d.first("") {
		t.Error("a delivery without an ID didn't count")
	}
}
