package web

import (
	"context"
	"net/http"
	"slices"
	"testing"

	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/reviewkinds"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/web/reviewkindsui"
)

// With Try the app on and no docs/qa.md on the default branch, its panel's
// one next step makes the task that writes it on Mergepace's own list, once:
// a second press makes no second task. Nothing is saved or turned on.
func TestTryItPanelMakesTheGuideTask(t *testing.T) {
	t.Parallel()
	p, _ := kindSite(t) // a whole tree with no docs/qa.md
	list := newFakeOwnTasks()
	p.app.Router.TaskSources = []route.TaskSource{route.GitHubIssues{}, &route.Builtin{Store: list, Invalidate: p.app.Router.Invalidate, Events: p.app.Events}}
	p.hl.set(&p.hl.repo, levelsRepo, levels.Kinds, levels.Entry{Value: []reviewkinds.Kind{{Name: reviewkinds.TryItName, Files: []string{reviewkinds.EveryPull}, Text: "Use it.", Size: reviewkinds.SizeStandard, Advice: true}}})
	id := reviewkindsui.ID(reviewkinds.TryItName)
	at := "/panel/" + id
	p.raw(http.MethodGet, at+"?live=1", nil) // the panel's own second look reads the files
	body := panelText(p.open(id))
	wantIn(t, "panel", body, "This repository has no docs/qa.md, so it can't start your app yet.", "Make a task that writes it")
	wantNotIn(t, "panel", body, "Review needed")

	before := p.kinds()
	press := p.form(id)
	press.Set(reviewkindsui.GuideField, "task")
	wantIn(t, "press", p.raw(http.MethodPost, at, press), "The task is made: a builder writes the steps to start your app")
	tasks, err := (&route.Builtin{Store: list}).Tasks(context.Background(), "acme/app")
	if err != nil || len(tasks) != 1 || tasks[0].Ref != reviewkindsui.GuideTaskRef || !slices.Equal(tasks[0].Paths, []string{"docs/qa.md"}) {
		t.Fatalf("tasks = %+v, %v", tasks, err)
	}
	wantIn(t, "again", p.raw(http.MethodPost, at, press), "the task that writes them is open already")
	if tasks, _ := (&route.Builtin{Store: list}).Tasks(context.Background(), "acme/app"); len(tasks) != 1 {
		t.Fatalf("a second press made another task: %+v", tasks)
	}
	if after := p.kinds(); !slices.EqualFunc(before, after, func(a, b reviewkinds.Kind) bool { return a.Version() == b.Version() && a.Advice == b.Advice }) {
		t.Errorf("the press changed the kinds: %+v → %+v", before, after)
	}
}

// Try the app's panel has the preview webhook's part, as a frame that shows
// at once and loads the card behind it (#1734): opening the panel reads no
// connection and asks no other service for it. Another kind's panel has none.
func TestTryItPanelHasThePreviewWebhook(t *testing.T) {
	t.Parallel()
	p, _ := kindSite(t)
	p.hl.set(&p.hl.repo, levelsRepo, levels.Kinds, levels.Entry{Value: []reviewkinds.Kind{
		{Name: reviewkinds.TryItName, Files: []string{reviewkinds.EveryPull}, Text: "Use it.", Size: reviewkinds.SizeStandard, Advice: true},
		{Name: "Database", Files: []string{"**/migrations/**"}, Text: "Mind it.", Size: reviewkinds.SizeStandard},
	}})
	body := p.open(reviewkindsui.ID(reviewkinds.TryItName))
	wantIn(t, "Try the app", body, `id="preview-webhook"`, `hx-get="/r/acme/app/preview-webhook"`, "Preview webhook", "Reading…")
	wantNotIn(t, "Try the app", body, `value="connect"`, "-secret")
	wantNotIn(t, "Database", p.open(reviewkindsui.ID("Database")), "preview-webhook")
}
