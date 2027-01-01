package web

import (
	"context"
	"github.com/mergepace/mergepace/internal/store"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/web/knowledge"
)

// The switch's own panel: off shows nothing more; on shows who it is for,
// the version ("Follow the source" or "Stay on …") and the files, and what
// is chosen is saved. Going from Stay back to Follow says the version can
// then change by itself.
func TestDocumentMustBeReadOptions(t *testing.T) {
	t.Parallel()
	p := newPanelSite(t)
	form := p.form("z_address")
	form.Set("where", "web")
	form.Set("address", "https://docs.example.com/handbook")
	p.press("/rules/agent-rules", form)
	id := regexp.MustCompile(`/panel/(doc\.[0-9a-f]+)`).FindStringSubmatch(p.open("docs2"))[1]

	off := p.raw("GET", "/panel/"+id, nil)
	for _, no := range []string{"ref_version.0", "ref_files.0", "Follow the source"} {
		if strings.Contains(off, no) {
			t.Errorf("off shows %q", no)
		}
	}
	form = p.form(id)
	form.Set("ref_must.0", "on")
	p.press("/rules/agent-rules", form)
	on := p.raw("GET", "/panel/"+id, nil)
	for _, want := range []string{"Follow the source", "Stay on this version", "ref_version.0", "ref_files.0"} {
		if !strings.Contains(on, want) {
			t.Errorf("on doesn't show %q:\n%s", want, on)
		}
	}
	form = p.form(id)
	form.Set("ref_version.0", "stay")
	form.Set("ref_files.0", "internal/store/**\nweb/a.go")
	p.press("/rules/agent-rules", form)
	if r := agentSaved(t, p.app).AgentReferences[0]; !r.Stays() || strings.Join(r.Files, ",") != "internal/store/**,web/a.go" {
		t.Fatalf("saved %+v", r)
	}
	form = p.form(id)
	form.Set("ref_version.0", "follow")
	body := p.press("/rules/agent-rules", form)
	if !strings.Contains(body, "now follows its source: the version agents get can change by itself.") {
		t.Fatalf("no word that the version can change:\n%s", body)
	}
	if agentSaved(t, p.app).AgentReferences[0].Stays() {
		t.Fatal("still stays")
	}
}

// How big it is and how often it was sent come from the saved receipts of
// the last 30 days.
func TestMustOften(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	old, fresh := now.AddDate(0, 0, -40), now.AddDate(0, 0, -3)
	ran := func(m map[int64]int) knowledge.Use { return knowledge.Use{Runs: 20, Sent: m} }
	for _, c := range []struct {
		name  string
		size  int
		use   knowledge.Use
		added time.Time
		want  string
	}{
		{"many", 9200, ran(map[int64]int{7: 12}), old, "About 2,300 tokens each time it is sent. Sent with 12 tasks in the last 30 days."},
		{"one", 400, ran(map[int64]int{7: 1}), fresh, "About 100 tokens each time it is sent. Sent with 1 task in the last 30 days."},
		{"none, listed long", 400, ran(nil), old, "About 100 tokens each time it is sent. Not sent in the last 30 days."},
		{"none, listed lately", 400, ran(nil), fresh, "About 100 tokens each time it is sent."},
		{"none, listing time unknown", 400, ran(nil), time.Time{}, "About 100 tokens each time it is sent."},
		{"no task ran: never 0", 400, knowledge.Use{}, old, "About 100 tokens each time it is sent."},
		{"nothing known", 0, knowledge.Use{}, old, ""},
	} {
		if got := knowledge.Often(c.size, c.use, 7, c.added, now); got != c.want {
			t.Errorf("%s: knowledge.Often = %q, want %q", c.name, got, c.want)
		}
	}
}

// A newer version of a must-read that stays says "See what changed" and
// "Take it"; any other keeps its words. Nothing moves before the press.
func TestStayingDocumentNewVersionWords(t *testing.T) {
	t.Parallel()
	row := refRow{ID: 7, Title: "Guide", Held: true, HeldPin: "bbb", PinShown: "aaa"}
	for _, c := range []struct {
		stays      bool
		show, take string
	}{{true, "See what changed", "Take it"}, {false, "Show changes", "Accept"}} {
		rows, _ := docVersions("acme/app", "doc.1", row, true, c.stays)
		held := rows[len(rows)-1]
		if got := string(held.LineHTML); strings.Contains(got, "accept it") == c.stays || (c.stays && !strings.Contains(got, "A newer version is there.")) {
			t.Errorf("stays %v: line %q", c.stays, got)
		}
		if held.Action == nil || held.Action.Label != c.take || len(held.Also) != 1 || held.Also[0].Label != c.show {
			t.Errorf("stays %v: %+v", c.stays, held)
		}
	}
}

// countsStore is a launcher store that also counts saved receipts, as the
// server's does (cmd/mergepace launcherDB).
type countsStore struct {
	LauncherStore
	use map[string]store.ReferenceUse
	got []string // the repositories of the last ask
}

func (c *countsStore) ReferenceUses(_ context.Context, repos []string, _ time.Time) (map[string]store.ReferenceUse, error) {
	c.got = repos
	return c.use, nil
}

// "How often" reads the counts of the store the server runs on: the
// store's counts reach the panel's words, and a store that can't count
// leaves them out.
func TestReceiptCountsReachTheWords(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	cs := &countsStore{use: map[string]store.ReferenceUse{"acme/app": {Runs: 30, Sent: map[int64]int{7: 12}}}}
	s := &Server{Now: func() time.Time { return now }, Launch: launchDeps{Store: cs}}
	k := &knowledgeRead{s: s, repo: "Acme/App"}
	if got := knowledge.Often(400, k.receiptUse(context.Background()), 7, now.AddDate(0, 0, -40), now); got != "About 100 tokens each time it is sent. Sent with 12 tasks in the last 30 days." {
		t.Errorf("with counts: %q", got)
	}
	// The workspace's page asks once for all its repositories.
	got := receiptUses(context.Background(), s, []string{"acme/app", "acme/web"})
	if len(cs.got) != 2 || got["acme/app"].Runs != 30 {
		t.Errorf("one ask for both repositories: asked %v, got %v", cs.got, got)
	}
	s.Launch = launchDeps{}
	if u := k.receiptUse(context.Background()); u.Ran() {
		t.Errorf("without a counting store: %v", u)
	}
}

// "Not used lately" lists what was listed for 30 days and not sent, and only
// when tasks ran; a count that isn't known never lands there.
func TestNotUsedLately(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	old, fresh := now.AddDate(0, 0, -40), now.AddDate(0, 0, -3)
	mk := func() []knowledge.Doc {
		return []knowledge.Doc{{SavedID: 1, Added: old}, {SavedID: 2, Added: old}, {SavedID: 3, Added: fresh}, {SavedID: 0, Added: old}, {SavedID: 4}}
	}
	docs := mk()
	knowledge.NotUsed(docs, knowledge.Use{Runs: 5, Sent: map[int64]int{1: 2}}, now)
	for i, want := range []bool{false, true, false, false, false} {
		if docs[i].Stale != want {
			t.Errorf("doc %d stale = %v, want %v", i, docs[i].Stale, want)
		}
	}
	docs = mk()
	knowledge.NotUsed(docs, knowledge.Use{}, now) // no task ran: nothing is known
	for i, d := range docs {
		if d.Stale {
			t.Errorf("doc %d is not used with no task run", i)
		}
	}
}
