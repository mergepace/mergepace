package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/notify"
	"github.com/mergepace/mergepace/internal/stats"
	"github.com/mergepace/mergepace/internal/store"
)

// historyLevels is fakeLevels with the kept history a by-hand change is
// read from (store.DB.History).
type historyLevels struct {
	*fakeLevels
	hist []store.HistoryEntry
	// now, when set, is the time the saves made through the fake have
	// (the fake keeps none): they count as just made.
	now func() time.Time
}

// History is the saves made through the fake (newest first), then hist.
func (h historyLevels) History(_ context.Context, _ levels.Ref, s levels.Setting) ([]store.HistoryEntry, error) {
	var list []store.HistoryEntry
	saves := h.savesMade()
	for i := len(saves) - 1; i >= 0; i-- {
		if slices.ContainsFunc(saves[i].changes, func(c store.Change) bool { return c.Setting == s }) {
			e := store.HistoryEntry{By: saves[i].who}
			if h.now != nil {
				e.At = h.now()
			}
			list = append(list, e)
		}
	}
	return append(list, h.hist...), nil
}

func (h historyLevels) LevelsBelow(context.Context, levels.Ref, levels.Setting) (store.Below, error) {
	return store.Below{}, nil
}

// fakeApplied is SuggestApplyStore in memory: one row per repository,
// rule and target, as the table's unique key.
// Claims aren't taken over here (the database's tests cover that).
type fakeApplied struct {
	mu     sync.Mutex
	next   int64
	rows   map[store.SuggestionKey]*store.SuggestionApplied
	claims int
	ours   []config.FirstTask // SeeFirst's: nothing is ever seen taken off
}

func (f *fakeApplied) ClaimSuggestion(_ context.Context, repo string, key store.SuggestionKey, setting string, now time.Time) (store.SuggestionClaim, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.claims++
	if f.rows == nil {
		f.rows = map[store.SuggestionKey]*store.SuggestionApplied{}
	}
	if _, ok := f.rows[key]; ok {
		return store.SuggestionClaim{}, false, nil
	}
	f.next++
	f.rows[key] = &store.SuggestionApplied{ID: f.next, Repo: strings.ToLower(repo), Rule: key.Rule, Target: key.Target, Setting: setting}
	return store.SuggestionClaim{ID: f.next, ClaimedAt: now}, true, nil
}

func (f *fakeApplied) NoteSuggestion(context.Context, store.SuggestionClaim, any, any) error {
	return nil
}

func (f *fakeApplied) SeeFirst(_ context.Context, _ string, _ []config.FirstTask, _ time.Time, added *config.FirstTask, _ time.Time) (store.FirstSeen, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if added != nil {
		f.ours = append(f.ours, *added)
	}
	return store.FirstSeen{Ours: slices.Clone(f.ours)}, nil
}

func (f *fakeApplied) FinishSuggestion(_ context.Context, c store.SuggestionClaim, before, after any, changed bool, because string, at, until time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	raw := func(v any) json.RawMessage {
		if v == nil {
			return nil
		}
		b, _ := json.Marshal(v)
		return b
	}
	for _, r := range f.rows {
		if r.ID == c.ID && r.AppliedAt.IsZero() {
			r.Changed, r.Because, r.AppliedAt, r.UndoUntil = changed, because, at, until
			r.Before, r.After = raw(before), raw(after)
			return nil
		}
	}
	return store.ErrSuggestionClaimLost
}

func (f *fakeApplied) DropSuggestionClaim(_ context.Context, c store.SuggestionClaim, _ bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for k, r := range f.rows {
		if r.ID == c.ID && r.AppliedAt.IsZero() {
			delete(f.rows, k)
		}
	}
	return nil
}

