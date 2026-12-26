package web

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/events"
)

// keysDown is an agenttoken.Backend whose database can be read at start
// (no keys yet) and then never written: every other call fails.
type keysDown struct{}

var errKeysDown = errors.New("connection refused")

func (keysDown) Insert(context.Context, agenttoken.Issued, time.Time) error { return errKeysDown }

func (keysDown) Keys(context.Context, []string) ([]agenttoken.Issued, error) {
	return nil, errKeysDown
}

func (keysDown) Changed(context.Context, time.Time, time.Time) ([]agenttoken.Issued, time.Time, error) {
	return nil, time.Now(), nil
}

func (keysDown) Cancel(context.Context, string, string, int64, time.Time) (agenttoken.Issued, bool, error) {
	return agenttoken.Issued{}, false, errKeysDown
}

func (keysDown) CancelParent(context.Context, string, string, time.Time) ([]string, error) {
	return nil, errKeysDown
}

func (keysDown) SetLostAdmin(context.Context, string, time.Time) (time.Time, bool, error) {
	return time.Time{}, false, errKeysDown
}

// Cancelling a key while the database can't be written says so in plain
// words and what to do, not that the saved keys are still being read.
func TestCancelTokenDatabaseDown(t *testing.T) {
	t.Parallel()

	app, srv := tokenServer(t)
	code, body := tokenForm(t, http.DefaultClient, srv.URL+"/connect/tokens", "", url.Values{"repo": {"acme/app"}})
	i := strings.Index(body, agenttoken.Prefix)
	if code != http.StatusOK || i < 0 {
		t.Fatalf("make: %d", code)
	}
	c, err := app.Tokens.Check(body[i:i+strings.IndexAny(body[i:], "<\n ")], time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := app.Issued.UseBackend(context.Background(), keysDown{}, time.Now()); err != nil {
		t.Fatal(err)
	}
	code, body = tokenForm(t, http.DefaultClient, srv.URL+"/connect/tokens/cancel", "", url.Values{"token": {c.Nonce}})
	if code != http.StatusServiceUnavailable || !strings.Contains(body, "reach its database right now. Try again in a minute.") ||
		strings.Contains(body, "still reading") {
		t.Fatalf("cancel with the database down: %d, want 503 saying the database can't be reached", code)
	}
}

// Cancel every key here, opened with the repository in another case
// (Acme/App), logs its event under the repository's own name, as the keys
// keep it, so it shows in that repository's list like a single cancel.
func TestCancelAllTokensEventUsesRepoName(t *testing.T) {
	t.Parallel()

	app, srv := tokenServer(t)
	now := time.Now()
	_, c, _ := app.Tokens.Make("acme/app", "", now)
	if err := app.Issued.Add(c, now); err != nil {
		t.Fatal(err)
	}
	// (The test's code host knows only acme/app, so the page itself can't
	// show Acme/App; the cancel is what counts.)
	if code, _ := tokenForm(t, http.DefaultClient, srv.URL+"/r/Acme/App/agents/keys/cancel-all", "", nil); code != http.StatusOK {
		t.Fatalf("cancel all: %d", code)
	}
	if got, _ := app.Issued.Get(c.Nonce); got.Cancelled.IsZero() {
		t.Fatal("the key wasn't cancelled")
	}
	var logged []events.Event
	for _, e := range app.Events.Recent("acme/app", 100) {
		if e.Kind == events.TokenCancelledAll {
			logged = append(logged, e)
		}
	}
	if len(logged) != 1 || logged[0].Repo != "acme/app" {
		t.Fatalf("events: %+v, want one under acme/app", logged)
	}
}

// Cancelling one key, or every key of the repository, gives back the claims
// those keys hold at once and says how many; another key's claims stay, and
// a released file can be claimed again (#3065).
func TestCancelKeysGiveBackClaims(t *testing.T) {
	t.Parallel()

	for _, all := range []bool{false, true} {
		name := "one key"
		if all {
			name = "every key"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			app, srv := tokenServer(t)
			now := time.Now()
			mk := func(repo string) (string, agenttoken.Claims) {
				tok, c, err := app.Tokens.Make(repo, "", now)
				if err != nil {
					t.Fatal(err)
				}
				if err := app.Issued.Add(c, now); err != nil {
					t.Fatal(err)
				}
				return tok, c
			}
			keyA, a := mk("acme/app")
			_, other := mk("acme/other")
			hold := func(agent, nonce, file string) {
				if _, err := app.Router.Leases.GrantBy("acme/app", agent, "token:"+nonce, "#"+file, []string{file}, time.Hour, now); err != nil {
					t.Fatal(err)
				}
			}
			hold("octo/a1", a.Nonce, "lib/shared.go")
			hold("octo/a2", a.Nonce, "lib/two.go")
			hold("octo/o1", other.Nonce, "lib/other.go")

			var code int
			var body string
			if all {
				code, body = tokenForm(t, http.DefaultClient, srv.URL+"/r/acme/app/agents/keys/cancel-all", "", nil)
			} else {
				code, body = tokenForm(t, http.DefaultClient, srv.URL+"/connect/tokens/cancel", "", url.Values{"token": {a.Nonce}})
			}
			if code != http.StatusOK || !strings.Contains(body, "2 claims on files were given back") {
				t.Fatalf("cancel: %d, want it to say 2 claims were given back:\n%s", code, body)
			}
			held, err := app.Router.Leases.ReadActive("acme/app", time.Now())
			if err != nil {
				t.Fatal(err)
			}
			// (Every key of acme/app is cancelled when all: "other" is a key
			// of another repository, so its claim stays either way.)
			if len(held) != 1 || held[0].Agent != "octo/o1" {
				t.Fatalf("claims left: %+v, want only the other key's", held)
			}
			// A cancelled key can't claim, and the released file is free for a
			// working key to claim through the API.
			if code, body := call(t, "POST", srv.URL+"/api/v1/claim", keyA, `{"repo":"acme/app","agent":"b9","task":"again","paths":["lib/shared.go"]}`); code == http.StatusOK {
				t.Fatalf("a cancelled key claimed: %s", body)
			}
			keyB, _ := mk("acme/app")
			if code, body := call(t, "POST", srv.URL+"/api/v1/claim", keyB, `{"repo":"acme/app","agent":"b9","task":"again","paths":["lib/shared.go"]}`); code != http.StatusOK {
				t.Fatalf("claiming the released file: %d %s", code, body)
			}
			// The status no longer lists the cancelled keys' agents as running.
			code, body = call(t, "GET", srv.URL+"/api/v1/status?repo=acme/app", keyB, "")
			if code != http.StatusOK {
				t.Fatalf("status: %d %s", code, body)
			}
			if strings.Contains(body, "octo/a1") || strings.Contains(body, "octo/a2") {
				t.Fatalf("status still lists the cancelled keys' agents:\n%s", body)
			}
		})
	}
}

