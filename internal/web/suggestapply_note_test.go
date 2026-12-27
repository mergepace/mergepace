package web

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/notify"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/stats"
	"github.com/mergepace/mergepace/internal/store"
)

// An auto suggestion shows as auto where Mergepace would make it, and as
// ask where suggestions.apply is ask. Once made, the Report shows "Mergepace
// did this on [date]: …" with Undo for 7 days (only to those who may change
// the setting), in place of the suggestion; after that the suggestion
// shows as done (#4935).
func TestSuggestionShownOnReport(t *testing.T) {
	t.Parallel()
	clash := clashOnServer
	clash.Sentence = "internal/web/server.go was changed by 4 pull requests at once."
	x := newApplySite(t)
	w := x.worker(clash)
	if _, a := x.changeShown(t, x.now, true, clash); a.Suggestions[0].Kind != string(stats.KindAuto) {
		t.Fatalf("before it is made: kind %q, want auto", a.Suggestions[0].Kind)
	}
	ask := newApplySite(t)
	ask.worker(clash)
	ask.fl.set(&ask.fl.repo, levelsRepo, levels.SuggestionsApply, levels.Entry{Value: config.SuggestionsAsk})
	if _, a := ask.changeShown(t, ask.now, true, clash); a.Suggestions[0].Kind != string(stats.KindAsk) {
		t.Fatalf("suggestions.apply ask: kind %q, want ask", a.Suggestions[0].Kind)
	}

	x.refresh(t, w, 0, stats.ApplyHeldFor)
	at := x.now.Add(stats.ApplyHeldFor + time.Hour)
	body, _ := x.changeShown(t, at, true, clash)
	for _, want := range []string{`id="applied"`, "Mergepace did this on Fri 27 Nov: added internal/web/server.go to “One pull request at a time”.",
		"Most pull requests at once: 4", `<input type="hidden" name="days" value="7">`, ">Undo</button>", `action="/r/acme/app/report/undo"`} {
		if !strings.Contains(body, want) {
			t.Errorf("no %q in:\n%s", want, body)
		}
	}
	if strings.Contains(body, clash.Sentence) || strings.Contains(body, "Nothing to change") {
		t.Errorf("the suggestion shows next to the change made:\n%s", body)
	}
	if body, _ := x.changeShown(t, at, false, clash); strings.Contains(body, ">Undo</button>") || !strings.Contains(body, "Only the repository's admins can undo this.") {
		t.Errorf("a viewer who may not change it:\n%s", body)
	}

	after := x.now.Add(stats.ApplyHeldFor + suggestUndoFor + time.Minute)
	body, a := x.changeShown(t, after, true, clash)
	if a.Suggestions[0].Kind != string(stats.KindDone) || strings.Contains(body, `id="applied"`) ||
		!strings.Contains(body, "Mergepace does this: only one pull request at a time changes internal/web/server.go.") || !strings.Contains(body, "Already on") {
		t.Errorf("after 7 days: kind %q\n%s", a.Suggestions[0].Kind, body)
	}
}

