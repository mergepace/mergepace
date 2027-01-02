package keep

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/testdb"
	"github.com/mergepace/mergepace/internal/weakspot"
)

var today = time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)

func testDB(t *testing.T) *store.DB {
	t.Helper()
	ctx := context.Background()
	db, err := store.Open(ctx, testdb.Fresh(t, store.SchemaKey(), func(ctx context.Context, url string) error {
		db, err := store.Open(ctx, url)
		if err == nil {
			db.Close()
		}
		return err
	}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	return db
}

type issue struct {
	title, body string
	labels      []string
	closed      time.Time
	comments    []string
}

// fakeHost is a code host with one repository.
type fakeHost struct {
	issues []*issue
	fail   error
}

func (h *fakeHost) FindTitledIssue(_ context.Context, _, _, title string) (int, bool, error) {
	for i := len(h.issues) - 1; i >= 0; i-- {
		if h.issues[i].title == title {
			return i + 1, h.issues[i].closed.IsZero(), nil
		}
	}
	return 0, false, h.fail
}
func (h *fakeHost) OpenIssue(_ context.Context, _, _, title, body string, labels []string) (int, error) {
	n := len(h.issues) + 1
	h.issues = append(h.issues, &issue{title, body, labels, time.Time{}, nil})
	return n, nil
}
func (h *fakeHost) AddComment(_ context.Context, _, _ string, n int, body string) error {
	i := h.issues[n-1]
	i.comments = append(i.comments, body)
	return nil
}
func (h *fakeHost) ReopenIssue(_ context.Context, _, _ string, n int) error {
	if h.fail == nil {
		h.issues[n-1].closed = time.Time{}
	}
	return h.fail
}
func (h *fakeHost) ClosedAt(_ context.Context, _, _ string, n int) (time.Time, error) {
	return h.issues[n-1].closed, nil
}
func (h *fakeHost) RemoveIssueLabel(_ context.Context, _, _ string, n int, label string) error {
	h.issues[n-1].labels = slices.DeleteFunc(h.issues[n-1].labels, func(l string) bool { return l == label })
	return nil
}

func keeper(db *store.DB, h *fakeHost) *Keeper {
	k := &Keeper{Store: func() Store { return db }, Who: store.WeakWho{Own: []string{"acme-secret"}}, Version: "v1",
		Look: func(context.Context, string) (Settings, error) { return Settings{}, errors.New("not here") },
		Log:  slog.New(slog.DiscardHandler), Now: func() time.Time { return today }}
	if h != nil {
		k.Tasks = &Tasks{Repo: "o/server", Host: h, Labels: h, Label: "agent-ready"}
	}
	return k
}

func run(t *testing.T, k *Keeper, now time.Time) time.Time {
	t.Helper()
	next, err := k.Run(context.Background(), now)
	if err != nil {
		t.Fatal(err)
	}
	return next
}

func healed(t *testing.T, db *store.DB, repo string, days ...int) {
	t.Helper()
	var list []events.Event
	for _, d := range days {
		list = append(list, events.Event{Repo: repo, Kind: events.WatchdogHealed, Detail: "idle_team", At: today.AddDate(0, 0, -d).Add(time.Hour)})
	}
	if err := db.AddEvents(context.Background(), list, today); err != nil {
		t.Fatal(err)
	}
}

func saved(t *testing.T, db *store.DB, who store.WeakWho) []weakspot.Day {
	t.Helper()
	days, err := db.WeakDays(context.Background(), who, today.AddDate(0, 0, -100), today.AddDate(0, 0, 100), today)
	if err != nil {
		t.Fatal(err)
	}
	return days
}

func TestRunCountsAndOpensOnce(t *testing.T) {
	t.Parallel()
	db, h := testDB(t), &fakeHost{}
	healed(t, db, "acme-secret/app-secret", 1, 2, 3, 29, 40)
	healed(t, db, "other-secret/app-secret", 1, 2, 3)
	k := keeper(db, h)
	var approved []int
	k.Tasks.Approve = func(_ context.Context, repo string, n int, body string) error {
		if repo != "o/server" || body != h.issues[n-1].body {
			t.Errorf("approved %s #%d with another text", repo, n)
		}
		approved = append(approved, n)
		return nil
	}
	now := today.Add(20 * time.Minute)
	if next := run(t, k, now); !next.Equal(today.Add(at)) {
		t.Errorf("next run %v, want today at 6", next)
	}
	run(t, keeper(db, h), now) // another server copy
	days := saved(t, db, store.WeakWho{Everyone: true})
	n := 0
	for _, d := range days {
		n += d.Count
		if d.Repo != "acme-secret/app-secret" {
			t.Errorf("%s isn't ours, and is counted", d.Repo)
		}
	}
	if n != 4 {
		t.Errorf("%d counted, want the 4 of the last 30 days once: %+v", n, days)
	}
	if len(h.issues) != 1 || !slices.Equal(approved, []int{1}) {
		t.Fatalf("%d issues, approved %v; want one, that agents may take", len(h.issues), approved)
	}
	i := h.issues[0]
	if strings.Contains(i.title+i.body, "secret") || !strings.Contains(i.body, "our own workspaces") || !slices.Equal(i.labels, []string{"bug", "agent-ready"}) {
		t.Errorf("issue: %q %q %s", i.title, i.labels, i.body)
	}
	watches, err := db.WeakSpots(context.Background(), today)
	if err != nil || len(watches) != 1 || watches[0].Issue != 1 || watches[0].Before.Count != 3 {
		t.Errorf("%+v, %v", watches, err)
	}
}

// A stop between opening the issue and saving it opens no second one.
func TestRunFindsTheIssueItOpened(t *testing.T) {
	t.Parallel()
	db, h := testDB(t), &fakeHost{}
	healed(t, db, "acme-secret/app", 1, 2, 3)
	h.issues = append(h.issues, &issue{title: weakspot.Title(weakspot.Spot{Kind: weakspot.PromiseBroken, What: "idle_team"})})
	run(t, keeper(db, h), today)
	if watches, err := db.WeakSpots(context.Background(), today); err != nil || len(h.issues) != 1 || len(watches) != 1 {
		t.Errorf("%d issues, %+v, %v", len(h.issues), watches, err)
	}
}

func TestRunWithNothingSet(t *testing.T) {
	t.Parallel()
	db, h := testDB(t), &fakeHost{}
	healed(t, db, "acme-secret/app", 1, 2, 3)
	k := keeper(db, h)
	k.Who = store.WeakWho{}
	run(t, k, today)
	if days := saved(t, db, store.WeakWho{Everyone: true}); len(days) != 0 || len(h.issues) != 0 {
		t.Errorf("with nothing set: %+v, %d issues", days, len(h.issues))
	}
	run(t, keeper(db, nil), today) // counted, with tasks off
	if days := saved(t, db, store.WeakWho{Everyone: true}); len(days) == 0 {
		t.Error("nothing counted with tasks off")
	}
}

var press = weakspot.Spot{Kind: weakspot.PressFailed, What: "POST /r/{owner}/{name}/settings 422"}

func pressed(t *testing.T, db *store.DB, from, days, count, chances int) {
	t.Helper()
	for i := range days {
		if err := db.AddWeakCounts(context.Background(), "acme-secret/app", today.AddDate(0, 0, from+i), "", []weakspot.Count{{Spot: press, Tally: weakspot.Tally{Count: count, Chances: chances}}}); err != nil {
			t.Fatal(err)
		}
	}
}

func version(t *testing.T, db *store.DB, commit string, at time.Time) {
	t.Helper()
	if err := db.AddEvents(context.Background(), []events.Event{{Repo: "acme-secret/app", Kind: events.ServerVersionChanged, Detail: commit, At: at}}, at); err != nil {
		t.Fatal(err)
	}
}

func TestRunChecksTheFix(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		after  int
		states []weakspot.State
		say    string
	}{
		"it helped":      {1, []weakspot.State{weakspot.Open, weakspot.Live, weakspot.Fixed}, "90% less often"},
		"it didn't":      {10, []weakspot.State{weakspot.Open, weakspot.Live, weakspot.Open}, "open again"},
		"nobody pressed": {0, []weakspot.State{weakspot.Open, weakspot.Live, weakspot.Little}, "Too little use"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			db, h := testDB(t), &fakeHost{}
			pressed(t, db, -14, 14, 10, 20)
			k := keeper(db, h)
			version(t, db, "old", today.AddDate(0, 0, -20))
			run(t, k, today)
			state := func() weakspot.State {
				w, err := db.WeakSpots(context.Background(), today)
				if err != nil || len(w) != 1 {
					t.Fatalf("%+v, %v", w, err)
				}
				return w[0].State
			}
			got := []weakspot.State{state()}
			h.issues[0].closed = today.Add(time.Hour)
			version(t, db, "new", today.Add(3*time.Hour))
			run(t, k, today.AddDate(0, 0, 1).Add(at))
			got = append(got, state())
			if c.after > 0 {
				pressed(t, db, 1, 14, c.after, 20)
			}
			for range 2 { // two copies: one comment
				run(t, k, today.AddDate(0, 0, 15).Add(at))
			}
			if got = append(got, state()); !slices.Equal(got, c.states) {
				t.Errorf("%v, want %v", got, c.states)
			}
			i := h.issues[0]
			if len(i.comments) != 1 || !strings.Contains(i.comments[0], c.say) || i.closed.IsZero() != (c.after == 10) || len(h.issues) != 1 {
				t.Errorf("%d issues, closed %v, comments %q", len(h.issues), i.closed, i.comments)
			}
		})
	}
}

