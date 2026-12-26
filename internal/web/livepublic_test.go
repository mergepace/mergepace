package web

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/livepage"
	"github.com/mergepace/mergepace/internal/route"
)

// livePageSite is a server whose file lists acme/app; private is what the code
// host says about it, and calls how often it was asked.
func livePageSite(t *testing.T, listed bool) (w *webTest, private *atomic.Bool, calls *atomic.Int64) {
	t.Helper()
	private, calls = &atomic.Bool{}, &atomic.Int64{}
	gh := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path != "/repositories/42" {
			http.NotFound(w, r)
			return
		}
		p := "false"
		if private.Load() {
			p = "true"
		}
		_, _ = io.WriteString(w, `{"id":42,"full_name":"acme/app","private":`+p+`,"owner":{"id":7}}`)
	}))
	w = newWebTest(t, withGitHub(gh), withQuietReports(), withConfig(func(c *config.Config) {
		if listed {
			c.LivePage.Repositories = []string{"acme/app"}
		}
	}))
	w.App.KeepPageSnaps(&MemoryPageSnaps{})
	h := &repoIDHost{}
	h.set("acme/app", "42")
	withRepoIDs(w.App, h)
	return w, private, calls
}

func liveGet(t *testing.T, w *webTest, path string) (int, string, http.Header) {
	t.Helper()
	resp, err := http.Get(w.Srv.URL + path)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, string(b), resp.Header
}

// #1066: anyone opens a listed public repository's line, and a visit never
// asks the code host. Titles are text; no account comes out.
func TestLivePageForAnyone(t *testing.T) {
	t.Parallel()
	w, _, calls := livePageSite(t, true)
	d := lineCards()
	d.Over.Pulls[0].Title = `<script>alert(1)</script> Export`
	publishLive(context.Background(), w.App, "acme/app", w.App.Now(), d)
	calls.Store(0)
	code, page, h := liveGet(t, w, "/live/acme/app")
	if code != http.StatusOK || h.Get("X-Robots-Tag") != "noindex" || !strings.Contains(page, `content="noindex"`) {
		t.Fatalf("%d %v\n%s", code, h, page)
	}
	for _, want := range []string{"&lt;script&gt;alert(1)", "5 changes on the way to main", "Waits for a person", "Tests pass on main", "Run this on your repository", "Updated just now"} {
		if !strings.Contains(page, want) {
			t.Errorf("the page doesn't say %q", want)
		}
	}
	_, js, _ := liveGet(t, w, "/live/acme/app.json")
	for _, private := range []string{"octo", "builder-1", "Needs you", "<script>alert"} {
		if strings.Contains(page, private) || strings.Contains(js, private) {
			t.Errorf("%q came out", private)
		}
	}
	if n := calls.Load(); n != 0 {
		t.Errorf("%d calls to the code host for two visits", n)
	}
}

// #1066: a repository not listed, private or not confirmed has no page.
func TestLivePageOnlyWhenPublicAndListed(t *testing.T) {
	t.Parallel()
	for name, set := range map[string]func(*webTest, *atomic.Bool){
		"private":       func(_ *webTest, private *atomic.Bool) { private.Store(true) },
		"not confirmed": func(w *webTest, _ *atomic.Bool) { w.App.RepoIDs = nil },
		"not listed":    nil,
	} {
		w, private, _ := livePageSite(t, set != nil)
		if set != nil {
			set(w, private)
		}
		publishLive(context.Background(), w.App, "acme/app", w.App.Now(), lineCards())
		for _, path := range []string{"/live/acme/app", "/live/acme/app.json"} {
			if code, body, _ := liveGet(t, w, path); code != http.StatusNotFound || strings.Contains(body, "acme") {
				t.Errorf("%s: %s: %d\n%s", name, path, code, body)
			}
		}
	}
}

// Mergepace removed from the repository: its page goes at once.
func TestLivePageGoesWhenRemoved(t *testing.T) {
	t.Parallel()
	w, _, _ := livePageSite(t, true)
	publishLive(context.Background(), w.App, "acme/app", w.App.Now(), lineCards())
	if code, _, _ := liveGet(t, w, "/live/acme/app"); code != http.StatusOK {
		t.Fatalf("before: %d", code)
	}
	if err := w.App.dropRepos(context.Background(), []string{"acme/app"}); err != nil {
		t.Fatal(err)
	}
	if code, _, _ := liveGet(t, w, "/live/acme/app"); code != http.StatusNotFound {
		t.Errorf("after: %d", code)
	}
}