// Undo puts routing.one_at_a_time back as it was, as the person, records
// setting_changed by them (looser) and drops the saved change; the rule
// isn't applied there again (it shows as ask), and Undo isn't offered
// twice or after 7 days (#4935).
func TestSuggestionUndo(t *testing.T) {
	t.Parallel()
	x := newApplySite(t)
	x.hl.now = x.app.Now
	w := x.worker(clashOnServer, waitOn44)
	x.refresh(t, w, 0, stats.ApplyHeldFor)
	if l, set := oneAtATimeSaved(x.fl); !set || !slices.Equal(l, []string{"internal/web/server.go"}) {
		t.Fatalf("applied: %v (set %v)", l, set)
	}
	id := appliedID(t, x.applied, stats.SuggestFileClash)
	code, loc, body := undoSuggestionPost(t, x.site.URL, id)
	if code != http.StatusSeeOther || loc != "/r/acme/app/report?days=14&undone=1&open=rp6#learned" {
		t.Fatalf("undo: %d %q\n%s", code, loc, body)
	}
	if l, set := oneAtATimeSaved(x.fl); set || len(l) != 0 {
		t.Fatalf("after undo: %v (set %v), want the level above's again", l, set)
	}
	saves := x.fl.savesMade()
	if last := saves[len(saves)-1]; last.who.IsServer() || last.changes[0].Op != store.UseParent {
		t.Fatalf("undo saved %+v, want the person's, back to none set", last)
	}
	evs := kindEvents(x.app, events.SettingChanged)
	last := evs[len(evs)-1]
	if looser, change := events.ParseSettingChanged(last.Detail); strings.HasPrefix(last.Agent, "Mergepace") || !looser ||
		change != "One pull request at a time: internal/web/server.go → none" {
		t.Errorf("undo's setting_changed by %q: looser %v, %q", last.Agent, looser, change)
	}
	if rows, _ := x.applied.SuggestionsApplied(context.Background(), "acme/app"); len(rows) != 1 || rows[0].Rule != stats.SuggestWaitsOnTask {
		t.Fatalf("rows after undo %+v, want only waits_on_task's", rows)
	}
	claims := x.applied.claims
	x.refresh(t, w, 2*stats.ApplyHeldFor, 3*stats.ApplyHeldFor)
	if l, _ := oneAtATimeSaved(x.fl); len(l) != 0 || x.applied.claims != claims {
		t.Fatalf("applied again after undo: %v, %d claims (was %d)", l, x.applied.claims, claims)
	}
	if _, a := x.changeShown(t, x.now, true, clashOnServer); a.Suggestions[0].Kind != string(stats.KindAsk) {
		t.Errorf("after undo: kind %q, want ask", a.Suggestions[0].Kind)
	}
	if code, _, body := undoSuggestionPost(t, x.site.URL, id); code != http.StatusConflict || !strings.Contains(body, msgUndoGone) {
		t.Errorf("undo twice: %d\n%s", code, body)
	}
	later := x.now.Add(stats.ApplyHeldFor + suggestUndoFor + time.Minute)
	x.app.Now = func() time.Time { return later }
	first := x.app.Settings.Config("acme/app").Routing.First
	if code, _, body := undoSuggestionPost(t, x.site.URL, appliedID(t, x.applied, stats.SuggestWaitsOnTask)); code != http.StatusConflict || !strings.Contains(body, "its 7 days are over") {
		t.Errorf("undo after 7 days: %d\n%s", code, body)
	}
	if now := x.app.Settings.Config("acme/app").Routing.First; !slices.Equal(now, first) {
		t.Errorf("undo after 7 days changed %+v to %+v", first, now)
	}
}

// Undo takes a task off routing.first as the person, and the rule isn't
// applied again there for 30 days: the task taken off counts as a change
// by hand (#4935). A task Mergepace only renewed goes back to its end.
func TestSuggestionUndoFirst(t *testing.T) {
	t.Parallel()
	x := newApplySite(t)
	db := sharedDB(t)
	w := x.dbWorker(db, db, waitOn44)
	x.refresh(t, w, 0, stats.ApplyHeldFor)
	if first := x.app.Settings.Config("acme/app").Routing.First; len(first) != 1 || first[0].Ref != "#44" {
		t.Fatalf("applied: %+v", first)
	}
	code, loc, body := undoSuggestionPost(t, x.site.URL, appliedID(t, db, stats.SuggestWaitsOnTask))
	if code != http.StatusSeeOther || !strings.HasSuffix(loc, "undone=1&open=rp6#learned") {
		t.Fatalf("undo: %d %q\n%s", code, loc, body)
	}
	if first := x.app.Settings.Config("acme/app").Routing.First; len(first) != 0 {
		t.Fatalf("after undo: %+v", first)
	}
	if st := x.app.Settings.For("acme/app"); strings.HasPrefix(st.UpdatedBy, "Mergepace") {
		t.Errorf("saved by %q, want the person", st.UpdatedBy)
	}
	if rows, _ := db.SuggestionsApplied(context.Background(), "acme/app"); len(rows) != 0 {
		t.Fatalf("rows after undo: %+v", rows)
	}
	day := 24 * time.Hour
	x.refresh(t, w, 2*stats.ApplyHeldFor, 3*stats.ApplyHeldFor, day, 29*day)
	if first := x.app.Settings.Config("acme/app").Routing.First; len(first) != 0 {
		t.Fatalf("handed out first again within 30 days of the undo: %+v", first)
	}

	// Renewed by Mergepace: Undo puts back the end it had; one that has
	// ended meanwhile goes.
	y := newApplySite(t)
	until := y.now.Add(stats.FirstFor)
	st := settings.From("acme/app", y.app.Settings.Base)
	st.First = []config.FirstTask{{Ref: "#44", Until: until}}
	if err := y.app.Settings.Set(st); err != nil {
		t.Fatal(err)
	}
	was := y.now.Add(2 * day)
	before, _ := json.Marshal([]config.FirstTask{{Ref: "#44", Until: was}})
	row := store.SuggestionApplied{Setting: stats.TargetFirst, Target: "#44", Before: before}
	r := httptest.NewRequest(http.MethodPost, "/r/acme/app/report/undo", nil)
	if code, problem := y.app.undoFirst(context.Background(), r, "acme/app", row, y.now); problem != "" {
		t.Fatalf("undo renewed: %d %s", code, problem)
	}
	if first := y.app.Settings.Config("acme/app").Routing.First; len(first) != 1 || !first[0].Until.Equal(was) {
		t.Fatalf("renewed: %+v, want #44 until %v", first, was)
	}
	if err := y.app.Settings.Set(st); err != nil {
		t.Fatal(err)
	}
	if code, problem := y.app.undoFirst(context.Background(), r, "acme/app", row, was.Add(time.Hour)); problem != "" {
		t.Fatalf("undo ended: %d %s", code, problem)
	}
	if first := y.app.Settings.Config("acme/app").Routing.First; len(first) != 0 {
		t.Fatalf("its earlier end passed: %+v, want none", first)
	}
}