// An issue that can't be opened again is tried again, and isn't lost.
func TestRunPutsBackWhatItCouldNotWrite(t *testing.T) {
	t.Parallel()
	db, h := testDB(t), &fakeHost{}
	pressed(t, db, -14, 14, 10, 20)
	k := keeper(db, h)
	run(t, k, today)
	h.issues[0].closed = today.Add(time.Hour)
	version(t, db, "new", today.Add(3*time.Hour))
	run(t, k, today.AddDate(0, 0, 1))
	pressed(t, db, 1, 14, 10, 20)
	h.fail = errors.New("down")
	if _, err := k.Run(context.Background(), today.AddDate(0, 0, 16)); err == nil {
		t.Error("the host was down and the run says nothing")
	}
	h.fail = nil
	run(t, k, today.AddDate(0, 0, 16))
	if w, err := db.WeakSpots(context.Background(), today); err != nil || len(w) != 1 || w[0].State != weakspot.Open || w[0].Tries != 1 || !h.issues[0].closed.IsZero() {
		t.Errorf("%+v, %v", w, err)
	}
}

func TestRunSeesAWorseVersion(t *testing.T) {
	t.Parallel()
	db, h := testDB(t), &fakeHost{}
	pressed(t, db, -8, 1, 2, 100)
	pressed(t, db, -1, 1, 20, 100)
	version(t, db, "worse123", today.Add(-20*time.Hour))
	run(t, keeper(db, h), today)
	var bodies string
	for _, i := range h.issues {
		bodies += i.title + i.body
	}
	if len(h.issues) != 1 || !strings.Contains(bodies, "`worse123`") || !strings.Contains(bodies, "A new version made it worse") {
		t.Errorf("%d issues: %s", len(h.issues), bodies)
	}
}