// One address asking too often is told to wait.
func TestLivePageVisitLimit(t *testing.T) {
	t.Parallel()
	w, _, _ := livePageSite(t, true)
	for range liveVisits {
		liveGet(t, w, "/live/acme/app.json")
	}
	if code, _, h := liveGet(t, w, "/live/acme/app"); code != http.StatusTooManyRequests || h.Get("Retry-After") == "" {
		t.Errorf("%d %v", code, h)
	}
}

// A task kept outside the repository's own issues isn't public there: its
// title and its name stay out.
func TestLivePageHidesTasksKeptElsewhere(t *testing.T) {
	t.Parallel()
	d := liveData{Repo: "acme/app"}
	d.Working = []working{{Lease: lease.Lease{Agent: "a", Task: "ACME-7", Granted: lineNow}, Title: "Secret plan"}, {Lease: lease.Lease{Agent: "a", Task: "#7", Granted: lineNow}, Title: "Open plan"}}
	d.Status.Taken = []route.TakenTask{{Task: "mergepace:x-1", Title: "Secret idea", HeldBy: "octo"}}
	d.Status.Running = []route.RunningAgent{{Name: "s-1", StartID: "s-1", Role: route.RoleBuilder, Task: "ACME-9"}}
	var got []string
	for _, c := range d.publicFacts(lineNow.Add(time.Minute), changeLinks{Web: "https://github.com"}).Changes {
		got = append(got, c.Title)
	}
	all := strings.Join(got, " | ")
	if len(got) != 4 || !strings.Contains(all, "Open plan") || strings.Contains(all, "Secret") || strings.Contains(all, "ACME") || strings.Contains(all, "mergepace:") {
		t.Errorf("titles: %s", all)
	}
	if d.Working[0].Title != "Secret plan" {
		t.Error("Today's own cards were changed")
	}
}

// The code host says the repository turned private: its page goes at once,
// and a read that finds it private keeps it away.
func TestLivePageGoesWhenPrivate(t *testing.T) {
	t.Parallel()
	w, private, _ := livePageSite(t, true)
	w.App.WebhookSecret = "s3cret"
	publishLive(context.Background(), w.App, "acme/app", w.App.Now(), lineCards())
	deliver := func(action string) {
		deliverOK(t, w.Srv.URL, "repository", `{"action":"`+action+`","repository":{"full_name":"acme/app","default_branch":"main"}}`)
	}
	deliver("edited")
	if code, _, _ := liveGet(t, w, "/live/acme/app"); code != http.StatusOK {
		t.Fatalf("another change took it away: %d", code)
	}
	private.Store(true)
	deliver("privatized")
	if code, _, _ := liveGet(t, w, "/live/acme/app"); code != http.StatusNotFound {
		t.Errorf("after turning private: %d", code)
	}
	publishLive(context.Background(), w.App, "acme/app", w.App.Now(), lineCards())
	if code, _, _ := liveGet(t, w, "/live/acme/app.json"); code != http.StatusNotFound {
		t.Errorf("after the next read: %d", code)
	}
}

// On a quiet day a listed repository's cards are still read, so its page
// doesn't say it is behind; nothing changes for the others.
func TestLivePageReadsOnAQuietDay(t *testing.T) {
	t.Parallel()
	cfg := config.Default()
	cfg.LivePage.Repositories = []string{"Acme/App"}
	soon := lineNow.Add(time.Second)
	if got := liveNextRead(cfg, "acme/app", time.Time{}, lineNow); !got.Equal(lineNow.Add(liveQuietRead)) || liveQuietRead >= livepage.BehindAfter {
		t.Errorf("listed: %v", got)
	}
	if got := liveNextRead(cfg, "acme/app", soon, lineNow); !got.Equal(soon) {
		t.Errorf("due sooner: %v", got)
	}
	if got := liveNextRead(cfg, "acme/other", time.Time{}, lineNow); !got.IsZero() {
		t.Errorf("not listed: %v", got)
	}
}

// #1139: when the code host can't be asked for a moment the page stays; one
// that is gone from the code host goes at once.
func TestLivePageWhenTheCodeHostCannotBeAsked(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		err  error
		want int
	}{
		"not asked": {errors.New("unreachable"), http.StatusOK},
		"gone":      {github.ErrNoRepo, http.StatusNotFound},
	} {
		w, _, _ := livePageSite(t, true)
		publishLive(context.Background(), w.App, "acme/app", w.App.Now(), lineCards())
		w.App.forgetVisibility("acme/app")
		w.App.RepoIDs = &github.RepoIDs{Fetch: func(context.Context, string, string) (string, error) { return "", tc.err }}
		publishLive(context.Background(), w.App, "acme/app", w.App.Now(), lineCards())
		if code, _, _ := liveGet(t, w, "/live/acme/app"); code != tc.want {
			t.Errorf("%s: %d, want %d", name, code, tc.want)
		}
	}
}
