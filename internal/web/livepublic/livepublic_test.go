package livepublic

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/livepage"
	"github.com/mergepace/mergepace/internal/web/snap"
	"github.com/mergepace/mergepace/internal/web/ui"
)

// countStore is a store in memory that counts reads and can fail.
type countStore struct {
	snap.MemoryStore
	reads int
	err   error
}

func (c *countStore) PageSnap(ctx context.Context, repo, page string) ([]byte, time.Time, bool, error) {
	c.reads++
	if c.err != nil {
		return nil, time.Time{}, false, c.err
	}
	return c.MemoryStore.PageSnap(ctx, repo, page)
}

type site struct {
	*Page
	st      *countStore
	now     time.Time
	allowed bool
	public  bool
	fresh   []bool // how each question about visibility was asked
	weeks   int
}

func newSite() *site {
	s := &site{st: &countStore{}, now: time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC), allowed: true, public: true}
	s.Page = New(Deps{
		Listed: func(repo string) (string, bool) { return "acme/app", strings.EqualFold(repo, "acme/app") },
		Store:  func() snap.Store { return s.st },
		Allow:  func(*http.Request) (bool, time.Duration) { return s.allowed, time.Minute },
		Refuse: func(w http.ResponseWriter, _ time.Duration) { w.WriteHeader(http.StatusTooManyRequests) },
		Render: func(w http.ResponseWriter, code int, v Screen) {
			w.WriteHeader(code)
			_ = json.NewEncoder(w).Encode(v)
		},
		Now: func() time.Time { return s.now },
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	return s
}

func (s *site) publish(title string, newest int) {
	s.Publish(context.Background(), "ACME/app", s.now, Facts{
		Facts:  livepage.Facts{TestsPass: true, Updated: s.now, Changes: []livepage.Change{{Title: title, Place: "Review", Words: "In review", Account: "octo"}}},
		Newest: newest,
		Public: func(_ context.Context, fresh bool) bool { s.fresh = append(s.fresh, fresh); return s.public },
		Week:   func(context.Context) (int, error) { s.weeks++; return 40 + s.weeks, nil },
		Events: func(context.Context) ([]events.Event, error) {
			return []events.Event{{Kind: events.PRMerged, At: s.now}}, nil
		},
	})
}

func (s *site) get(path string) *httptest.ResponseRecorder {
	mux := http.NewServeMux()
	mux.Handle("GET /live/{owner}/{name}", s.Page)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
	return w
}

// Everything that isn't a confirmed public, listed repository gives the same
// answer, on the page and in the JSON.
func TestNotFoundIsAlwaysTheSame(t *testing.T) {
	t.Parallel()
	never := newSite()
	private := newSite()
	private.public = false
	private.publish("secret", 1)
	turned := newSite()
	turned.publish("secret", 1)
	turned.get("/live/acme/app")
	turned.Hide(context.Background(), "acme/app")
	old := newSite()
	old.publish("secret", 1)
	old.now = old.now.Add(confirmedFor)
	for _, ext := range []string{"", ".json"} {
		want := newSite().get("/live/acme/other" + ext)
		if want.Code != http.StatusNotFound {
			t.Fatalf("not listed: %d", want.Code)
		}
		for name, s := range map[string]*site{"never saved": never, "private": private, "turned private": turned, "not confirmed for a day": old} {
			got := s.get("/live/acme/app" + ext)
			if got.Code != want.Code || got.Body.String() != want.Body.String() {
				t.Errorf("%s%s: %d %s", name, ext, got.Code, got.Body)
			}
		}
	}
}

// One saved answer for everyone, read again at most every 15 seconds.
func TestOneAnswerForEveryone(t *testing.T) {
	t.Parallel()
	s := newSite()
	s.publish("one", 1)
	s.st.reads = 0
	for range 50 {
		if w := s.get("/live/acme/app"); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "one") {
			t.Fatalf("%d %s", w.Code, w.Body)
		}
	}
	if s.st.reads != 1 {
		t.Errorf("%d reads for 50 visits", s.st.reads)
	}
	s.now = s.now.Add(remake)
	s.publish("two", 1)
	if w := s.get("/live/Acme/App.json"); !strings.Contains(w.Body.String(), "two") {
		t.Errorf("after 15 seconds: %s", w.Body)
	}
	for _, other := range []string{"/live/a/b", "/live/c/d.json"} {
		s.get(other)
	}
	if len(s.kept) != 1 {
		t.Errorf("%d answers kept, want only the listed repository's", len(s.kept))
	}
}

func TestJSONForAnotherSite(t *testing.T) {
	t.Parallel()
	s := newSite()
	s.publish("one", 1)
	w := s.get("/live/acme/app.json")
	h := w.Header()
	if h.Get("Access-Control-Allow-Origin") != "*" || h.Get("Set-Cookie") != "" || h.Get("X-Robots-Tag") != "noindex" {
		t.Errorf("headers %v", h)
	}
	var v livepage.View
	if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil || !v.Updated.Equal(s.now) {
		t.Errorf("made at %v, %v", v.Updated, err)
	}
	if strings.Contains(w.Body.String(), "octo") {
		t.Errorf("an account came out: %s", w.Body)
	}
}