func (f *fakeApplied) SuggestionsApplied(context.Context, string) ([]store.SuggestionApplied, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []store.SuggestionApplied
	for _, r := range f.rows {
		if !r.AppliedAt.IsZero() {
			out = append(out, *r)
		}
	}
	// Newest first, as the database gives them.
	slices.SortFunc(out, func(a, b store.SuggestionApplied) int { return b.AppliedAt.Compare(a.AppliedAt) })
	return out, nil
}

func (f *fakeApplied) MarkSuggestionNotified(_ context.Context, repo string, id int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, r := range f.rows {
		if r.ID == id && strings.EqualFold(r.Repo, repo) && !r.AppliedAt.IsZero() {
			r.Notified = true
		}
	}
	return nil
}

func (f *fakeApplied) DropSuggestionApplied(_ context.Context, _ string, id int64) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for k, r := range f.rows {
		if r.ID == id && !r.AppliedAt.IsZero() {
			delete(f.rows, k)
			return true, nil
		}
	}
	return false, nil
}

// fakeTicks is stats.AutoStore in memory, shared by the workers of a test
// as the database is by server copies.
type fakeTicks struct {
	mu      sync.Mutex
	since   map[stats.AutoKey]time.Time
	applied *fakeApplied
}

func (f *fakeTicks) HeldOn(_ context.Context, _ string, held []stats.AutoKey, now time.Time) (map[stats.AutoKey]stats.AutoSeen, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	keep, out := map[stats.AutoKey]time.Time{}, map[stats.AutoKey]stats.AutoSeen{}
	for _, k := range held {
		since, ok := f.since[k]
		if !ok {
			since = now
		}
		keep[k] = since
		seen := []time.Time{now}
		if since.Before(now) {
			seen = []time.Time{since, now}
		}
		f.applied.mu.Lock()
		_, claimed := f.applied.rows[store.SuggestionKey{Rule: k.Rule, Target: k.Target}]
		f.applied.mu.Unlock()
		out[k] = stats.AutoSeen{Seen: seen, Applied: claimed}
	}
	f.since = keep
	return out, nil
}

// noRows is a stats.WorkerStore with nothing saved: the refresh saves
// empty rows, so a test reaches the applying after it.
type noRows struct{}

func (noRows) EventRepos(context.Context, time.Time) ([]string, error) { return nil, nil }
func (noRows) Events(context.Context, string, time.Time, []int, []string) ([]stats.Event, error) {
	return nil, nil
}
func (noRows) Save(context.Context, stats.Rows) error         { return nil }
func (noRows) TryLock(context.Context, string) (func(), bool) { return func() {}, true }
func (noRows) DeleteOld(context.Context, time.Time) error     { return nil }

// fixedSuggestions is the server's Applier with the suggestions given, as
// the stats rows would give them.
type fixedSuggestions struct {
	stats.Applier
	list []stats.Suggestion
}

func (f fixedSuggestions) Suggestions(ctx context.Context, repo string, now time.Time) ([]stats.Suggestion, error) {
	if a, ok := f.Applier.(suggestApplier); ok {
		a.notifyPending(ctx, repo, now) // as the server's Suggestions does first
	}
	return f.list, nil
}

var (
	clashOnServer = stats.Suggestion{ID: stats.SuggestFileClash, Kind: stats.KindAuto, Numbers: []stats.Number{
		{Label: "File", Value: "internal/web/server.go"}, {Label: "Most pull requests at once", Value: "4"}}}
	waitOn44 = stats.Suggestion{ID: stats.SuggestWaitsOnTask, Kind: stats.KindAuto, HostLink: stats.HostTask, HostRef: "#44",
		Numbers: []stats.Number{{Label: "#45", Value: "2 h"}, {Label: "#46", Value: "1 h"}, {Label: "#47", Value: "1 h"}}}
)

// applySite is a server with settings at levels (with history), the
// suggestions' saved rows and a fixed clock, and a stats worker applying
// through it with AutoApply on.
type applySite struct {
	site    *httptest.Server
	app     *Server
	fl      *fakeLevels
	hl      *historyLevels
	applied *fakeApplied
	ticks   *fakeTicks
	now     time.Time
}

