package store

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/usage"
)

func TestExportColumns(t *testing.T) {
	t.Parallel()

	cols, ok := ExportColumns("usage")
	if !ok || cols[0].Name != "id" || cols[1].Name != "received_at" || cols[len(cols)-1].Name != "resets_at" {
		t.Fatalf("usage columns: %v %v", ok, cols)
	}
	for _, c := range cols {
		if c.Name == "models" && (c.Max != usage.MaxModels || len(c.Each) != 6) {
			t.Fatalf("models: %+v", c)
		}
	}
	ev, _ := ExportColumns("events")
	if au, ok := ExportColumns("audit"); !ok || fmt.Sprint(au) != fmt.Sprint(ev) {
		t.Fatalf("audit columns: %v %v", ok, au)
	}
	if _, ok := ExportColumns("pulls"); ok {
		t.Fatal("pulls isn't an export yet")
	}
	if ExportLockKey("Acme/App") != ExportLockKey("acme/app") || ExportLockKey("acme/app") == ExportLockKey("acme/other") {
		t.Fatal("lock keys")
	}
}

func TestExportEventsInPages(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	from := now.Add(-48 * time.Hour)
	var list []events.Event
	n := ExportPage*2 + 5
	for i := 0; i < n; i++ {
		// Many rows share a time, so paging must go on by ID too.
		list = append(list, events.Event{At: from.Add(time.Duration(i/7) * time.Second), Repo: "Acme/App", Kind: "claim_granted", Task: fmt.Sprint("#", i)})
	}
	// A merged pull request's title is the last column; other events have none.
	list = append(list, events.Event{At: from.Add(time.Hour), Repo: "acme/app", Kind: events.PRMerged, PR: 9, Title: "Add the thing"})
	n++
	list = append(list,
		events.Event{At: from.Add(-time.Second), Repo: "acme/app", Kind: "before"},
		events.Event{At: now, Repo: "acme/app", Kind: "at the end"}, // to is excluded
		events.Event{At: from, Repo: "acme/other", Kind: "other repository"})
	if err := db.AddEvents(ctx, list, now); err != nil {
		t.Fatal(err)
	}
	var got [][]any
	pages := 0
	err := db.ExportRows(ctx, "acme/app", "events", from, now, func(rows [][]any) error {
		pages++
		got = append(got, rows...)
		// The lock is held for the whole read, on this copy or another.
		if err := db.ExportRows(ctx, "ACME/app", "events", from, now, func([][]any) error { return nil }); !errors.Is(err, ErrExportBusy) {
			t.Errorf("second export at once: %v", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if pages != 3 || len(got) != n {
		t.Fatalf("%d pages, %d rows; want 3, %d", pages, len(got), n)
	}
	seen := map[string]bool{}
	titled := 0
	for _, r := range got {
		if r[len(r)-1] == "Add the thing" {
			titled++
		}
	}
	if titled != 1 {
		t.Fatalf("%d rows carry the merged pull request's title, want 1", titled)
	}
	for i, r := range got {
		if r[3] == events.PRMerged {
			continue
		}
		if r[3] != "claim_granted" || r[2] != "Acme/App" {
			t.Fatalf("row %d: %v", i, r)
		}
		if seen[r[5].(string)] {
			t.Fatalf("row %d given twice: %v", i, r)
		}
		seen[r[5].(string)] = true
		if i > 0 && r[1].(time.Time).Before(got[i-1][1].(time.Time)) {
			t.Fatalf("row %d out of order", i)
		}
		if _, ok := r[0].(int64); !ok {
			t.Fatalf("id %T", r[0])
		}
	}
	// Given back: another export can start, and another repository never waits.
	called := false
	if err := db.ExportRows(ctx, "acme/other", "events", from, now, func(rows [][]any) error {
		called = len(rows) == 1
		return db.ExportRows(ctx, "acme/app", "events", now, now.Add(time.Hour), func([][]any) error { return nil })
	}); err != nil || !called {
		t.Fatalf("other repository: %v %v", err, called)
	}

	// A period with no rows: page is never called.
	if err := db.ExportRows(ctx, "acme/app", "events", now.Add(time.Hour), now.Add(2*time.Hour), func([][]any) error {
		t.Error("page called for an empty period")
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	// An error from page stops the read and gives the lock back.
	stop := errors.New("client went away")
	if err := db.ExportRows(ctx, "acme/app", "events", from, now, func([][]any) error { return stop }); err != stop {
		t.Fatalf("page error: %v", err)
	}
	if err := db.ExportRows(ctx, "acme/app", "events", from, from.Add(time.Second), func([][]any) error { return nil }); err != nil {
		t.Fatalf("after an error: %v", err)
	}
	if err := db.ExportRows(ctx, "acme/app", "pulls", from, now, nil); err == nil {
		t.Fatal("unknown export")
	}
}

func TestExportUsage(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	read, cache := int64(10), int64(500)
	resets := now.Add(30 * time.Minute)
	r := usage.Report{Repo: "acme/app", ReportID: "r1", Agent: "builder-1", Run: "run-1", Kind: "final", Role: "builder",
		End: usage.EndCodeHostLimit, ResetsAt: resets.Format(time.RFC3339),
		Tokens: usage.Tokens{Read: &read}, Models: []usage.ModelTokens{{Model: "m1", Tokens: usage.Tokens{Read: &read, CacheRead: &cache}}}}
	if _, _, err := db.AddUsageReport(ctx, r, UsageMeta{ReceivedAt: now, Login: "octo"}); err != nil {
		t.Fatal(err)
	}
	cols, _ := ExportColumns("usage")
	var got [][]any
	if err := db.ExportRows(ctx, "acme/app", "usage", now.Add(-time.Hour), now.Add(time.Hour), func(rows [][]any) error {
		got = append(got, rows...)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || len(got[0]) != len(cols) {
		t.Fatalf("%v", got)
	}
	v := map[string]any{}
	for i, c := range cols {
		v[c.Name] = got[0][i]
	}
	h := usage.RunHash("run-1")
	if v["run"] != hex.EncodeToString(h[:]) || v["login"] != "octo" || v["tokens_read"] != int64(10) || v["tokens_written"] != nil ||
		v["cost_estimate"] != false || v["ignored_at"] != nil || !v["received_at"].(time.Time).Equal(now) ||
		!v["resets_at"].(time.Time).Equal(resets) {
		t.Fatalf("%v", v)
	}
	var models []map[string]any
	if err := json.Unmarshal(v["models"].(json.RawMessage), &models); err != nil || len(models) != 1 || models[0]["cache_read"] != float64(500) {
		t.Fatalf("models %s: %v", v["models"], err)
	}
}

func TestExportAudit(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	from := now.Add(-48 * time.Hour)
	var list []events.Event
	n := ExportPage*2 + 5
	for i := 0; i < n; i++ {
		// Many rows share a time, so paging must go on by ID too; the
		// other kinds sit between them and must not take a place.
		kind := events.SettingChanged
		if i%2 == 1 {
			kind = events.MergeRecorded
		}
		list = append(list, events.Event{At: from.Add(time.Duration(i/7) * time.Second), Repo: "Acme/App", Kind: kind, Task: fmt.Sprint("#", i)})
		if i%3 == 0 {
			list = append(list, events.Event{At: from.Add(time.Duration(i/7) * time.Second), Repo: "Acme/App", Kind: "claim_granted", Task: fmt.Sprint("x", i)})
		}
	}
	list = append(list,
		events.Event{At: from.Add(-time.Second), Repo: "acme/app", Kind: events.SettingChanged, Task: "before"},
		events.Event{At: now, Repo: "acme/app", Kind: events.SettingChanged, Task: "at the end"}, // to is excluded
		events.Event{At: from, Repo: "acme/other", Kind: events.SettingChanged, Task: "other repository"})
	if err := db.AddEvents(ctx, list, now); err != nil {
		t.Fatal(err)
	}
	var tasks []string
	var ids []int64
	pages := 0
	if err := db.ExportRows(ctx, "ACME/app", "audit", from, now, func(rows [][]any) error {
		pages++
		for _, r := range rows {
			if !events.IsAudit(r[3].(string)) {
				t.Errorf("kind %q isn't an audit kind", r[3])
			}
			ids = append(ids, r[0].(int64))
			tasks = append(tasks, r[5].(string))
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if pages < 3 || len(tasks) != n {
		t.Fatalf("%d pages, %d rows, want at least 3 pages and %d rows", pages, len(tasks), n)
	}
	for i, task := range tasks {
		// Oldest first, none missing, none twice, across the page edges.
		if want := fmt.Sprint("#", i); task != want {
			t.Fatalf("row %d is %q, want %q", i, task, want)
		}
		if i > 0 && ids[i] <= ids[i-1] {
			t.Fatalf("row %d: id %d after %d", i, ids[i], ids[i-1])
		}
	}
}
