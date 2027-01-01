package knowledge

import (
	"net/url"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/agentrules/sources"
)

// A ticked page keeps the title the list showed, until a longer one or none
// is sent.
func TestPickedPageTitle(t *testing.T) {
	t.Parallel()
	form := url.Values{PickField: {pageValue("confluence", "ENG:7", " TEST\nBig "), pageValue("confluence", "ENG:8", strings.Repeat("a", 500)), "page confluence ENG:9"}}
	got := PickedDocs(form)
	if len(got) != 3 || got[0].Title != "TEST Big" || len([]rune(got[1].Title)) != agentrules.MaxTitleChars || got[2].Title != "9" && got[2].Title != DocTitle("ENG:9") {
		t.Fatalf("picked %+v", got)
	}
	rows := Rows("acme/app", nil, form, nil)
	if rows[0].Title != "TEST Big" || rows[0].Value != "page confluence ENG:7\tTEST Big" {
		t.Errorf("row %+v", rows[0])
	}
	if had := PageRows("confluence", []sources.Listed{{Title: "TEST Big", Address: "ENG:7"}}, form, nil); len(had) != 0 {
		t.Errorf("a ticked page is listed twice: %+v", had)
	}
	// A title a person typed stays, whatever the page calls itself.
	if r := Named(agentrules.Reference{Source: "notion", Address: "x", Title: "Ours"}, "Theirs"); r.Title != "Ours" {
		t.Errorf("renamed: %+v", r)
	}
}

// A ticked page is saved by its source and address: one the source
// can't read, of a source that can't list, or twice, is dropped.
func TestPickedPages(t *testing.T) {
	t.Parallel()
	form := url.Values{PickField: {"page confluence ENG:7", "page confluence ENG:7", "page confluence not a page", "page web https://x.example/", "page nope ENG:7", "document acme/app:a.md"}}
	got := PickedDocs(form)
	if len(got) != 2 || got[0].Source != "confluence" || got[0].Address != "ENG:7" || got[0].Title != DocTitle("ENG:7") || got[1].Source != "git" {
		t.Fatalf("picked %+v", got)
	}
	rows := Rows("acme/app", nil, form, nil)
	if len(rows) != 2 || rows[0].Value != "page confluence ENG:7" || !rows[0].On || rows[0].Title != "A page in Confluence" {
		t.Errorf("ticked rows %+v", rows)
	}
}

// Pages found show their titles, except what is ticked already, and say
// what agents get.
func TestPageRows(t *testing.T) {
	t.Parallel()
	had := Had([]Doc{{Ref: agentrules.Reference{Source: "confluence", Address: "ENG:8"}}})
	found := []sources.Listed{{Title: "Runbook", Address: "ENG:7"}, {Title: "Handbook", Address: "ENG:8"}, {Title: "Plans", Address: "ENG:9"}}
	rows := PageRows("confluence", found, url.Values{PickField: {"page confluence ENG:9"}}, had)
	if len(rows) != 2 || rows[0].Title != "Runbook" || rows[1].Have != "Added" {
		t.Errorf("rows %+v", rows)
	}
	if name, ok := AppOf(AppIn("notion")); !ok || name != "notion" {
		t.Errorf("AppOf: %q %v", name, ok)
	}
	if _, ok := AppOf("acme/app"); ok {
		t.Error("a repository is an app")
	}
	for n, want := range map[int]string{0: "No page is named like that", 3: "3 found.", 8: "8 found.", 23: "Showing 8 of 23.", sources.MaxListed: "Showing 8 of more than 49."} {
		if got := PagesCounted(n, 8, "run"); !strings.HasPrefix(got, want) {
			t.Errorf("%d: %q", n, got)
		}
	}
}

// The picker offers the apps that list and Google's chooser, and says
// which are connected.
func TestApps(t *testing.T) {
	t.Parallel()
	apps := Apps(func(src sources.DocSource) bool { return src.Name() == "notion" })
	by := map[string]App{}
	for _, a := range apps {
		by[a.Name] = a
	}
	if !by["notion"].Connected || by["confluence"].Connected || by["sharepoint"].Name == "" || by["googledocs"].Chooser == "" {
		t.Errorf("apps %+v", apps)
	}
	if _, ok := by["web"]; ok {
		t.Error("the web source is offered as an app")
	}
}

// Where only pages are listed, a file or skill sent along is dropped and
// the rest of the form stays.
func TestPagesOnly(t *testing.T) {
	t.Parallel()
	form := url.Values{PickField: {"page confluence ENG:7", "document acme/app:a.md", "skill acme/app:skills/x"}, PickIn: {"app:confluence"}}
	got := PagesOnly(form)
	if len(got[PickField]) != 1 || got[PickField][0] != "page confluence ENG:7" || got.Get(PickIn) != "app:confluence" {
		t.Fatalf("pages only %v", got)
	}
	if picked := PickedDocs(got); len(picked) != 1 || picked[0].Source != "confluence" {
		t.Errorf("picked %+v", picked)
	}
	if len(form[PickField]) != 3 {
		t.Error("the form sent was changed")
	}
}
