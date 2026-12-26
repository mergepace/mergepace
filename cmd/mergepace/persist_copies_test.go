package main

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
)

// Tests of the persister's work with several server copies (#1284).

// twoCopies is two loaded persisters on one fresh database, with acme/app's
// settings saved by A and read by B.
func twoCopies(t *testing.T) (url string, pa, pb *persister, st settings.Settings) {
	t.Helper()
	url = freshDB(t)
	ctx := context.Background()
	pa, _, _ = newPersister(t, url)
	pb, _, _ = newPersister(t, url)
	for _, p := range []*persister{pa, pb} {
		p.conn.Store(p.db)
		p.useFresh()
		p.load(ctx)
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	st = settings.Settings{Repo: "acme/app", Label: "ready", MinAgents: 1, MaxAgents: 3, TargetMergeHours: 1, ClaimMinutes: 45, UpdatedAt: now}
	if err := pa.prefs.Set(st); err != nil {
		t.Fatal(err)
	}
	pa.flush(ctx)
	pb.settingsChecked = time.Time{}
	pb.flush(ctx)
	if _, ok := pb.prefs.Get("acme/app"); !ok {
		t.Fatal("copy B didn't read acme/app's settings")
	}
	return url, pa, pb, st
}

// makeUnreadable has A save acme/app's row with a value other copies
// refuse, as a newer version could, and returns its version.
func makeUnreadable(t *testing.T, pa *persister, at time.Time) int64 {
	t.Helper()
	ctx := context.Background()
	row, _, err := pa.db.SettingsRow(ctx, "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	odd := row.Settings
	odd.MaxAgents, odd.UpdatedAt = settings.MaxAgents+50, at
	v, err := pa.db.PutSettings(ctx, odd, row.Version)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// changes records the repositories whose caches p dropped.
type changes struct {
	mu   sync.Mutex
	list []string
}

func watchChanges(p *persister) *changes {
	c := &changes{}
	p.onSettingsChanged = func(repo string) {
		c.mu.Lock()
		c.list = append(c.list, strings.ToLower(repo))
		c.mu.Unlock()
	}
	return c
}

// take reports whether repo's caches were dropped since the last take.
func (c *changes) take(repo string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	ok := slices.Contains(c.list, repo)
	c.list = nil
	return ok
}

// #1285 review finding 1: a read of every row that began before a fresh
// read of one row (a pause saved on another copy) doesn't put the older
// row back in memory, nor its version, so the pause can't be written over.
func TestSyncKeepsRowReadFreshMeanwhile(t *testing.T) {
	ctx := context.Background()
	_, pa, pb, _ := twoCopies(t)

	// B's read of every row begins: acme/app isn't paused yet.
	start := pb.freshCount()
	rows, seen, bad, err := pb.db.LoadSettingsRows(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// A pauses; B, about to change acme/app, reads its row first.
	now := time.Now().UTC().Truncate(time.Microsecond)
	if _, _, err := pa.prefs.Update("acme/app", func(s *settings.Settings) { s.Paused = &settings.Pause{By: "octo/a", Since: now} }); err != nil {
		t.Fatal(err)
	}
	pa.flush(ctx)
	paused, _, err := pa.db.SettingsRow(ctx, "acme/app")
	if err != nil || paused.Settings.Paused == nil {
		t.Fatalf("A's pause wasn't saved: %+v %v", paused, err)
	}
	pb.freshSettings("acme/app")

	// B's older read reaches memory now.
	list := make(map[string]settings.Settings, len(rows))
	vers := make(map[string]int64, len(rows))
	for k, r := range rows {
		list[k], vers[k] = r.Settings, r.Version
	}
	pb.settingsMu.Lock()
	// A counter other than the read's, so a move to it shows.
	pb.settingsSeen = seen - 1
	before := pb.settingsSeen
	pb.syncLocked(rows, list, vers, bad, seen, start)
	after := pb.settingsSeen
	pb.settingsMu.Unlock()
	if got, _ := pb.prefs.Get("acme/app"); got.Paused == nil {
		t.Fatal("the older read put the unpaused settings back")
	}
	if after != before {
		t.Fatalf("counter of changes moved to the read's (%d, was %d) though a row was left as memory has it", after, before)
	}
	if v := pb.rowVer("acme/app"); v != paused.Version {
		t.Fatalf("B's version for acme/app: %d, want the paused row's %d", v, paused.Version)
	}

	// B's change, made on that memory, keeps the pause on the row.
	pb.prefs.Fresh = nil
	if _, _, err := pb.prefs.Update("acme/app", func(s *settings.Settings) { s.ClaimMinutes = 50 }); err != nil {
		t.Fatal(err)
	}
	pb.flush(ctx)
	pb.flush(ctx)
	r, _, err := pb.db.SettingsRow(ctx, "acme/app")
	if err != nil || r.Settings.Paused == nil || r.Settings.ClaimMinutes != 50 {
		t.Fatalf("saved row: %+v %v; want A's pause and B's edit", r.Settings, err)
	}
}

// #1285 second review: freshSettings marks a row after reading it, so the
// row it took can be older than a read of every row that began first. A
// pause saved between the two is then taken from the read, not skipped,
// even when the change that called Fresh writes nothing.
func TestSyncTakesPauseNewerThanFreshRead(t *testing.T) {
	ctx := context.Background()
	_, pa, pb, _ := twoCopies(t)

	// B's Fresh reads acme/app: not paused.
	old, ok, err := pb.db.SettingsRow(ctx, "acme/app")
	if err != nil || !ok || old.Unreadable {
		t.Fatalf("B's fresh read: %+v %v %v", old, ok, err)
	}
	// A pauses.
	now := time.Now().UTC().Truncate(time.Microsecond)
	if _, _, err := pa.prefs.Update("acme/app", func(s *settings.Settings) { s.Paused = &settings.Pause{By: "octo/a", Since: now} }); err != nil {
		t.Fatal(err)
	}
	pa.flush(ctx)
	paused, _, err := pa.db.SettingsRow(ctx, "acme/app")
	if err != nil || paused.Settings.Paused == nil || paused.Version <= old.Version {
		t.Fatalf("A's pause wasn't saved: %+v %v", paused, err)
	}
	// B's read of every row begins and gets the pause.
	start := pb.freshCount()
	rows, seen, bad, err := pb.db.LoadSettingsRows(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// B's Fresh now takes its older row into memory (freshSettings' last
	// steps, under the row's lock).
	l := pb.repoLock("acme/app")
	l.Lock()
	if !pb.prefs.Adopt("acme/app", old.Settings, true) {
		t.Fatal("B didn't adopt its fresh read")
	}
	pb.setFreshRowVer("acme/app", old.Version)
	l.Unlock()

	list := make(map[string]settings.Settings, len(rows))
	vers := make(map[string]int64, len(rows))
	for k, r := range rows {
		list[k], vers[k] = r.Settings, r.Version
	}
	pb.settingsMu.Lock()
	pb.syncLocked(rows, list, vers, bad, seen, start)
	pb.settingsMu.Unlock()
	// The change that called Fresh writes nothing; flushes run.
	for range 3 {
		pb.settingsChecked = time.Time{}
		pb.flush(ctx)
	}
	if got, _ := pb.prefs.Get("acme/app"); got.Paused == nil {
		t.Fatalf("B runs acme/app unpaused though the saved row is paused (B's version %d, row's %d)", pb.rowVer("acme/app"), paused.Version)
	}
	if v := pb.rowVer("acme/app"); v != paused.Version {
		t.Fatalf("B's version for acme/app: %d, want the paused row's %d", v, paused.Version)
	}
}

// #1285 review finding 2: a pause made on a copy that can't read the saved
// row, whose write onto the row failed, is tried again on the next flush,
// not left waiting until the counter of changes moves.
func TestFailedSafetyPatchTriedAgain(t *testing.T) {
	ctx := context.Background()
	url, pa, pb, st := twoCopies(t)
	makeUnreadable(t, pa, st.UpdatedAt.Add(time.Second))

	// The database refuses the pause's write once.
	sqlExec(t, url, `CREATE FUNCTION fail_pause() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			IF NEW.settings ? 'paused' AND NOT OLD.settings ? 'paused' THEN
				RAISE EXCEPTION 'database down';
			END IF;
			RETURN NEW;
		END $$;
		CREATE TRIGGER fail_pause BEFORE UPDATE ON repo_settings FOR EACH ROW EXECUTE FUNCTION fail_pause()`)
	now := time.Now().UTC().Truncate(time.Microsecond)
	if _, _, err := pb.prefs.Update("acme/app", func(s *settings.Settings) { s.Paused = &settings.Pause{By: "octo/b", Since: now} }); err != nil {
		t.Fatal(err)
	}
	pb.settingsChecked = time.Now() // no read of every row: the counter stays
	pb.flush(ctx)
	if r, _, _ := pb.db.SettingsRow(ctx, "acme/app"); !r.Unreadable {
		t.Fatal("the row became readable")
	}
	var paused bool
	read := func() {
		t.Helper()
		c, err := pgx.Connect(ctx, url)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close(ctx)
		if err := c.QueryRow(ctx, `SELECT settings ? 'paused' FROM repo_settings WHERE repo = 'acme/app'`).Scan(&paused); err != nil {
			t.Fatal(err)
		}
	}
	if read(); paused {
		t.Fatal("paused although the database refused it")
	}

	sqlExec(t, url, `DROP TRIGGER fail_pause ON repo_settings`)
	pb.settingsChecked = time.Now()
	pb.flush(ctx)
	if read(); !paused {
		t.Fatal("the pause wasn't tried again once the database was back")
	}
}

// #1284 line 3: a change waiting on a row this copy can't read isn't
// tried again until the counter of changes moves; once the row can be
// read, it is written and nothing is left waiting.
func TestChangeOnUnreadableRowWaitsForCounter(t *testing.T) {
	ctx := context.Background()
	_, pa, pb, st := twoCopies(t)
	oddVer := makeUnreadable(t, pa, st.UpdatedAt.Add(time.Second))
	if _, _, err := pb.prefs.Update("acme/app", func(s *settings.Settings) { s.ClaimMinutes = 50 }); err != nil {
		t.Fatal(err)
	}
	pb.settingsChecked = time.Now()
	pb.flush(ctx)
	waiting := pb.prefs.Unwritten()
	if len(waiting) != 1 || !pb.stillWaiting(waiting[0]) {
		t.Fatalf("%d changes, waiting %v; want B's change waiting", len(waiting), len(waiting) == 1 && pb.stillWaiting(waiting[0]))
	}

	// Another repository's row changes: the counter moves, so B tries
	// again (the row is still unreadable: it waits again).
	other := st
	other.Repo = "acme/other"
	if err := pa.prefs.Set(other); err != nil {
		t.Fatal(err)
	}
	pa.flush(ctx)
	pb.settingsChecked = time.Time{}
	pb.flush(ctx) // writes (waits), then reads every row: the counter moved
	if pb.stillWaiting(waiting[0]) {
		t.Fatal("still waiting after the counter of changes moved")
	}

	// A saves the row readable again: B's change is merged onto it and
	// written, and nothing waits.
	fixed := st
	fixed.UpdatedAt = st.UpdatedAt.Add(2 * time.Second)
	if _, err := pa.db.PutSettings(ctx, fixed, oddVer); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		pb.settingsChecked = time.Time{}
		pb.flush(ctx)
	}
	if n := len(pb.prefs.Unwritten()); n != 0 {
		t.Fatalf("%d changes still waiting on B", n)
	}
	r, _, _ := pb.db.SettingsRow(ctx, "acme/app")
	if r.Unreadable || r.Settings.ClaimMinutes != 50 {
		t.Fatalf("saved row: %+v (unreadable %v); want B's edit", r.Settings, r.Unreadable)
	}
	pb.verMu.Lock()
	left := len(pb.unreadableWait)
	pb.verMu.Unlock()
	if left != 0 {
		t.Fatalf("%d entries left waiting after the write", left)
	}
}

// #1284 line 11: a copy that starts after a row became unreadable holds
// the repository paused (not on the server's settings) until it can read
// the row, and then uses it.
func TestCopyStartedOnUnreadableRowHoldsPaused(t *testing.T) {
	ctx := context.Background()
	url, pa, _, st := twoCopies(t)
	oddVer := makeUnreadable(t, pa, st.UpdatedAt.Add(time.Second))

	pc, _, _ := newPersister(t, url)
	seen := watchChanges(pc)
	pc.conn.Store(pc.db)
	pc.useFresh()
	pc.load(ctx)
	got, ok := pc.prefs.Get("acme/app")
	if !ok || got.Paused == nil || got.Paused.By != heldBy {
		t.Fatalf("new copy: %+v %v; want acme/app held paused", got, ok)
	}
	if !seen.take("acme/app") {
		t.Error("the hold didn't drop acme/app's caches")
	}
	pc.flush(ctx)
	if r, _, _ := pc.db.SettingsRow(ctx, "acme/app"); r.Version != oddVer {
		t.Fatalf("row version %d, want %d: the hold is never written", r.Version, oddVer)
	}

	fixed := st
	fixed.UpdatedAt = st.UpdatedAt.Add(2 * time.Second)
	if _, err := pa.db.PutSettings(ctx, fixed, oddVer); err != nil {
		t.Fatal(err)
	}
	pc.settingsChecked = time.Time{}
	pc.flush(ctx)
	if got, _ := pc.prefs.Get("acme/app"); got.Paused != nil || got.MaxAgents != st.MaxAgents {
		t.Fatalf("once readable: %+v; want the saved settings, unpaused", got)
	}
	if !seen.take("acme/app") {
		t.Error("reading the row didn't drop acme/app's caches")
	}
}

// #1284 line 2: a change of settings reads its row without waiting on a
// flush that holds every repository's settings.
func TestFreshDoesNotWaitOnFlush(t *testing.T) {
	_, _, pb, _ := twoCopies(t)
	pb.settingsMu.Lock() // a slow flush
	defer pb.settingsMu.Unlock()
	done := make(chan error, 1)
	go func() {
		_, _, err := pb.prefs.Update("acme/app", func(s *settings.Settings) { s.Paused = &settings.Pause{By: "octo/b", Since: time.Now().UTC()} })
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Minute): // a safety net, far longer than the test needs
		t.Fatal("the pause waited on the flush")
	}
}

// #1284 line 10: settings changed on another copy drop this copy's caches
// for that repository, whether read with every row (Sync), before a change
// (Adopt) or merged onto after a refused write (Rebase).
func TestSettingsChangedElsewhereDropCaches(t *testing.T) {
	ctx := context.Background()
	_, pa, pb, _ := twoCopies(t)
	seen := watchChanges(pb)
	edit := func(p *persister, f func(*settings.Settings)) {
		t.Helper()
		if _, _, err := p.prefs.Update("acme/app", f); err != nil {
			t.Fatal(err)
		}
		p.flush(ctx)
	}

	edit(pa, func(s *settings.Settings) { s.MaxAgents = 4 })
	pb.settingsChecked = time.Time{}
	pb.flush(ctx)
	if !seen.take("acme/app") {
		t.Error("Sync: caches kept")
	}

	edit(pa, func(s *settings.Settings) { s.MaxAgents = 5 })
	pb.freshSettings("acme/app")
	if !seen.take("acme/app") {
		t.Error("Adopt: caches kept")
	}

	edit(pa, func(s *settings.Settings) { s.MaxAgents = 6 })
	pb.prefs.Fresh = nil // B changes on its older copy: its write is refused
	pb.settingsChecked = time.Now()
	edit(pb, func(s *settings.Settings) { s.ClaimMinutes = 50 })
	if !seen.take("acme/app") {
		t.Error("Rebase: caches kept")
	}

	// Nothing changed: nothing dropped.
	pb.settingsChecked = time.Time{}
	pb.flush(ctx)
	pb.flush(ctx)
	if seen.take("acme/app") {
		t.Error("caches dropped although nothing changed")
	}
}

// Old events are deleted by the daily raw history cleanup (cleanRaw), not
// by the hourly flush, and only past retention.raw_days.
func TestOldEventsDeletedByDailyCleanup(t *testing.T) {
	url := freshDB(t)
	ctx := context.Background()
	p, _, _ := newPersister(t, url)
	clock := time.Now()
	p.now = func() time.Time { return clock }
	p.load(ctx)
	p.conn.Store(p.db)
	p.flush(ctx)
	old := events.Event{At: clock.Add(-store.KeepEvents - time.Hour), Repo: "acme/app", Kind: "claimed", Agent: "a"}
	if err := p.db.AddEvents(ctx, []events.Event{old}, clock); err != nil {
		t.Fatal(err)
	}
	count := func() int {
		t.Helper()
		c, err := pgx.Connect(ctx, url)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close(ctx)
		var n int
		if err := c.QueryRow(ctx, `SELECT count(*) FROM events WHERE repo = 'acme/app'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	clock = clock.Add(2 * time.Hour)
	p.flush(ctx)
	if n := count(); n != 1 {
		t.Fatalf("%d old events after a flush, want 1 (kept until the daily cleanup)", n)
	}
	p.cleanRaw(ctx)
	if n := count(); n != 0 {
		t.Fatalf("%d old events after the daily cleanup, want 0", n)
	}
}

// syncBuf is a log destination safe for concurrent writes.
type syncBuf struct {
	mu sync.Mutex
	b  strings.Builder
}

func (w *syncBuf) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.b.Write(p)
}

func (w *syncBuf) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.b.String()
}

// #1287: a change made on a copy while it holds a repository paused (its
// row unreadable) is merged onto the row once it can be read: where the
// saved row differs from the hold, the saved value is kept, and the change
// made here it drops is logged, saying what to do.
func TestChangeOnHoldDroppedIsLogged(t *testing.T) {
	ctx := context.Background()
	url, pa, _, st := twoCopies(t)
	oddVer := makeUnreadable(t, pa, st.UpdatedAt.Add(time.Second))

	pc, _, _ := newPersister(t, url)
	logs := &syncBuf{}
	pc.log = slog.New(slog.NewTextHandler(logs, nil))
	pc.conn.Store(pc.db)
	pc.useFresh()
	pc.load(ctx)
	held, ok := pc.prefs.Get("acme/app")
	if !ok || held.Paused == nil || held.Paused.By != heldBy {
		t.Fatalf("new copy: %+v %v; want acme/app held paused", held, ok)
	}
	if held.ClaimMinutes == st.ClaimMinutes || held.ClaimMinutes == 50 {
		t.Fatalf("the hold's claim minutes (%d) must differ from the saved row's and the edit's", held.ClaimMinutes)
	}
	// A person changes the claim length on C, on the hold.
	if _, _, err := pc.prefs.Update("acme/app", func(s *settings.Settings) { s.ClaimMinutes = 50 }); err != nil {
		t.Fatal(err)
	}
	if !pc.prefs.ChangedOnHold("acme/app") {
		t.Fatal("the change isn't known as made on the hold")
	}
	pc.flush(ctx) // the row is unreadable: the change waits

	fixed := st
	fixed.UpdatedAt = st.UpdatedAt.Add(2 * time.Second)
	if _, err := pa.db.PutSettings(ctx, fixed, oddVer); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		pc.settingsChecked = time.Time{}
		pc.flush(ctx)
	}
	got, _ := pc.prefs.Get("acme/app")
	if got.ClaimMinutes != st.ClaimMinutes || got.Paused != nil {
		t.Fatalf("after the row could be read: %+v; want the saved row's claim minutes, unpaused", got)
	}
	out := logs.String()
	if !strings.Contains(out, "settings changed here while this server copy couldn't read the saved ones") ||
		!strings.Contains(out, "change these again on the repository's Merging page") || !strings.Contains(out, "claim_minutes") {
		t.Fatalf("no dropped-edits log line naming claim_minutes:\n%s", out)
	}
}
