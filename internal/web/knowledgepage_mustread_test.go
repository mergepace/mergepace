package web

import (
	"context"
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
	for _, c := range []struct {
		size int
		runs map[int64]int
		want string
	}{
		{9200, map[int64]int{7: 12}, "About 2,300 tokens each time it is sent. Sent with 12 tasks in the last 30 days."},
		{400, map[int64]int{7: 1}, "About 100 tokens each time it is sent. Sent with 1 task in the last 30 days."},
		{400, map[int64]int{}, "About 100 tokens each time it is sent. Not sent in the last 30 days."},
		{0, nil, ""},
		{400, nil, "About 100 tokens each time it is sent."},
	} {
		if got := knowledge.Often(c.size, c.runs, 7); got != c.want {
			t.Errorf("knowledge.Often(%d, %v) = %q, want %q", c.size, c.runs, got, c.want)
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
	n map[int64]int
}

func (c countsStore) ReferenceReceiptCounts(context.Context, string, time.Time) (map[int64]int, error) {
	return c.n, nil
}

// "How often" reads the counts of the store the server runs on: the
// store's counts reach the panel's words, and a store that can't count
// leaves them out.
func TestReceiptCountsReachTheWords(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	s := &Server{Now: func() time.Time { return now }, Launch: launchDeps{Store: countsStore{n: map[int64]int{7: 12}}}}
	k := &knowledgeRead{s: s, repo: "acme/app"}
	if got := knowledge.Often(400, k.receiptCounts(context.Background()), 7); got != "About 100 tokens each time it is sent. Sent with 12 tasks in the last 30 days." {
		t.Errorf("with counts: %q", got)
	}
	s.Launch = launchDeps{}
	if n := k.receiptCounts(context.Background()); n != nil {
		t.Errorf("without a counting store: %v", n)
	}
}