// Undo by someone who may not change the repository's settings is refused
// with who can, and changes nothing; so is a press from another site
// (#4935).
func TestSuggestionUndoRefused(t *testing.T) {
	t.Parallel()
	srv, app, h, c := signedInMergeSite(t)
	h.mu.Lock()
	h.octo = "read"
	h.mu.Unlock()
	applied := &fakeApplied{}
	now := app.Now()
	c0, _, _ := applied.ClaimSuggestion(context.Background(), "acme/app", store.SuggestionKey{Rule: stats.SuggestFileClash, Target: "go.mod"}, stats.TargetOneAtATime, now)
	if err := applied.FinishSuggestion(context.Background(), c0, nil, []string{"go.mod"}, true, "", now, now.Add(suggestUndoFor)); err != nil {
		t.Fatal(err)
	}
	app.SuggestApplier(func() SuggestApplyStore { return applied })
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	for _, origin := range []string{srv.URL, "https://evil.example"} {
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/r/acme/app/report/undo", strings.NewReader("id="+strconv.FormatInt(c0.ID, 10)))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", origin)
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Errorf("%s: %d, want 403\n%s", origin, resp.StatusCode, b)
		}
		if origin == srv.URL && !strings.Contains(string(b), msgUndoOnlyAdmins) {
			t.Errorf("refused without saying who can:\n%s", b)
		}
	}
	if rows, _ := applied.SuggestionsApplied(context.Background(), "acme/app"); len(rows) != 1 {
		t.Errorf("a refused undo dropped the change: %+v", rows)
	}
}

// #5004: a change that waited tasks on one blocker is told in one short
// line, not by listing every task.
func TestSuggestNumbersWaitsOnTaskIsOneLine(t *testing.T) {
	t.Parallel()
	got := stats.Suggest(stats.SuggestInput{Blockers: []stats.Blocker{{Ref: "#44", Tasks: []stats.BlockedTask{
		{Ref: "#12", Waited: 3 * time.Hour}, {Ref: "#13", Waited: 2 * time.Hour}, {Ref: "#14", Waited: 5 * time.Hour},
	}}}})
	if len(got) != 1 || got[0].ID != stats.SuggestWaitsOnTask {
		t.Fatalf("Suggest = %+v, want just waits_on_task", got)
	}
	sg := got[0]
	if got, want := suggestNumbers(sg), "3 tasks waited on it for 10 h in total"; got != want {
		t.Errorf("suggestNumbers = %q, want %q", got, want)
	}
}

// #5004: Undo is offered while the Report can still undo the change; after
// suggestUndoFor the notice says Open.
func TestNoteRowsSuggestionAppliedUndoEnds(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	items := []notify.Item{{Repo: "acme/app", Kind: notify.KindSuggestionApplied, At: at}}
	for name, c := range map[string]struct {
		now  time.Time
		want string
	}{
		"inside the window": {at.Add(suggestUndoFor), "Undo"},
		"after the window":  {at.Add(suggestUndoFor + time.Second), "Open"},
		"just delivered":    {at, "Undo"},
	} {
		rows := noteRows(items, nil, c.now)
		if rows[0].Label != c.want || !strings.HasSuffix(rows[0].Home, "/r/acme/app/report?open=rp6#applied") {
			t.Errorf("%s: row %+v, want %s to the Report", name, rows[0], c.want)
		}
	}
}
