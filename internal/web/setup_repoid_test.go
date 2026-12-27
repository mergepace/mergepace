package web

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/setupcheck"
)

// The Setup steps put off and the task label are read for the repository
// with its current ID (#1124): a replaced repository has none put off and
// the server's label; while the ID can't be read none is put off and the
// label isn't created.
func TestSetupRepoID(t *testing.T) {
	t.Parallel()

	app, h := idApp(t, func(st *settings.Settings) {
		st.PutOff = []string{putOffRequired}
		st.Label = "mine"
		st.QuestionLabel = "asks"
	})
	ctx := context.Background()
	if off := app.putOff(context.Background(), "acme/app"); len(off) != 1 {
		t.Fatalf("own: put off %v", off)
	}
	if l, err := app.taskLabel(ctx, "acme/app"); err != nil || l != "mine" {
		t.Fatalf("own: label %q, %v", l, err)
	}
	checker := SetupSettings{Store: app.Settings}
	if l, _ := checker.For("acme/app"); l != "mine" {
		t.Fatalf("own: checker label %q", l)
	}
	if q := checker.QuestionLabel("acme/app"); q != "asks" {
		t.Fatalf("own: checker question label %q", q)
	}
	h.set("acme/app", "43")
	if l, _ := checker.For("acme/app"); l != app.Settings.Base.Tasks.Label {
		t.Fatalf("replaced: checker label %q; want the server's", l)
	}
	if q := checker.QuestionLabel("acme/app"); q != app.Settings.Base.Tasks.QuestionLabel {
		t.Fatalf("replaced: checker question label %q; want the server's", q)
	}
	if off := app.putOff(context.Background(), "acme/app"); len(off) != 0 {
		t.Fatalf("replaced: put off %v", off)
	}
	if l, err := app.taskLabel(ctx, "acme/app"); err != nil || l != app.Settings.Base.Tasks.Label {
		t.Fatalf("replaced: label %q, %v; want the server's", l, err)
	}
	h.set("acme/app", "")
	if off := app.putOff(context.Background(), "acme/app"); len(off) != 0 {
		t.Fatalf("ID unknown: put off %v", off)
	}
	if _, err := app.taskLabel(ctx, "acme/app"); !errors.Is(err, settings.ErrRepoIDUnknown) {
		t.Fatalf("ID unknown: %v", err)
	}
	if l, check := checker.For("acme/app"); l != "" || check != CheckName {
		t.Fatalf("ID unknown: checker label %q, check %q; want no label", l, check)
	}
	if q := checker.QuestionLabel("acme/app"); q != "" {
		t.Fatalf("ID unknown: checker question label %q; want none (not checked)", q)
	}
	if code, msg := app.createTaskLabel(ctx, "acme/app", "octo"); code != http.StatusServiceUnavailable || !strings.Contains(msg, "try again") {
		t.Fatalf("ID unknown: create label %d %q", code, msg)
	}
}

// While the repository's ID can't be read, the Setup page says so and what
// to do next, and leaves out the task label's row: the checker looked for
// a label that may not be the repository's (#1124).
func TestSetupPageRepoIDUnknown(t *testing.T) {
	t.Parallel()

	app, h := idApp(t, func(st *settings.Settings) { st.Label = "mine" })
	label := row(setupcheck.KeyTaskLabel, setupcheck.Problem, "Tasks have a label")
	app.Setup = &fakeSetup{ok: true, checked: setupChecked, rows: []setupcheck.Row{
		label, row(setupcheck.KeyInstalled, setupcheck.Done, "Mergepace is installed")}}
	render := func() string {
		w := httptest.NewRecorder()
		app.renderSetupPage(w, httptest.NewRequest(http.MethodGet, "/r/acme/app/setup", nil), "acme/app", setupProblem{})
		return w.Body.String()
	}
	if body := render(); !strings.Contains(body, "Tasks have a label") || strings.Contains(body, "read this repository") {
		t.Fatalf("own: want the label row and no ID problem\n%s", body)
	}
	if n, _ := app.setupTab(t.Context(), "acme/app"); n != 1 {
		t.Fatalf("own: badge %d, want 1 (the label row)", n)
	}
	h.set("acme/app", "")
	if n, _ := app.setupTab(t.Context(), "acme/app"); n != 0 {
		t.Fatalf("ID unknown: badge %d; the task label's row counts", n)
	}
	body := render()
	if strings.Contains(body, "Tasks have a label") {
		t.Fatalf("ID unknown: the task label's row is shown\n%s", body)
	}
	if !strings.Contains(body, "Check that the code host is reachable, then try again") {
		t.Fatalf("ID unknown: no ID problem or next step\n%s", body)
	}
	if !strings.Contains(body, "Mergepace is installed") {
		t.Fatalf("ID unknown: other rows missing\n%s", body)
	}
}

// "Set for you" on the Merging page shows the settings of the repository
// with its current ID (#1124), and nothing while the ID can't be read.
func TestSetForYouRepoID(t *testing.T) {
	t.Parallel()

	app, h := idApp(t, func(st *settings.Settings) { st.DailyStarts = 3 })
	ctx := context.Background()
	budget := func() string {
		f := &mergeForm{}
		app.setForYou(ctx, "acme/app", app.Settings.Base.Merge, f)
		if f.Set.Limits == nil {
			return ""
		}
		return f.Set.Limits.Text
	}
	if b := budget(); !strings.HasSuffix(b, " · 3 agent starts a day") {
		t.Fatalf("own: %q", b)
	}
	h.set("acme/app", "43")
	if b := budget(); strings.Contains(b, " 3 agent starts") || b == "" {
		t.Fatalf("replaced: %q, want the server's", b)
	}
	h.set("acme/app", "")
	if rows := app.setForYou(ctx, "acme/app", app.Settings.Base.Merge, &mergeForm{}); rows != nil {
		t.Fatalf("ID unknown: %+v", rows)
	}
}
