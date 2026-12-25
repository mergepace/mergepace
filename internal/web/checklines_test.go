package web

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/learn"
)

// lineDB is a team database that keeps Check lines by issue number.
type lineDB struct {
	*teamDB
	mu    sync.Mutex
	lines map[int]learn.Check
}

func (d *lineDB) SaveCheckLine(_ context.Context, _ string, issue int, c learn.Check, _ time.Time) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.lines[issue] = c
	return nil
}

func (d *lineDB) ForgetCheckLine(_ context.Context, _ string, issue int) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.lines, issue)
	return nil
}

func (d *lineDB) line(issue int) (learn.Check, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	c, ok := d.lines[issue]
	return c, ok
}

// An issue delivery saves an agent-found issue's Check line, as a number
// and a direction only; a line on an issue without the label, a label
// taken off, a line edited away or an issue deleted keeps none (#915).
func TestIssueDeliverySavesCheckLine(t *testing.T) {
	t.Parallel()
	db := &lineDB{teamDB: &teamDB{}, lines: map[int]learn.Check{}}
	wt := newWebTest(t, withServer(func(s *Server) { s.Usage = db }))
	found := []webhookLabel{{Name: "idea"}, {Name: "agent-found"}}
	line := "What I saw.\nCheck: reviewer wait should go down\n"
	deliver := func(action string, n int, labels []webhookLabel, body string) {
		wt.App.recordIssueEvents("issues", "acme/app", &webhookPayload{Action: action,
			Issue: &webhookIssue{Number: n, State: "open", Labels: labels, Body: body, UpdatedAt: []byte(`"2026-12-25T07:00:00Z"`)}})
	}

	deliver("opened", 7, found, line)
	if c, ok := db.line(7); !ok || c != (learn.Check{Number: learn.NumberReviewerWait, Down: true}) {
		t.Fatalf("opened: %+v %v", c, ok)
	}
	deliver("opened", 8, []webhookLabel{{Name: "idea"}}, line)
	if _, ok := db.line(8); ok {
		t.Fatal("a line on an issue without agent-found was saved")
	}
	deliver("labeled", 8, found, line)
	if _, ok := db.line(8); !ok {
		t.Fatal("labelled agent-found: no line")
	}
	deliver("unlabeled", 8, []webhookLabel{{Name: "idea"}}, line)
	if _, ok := db.line(8); ok {
		t.Fatal("the label taken off: the line stays")
	}
	deliver("edited", 7, found, "Check: merged should go up")
	if c, _ := db.line(7); c != (learn.Check{Number: learn.NumberMerged}) {
		t.Fatalf("edited: %+v", c)
	}
	deliver("closed", 7, nil, "") // a close changes nothing
	if _, ok := db.line(7); !ok {
		t.Fatal("closed: the line went")
	}
	deliver("edited", 7, found, "No line now.")
	if _, ok := db.line(7); ok {
		t.Fatal("edited away: the line stays")
	}
	deliver("opened", 9, found, line)
	deliver("deleted", 9, found, line)
	if _, ok := db.line(9); ok {
		t.Fatal("deleted: the line stays")
	}
}