func TestSettingCounts(t *testing.T) {
	t.Parallel()
	got := settingCounts(Settings{Moved: map[string]string{"review_parallel": "up"}, Compared: []string{"label", "claim_minutes"}, Differ: []string{"label"}})
	want := []weakspot.Count{
		{Spot: weakspot.Spot{Kind: weakspot.WrongDefault, What: "review_parallel up"}, Tally: weakspot.Tally{Count: 1, Chances: 1}},
		{Spot: weakspot.Spot{Kind: weakspot.NoEffect, What: "label"}, Tally: weakspot.Tally{Count: 1, Chances: 1}},
		{Spot: weakspot.Spot{Kind: weakspot.NoEffect, What: "claim_minutes"}, Tally: weakspot.Tally{Chances: 1}},
	}
	if !slices.Equal(got, want) {
		t.Errorf("%+v", got)
	}
	for _, c := range got {
		if !weakspot.Known(c.Spot) {
			t.Errorf("%v would be left out", c.Spot)
		}
	}
}

// badRepo is a database that can't read one repository's day.
type badRepo struct{ *store.DB }

func (b badRepo) WeakFacts(ctx context.Context, repo string, day time.Time) (weakspot.Facts, error) {
	if repo == "acme-secret/broken" {
		return weakspot.Facts{}, errors.New("can't read it")
	}
	return b.DB.WeakFacts(ctx, repo, day)
}

// A repository that can't be read never stops the tasks of the others.
func TestRunGoesOnPastARepositoryItCannotRead(t *testing.T) {
	t.Parallel()
	db, h := testDB(t), &fakeHost{}
	healed(t, db, "acme-secret/broken", 1)
	healed(t, db, "acme-secret/works", 1, 2, 3)
	k := keeper(db, h)
	k.Store = func() Store { return badRepo{db} }
	if _, err := k.Run(context.Background(), today); err == nil {
		t.Error("the run doesn't say that a repository couldn't be read")
	}
	if len(h.issues) != 1 {
		t.Errorf("%d issues, want the one of the repository that works", len(h.issues))
	}
}

// onAgain is the database, with repos' workspace turned counting on again
// so that it counts from from.
type onAgain struct {
	*store.DB
	repos []string
	from  time.Time
}

func (o onAgain) WeakRepos(ctx context.Context, who store.WeakWho, since, now time.Time) ([]store.WeakRepo, error) {
	list, err := o.DB.WeakRepos(ctx, who, since, now)
	for i := range list {
		if slices.Contains(o.repos, list[i].Repo) {
			list[i].From = o.from
		}
	}
	return list, err
}

// A workspace turned off and on again is counted from the first whole day
// after, even on a repository it never counted before; one that never
// turned it off is still counted 30 days back.
func TestRunStartsWhereItWasTurnedOnAgain(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	healed(t, db, "acme-secret/app", 1, 2, 3, 4, 5, 29)
	healed(t, db, "acme-secret/new", 2, 5)
	healed(t, db, "acme-secret/never", 1, 2, 29)
	k := keeper(db, nil)
	k.Store = func() Store {
		return onAgain{DB: db, repos: []string{"acme-secret/app", "acme-secret/new"}, from: today.AddDate(0, 0, -3)}
	}
	run(t, k, today.Add(20*time.Minute))
	got := map[string]int{}
	for _, d := range saved(t, db, store.WeakWho{Everyone: true}) {
		got[d.Repo] += d.Count
		if d.Repo != "acme-secret/never" && d.Date.Before(today.AddDate(0, 0, -3)) {
			t.Errorf("%s counted on %v, before it was on again", d.Repo, d.Date)
		}
	}
	if got["acme-secret/app"] != 3 || got["acme-secret/new"] != 1 || got["acme-secret/never"] != 3 {
		t.Errorf("counted %v, want app 3, new 1 and never 3", got)
	}
}