func newApplySite(t *testing.T) *applySite {
	t.Helper()
	site, app := settingsSite(t)
	fl := heldLevels(app)
	hl := &historyLevels{fakeLevels: fl}
	app.UseLevels(func(context.Context) bool { return true }, func() LevelsStore { return hl })
	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	app.Now = func() time.Time { return now }
	applied := &fakeApplied{}
	return &applySite{site: site, app: app, fl: fl, hl: hl, applied: applied, ticks: &fakeTicks{applied: applied}, now: now}
}

// worker is a stats worker of this site (one server copy) giving list.
func (x *applySite) worker(list ...stats.Suggestion) *stats.Worker {
	a := x.app.SuggestApplier(func() SuggestApplyStore { return x.applied })
	return &stats.Worker{Store: noRows{}, AutoApply: true, Auto: x.ticks, Applier: fixedSuggestions{Applier: a, list: list}}
}

// dbTicks is stats.AutoStore on a database, as the server's.
type dbTicks struct{ db *store.DB }

func (d dbTicks) HeldOn(ctx context.Context, repo string, held []stats.AutoKey, now time.Time) (map[stats.AutoKey]stats.AutoSeen, error) {
	keys := make([]store.SuggestionKey, len(held))
	for i, k := range held {
		keys[i] = store.SuggestionKey{Rule: k.Rule, Target: k.Target}
	}
	saved, err := d.db.SaveSuggestionTicks(ctx, repo, keys, now)
	if err != nil {
		return nil, err
	}
	out := map[stats.AutoKey]stats.AutoSeen{}
	for k, v := range saved {
		seen := []time.Time{v.LastSeen}
		if v.HeldSince.Before(v.LastSeen) {
			seen = []time.Time{v.HeldSince, v.LastSeen}
		}
		out[stats.AutoKey{Rule: k.Rule, Target: k.Target}] = stats.AutoSeen{Seen: seen, Applied: v.Applied}
	}
	return out, nil
}

// finishFails is a database whose FinishSuggestion fails while fail is
// set, as when the database goes away just after the setting is saved.
type finishFails struct {
	*store.DB
	fail atomic.Bool
}

func (f *finishFails) FinishSuggestion(ctx context.Context, c store.SuggestionClaim, before, after any, changed bool, because string, at, until time.Time) error {
	if f.fail.Load() {
		return errors.New("the database went away")
	}
	return f.DB.FinishSuggestion(ctx, c, before, after, changed, because, at, until)
}

// dbWorker is a stats worker of this site saving to db, giving list.
func (x *applySite) dbWorker(db SuggestApplyStore, ticks *store.DB, list ...stats.Suggestion) *stats.Worker {
	a := x.app.SuggestApplier(func() SuggestApplyStore { return db })
	return &stats.Worker{Store: noRows{}, AutoApply: true, Auto: dbTicks{ticks}, Applier: fixedSuggestions{Applier: a, list: list}}
}

// refresh refreshes acme/app with w at each offset from the site's now.
func (x *applySite) refresh(t *testing.T, w *stats.Worker, offsets ...time.Duration) {
	t.Helper()
	for _, m := range offsets {
		if err := w.Refresh(context.Background(), "acme/app", x.now.Add(m)); err != nil {
			t.Fatal(err)
		}
	}
}

// adminsSeen makes octo (person 1) and other (person 2) admins of
// acme/app who visited it an hour before now, as the notices' recipients
// (with app.App nil, access comes from these cached answers).
func adminsSeen(t *testing.T, app *Server, st *notify.Memory, now time.Time) {
	t.Helper()
	for _, v := range []notify.Viewer{
		{Person: 1, Login: "octo", Repo: "acme/app", Access: "admin", Seen: now.Add(-time.Hour)},
		{Person: 2, Login: "other", Repo: "acme/app", Access: "admin", Seen: now.Add(-time.Hour)},
	} {
		if err := st.SeeRepo(context.Background(), v); err != nil {
			t.Fatal(err)
		}
	}
	app.permMu.Lock()
	app.perms = permsFrom(map[string]permEntry{
		"token|" + permKey("octo", 1, "acme/app", false):  {perm: "admin", id: 1, at: now},
		"token|" + permKey("other", 2, "acme/app", false): {perm: "admin", id: 2, at: now},
	})
	app.permMu.Unlock()
	app.Now = func() time.Time { return now.Add(time.Minute) } // inside the cached answers
}

