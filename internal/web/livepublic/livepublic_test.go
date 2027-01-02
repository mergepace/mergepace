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
	public  Answer
	fresh   []bool // how each question about visibility was asked
	weeks   int
}

func newSite() *site {
	s := &site{st: &countStore{}, now: time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC), allowed: true, public: Public}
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
		Public: func(_ context.Context, fresh bool) Answer { s.fresh = append(s.fresh, fresh); return s.public },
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
	private.public = NotPublic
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

// A row saved before the merges were known to be the repository's own (#1573)
// is worked out again at the next read, not kept.
func TestRowOfAnotherRepositoryIsNotKept(t *testing.T) {
	t.Parallel()
	s := newSite()
	s.publish("a", 1)
	var row map[string]any
	b, _, _, err := s.st.PageSnap(context.Background(), "acme/app", page)
	if err != nil || json.Unmarshal(b, &row) != nil || row["own"] != true {
		t.Fatalf("%v\n%s", err, b)
	}
	delete(row, "own")
	b, _ = json.Marshal(row)
	if err := s.st.SavePageSnap(context.Background(), "acme/app", page, b, s.now); err != nil {
		t.Fatal(err)
	}
	s.now = s.now.Add(time.Second)
	if s.publish("b", 1); s.weeks != 2 {
		t.Errorf("%d counts: the old row's was kept", s.weeks)
	}
	if s.publish("c", 1); s.weeks != 2 {
		t.Errorf("%d counts: its own isn't kept", s.weeks)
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
	// A quick check passes first: the last result before the merge counts.
	if got := words(events.Event{Kind: events.CIPassed, At: at(1)}, events.Event{Kind: events.CIFailed, At: at(2)}, events.Event{Kind: events.CIPassed, At: at(3)}, events.Event{Kind: events.PRMerged, At: at(4)}); got != "Its tests failed; It was fixed, and its tests passed; It merged" {
		t.Error(got)
	}
	if got := words(events.Event{Kind: events.CIPassed, At: at(1)}, events.Event{Kind: events.CIFailed, At: at(2)}, events.Event{Kind: events.PRMerged, At: at(3)}); got != "Its tests failed; It merged" {
		t.Error(got)
	}
	// Merged, undone and merged again: its newest merge ends it.
	again := Steps([]events.Event{{Kind: events.PRMerged, At: at(3)}, {Kind: events.PROpened, At: at(1)}, {Kind: events.Approved, At: at(2)},
		{Kind: events.Approved, At: at(5)}, {Kind: events.PRMerged, At: at(6)}})
	if len(again) != 3 || !again[1].At.Equal(at(5)) || again[2].Words != "It merged" || !again[2].At.Equal(at(6)) {
		t.Errorf("merged twice: %+v", again)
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

// The code host can't be asked for a while: a page confirmed public stays
// for an hour, its rows still new, and then goes. A clear "no" hides it at
// once, and not being able to ask never brings it back.
func TestCodeHostCannotBeAsked(t *testing.T) {
	t.Parallel()
	s := newSite()
	page := func(when, want string) {
		t.Helper()
		s.now = s.now.Add(remake)
		w := s.get("/live/acme/app")
		if want == "" && w.Code != http.StatusNotFound || want != "" && !strings.Contains(w.Body.String(), want) {
			t.Errorf("%s: %d %s", when, w.Code, w.Body)
		}
	}
	s.public = NotAsked
	s.publish("never confirmed", 1)
	page("never confirmed", "")

	s.public = Public
	s.publish("one", 1)
	page("confirmed", "one")
	s.public = NotAsked
	s.publish("two", 1)
	page("not asked", "two")
	s.now = s.now.Add(unaskedFor / 2)
	s.publish("three", 1)
	page("half an hour later", "three")
	s.now = s.now.Add(unaskedFor / 2)
	s.publish("four", 1)
	page("an hour after it was confirmed", "")
	s.publish("five", 1)
	page("still not asked", "")

	s.public = Public
	s.publish("six", 1)
	page("confirmed again", "six")
	s.public = NotPublic
	s.publish("seven", 1)
	page("private", "")
	s.public = NotAsked
	s.publish("eight", 1)
	page("not asked after private", "")
}

// With neither the code host nor the last answer to go by, nothing is saved.
func TestNothingSavedWhenNothingCanBeRead(t *testing.T) {
	t.Parallel()
	s := newSite()
	s.publish("one", 1)
	s.st.err, s.public = errors.New("down"), NotAsked
	s.now = s.now.Add(time.Second)
	s.publish("two", 1)
	s.st.err = nil
	if w := s.get("/live/acme/app"); !strings.Contains(w.Body.String(), "one") {
		t.Errorf("%d %s", w.Code, w.Body)
	}
}

// A page saved before it kept when it was confirmed still shows.
func TestRowWithoutConfirmed(t *testing.T) {
	t.Parallel()
	s := newSite()
	if err := s.save(context.Background(), "acme/app", Row{Public: true, At: s.now}); err != nil {
		t.Fatal(err)
	}
	if w := s.get("/live/acme/app"); w.Code != http.StatusOK {
		t.Errorf("%d", w.Code)
	}
}

// A row saved before the week existed still opens, and its JSON has no week.
func TestRowWithoutWeekStillOpens(t *testing.T) {
	t.Parallel()
	s := newSite()
	s.publish("one", 1)
	if w := s.get("/live/acme/app.json"); w.Code != 200 || strings.Contains(w.Body.String(), `"week"`) {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}

// The week is saved with the row: a visit reads one row and never asks again,
// and a failed read keeps the last week.
func TestWeekIsSavedWithTheRow(t *testing.T) {
	t.Parallel()
	s := newSite()
	week := &livepage.WeekFacts{First: s.now.AddDate(0, 0, -6), Last: s.now, Merged: 7, MainGreen: 1}
	var err error
	publish := func() {
		s.Publish(context.Background(), "acme/app", s.now, Facts{
			Facts:    livepage.Facts{TestsPass: true, Updated: s.now},
			Public:   func(context.Context, bool) Answer { return Public },
			Week:     func(context.Context) (int, error) { return 3, nil },
			Events:   func(context.Context) ([]events.Event, error) { return nil, nil },
			Headline: func(context.Context) (*livepage.WeekFacts, error) { return week, err },
		})
	}
	publish()
	read := func() livepage.View {
		var v livepage.View
		_ = json.Unmarshal(s.get("/live/acme/app.json").Body.Bytes(), &v)
		return v
	}
	if v := read(); v.Week == nil || v.Week.Merged != 7 {
		t.Fatalf("week %+v", v.Week)
	}
	s.now = s.now.Add(time.Minute)
	week, err = nil, errors.New("down")
	publish()
	if v := read(); v.Week == nil || v.Week.Merged != 7 {
		t.Errorf("a failed read lost the week: %+v", v.Week)
	}
}

func TestStepsApprovalWhileTestsFail(t *testing.T) {
	t.Parallel()
	at := func(m int) time.Time { return time.Date(2026, 12, 25, 12, m, 0, 0, time.UTC) }
	var got []string
	for _, s := range Steps([]events.Event{{Kind: events.PROpened, At: at(1)}, {Kind: events.CIFailed, At: at(2)},
		{Kind: events.Approved, At: at(3)}, {Kind: events.PRMerged, At: at(4)}}) {
		got = append(got, s.Words)
	}
	want := "A reviewer agent approved it. Mergepace still waited, because tests failed."
	if len(got) != 4 || got[2] != want {
		t.Errorf("got %q", got)
	}
}

func TestAgeLine(t *testing.T) {
	t.Parallel()
	quiet := Screen{Ago: "55 minutes ago"}
	if got := quiet.AgeLine(); got != "Nothing has moved for 55 minutes" {
		t.Error(got)
	}
	busy := Screen{Ago: "55 minutes ago", View: livepage.View{Changes: []livepage.ChangeView{{Title: "x"}}}}
	if got := busy.AgeLine(); got != "Updated 55 minutes ago" {
		t.Error(got)
	}
	if got := (Screen{Ago: "just now"}).AgeLine(); got != "Updated just now" {
		t.Error(got)
	}
}
