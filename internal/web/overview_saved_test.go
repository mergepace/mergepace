package web

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/stuck"
)

// savedCardsServer is a server copy keeping its Today cards in st, on
// countingHost; calls counts every request it makes to the code host.
func savedCardsServer(t *testing.T, st LiveCardStore, now time.Time, calls *atomic.Int64) (*Server, *httptest.Server) {
	t.Helper()
	gh := countingHost(t, nil)
	t.Cleanup(gh.Close)
	counted := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		gh.Config.Handler.ServeHTTP(w, r)
	}))
	t.Cleanup(counted.Close)
	client := &github.Client{BaseURL: counted.URL, HTTP: githubtest.HTTP(counted)}
	leases, _ := lease.Open("")
	cfg := config.Default()
	app, err := New(client, cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	clock := func() time.Time { return now }
	app.Now = clock
	app.Router = &route.Router{Src: client, Leases: leases, Config: cfg, Now: clock}
	if st != nil {
		app.KeepLiveCards(st)
	}
	srv := serveApp(t, app)
	return app, srv
}

func getLive(t *testing.T, srv *httptest.Server) string {
	t.Helper()
	resp, err := noFollow().Get(srv.URL + "/r/acme/app/live")
	if err != nil {
		t.Fatal(err)
	}
	return readAll(t, resp)
}

// liveUpdatedLine is the "Updated … ago" line over the cards.
var liveUpdatedLine = regexp.MustCompile(`<p class="facts" id="live-updated"[^>]*>[^<]*</p>`)

// #4704: a server copy that just started (a deploy, or another copy) answers
// the first Today visit from the cards another copy saved, at once, with
// their read time, and without asking the code host anything; cards still
// fresh start no read behind them. What depends on who looks isn't saved.
func TestTodayAfterRestartAnswersFromSavedCards(t *testing.T) {
	t.Parallel()
	st := &MemoryLiveCards{}
	now := time.Date(2026, 11, 27, 9, 0, 0, 0, time.UTC)

	var callsA atomic.Int64
	a, srvA := savedCardsServer(t, st, now, &callsA)
	if b := getLive(t, srvA); !strings.Contains(b, liveLoadingMark) {
		t.Fatalf("the first copy had cards before reading:\n%s", b)
	}
	a.WaitLiveReads()
	before := getLive(t, srvA)
	if strings.Contains(before, liveLoadingMark) || callsA.Load() == 0 {
		t.Fatalf("the first copy read nothing (%d calls):\n%s", callsA.Load(), before)
	}
	data, at, found, _ := st.LiveCards(context.Background(), "acme/app")
	if !found || !at.Equal(now) {
		t.Fatalf("cards saved %v at %s, want them at %s", found, at, now)
	}
	saved, err := decodeLive(data)
	if err != nil {
		t.Fatal(err)
	}
	if saved.State != nil || saved.CanAllow || saved.CanUseFiles || saved.Seen.Admin || saved.Updated != "" {
		t.Errorf("the viewer's parts were saved: %+v", saved)
	}

	// The restart: a new copy, three minutes later, with nothing in memory.
	var callsB atomic.Int64
	b, srvB := savedCardsServer(t, st, now.Add(3*time.Minute), &callsB)
	after := getLive(t, srvB)
	b.WaitLiveReads()
	if strings.Contains(after, liveLoadingMark) {
		t.Fatalf("the new copy answered with the loading row:\n%s", after)
	}
	if n := callsB.Load(); n != 0 {
		t.Errorf("the new copy asked the code host %d times for saved cards, want none", n)
	}
	if b.live.Reads != 0 {
		t.Errorf("%d reads started behind fresh saved cards, want none", b.live.Reads)
	}
	if !strings.Contains(after, "Updated 3 minutes ago") || strings.Contains(after, "· updating") {
		t.Errorf("no read time over the saved cards:\n%s", after)
	}
	if got, want := liveUpdatedLine.ReplaceAllString(after, ""), liveUpdatedLine.ReplaceAllString(before, ""); got != want {
		t.Errorf("the saved cards show otherwise than the read:\n%s\nwant:\n%s", got, want)
	}
	// The page itself (its first paint) shows the same cards and time.
	if d := b.liveFirstPaint(httptest.NewRequest(http.MethodGet, "/r/acme/app", nil), "acme/app"); d == nil || d.Updated != "Updated 3 minutes ago" {
		t.Errorf("first paint: %+v, want the saved cards with their read time", d)
	}
}

// Saved cards older than liveFresh are shown at once too, saying a read
// runs behind them, and exactly that one read starts; its cards are saved.
func TestOldSavedCardsAnswerAndReadAgain(t *testing.T) {
	t.Parallel()
	st := &MemoryLiveCards{}
	now := time.Date(2026, 11, 27, 9, 0, 0, 0, time.UTC)
	data, err := encodeLive(liveData{Repo: "acme/app", Label: "agent-ready"})
	if err != nil {
		t.Fatal(err)
	}
	st.SaveLiveCards(context.Background(), "acme/app", data, now.Add(-30*time.Minute))

	var calls atomic.Int64
	app, srv := savedCardsServer(t, st, now, &calls)
	b := getLive(t, srv)
	if strings.Contains(b, liveLoadingMark) || !strings.Contains(b, "Updated 30 minutes ago · updating") {
		t.Errorf("want the old saved cards with the updating line:\n%s", b)
	}
	app.WaitLiveReads()
	if app.live.Reads != 1 {
		t.Errorf("%d reads, want 1", app.live.Reads)
	}
	if _, at, _, _ := st.LiveCards(context.Background(), "acme/app"); !at.Equal(now) {
		t.Errorf("the new read's cards weren't saved: saved at %s", at)
	}
	// This copy's own cards are no longer the saved ones: no line over them.
	if b := getLive(t, srv); strings.Contains(b, `id="live-updated"`) {
		t.Errorf("the copy's own fresh cards say when they were read:\n%s", b)
	}
}

