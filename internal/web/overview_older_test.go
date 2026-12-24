package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/web/snap"
)

// fewerCards is Today's cards as code with fewer fields saved them.
type fewerCards struct {
	D struct {
		Repo, Label string
		Queue       []route.Queued
		Suggested   [][]string
		Held        []heldRow
		Top         *overviewCard
		Waiting     int
	}
	Estimates []route.Estimate
	HasEst    []bool
}

// saveFewer saves c for acme/app as that code did.
func saveFewer(t *testing.T, st *MemoryLiveCards, version int, c fewerCards, at time.Time) {
	t.Helper()
	c.D.Repo = "acme/app"
	data, err := snap.NewGrown[fewerCards](version).Encode(c)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SaveLiveCards(context.Background(), "acme/app", data, at); err != nil {
		t.Fatal(err)
	}
}

func getOlder(t *testing.T, srv *httptest.Server, path string) string {
	t.Helper()
	resp, err := noFollow().Get(srv.URL + "/r/acme/app" + path)
	if err != nil {
		t.Fatal(err)
	}
	return readAll(t, resp)
}

// #878: after an update that only added to the cards, the first visit shows
// the cards saved before it, however new they are, says they are being
// updated and never that all is well; one read runs behind them, and then
// the page is as ever.
func TestCardsSavedBeforeAnUpdateShowWhileUpdating(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)
	allClear := fewerCards{}
	allClear.D.Label = "agent-ready"
	allClear.D.Top = &overviewCard{Tone: "ok", Title: "Nothing needs you", Facts: factsYes}
	allClear.D.Queue = []route.Queued{{Task: route.Task{Ref: "#7", Title: "Older task"}}}
	for path, wants := range map[string][]string{
		"/live":        {"Updating…", "Updated just now · updating", "Reading what needs you…", "Older task"},
		"/today":       {"Updating…", "Updated just now · updating", "Reading what needs you…", "Older task"},
		"/tasks/board": {"Updated just now · updating", "Older task"},
	} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			st := &MemoryLiveCards{}
			saveFewer(t, st, liveVersion, allClear, now)
			var calls atomic.Int64
			app, srv := savedCardsServer(t, st, now, &calls)
			b := getOlder(t, srv, path)
			for _, want := range wants {
				if !strings.Contains(b, want) {
					t.Errorf("no %q in:\n%s", want, b)
				}
			}
			for _, not := range []string{"Nothing needs you", "Nothing needs you", liveLoadingMark} {
				if strings.Contains(b, not) {
					t.Errorf("older cards say %q:\n%s", not, b)
				}
			}
			app.WaitLiveReads()
			if app.live.Reads != 1 {
				t.Errorf("%d reads, want 1", app.live.Reads)
			}
			b = getOlder(t, srv, path)
			if strings.Contains(b, "Updating…") || strings.Contains(b, "· updating") || strings.Contains(b, "Older task") {
				t.Errorf("still the older cards after the read:\n%s", b)
			}
		})
	}
}

// A board with no card in older cards says it is reading, not that there is
// nothing.
func TestEmptyOlderBoardIsReading(t *testing.T) {
	t.Parallel()
	d := liveData{Repo: "acme/app", Older: true}
	if b := buildWorkBoard(workIn{d: d, show: workShowNeeds}); !b.Loading || b.Empty != nil {
		t.Errorf("loading %v, empty %+v", b.Loading, b.Empty)
	}
	d.Older = false
	if b := buildWorkBoard(workIn{d: d, show: workShowNeeds}); b.Loading || b.Empty == nil {
		t.Errorf("current cards: loading %v, empty %+v", b.Loading, b.Empty)
	}
}

