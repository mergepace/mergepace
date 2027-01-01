package knowledge

import (
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/web/ui"
)

// A row says how often its document was sent, and the ones not sent in 30
// days are listed together.
func TestDocsSaySentAndNotUsed(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	old := now.AddDate(0, 0, -60)
	use := Use{Runs: 9, Sent: map[int64]int{1: 12}}
	docs := []Doc{
		{Ref: agentrules.Reference{Title: "Handbook"}, Place: "Web: a", SavedID: 1, Added: old},
		{Ref: agentrules.Reference{Title: "Style guide"}, Place: "Web: b", SavedID: 2, Added: old},
	}
	for i := range docs {
		docs[i].Sent = Sent(use, docs[i].SavedID, docs[i].Added, now)
	}
	NotUsed(docs, use, now)
	var p ui.Panel
	Desk{}.Docs(&p, docs, 0)
	if len(p.Rows) != 3 {
		t.Fatalf("rows: %+v", p.Rows)
	}
	if !strings.Contains(p.Rows[0].Line, "Sent with 12 tasks in the last 30 days.") || !strings.Contains(p.Rows[1].Line, "Not sent in the last 30 days.") {
		t.Errorf("row lines: %q, %q", p.Rows[0].Line, p.Rows[1].Line)
	}
	if last := p.Rows[2]; last.Title != "Not used lately" || !strings.Contains(last.Line, "Style guide") || strings.Contains(last.Line, "Handbook") {
		t.Errorf("not used lately: %+v", last)
	}
}