// flakyNotify is a notification store whose AddItems fails while fail is
// set, and counts the deliveries tried.
type flakyNotify struct {
	*notify.Memory
	fail  atomic.Bool
	tries atomic.Int32
}

func (f *flakyNotify) AddItems(ctx context.Context, items []notify.Item) (int, error) {
	f.tries.Add(1)
	if f.fail.Load() {
		return 0, errors.New("the database went away")
	}
	return f.Memory.AddItems(ctx, items)
}

// notedStore is fakeApplied whose claims come back as an earlier copy's
// noted change (it saved and stopped before finishing).
type notedStore struct {
	*fakeApplied
	before, after string
}

func (n notedStore) ClaimSuggestion(ctx context.Context, repo string, key store.SuggestionKey, setting string, now time.Time) (store.SuggestionClaim, bool, error) {
	c, ok, err := n.fakeApplied.ClaimSuggestion(ctx, repo, key, setting, now)
	c.Noted, c.Before, c.After = true, json.RawMessage(n.before), json.RawMessage(n.after)
	return c, ok, err
}

// reportAnswer is acme/app's stats answer with list as its suggestions.
func reportAnswer(list ...stats.Suggestion) statsAnswer {
	a := statsAnswer{Repos: []string{"acme/app"}, EndedPulls: 10, suggested: list}
	for _, sg := range list {
		a.Suggestions = append(a.Suggestions, advice(sg, a.Repos))
	}
	return a
}

// changeShown is the changes made and What to change for list as the Report shows it at now,
// to a viewer who may undo or not, and the answer with its kinds set.
func (x *applySite) changeShown(t *testing.T, now time.Time, mayUndo bool, list ...stats.Suggestion) (string, statsAnswer) {
	t.Helper()
	a := reportAnswer(list...)
	shown := x.app.shownAt(context.Background(), "acme/app", &a, now)
	v := &reportStatsView{Applied: reportAppliedOf("acme/app", 7, shown.window, func() bool { return mayUndo }), inWindow: shown.inWindow}
	v.suggestions(x.app, "acme/app", a)
	var b bytes.Buffer
	for _, block := range []string{"report-applied", "report-change"} { // two panels: what it did, and what a person can do
		if err := x.app.pageTemplates("report").ExecuteTemplate(&b, block, v); err != nil {
			t.Fatal(err)
		}
	}
	return html.UnescapeString(b.String()), a
}

