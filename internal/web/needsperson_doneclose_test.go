package web

import (
	"strings"
	"testing"
	"time"
)

func TestDoneCloseRowSaysWhenItGoesBack(t *testing.T) {
	t.Parallel()
	it := doneCloseItem{Task: "#7", Why: "w", Verdict: "v", BackAt: time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC)}
	row := liveData{}.doneCloseRow(it)
	if !strings.Contains(strings.Join(row.Details, "\n"), "goes back to the queue on 8 December 2026") {
		t.Fatalf("details: %q", row.Details)
	}
}
