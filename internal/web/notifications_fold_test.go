package web

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/notify"
)

// The Notifications page puts what needs the person first and folds the
// fixed items under More, closed (#3826).
func TestNotificationsFoldFixedUnderMore(t *testing.T) {
	t.Parallel()

	srv, app, c, st := notifySite(t)
	withMyRepos(t, app)
	now := time.Now()
	_, _ = st.AddItems(context.Background(), []notify.Item{
		{Person: 1, Repo: "acme/app", Kind: notify.KindBudgetUsedUp, Text: "Used up.", Key: "b", At: now.Add(-time.Minute)},
		{Person: 1, Repo: "acme/app", Kind: notify.KindMerged, PR: 7, Link: "https://github.com/acme/app/pull/7", Text: "Merged seven.", Key: "m", At: now.Add(-2 * time.Minute)},
	})
	app.orgLast.put("acme/app", orgBlankRow("acme/app"), []orgNeed{
		{Text: "acme/app: tests are failing on main", Link: "/r/acme/app", red: true},
	}, now)
	_, page := get(t, c, srv.URL+"/needs")

	need := strings.Index(page, `class="needs-item"`)
	more := strings.Index(page, `id="notes-more"`)
	fixed := strings.Index(page, `id="notes-fixed"`)
	follows := strings.Index(page, `id="notes-follows"`)
	if need < 0 || !(need < more && more < fixed && fixed < follows) {
		t.Fatalf("order is not needs-you, told, fixed, follows (%d %d %d %d):\n%s", need, more, fixed, follows, page)
	}
	// The open row is before the fold, the resolved one inside it.
	open := strings.Index(page, `data-kind="`+notify.KindBudgetUsedUp+`" data-open="true"`)
	done := strings.Index(page, `data-kind="`+notify.KindMerged+`" data-open="false"`)
	if open < more || open > fixed || done < fixed || done > follows {
		t.Errorf("rows are in the wrong place (open %d, fixed %d):\n%s", open, done, page)
	}
	// Closed by default, with its count.
	if !strings.Contains(page, `<details id="notes-fixed" data-count="1">`) {
		t.Errorf("fixed fold isn't closed with a count of 1:\n%s", page)
	}
	if strings.Contains(page, `id="latest-title"`) {
		t.Errorf("the old Latest list is still there")
	}
}

func TestNotificationsFoldEmpty(t *testing.T) {
	t.Parallel()

	srv, app, c, _ := notifySite(t)
	withMyRepos(t, app)
	_, page := get(t, c, srv.URL+"/needs")
	for _, want := range []string{`id="notes-title">Nothing needs you<`, `id="notes-follows">`, `/docs/how-to/get-told-on-github`} {
		if !strings.Contains(page, want) {
			t.Errorf("page lacks %q:\n%s", want, page)
		}
	}
	for _, empty := range []string{`<details id="notes-fixed"`, `<details id="notes-follows"`} {
		if strings.Contains(page, empty) {
			t.Errorf("a fold with nothing in it is shown: %s", empty)
		}
	}
	if strings.Contains(page, `id="notes-need"`) {
		t.Errorf("an empty needs-you list is shown:\n%s", page)
	}
}

func TestFoldNoteRows(t *testing.T) {
	t.Parallel()

	rows := []noteRow{
		{Item: notify.Item{Text: "a"}, Open: true},
		{Item: notify.Item{Text: "b"}}, {Item: notify.Item{Text: "c"}},
		{Item: notify.Item{Text: "d"}}, {Item: notify.Item{Text: "e"}},
	}
	need, fixed, first := foldNoteRows(rows)
	if len(need) != 1 || len(fixed) != 4 || first != "b, c, d" {
		t.Errorf("got %d, %d, %q", len(need), len(fixed), first)
	}
}

// Lines of one kind about one thing show once, as the newest (#4138).
func TestFoldNoteRowsCollapsesOneKind(t *testing.T) {
	t.Parallel()

	rows := []noteRow{
		{Item: notify.Item{Repo: "a/b", Kind: notify.KindBudgetUsedUp, Text: "new"}, Open: true},
		{Item: notify.Item{Repo: "a/b", Kind: notify.KindBudgetUsedUp, Text: "old"}, Open: true},
		{Item: notify.Item{Repo: "c/d", Kind: notify.KindBudgetUsedUp, Text: "other repo"}, Open: true},
		{Item: notify.Item{Repo: "a/b", Kind: notify.KindMerged, PR: 1, Text: "seven"}},
		{Item: notify.Item{Repo: "a/b", Kind: notify.KindMerged, PR: 2, Text: "eight"}},
		{Item: notify.Item{Repo: "a/b", Kind: notify.KindMerged, PR: 1, Text: "seven again"}},
	}
	need, fixed, _ := foldNoteRows(rows)
	if len(need) != 2 || need[0].Text != "new" || need[1].Text != "other repo" {
		t.Errorf("need = %+v", need)
	}
	if len(fixed) != 2 || fixed[0].Text != "seven" || fixed[1].Text != "eight" {
		t.Errorf("fixed = %+v", fixed)
	}
}