// Cards another version of the meaning saved are skipped, as cards of
// another shape are.
func TestCardsOfAnotherVersionAreSkipped(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)
	st := &MemoryLiveCards{}
	saveFewer(t, st, liveVersion+1, fewerCards{}, now)
	var calls atomic.Int64
	app, srv := savedCardsServer(t, st, now, &calls)
	if b := getLive(t, srv); !strings.Contains(b, liveLoadingMark) {
		t.Errorf("cards of another version were shown:\n%s", b)
	}
	app.WaitLiveReads()
}

// Older cards offer nothing to press, while the same cards read now do.
func TestOlderCardsHaveNoButtons(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)
	st := &MemoryLiveCards{}
	var calls atomic.Int64
	app, _ := savedCardsServer(t, st, now, &calls)
	r := httptest.NewRequest(http.MethodGet, "/r/acme/app/live", nil)
	draw := func(older bool) string {
		d := liveData{Repo: "acme/app", Older: older, Top: &overviewCard{Tone: "warn", Title: "1 thing needs you", Facts: factsNeeds}, Waiting: 1,
			Queue:       []route.Queued{{Task: route.Task{Ref: "#7", Title: "A task"}}},
			Suggested:   [][]string{{"web/a.go"}},
			SuggestedBy: []string{""},
			Problems:    [][]*uiNotice{nil},
			Held:        []heldRow{{Ref: "#7", Title: "A task"}},
			Brake:       &brakeLine{Before: "Merging stopped.", Rules: true}}
		app.liveForViewer(r.Context(), r, &d)
		if !older {
			d.CanAllow, d.CanUseFiles, d.CanResume = true, true, true
		}
		w := httptest.NewRecorder()
		app.render(w, "repo", "live", d)
		return w.Body.String()
	}
	if b := draw(false); !strings.Contains(b, "<form") || !strings.Contains(b, "<button") {
		t.Fatalf("the same cards read now have no button, so this test proves nothing:\n%s", b)
	}
	b := draw(true)
	for _, press := range []string{"<form", "<button", "hx-post"} {
		if strings.Contains(b, press) {
			t.Errorf("older cards have a %s:\n%s", press, b)
		}
	}
	if !strings.Contains(b, "A task") {
		t.Errorf("older cards lost their rows:\n%s", b)
	}
}

// An action's answer waits for the new cards; it never decides from older
// ones.
func TestActionsWaitForNewCards(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)
	st := &MemoryLiveCards{}
	older := fewerCards{}
	older.D.Label = "an older label"
	saveFewer(t, st, liveVersion, older, now)
	var calls atomic.Int64
	app, _ := savedCardsServer(t, st, now, &calls)
	if _, ok := todaySnap.held(app, "acme/app"); ok {
		t.Error("older cards are counted")
	}
	res, ok := app.liveWaitFor(context.Background(), nil, "acme/app")
	if !ok || res.d.Older || res.d.Label == "an older label" {
		t.Errorf("an action got %+v, %v", res.d, ok)
	}
}

// The fields named as never saved are the ones a read leaves empty: one
// that a read sets would be lost at every restart.
func TestFieldsNeverSavedAreEmptyAfterARead(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)
	var calls atomic.Int64
	app, _ := savedCardsServer(t, nil, now, &calls)
	d, unreadable := app.computeLive(context.Background(), "acme/app")
	if unreadable {
		t.Fatal("the repository wasn't read")
	}
	data, err := encodeLive(d)
	if err != nil {
		t.Fatal(err)
	}
	back, err := decodeLive(data)
	if err != nil {
		t.Fatal(err)
	}
	again, err := snap.NewGob[liveData]().Encode(withoutNilEstimates(back))
	if err != nil {
		t.Fatal(err)
	}
	want, err := snap.NewGob[liveData]().Encode(withoutNilEstimates(d))
	if err != nil {
		t.Fatal(err)
	}
	if string(again) != string(want) {
		t.Errorf("saving lost something a read sets:\n%+v\nwant:\n%+v", back, d)
	}
}

// withoutNilEstimates is d as gob can encode it.
func withoutNilEstimates(d liveData) liveData {
	d.Estimates = nil
	return d
}