func TestVisitLimit(t *testing.T) {
	t.Parallel()
	s := newSite()
	s.publish("one", 1)
	s.allowed, s.st.reads = false, 0
	if w := s.get("/live/acme/app"); w.Code != http.StatusTooManyRequests || s.st.reads != 0 {
		t.Errorf("%d after %d reads", w.Code, s.st.reads)
	}
}

// Its age is worked out at each visit, so an old answer can't look new.
func TestOldAnswerSaysSo(t *testing.T) {
	t.Parallel()
	s := newSite()
	s.publish("one", 1)
	s.now = s.now.Add(livepage.BehindAfter + time.Second)
	if w := s.get("/live/acme/app"); !strings.Contains(w.Body.String(), livepage.BehindWords) {
		t.Errorf("%s", w.Body)
	}
}

// While the row can't be read the last answer serves for a minute, no longer:
// the repository may have turned private.
func TestStoreThatFails(t *testing.T) {
	t.Parallel()
	s := newSite()
	s.publish("one", 1)
	s.get("/live/acme/app")
	s.st.err = errors.New("down")
	s.now = s.now.Add(remake)
	if w := s.get("/live/acme/app"); w.Code != http.StatusOK {
		t.Errorf("after 15 seconds: %d", w.Code)
	}
	s.now = s.now.Add(keptAfterError)
	if w := s.get("/live/acme/app"); w.Code != http.StatusNotFound {
		t.Errorf("after a minute: %d", w.Code)
	}
}

// After Hide a kept "it's public" isn't enough: the code host is asked again,
// and a read that began before Hide doesn't bring the page back.
func TestHide(t *testing.T) {
	t.Parallel()
	s := newSite()
	s.publish("one", 1)
	s.publish("one", 1)
	began := s.now
	s.now = s.now.Add(time.Second)
	s.Hide(context.Background(), "acme/app")
	after := s.now
	s.now = began
	s.publish("late", 1)
	s.now = after.Add(remake)
	if w := s.get("/live/acme/app"); w.Code != http.StatusNotFound {
		t.Errorf("a late read brought it back: %s", w.Body)
	}
	s.publish("back", 1)
	if got := s.fresh; len(got) != 4 || !got[0] || got[1] || !got[2] || !got[3] {
		t.Errorf("asked fresh: %v, want only the one after a public answer kept", got)
	}
	s.now = s.now.Add(remake)
	if w := s.get("/live/acme/app"); w.Code != http.StatusOK {
		t.Errorf("public again: %d", w.Code)
	}
}

// The week's merges are counted again on a new merge, or after 10 minutes.
func TestWeekIsKept(t *testing.T) {
	t.Parallel()
	s := newSite()
	s.publish("a", 1)
	s.publish("b", 1)
	if s.weeks != 1 {
		t.Errorf("%d counts with nothing merged", s.weeks)
	}
	s.publish("c", 2)
	s.now = s.now.Add(countFor)
	s.publish("d", 2)
	if s.weeks != 3 {
		t.Errorf("%d counts, want 3", s.weeks)
	}
}

func TestSteps(t *testing.T) {
	t.Parallel()
	at := func(m int) time.Time { return time.Date(2026, 12, 25, 12, m, 0, 0, time.UTC) }
	words := func(evs ...events.Event) string {
		var out []string
		for _, s := range Steps(evs) {
			out = append(out, s.Words)
		}
		return strings.Join(out, "; ")
	}
	got := words(
		events.Event{Kind: events.PRMerged, At: at(9)},
		events.Event{Kind: events.PROpened, At: at(1), Agent: "octo/builder-1"},
		events.Event{Kind: events.CIFailed, At: at(2)}, events.Event{Kind: events.CIFailed, At: at(3)},
		events.Event{Kind: events.CIPassed, At: at(4)}, events.Event{Kind: events.Approved, At: at(5), Agent: "octo/r"},
		events.Event{Kind: events.CIPassed, At: at(6)}, events.Event{Kind: events.Approved, At: at(7)},
		events.Event{Kind: events.CIFailed, At: at(10)})
	if want := "An agent opened it; Its tests failed; It was fixed, and its tests passed; A reviewer agent approved it; It merged"; got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	if got := words(events.Event{Kind: events.PROpened}, events.Event{Kind: events.CIPassed}); got != "It was opened; Its tests passed" {
		t.Error(got)
	}
	if n := len(Steps(nil)); n != 0 {
		t.Errorf("%d steps from nothing", n)
	}
}

func TestRows(t *testing.T) {
	t.Parallel()
	for words, want := range map[string]string{"Writing, 5 min": ui.StateNow, "Next to merge": ui.StateNow, "Draft": ui.StateNext,
		livepage.WaitsForPerson: ui.StateHold, "Held": ui.StateHold, "": ui.StateHold} {
		if got := stateOf(words); got != want {
			t.Errorf("%q looks %s, want %s", words, got, want)
		}
	}
	if placeOf("Merging") != ui.PlaceMerging || placeOf("elsewhere") != ui.PlaceBuilding {
		t.Error("places")
	}
	for n, want := range map[int]string{0: livepage.QuietWords, 1: "1 change on the way to main", 9: "9 changes on the way to main"} {
		v := livepage.Build(livepage.Facts{Changes: make([]livepage.Change, n)}, time.Time{})
		if got := (Screen{View: v}).Title(); got != want {
			t.Errorf("%d: %q", n, got)
		}
	}
}
