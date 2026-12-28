package web

import (
	"html"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/route"
)

// A task's page shows the work itself: when it is done, its files, its ID,
// where it comes from and who added it. One on Mergepace's list has Edit and
// Remove there for a person who may write, says it was just added from the
// first second, and shows its text only as text (#1582).
func TestTaskPageShowsTheWholeTask(t *testing.T) {
	t.Parallel()
	tp := newTaskPageTest(t, "write")
	title := `Show <b>"R&D"</b> & <script>x()</script>`
	if code, _, body := tp.post("add", url.Values{"ref": {"ENG-7"}, "title": {title}, "paths": {"web/**\napi/users.go"}, "done_when": {"The page shows <i>R&D</i>.\nA test covers it."}, "url": {"https://tracker.example/ENG-7"}}, ""); code != http.StatusSeeOther {
		t.Fatalf("add: %d\n%s", code, body)
	}
	at := tp.app.Now()
	tp.app.Why = fakeWhy{evs: []events.Event{{At: at, Repo: "acme/app", Kind: events.TaskAdded, Agent: "octo", Task: "ENG-7", Detail: title}}}

	page := func() string { // from cards read before the task was added
		t.Helper()
		settleBackground(t, tp.app)
		seedCards(tp.app, liveData{Repo: "acme/app"})
		return tp.pageAt("/r/acme/app/task/ENG-7")
	}

	raw := page()
	if strings.Contains(raw, "<b>") || strings.Contains(raw, "<script>x()") || strings.Contains(raw, "<i>R&D") {
		t.Fatalf("outside text is shown as HTML:\n%s", raw)
	}
	body := html.UnescapeString(raw)
	inOrder(t, body, "<title>"+title+" in acme/app · Mergepace</title>", "<h1>"+title+"</h1>", "Just added, just now: an agent gets it in its turn.",
		`class="ui-pill">Up next`, `<li class="mp-step next here" aria-current="step">`, "Up next",
		"The work", "Done when", "<li>The page shows <i>R&D</i>.</li>", "<li>A test covers it.</li>",
		"Files:</span> web/**, api/users.go", "ID:</span> ENG-7", "From:</span> Mergepace's list", `<a href="https://tracker.example/ENG-7"`, "Added:</span> by octo, ",
		`href="/r/acme/app/tasks?edit=ENG-7"`, ">Edit<", `href="/r/acme/app/tasks?remove=ENG-7#remove-task"`, ">Remove<",
		"What happened", "Added to Mergepace's list", "By octo.")
	if !strings.Contains(body, "Steps: Up next where it is now, Working not started") || strings.Contains(body, "Nothing saved about it yet") || strings.Contains(body, taskNoNews) {
		t.Errorf("a new task reads as unknown:\n%s", body)
	}

	// Paused, it promises no agent; for a reader it has no buttons.
	if _, err := tp.app.setPause("acme/app", "octo", time.Time{}, mayPause); err != nil {
		t.Fatal(err)
	}
	tp.perm("read")
	body = html.UnescapeString(page())
	if !strings.Contains(body, "Just added, just now. "+pausedNote) || strings.Contains(body, "in its turn") || strings.Contains(body, "?edit=ENG-7") || strings.Contains(body, "?remove=") {
		t.Errorf("a paused repository's new task, for a reader:\n%s", body)
	}
}

// An issue and a tracker's task show the same, with a link to their source,
// where they are changed, and no Edit or Remove.
func TestTaskPageWorkOfOtherSources(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		task route.Task
		done string
		from taskFact
	}{
		{route.Task{Ref: "#41", Title: "Export", URL: "https://github.com/acme/app/issues/41", SourceName: config.SourceGitHub, Paths: []string{"api/**"},
			CheckText: "What it is.\n\nDone when:\n- [ ] It works\n- [ ] A <b>test</b> says so\n\nPaths: api/**"},
			"It works|A <b>test</b> says so", taskFact{Name: "From", Value: "GitHub", Href: "https://github.com/acme/app/issues/41"}},
		{route.Task{Ref: "LIN-9", URL: "javascript:x()", SourceName: config.SourceHook, DoneWhen: "Every column is there.\n"},
			"Every column is there.", taskFact{Name: "From", Value: "Webhook"}},
	} {
		w := readyWork(c.task)
		if got := strings.Join(w.DoneWhen, "|"); got != c.done {
			t.Errorf("%s: done when %q", c.task.Ref, got)
		}
		if got := w.Facts[len(w.Facts)-1]; got != c.from {
			t.Errorf("%s: %+v", c.task.Ref, got)
		}
		if len(w.Buttons) != 0 || !w.since.IsZero() {
			t.Errorf("%s: it can be changed here: %+v", c.task.Ref, w)
		}
	}
}