// failingCards is a store that can't be read.
type failingCards struct{ MemoryLiveCards }

func (*failingCards) LiveCards(context.Context, string) ([]byte, time.Time, bool, error) {
	return nil, time.Time{}, false, errors.New("database down")
}

// Saved cards that can't be used (the database fails, they are garbage, or
// code whose cards had another shape saved them) are skipped: the visit
// answers as with none saved, and the read starts.
func TestUnusableSavedCardsAreSkipped(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 27, 9, 0, 0, 0, time.UTC)
	for name, st := range map[string]LiveCardStore{
		"database down": &failingCards{},
		"garbage": func() LiveCardStore {
			m := &MemoryLiveCards{}
			m.SaveLiveCards(context.Background(), "acme/app", []byte("garbage"), now)
			return m
		}(),
		"other shape": func() LiveCardStore {
			m := &MemoryLiveCards{}
			data, err := encodeLive(liveData{Repo: "acme/app"})
			if err != nil {
				t.Fatal(err)
			}
			// The same cards with another shape mark.
			d := []byte(strings.Replace(string(data), liveShape, strings.Repeat("0", len(liveShape)), 1))
			m.SaveLiveCards(context.Background(), "acme/app", d, now)
			return m
		}(),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var calls atomic.Int64
			app, srv := savedCardsServer(t, st, now, &calls)
			if b := getLive(t, srv); !strings.Contains(b, liveLoadingMark) {
				t.Errorf("unusable saved cards were shown:\n%s", b)
			}
			app.WaitLiveReads()
			if app.live.Reads != 1 {
				t.Errorf("%d reads, want 1", app.live.Reads)
			}
		})
	}
}

// Only a read that went through is saved: one that failed, hit the limit,
// couldn't read the pull requests or the repository keeps the cards saved
// before, so the next copy doesn't show a passing error as current.
func TestFailedReadsAreNotSaved(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 27, 9, 0, 0, 0, time.UTC)
	for name, c := range map[string]struct {
		d          liveData
		unreadable bool
	}{
		"error":        {d: liveData{Err: "Couldn't read this repository from GitHub just now."}},
		"limit":        {d: liveData{Limited: true}},
		"pulls unread": {d: liveData{PullsUnread: true}},
		"unreadable":   {unreadable: true},
	} {
		st := &MemoryLiveCards{}
		app, _ := savedCardsServer(t, st, now, new(atomic.Int64))
		app.liveSave("acme/app", c.d, c.unreadable, now)
		if _, _, found, _ := st.LiveCards(context.Background(), "acme/app"); found {
			t.Errorf("%s: saved", name)
		}
	}
}

// What the cards show comes back whole from the database: also the fields
// JSON leaves out (the question label's button) and an estimate missing
// among others.
func TestSavedCardsKeepWhatTheyShow(t *testing.T) {
	t.Parallel()
	since := time.Date(2026, 11, 27, 8, 0, 0, 0, time.UTC)
	d := liveData{Repo: "acme/app", Label: "agent-ready", Ready: 2, BiggestTask: 100000,
		Queue: []route.Queued{
			{Task: route.Task{Ref: "#5", Title: "API", Paths: []string{"api/**"}, URL: "https://github.com/acme/app/issues/5"}},
			{Task: route.Task{Ref: "#6", Title: "Web"}, WaitsFor: "PR #2", PathsNeedLook: true},
		},
		Estimates: []*route.Estimate{{Median: 120000, Sentence: "about 120k tokens"}, nil},
		Stuck: []stuckLine{{Item: stuck.Item{Kind: "question_settled", Ref: "#7", Since: since, Why: "The question on #7 was answered.", RemoveLabel: "needs-answer"},
			URL: "https://github.com/acme/app/issues/7"}},
		Top: &overviewCard{Tone: "warn", Title: "1 needs you"}}
	data, err := encodeLive(d)
	if err != nil {
		t.Fatal(err)
	}
	got, err := decodeLive(data)
	if err != nil {
		t.Fatal(err)
	}
	if got.Stuck[0].RemoveLabel != "needs-answer" || len(got.Estimates) != 2 || got.Estimates[1] != nil || got.Estimates[0].Median != 120000 {
		t.Errorf("lost on the way: %+v", got)
	}
	app, _ := savedCardsServer(t, nil, since, new(atomic.Int64))
	render := func(d liveData) string {
		rec := httptest.NewRecorder()
		app.render(rec, "repo", "live", d)
		return rec.Body.String()
	}
	if a, b := render(got), render(d); a != b || !strings.Contains(a, "Remove needs-answer") || !strings.Contains(a, "about 120k tokens") {
		t.Errorf("saved cards render otherwise:\n%s\nwant:\n%s", a, b)
	}
}