// undoSuggestionPost presses Undo on the Report for the saved change id.
func undoSuggestionPost(t *testing.T, site string, id int64) (int, string, string) {
	t.Helper()
	v := url.Values{"id": {strconv.FormatInt(id, 10)}, "days": {"14"}}
	req, _ := http.NewRequest(http.MethodPost, site+"/r/acme/app/report/undo", strings.NewReader(v.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", site)
	resp, err := noFollow().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header.Get("Location"), string(b)
}

// appliedID is the saved change of rule at acme/app.
func appliedID(t *testing.T, db SuggestApplyStore, rule string) int64 {
	t.Helper()
	rows, err := db.SuggestionsApplied(context.Background(), "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if r.Rule == rule {
			return r.ID
		}
	}
	t.Fatalf("no saved change for %s in %+v", rule, rows)
	return 0
}

// foldersOff is rule 21's auto suggestion, as it is given where
// routing.folders_first is off.
var foldersOff = stats.Suggestion{ID: stats.SuggestFolderQueue, Kind: stats.KindAuto,
	Numbers: []stats.Number{{Label: "Times waited", Value: "12"}, {Label: "Usual wait", Value: "52 min"}}}

// foldersFirstSaved is routing.folders_first at the repository's own level
// (set false: none set, the level above's applies).
func foldersFirstSaved(fl *fakeLevels) (on, set bool) {
	fl.mu.Lock()
	defer fl.mu.Unlock()
	if fl.repo == nil {
		return false, false
	}
	e := fl.repo.Level.Settings[levels.FoldersFirst]
	on, _ = e.Value.(bool)
	return on, e.IsSet()
}

// Rule 21 turns routing.folders_first back on where it was switched off,
// as Mergepace, once it held on two ticks, with the numbers in What
// happened; Undo puts it back off as the person, drops the change, and the
// rule isn't applied there again for 30 days (it shows as ask).
func TestSuggestionFoldersFirstAppliedAndUndone(t *testing.T) {
	t.Parallel()
	x := newApplySite(t)
	x.hl.now = x.app.Now
	x.fl.set(&x.fl.repo, levelsRepo, levels.FoldersFirst, levels.Entry{Value: false})
	w := x.worker(foldersOff)
	x.refresh(t, w, 0)
	if on, _ := foldersFirstSaved(x.fl); on {
		t.Fatal("turned on after one tick")
	}
	x.refresh(t, w, stats.ApplyHeldFor)
	if on, set := foldersFirstSaved(x.fl); !on || !set {
		t.Fatalf("after two ticks: on %v, set %v", on, set)
	}
	saves := x.fl.savesMade()
	if last := saves[len(saves)-1]; !last.who.IsServer() || last.changes[0].Setting != levels.FoldersFirst {
		t.Fatalf("saves %+v, want Mergepace's last", saves)
	}
	evs := kindEvents(x.app, events.SettingChanged)
	if len(evs) != 1 || evs[0].Agent != "Mergepace (suggestion folder_queue)" {
		t.Fatalf("setting_changed %+v", evs)
	}
	if looser, change := events.ParseSettingChanged(evs[0].Detail); looser || !strings.Contains(change, "off → on; because Times waited: 12, Usual wait: 52 min") {
		t.Errorf("looser %v, %q", looser, change)
	}
	rows, _ := x.applied.SuggestionsApplied(context.Background(), "acme/app")
	if len(rows) != 1 || !rows[0].Changed || rows[0].Target != "on" || rows[0].Setting != stats.TargetFoldersFirst ||
		!rows[0].UndoUntil.Equal(rows[0].AppliedAt.Add(7*24*time.Hour)) {
		t.Fatalf("saved rows: %+v", rows)
	}
	if got := appliedText(rows[0]); !strings.HasPrefix(got, "Mergepace turned on “Folders with nothing open first” because ") {
		t.Errorf("line: %q", got)
	}

	// The Report offers Undo for 7 days.
	if body, _ := x.changeShown(t, x.now.Add(stats.ApplyHeldFor), true, foldersOff); !strings.Contains(body, ">Undo</button>") {
		t.Errorf("no Undo offered:\n%s", body)
	}
	code, loc, body := undoSuggestionPost(t, x.site.URL, rows[0].ID)
	if code != http.StatusSeeOther || loc != "/r/acme/app/report?days=14&undone=1&open=rp6#learned" {
		t.Fatalf("undo: %d %q\n%s", code, loc, body)
	}
	if on, set := foldersFirstSaved(x.fl); on || !set {
		t.Fatalf("after undo: on %v, set %v, want off as it was", on, set)
	}
	saves = x.fl.savesMade()
	if last := saves[len(saves)-1]; last.who.IsServer() {
		t.Fatalf("undo saved %+v, want the person's", last)
	}
	if rows, _ := x.applied.SuggestionsApplied(context.Background(), "acme/app"); len(rows) != 0 {
		t.Fatalf("rows after undo %+v", rows)
	}
	// Not applied again: the undo pauses the rule here for 30 days.
	claims := x.applied.claims
	x.refresh(t, w, 2*stats.ApplyHeldFor, 3*stats.ApplyHeldFor)
	if on, _ := foldersFirstSaved(x.fl); on || x.applied.claims != claims {
		t.Fatalf("applied again after undo: on %v, %d claims (was %d)", on, x.applied.claims, claims)
	}
	if _, a := x.changeShown(t, x.now, true, foldersOff); a.Suggestions[0].Kind != string(stats.KindAsk) {
		t.Errorf("after undo: kind %q, want ask", a.Suggestions[0].Kind)
	}
	if code, _, body := undoSuggestionPost(t, x.site.URL, rows[0].ID); code != http.StatusConflict || !strings.Contains(body, msgUndoGone) {
		t.Errorf("undo twice: %d\n%s", code, body)
	}
}

// heldBackPreps are the setups that keep a rule from changing setting: a
// lock above, a change by hand in the last 30 days, suggestions.apply ask,
// and levels that can't be read. locked is the value the level above holds.
func heldBackPreps(setting levels.Setting, locked any) map[string]func(x *applySite) {
	return map[string]func(x *applySite){
		"locked above": func(x *applySite) {
			x.fl.set(&x.fl.org, levelsOrg, setting, levels.Entry{Value: locked, Lock: levels.Locked})
		},
		"stricter above": func(x *applySite) {
			x.fl.set(&x.fl.org, levelsOrg, setting, levels.Entry{Value: locked, Lock: levels.Stricter})
		},
		"by hand": func(x *applySite) {
			x.hl.hist = []store.HistoryEntry{{By: store.Who{ID: "7", Login: "octo"}, At: x.now.Add(-29 * 24 * time.Hour)}}
		},
		"ask": func(x *applySite) {
			x.fl.set(&x.fl.repo, levelsRepo, levels.SuggestionsApply, levels.Entry{Value: config.SuggestionsAsk})
		},
		"levels unreadable": func(x *applySite) { x.fl.setFail(true) },
	}
}

// A lock above, a change by hand in the last 30 days, or suggestions.apply
// ask keep rule 21 from turning routing.folders_first on; it is never
// switched on over them (fail closed).
func TestSuggestionFoldersFirstHeldBack(t *testing.T) {
	t.Parallel()
	for name, prep := range heldBackPreps(levels.FoldersFirst, false) {
		x := newApplySite(t)
		if name != "locked above" && name != "stricter above" {
			x.fl.set(&x.fl.repo, levelsRepo, levels.FoldersFirst, levels.Entry{Value: false})
		}
		prep(x)
		x.refresh(t, x.worker(foldersOff), 0, stats.ApplyHeldFor, 2*stats.ApplyHeldFor)
		if on, _ := foldersFirstSaved(x.fl); on || x.applied.claims != 0 {
			t.Errorf("%s: on %v, %d claims, want none", name, on, x.applied.claims)
		}
		if evs := kindEvents(x.app, events.SettingChanged); len(evs) != 0 {
			t.Errorf("%s: setting_changed %+v", name, evs)
		}
	}
}

// A suggestion a trial tries first says so, not that Mergepace turns it on
// (#960).
func TestTriedSentenceSaysItIsTried(t *testing.T) {
	t.Parallel()
	got := triedSentence("5 pull requests waited 30m: tasks aren't handed out in free folders first here. Mergepace turns that back on.")
	want := "5 pull requests waited 30m: tasks aren't handed out in free folders first here. " + stats.WhyTried
	if got != want {
		t.Errorf("triedSentence = %q, want %q", got, want)
	}
	if got := triedSentence("Keep fewer tasks open."); !strings.HasSuffix(got, stats.WhyTried) || strings.Contains(got, "turns that back on") {
		t.Errorf("triedSentence = %q", got)
	}
}
