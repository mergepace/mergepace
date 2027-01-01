package web

import (
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/stats"
	"github.com/mergepace/mergepace/internal/web/mergeline"
)

// #1171: the board has the merge line's block only when it has something
// to say: nothing ready and no train, no block.
func TestWorkBoardMergeLineOnlyWhenReady(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	d := liveData{Repo: "acme/app", Over: overview{Pulls: []overviewPull{{Number: 7, Title: "One", Phase: stats.PhaseTests}}}}
	if b := buildWorkBoard(workIn{d: d, now: now}); b.MergeLine != nil {
		t.Fatalf("nothing is ready, yet the block shows: %+v", b.MergeLine)
	}
	line := mergeline.Line([]mergeline.Train{{Number: 2, Refs: "#7 and #8", State: "testing", Started: now.Add(-3 * time.Minute), Typical: 9 * time.Minute}}, nil, now, time.Hour)
	b := buildWorkBoard(workIn{d: d, now: now, line: line})
	if len(b.MergeLine) != 1 || b.MergeLine[0].Title != "Tested together: #7 and #8 testing" || b.MergeLine[0].Line != "about 6 min left" {
		t.Fatalf("rows = %+v", b.MergeLine)
	}
}

// The rows link each waiting pull request, and "and 7 more" closes a long
// list.
func TestMergeLineRows(t *testing.T) {
	t.Parallel()
	rows := mergeLineRows("acme/app", mergeline.View{
		Next: []mergeline.Item{{Title: "#5", Line: "security fix", Number: 5}},
		More: "and 7 more",
	})
	if len(rows) != 2 || rows[0].Href != "/r/acme/app/pr/5" || rows[0].Line != "security fix" || rows[1].Title != "and 7 more" || rows[1].Href != "" {
		t.Fatalf("rows = %+v", rows)
	}
}

// At 375 px (#1171): the block is the shared rows, which stack and wrap
// long reasons on a phone, and it is drawn from the saved cards while every
// read of the git host hangs.
func TestWorkMergeLinePhone(t *testing.T) {
	t.Parallel()
	srv, app, h, c := signedInMergeSite(t)
	h.mu.Lock()
	h.octo = "write"
	h.mu.Unlock()
	blockReads(t, app)
	c.Timeout = 30 * time.Second
	seedCards(app, liveData{Repo: "acme/app", Trains: []trainView{{Number: 4, PRs: []int{31, 32}, State: "testing", Started: time.Now().Add(-2 * time.Minute)}},
		Over: overview{Pulls: []overviewPull{{Number: 31, Title: "A", Phase: stats.PhaseTests}, {Number: 32, Title: "B", Phase: stats.PhaseTests}}}})
	code, body := get(t, c, srv.URL+"/r/acme/app/tasks/board")
	if code != http.StatusOK {
		t.Fatalf("answered %d", code)
	}
	at, board := strings.Index(body, `class="mp-section work-mergeline"`), strings.Index(body, `class="mp-board"`)
	if at < 0 || board < at || !strings.Contains(body[at:board], "Tested together: #31 and #32 testing") || !strings.Contains(body[at:board], `class="ui-rows"`) {
		t.Fatalf("no merge line block before the board:\n%s", body)
	}
	b, err := os.ReadFile("static/app.css")
	if err != nil {
		t.Fatal(err)
	}
	css := string(b)
	for _, want := range []string{
		"  .ui-row { flex-direction: column; align-items: stretch; }",
		".ui-row-title { font-weight: 500; overflow-wrap: anywhere; }",
		".ui-row-line { color: var(--muted); font-size: var(--fs-sm); overflow-wrap: anywhere; }",
	} {
		if !strings.Contains(css, want) {
			t.Errorf("app.css lacks %q: a long reason would run off a 375 px screen", want)
		}
	}
}
