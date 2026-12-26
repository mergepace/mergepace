package stats

import (
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/attachments"
)

// The attached files line counts the tasks handed out in the window from
// the saved facts: with a file, by type, and from someone who can't write
// (or who Mergepace couldn't tell).
func TestCountAttached(t *testing.T) {
	t.Parallel()
	to := time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC)
	from := to.Add(-AttachedWindow)
	pic := attachments.File{Name: "a.png", Kind: attachments.Picture}
	doc := attachments.File{Name: "b.docx", Kind: attachments.Word}
	saved := []attachments.Saved{
		{Task: "#1", At: to.Add(-time.Hour), Author: attachments.Writer, Files: []attachments.File{pic, pic, doc}},
		{Task: "#2", At: to.Add(-2 * time.Hour), Author: attachments.NotWriter, Files: []attachments.File{pic}},
		{Task: "#3", At: to.Add(-3 * time.Hour), Author: attachments.Unknown, More: 2},
		{Task: "#4", At: to.Add(-4 * time.Hour), Author: attachments.Writer},
		{Task: "#5", At: from.Add(-time.Hour), Author: attachments.NotWriter, Files: []attachments.File{pic}}, // before
		{Task: "#6", At: to, Author: attachments.NotWriter, Files: []attachments.File{pic}},                   // after
	}
	c := CountAttached(saved, from, to)
	if c.Handed != 4 || c.WithFiles != 3 || c.NotWriter != 2 {
		t.Errorf("counts = %+v, want 4 handed, 3 with files, 2 not from writers", c)
	}
	if c.ByKind[attachments.Picture] != 2 || c.ByKind[attachments.Word] != 1 || c.ByKind[attachments.Other] != 1 {
		t.Errorf("by kind = %v", c.ByKind)
	}
	l, ok := AttachedLine(c)
	if !ok || l.Key != MoreAttached || l.Value != "3 of 4" {
		t.Fatalf("line = %+v", l)
	}
	if want := "2 with a picture, 1 with a Word file, 1 with another type · 2 from someone who can't write here"; l.Of != want {
		t.Errorf("Of = %q, want %q", l.Of, want)
	}
}

func TestAttachedLineNoneHanded(t *testing.T) {
	t.Parallel()
	if _, ok := AttachedLine(AttachedCounts{}); ok {
		t.Error("a line with no task handed out")
	}
	l, ok := AttachedLine(AttachedCounts{Handed: 3})
	if !ok || l.Value != "0 of 3" || l.Of != "none had a file" {
		t.Errorf("no file: %+v", l)
	}
}