// keysOf counts the access keys made for repo, cancelled ones included.
func keysOf(app *Server, repo string) int {
	n := 0
	for _, k := range app.Issued.All(time.Now()) {
		if k.Repo == repo {
			n++
		}
	}
	return n
}

// postKey posts the Make the key form once, without following the
// redirect: its status, the new key's waiting cookie value ("" for none)
// and the answer's text.
func postKey(t *testing.T, site string, v url.Values) (int, string, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, site+"/connect/tokens", strings.NewReader(v.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := noFollowT(t).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	for _, ck := range resp.Cookies() {
		if ck.Name == newKeyCookie {
			return resp.StatusCode, ck.Value, string(b)
		}
	}
	return resp.StatusCode, "", string(b)
}

// Double-clicking Make the key (#3179): the same form posted twice within a
// few seconds makes one key, and the second post is sent to that key, shown
// once. Another page asking for the same key is told one was just made;
// another name, or a post after the wait, makes a key as before.
func TestMakeKeyTwiceQuicklyMakesOne(t *testing.T) {
	t.Parallel()

	app, srv := tokenServer(t)
	var mu sync.Mutex
	now := time.Now()
	app.Now = func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	form := url.Values{"repo": {"acme/app"}, "name": {"laptop-1"}, "once": {"page-1"}}

	code, first, _ := postKey(t, srv.URL, form)
	if code != http.StatusSeeOther || first == "" {
		t.Fatalf("first post: %d, cookie %q, want 303 with the key waiting", code, first)
	}
	code, again, _ := postKey(t, srv.URL, form)
	if code != http.StatusSeeOther || again != first {
		t.Fatalf("second post: %d, cookie %q, want 303 to the same key %q", code, again, first)
	}
	if n := keysOf(app, "acme/app"); n != 1 {
		t.Fatalf("%d keys after two quick posts, want 1", n)
	}

	other := url.Values{"repo": {"acme/app"}, "name": {"laptop-1"}, "once": {"page-2"}}
	code, ck, body := postKey(t, srv.URL, other)
	if code != http.StatusUnprocessableEntity || ck != "" || !strings.Contains(body, "A key was just made: use the one shown.") ||
		strings.Contains(body, agenttoken.Prefix) {
		t.Fatalf("another page: %d, cookie %q, want 422 saying a key was just made, with no key", code, ck)
	}
	code, ck, _ = postKey(t, srv.URL, url.Values{"repo": {"acme/app"}, "name": {"laptop-1"}})
	if code != http.StatusUnprocessableEntity || ck != "" {
		t.Fatalf("a post with no form ID: %d, cookie %q, want 422 with no key", code, ck)
	}
	if n := keysOf(app, "acme/app"); n != 1 {
		t.Fatalf("%d keys, want still 1", n)
	}

	if code, ck, _ := postKey(t, srv.URL, url.Values{"repo": {"acme/app"}, "name": {"laptop-2"}, "once": {"page-1"}}); code != http.StatusSeeOther || ck == "" || ck == first {
		t.Fatalf("another name: %d, cookie %q, want a new key", code, ck)
	}
	mu.Lock()
	now = now.Add(keyAgainWait)
	mu.Unlock()
	if code, ck, _ := postKey(t, srv.URL, form); code != http.StatusSeeOther || ck == "" || ck == first {
		t.Fatalf("after the wait: %d, cookie %q, want a new key", code, ck)
	}
	if n := keysOf(app, "acme/app"); n != 3 {
		t.Fatalf("%d keys, want 3", n)
	}
}

// Two posts of the same form at the same moment make one key: the second
// waits for the first and is sent to its key.
func TestMakeKeyTwoPostsAtOnceMakeOne(t *testing.T) {
	t.Parallel()

	app, srv := tokenServer(t)
	form := url.Values{"repo": {"acme/app"}, "once": {"page-1"}}
	var wg sync.WaitGroup
	got := make([]string, 4)
	for i := range got {
		wg.Add(1)
		go func() {
			defer wg.Done()
			code, ck, _ := postKey(t, srv.URL, form)
			if code != http.StatusSeeOther {
				t.Errorf("post %d: %d, want 303", i, code)
			}
			got[i] = ck
		}()
	}
	wg.Wait()
	for _, ck := range got {
		if ck == "" || ck != got[0] {
			t.Fatalf("waiting keys %q, want one, the same for every post", got)
		}
	}
	if n := keysOf(app, "acme/app"); n != 1 {
		t.Fatalf("%d keys after posts at once, want 1", n)
	}
}

// A key that couldn't be made doesn't hold the next try back: it isn't
// told a key was just made.
func TestMakeKeyAfterAFailureTriesAgain(t *testing.T) {
	t.Parallel()

	app, srv := tokenServer(t)
	if err := app.Issued.UseBackend(context.Background(), keysDown{}, time.Now()); err != nil {
		t.Fatal(err)
	}
	form := url.Values{"repo": {"acme/app"}, "once": {"page-1"}}
	for i := 0; i < 2; i++ {
		code, ck, body := postKey(t, srv.URL, form)
		if code != http.StatusUnprocessableEntity || ck != "" || strings.Contains(body, "A key was just made") {
			t.Fatalf("try %d with the database down: %d, cookie %q, want 422 saying why, not that a key was just made", i, code, ck)
		}
	}
}

// Who makes which key: each repository, person, kind and name is apart.
func TestKeyAgainKeyApart(t *testing.T) {
	t.Parallel()

	base := keyAgainKey("acme/app", "octo", 7, false, "laptop-1")
	if keyAgainKey("Acme/App", "octo", 7, false, "laptop-1") != base {
		t.Error("the repository's case makes another key")
	}
	if keyAgainKey("acme/app", "renamed", 7, false, "laptop-1") != base {
		t.Error("a renamed login with the same account ID is another person")
	}
	for name, k := range map[string]string{
		"repository": keyAgainKey("acme/other", "octo", 7, false, "laptop-1"),
		"person":     keyAgainKey("acme/app", "octo", 8, false, "laptop-1"),
		"no sign-in": keyAgainKey("acme/app", "", 0, false, "laptop-1"),
		"owned":      keyAgainKey("acme/app", "octo", 7, true, "laptop-1"),
		"name":       keyAgainKey("acme/app", "octo", 7, false, "laptop-2"),
	} {
		if k == base {
			t.Errorf("another %s counts as the same key", name)
		}
	}
}

// The Make the key form posts once: it carries its own form ID, and the
// page's script disables its button while it's on its way (#3179).
func TestMakeKeyButtonPostsOnce(t *testing.T) {
	t.Parallel()

	_, srv := tokenServer(t)
	resp, err := http.Get(srv.URL + "/r/acme/app/agents?open=keys")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	m := regexp.MustCompile(`<form class="inline" method="post" action="/connect/tokens" id="new-key" data-once[^>]*>\s*<input type="hidden" name="repo" value="acme/app">\s*<input type="hidden" name="once" value="([0-9a-f]{32})">`).FindSubmatch(b)
	if m == nil {
		t.Fatal("the Make the key form isn't marked to post once, or has no form ID")
	}
	resp, err = http.Get(srv.URL + "/r/acme/app/agents?open=keys")
	if err != nil {
		t.Fatal(err)
	}
	b2, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if strings.Contains(string(b2), string(m[1])) {
		t.Fatal("two loads of the page share a form ID")
	}
	js, err := os.ReadFile("static/app.js")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`f.matches("form[data-once]")`, `if (f._mpSent) { e.preventDefault(); return; }`, `b.disabled = true; b.setAttribute("aria-busy", "true");`, `"pageshow"`} {
		if !strings.Contains(string(js), want) {
			t.Errorf("app.js lacks %s", want)
		}
	}
}
