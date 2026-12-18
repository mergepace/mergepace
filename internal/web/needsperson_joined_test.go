package web

import (
	"context"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/store"
)

// #34: the Needs you item lists only the set-aside tasks the last read
// still listed (one closed by hand since goes), one item per task made,
// and none for a task made that set nothing aside or was undone.
func TestJoinedNeeds(t *testing.T) {
	t.Parallel()
	_, app, _, made, _, _ := makeTaskSite(t, "write", false)
	t0 := app.Now()
	made.rows = []store.MadeTask{
		{ID: 1, Repo: "acme/app", Ref: "#81", Title: "x", MadeAt: t0, Olds: []store.MadeOld{
			{Ref: "#50", Title: "Rename the report helpers", How: store.MadeSetAside},
			{Ref: "#59", Title: "Closed by hand", How: store.MadeSetAside},
			{Ref: "#51", How: store.MadeClosedIssue}}},
		{ID: 2, Repo: "acme/app", Ref: "mp-aaaaaa", Title: "y", MadeAt: t0, Olds: []store.MadeOld{{Ref: "#52", How: store.MadeClosedIssue}}},
		{ID: 3, Repo: "acme/app", Ref: "mp-bbbbbb", Title: "z", MadeAt: t0, UndoneAt: t0, Olds: []store.MadeOld{{Ref: "#53", How: store.MadeSetAside}}},
	}
	// The read that sets them aside notes which are still listed.
	if _, err := app.Router.Queue(context.Background(), "acme/app"); err != nil {
		t.Fatal(err)
	}
	app.Router.Invalidate("acme/app")
	if _, err := app.Router.Queue(context.Background(), "acme/app"); err != nil {
		t.Fatal(err)
	}
	needs := app.joinedNeedsFor(context.Background(), nil, "acme/app")
	if len(needs) != 1 || needs[0].Ref != "#81" || len(needs[0].Olds) != 1 || needs[0].Olds[0].Ref != "#50" {
		t.Fatalf("needs = %+v; want #81 with #50 only", needs)
	}
	row := liveData{Repo: "acme/app"}.joinedRow(needs[0])
	if row.Title != "Close this issue on GitHub: it's joined into #81." {
		t.Errorf("title %q", row.Title)
	}
	if len(row.Details) != 1 || !strings.HasPrefix(row.Details[0], "#50 “Rename the report helpers”: ") || row.Action == nil || !strings.HasSuffix(row.Action.Href, "/acme/app/issues/50") {
		t.Errorf("row = %+v", row)
	}
	// Tasks from another source are named as tasks, not GitHub issues.
	other := liveData{Repo: "acme/app"}.joinedRow(joinedNeed{Ref: "mp-c", Href: "/r/acme/app/tasks", Olds: []joinedOld{{Ref: "LIN-1", Href: "https://example.test/LIN-1"}, {Ref: "#50"}}})
	if !strings.HasPrefix(other.Title, "Close these 2 tasks where you keep them") {
		t.Errorf("mixed title %q", other.Title)
	}
}
