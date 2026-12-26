package store

import (
	"context"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/usage"
)

// The size read is saved for the start's launcher, the newest report's
// wins, and it never touches the launcher's own (picked) tier (#21).
func TestNoteTierRead(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	at := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	l := testLauncher(t, "l-read", "acme/app")
	picked := testLauncher(t, "l-picked", "acme/app")
	picked.Tier = "light"
	for _, x := range []launcher.Launcher{l, picked} {
		if err := db.SaveLauncher(ctx, x); err != nil {
			t.Fatal(err)
		}
	}
	for _, s := range []launcher.Start{
		{ID: "s-aaaa000001", Repo: "acme/app", LauncherID: l.ID, Role: launcher.RoleBuilder, At: at, Result: launcher.ResultSent},
		{ID: "s-aaaa000002", Repo: "acme/app", LauncherID: picked.ID, Role: launcher.RoleBuilder, At: at, Result: launcher.ResultSent},
	} {
		if err := db.AddStart(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	note := func(start, tier string, when time.Time) bool {
		t.Helper()
		ok, err := db.NoteTierRead(ctx, "ACME/app", start, tier, "model-"+tier, when)
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	if !note("s-aaaa000001", "strong", at) || !note("s-aaaa000002", "strong", at) {
		t.Fatal("not saved")
	}
	if note("s-aaaa000001", "light", at.Add(-time.Hour)) {
		t.Fatal("an older report's size replaced a newer one's")
	}
	if note("s-unknown001", "light", at) || note("", "light", at) {
		t.Fatal("saved for a start the store doesn't know")
	}
	read, err := db.TiersRead(ctx, []string{l.ID, picked.ID, "l-none"})
	if err != nil {
		t.Fatal(err)
	}
	if len(read) != 1 || read[l.ID] != "strong" {
		t.Fatalf("read %v: only the launcher nobody picked a size for", read)
	}
	if !note("s-aaaa000001", "", at.Add(time.Hour)) {
		t.Fatal("a newer report naming an unknown model wasn't saved")
	}
	if read, _ := db.TiersRead(ctx, []string{l.ID}); read[l.ID] != "" || len(read) != 1 {
		t.Fatalf("unknown model: %v", read)
	}
	// Saving the same tier again picks nothing; changing it, even to
	// standard, is a pick, and the size read is no longer answered.
	if ok, err := db.ChangeLauncher(ctx, "acme/app", l.ID, l, LauncherChange{Roles: l.Serves(), Tier: "standard", At: at}); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if read, _ := db.TiersRead(ctx, []string{l.ID}); len(read) != 1 {
		t.Fatalf("a change of roles only made the size picked: %v", read)
	}
	other := testLauncher(t, "l-later", "acme/app")
	if err := db.SaveLauncher(ctx, other); err != nil {
		t.Fatal(err)
	}
	if err := db.AddStart(ctx, launcher.Start{ID: "s-aaaa000003", Repo: "acme/app", LauncherID: other.ID, Role: launcher.RoleBuilder, At: at, Result: launcher.ResultSent}); err != nil {
		t.Fatal(err)
	}
	note("s-aaaa000003", "strong", at)
	if ok, err := db.SetLauncherTier(ctx, "acme/app", other.ID, "light"); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if ok, err := db.SetLauncherTier(ctx, "acme/app", other.ID, "standard"); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if read, _ := db.TiersRead(ctx, []string{other.ID}); len(read) != 0 {
		t.Fatalf("a size a person picked (standard, after light) was answered over: %v", read)
	}
	// The launchers' own tiers are untouched.
	ls, err := db.RepoLaunchers(ctx, "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range ls {
		if want := map[string]string{l.ID: "standard", picked.ID: "light", other.ID: "standard"}[x.ID]; x.Tier != want {
			t.Errorf("%s: tier %q, want %q", x.ID, x.Tier, want)
		}
	}
	if got, _ := db.TiersRead(ctx, nil); len(got) != 0 {
		t.Fatal(got)
	}
}

// TierWeek counts the week's builder starts by work tier with their final
// reports' tokens; the oldest report says how long usage has come in. The
// dismissal is kept per repository.
func TestTierWeekAndDismiss(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	since := now.Add(-7 * 24 * time.Hour)
	starts := []launcher.Start{
		{ID: "s-bbbb000001", WorkTier: "light", Role: launcher.RoleBuilder, At: now.Add(-time.Hour)},
		{ID: "s-bbbb000002", WorkTier: "light", Role: launcher.RoleBuilder, At: now.Add(-time.Hour)},
		{ID: "s-bbbb000003", WorkTier: "", Role: launcher.RoleBuilder, At: now.Add(-time.Hour)},
		{ID: "s-bbbb000004", WorkTier: "strong", Role: launcher.RoleReviewer, At: now.Add(-time.Hour)}, // not a builder
		{ID: "s-bbbb000005", WorkTier: "light", Role: launcher.RoleBuilder, At: since.Add(-time.Hour)}, // too old
		{ID: "s-bbbb000006", WorkTier: "light", Role: launcher.RoleBuilder, Rule: "test", At: now.Add(-time.Hour)},
	}
	for _, s := range starts {
		s.Repo, s.LauncherID, s.Result = "acme/app", "l-1", launcher.ResultSent
		if err := db.AddStart(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	report := func(id, start, kind string, tokens int64, at time.Time) {
		t.Helper()
		r := usage.Report{Repo: "acme/app", ReportID: id, StartID: start, Kind: kind, Role: "builder", Tokens: usage.Tokens{Read: num(tokens), Written: num(1)}}
		if _, _, err := db.AddUsageReport(ctx, r, UsageMeta{ReceivedAt: at}); err != nil {
			t.Fatal(err)
		}
	}
	report("r-old", "", "final", 5, now.Add(-10*24*time.Hour))
	report("r-1", "s-bbbb000001", "snapshot", 50, now)
	report("r-2", "s-bbbb000001", "final", 99, now)
	report("r-3", "s-bbbb000003", "final", 499, now)
	w, err := db.TierWeek(ctx, "ACME/app", since)
	if err != nil {
		t.Fatal(err)
	}
	if w.Starts["light"] != 2 || w.Starts["standard"] != 1 || w.Starts["strong"] != 0 {
		t.Errorf("starts %v", w.Starts)
	}
	if w.Reported["light"] != 1 || w.Tokens["light"] != 100 || w.Reported["standard"] != 1 || w.Tokens["standard"] != 500 {
		t.Errorf("reported %v tokens %v", w.Reported, w.Tokens)
	}
	if !w.FirstReport.Equal(now.Add(-10 * 24 * time.Hour)) {
		t.Errorf("first report %v", w.FirstReport)
	}
	if w, err := db.TierWeek(ctx, "acme/other", since); err != nil || !w.FirstReport.IsZero() || len(w.Starts) != 0 {
		t.Errorf("other repository: %+v %v", w, err)
	}

	if until, err := db.TierSuggestionDismissed(ctx, "acme/app"); err != nil || !until.IsZero() {
		t.Fatal(until, err)
	}
	if err := db.DismissTierSuggestion(ctx, "ACME/app", "octo", now.Add(30*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if until, err := db.TierSuggestionDismissed(ctx, "acme/App"); err != nil || !until.Equal(now.Add(30*24*time.Hour)) {
		t.Fatal(until, err)
	}
}
