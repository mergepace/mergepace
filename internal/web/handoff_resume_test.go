package web

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/interrupted"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/savework"
	"github.com/mergepace/mergepace/internal/store"
)

// resumeRoutes is a code host where the last run of #93 pushed feat/93 (p1)
// and saved more after it (s1), with pull request #4 open and lead asking
// for changes on it.
func resumeRoutes(saved string) map[string]string {
	const date = `"committer":{"date":"2026-12-28T09:00:00Z"}`
	return map[string]string{
		"/repos/acme/app/git/ref/heads/feat/93":         `{"ref":"refs/heads/feat/93","object":{"sha":"p1"}}`,
		"/repos/acme/app/git/ref/heads/" + saved:        `{"ref":"refs/heads/` + saved + `","object":{"sha":"s1"}}`,
		"/repos/acme/app/commits/p1":                    `{"sha":"p1","commit":{"message":"Half of it",` + date + `}}`,
		"/repos/acme/app/commits/s1":                    `{"sha":"s1","commit":{"message":"Save\n\nMergepace-Left-Out: .env (may hold a secret)",` + date + `}}`,
		"/repos/acme/app/compare/p1...s1":               `{"status":"ahead","ahead_by":1,"files":[{"filename":"web/new.go","status":"added"}]}`,
		"/repos/acme/app/compare/main...s1":             `{"status":"diverged","ahead_by":2,"files":[{"filename":"web/old.go","status":"modified"},{"filename":"web/new.go","status":"added"}]}`,
		"/repos/acme/app/compare/main...p1":             `{"status":"diverged","ahead_by":1,"files":[{"filename":"web/old.go","status":"modified"}]}`,
		"/repos/acme/app/commits/p1/check-runs":         `{"total_count":1,"check_runs":[{"id":1,"name":"lint","status":"completed","conclusion":"failure","head_sha":"p1","app":{"id":15368,"slug":"github-actions"}}]}`,
		"/repos/acme/app/commits/p1/status":             `{"state":"pending","total_count":0,"statuses":[]}`,
		"/repos/acme/app/pulls/4":                       `{"number":4,"state":"open","head":{"sha":"p1","ref":"feat/93"},"base":{"ref":"main"},"user":{"login":"builder","id":9}}`,
		"/repos/acme/app/pulls/4/reviews":               `[{"id":11,"state":"CHANGES_REQUESTED","commit_id":"p1","body":"Please fix the names.","user":{"login":"lead","id":5},"submitted_at":"2026-12-01T10:00:00Z"}]`,
		"/repos/acme/app/pulls/4/reviews/11/comments":   `[{"path":"web/old.go","line":7,"body":"rename this"}]`,
		"/repos/acme/app/collaborators/lead/permission": `{"permission":"write","user":{"login":"lead","id":5}}`,
		"/repos/acme/app/collaborators/lead":            ``,
		"/repos/acme/app/commits/p1/check-suites":       `{"total_count":0,"check_suites":[]}`,
		"/repos/acme/app":                               `{"full_name":"acme/app","default_branch":"main"}`,
		"/repos/acme/app/branches/main":                 `{"name":"main","commit":{"sha":"m1"}}`,
		"/repos/acme/app/actions/runs":                  `{"total_count":0,"workflow_runs":[]}`,
	}
}

// resumeApp is a server on that host, which remembers saved as #93's saved
// branch.
func resumeApp(t *testing.T, routes map[string]string, saved string) *Server {
	t.Helper()
	srv := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, ok := routes[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		if p := r.URL.Query().Get("page"); p != "" && p != "1" && strings.HasPrefix(body, "[") {
			body = "[]"
		}
		io.WriteString(w, body)
	}))
	app, _ := aboutCodeApp(t, false, "")
	app.Log = slog.New(slog.NewTextHandler(io.Discard, nil))
	app.GitHub = &github.Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv)}
	pushes := &fakeBranchPushes{}
	if err := pushes.SaveBranchPush(context.Background(), "acme/app", saved, app.Now().Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	app.BranchPushes = pushes
	return app
}

// The API's and the connector's answers carry the resume note for a task an
// earlier run left (docs/design/resume/README.md, section 4; #1473): its
// saved branch, the files changed, the checks and on which commit, the
// review findings, what the save left out and its own line; the
// instructions point to it. A task with no past has none, and one whose
// branches can't be read still has its stop and its line.
func TestHandoutHasTheResumeNote(t *testing.T) {
	t.Parallel()
	saved := savework.BranchFor("#93", "an earlier claim", time.Date(2026, 12, 28, 8, 0, 0, 0, time.UTC))
	stop := &interrupted.Stop{Task: "#93", Start: "s-7f3c01a9b2", Why: interrupted.WhyQuiet, At: time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)}
	for name, tc := range map[string]struct {
		past    *interrupted.Past
		change  func(app *Server, routes map[string]string)
		want    []string
		without []string
	}{
		"no past": {},
		"with a pull request": {past: &interrupted.Past{Stop: stop, Pushed: "feat/93", PR: 4, Main: "main", Line: "the page is left"},
			change: func(app *Server, _ map[string]string) {
				app.AgentChecks = &agentChecksMem{rows: map[string][]store.AgentCheck{agentChecksKey("acme/app", 4, "p1"): {{Name: "go vet", Passed: true}, {Name: "e2e", Skipped: true}, {Name: "gofmt"}}}}
			},
			want: []string{"Start from its saved branch " + saved + " (commit s1", "  - web/old.go\n  - web/new.go\n", "  - .env (may hold a secret)\n",
				"Checks on p1:\n  - lint: failed\n", "go vet (reported by the builder): passed", "e2e (reported by the builder): not run", "gofmt (reported by the builder): failed",
				"Review findings still open on #4:\n  - lead: Please fix the names.\n  - web/old.go:7: rename this\n", "Its own line about what is left:\n  - the page is left\n"},
			without: []string{"couldn't read"}},
		"its review can't be read": {past: &interrupted.Past{Stop: stop, Pushed: "feat/93", PR: 4, Main: "main"},
			change:  func(_ *Server, routes map[string]string) { delete(routes, "/repos/acme/app/pulls/4") },
			want:    []string{"couldn't read the review findings still open"},
			without: []string{"rename this"}},
		"nothing saved": {past: &interrupted.Past{Stop: stop, Pushed: "feat/93", Main: "main"},
			change:  func(app *Server, _ map[string]string) { app.BranchPushes = nil },
			want:    []string{"Start from the branch it pushed, feat/93 (commit p1", "  - web/old.go\n"},
			without: []string{saved, "web/new.go"}},
		"the saved branches can't be listed": {past: &interrupted.Past{Stop: stop, Pushed: "feat/93", Main: "main"},
			change:  func(app *Server, _ map[string]string) { app.BranchPushes.(*fakeBranchPushes).fail = true },
			want:    []string{"Start from the branch it pushed, feat/93 (commit p1"},
			without: []string{saved}},
		"nothing on the host": {past: &interrupted.Past{Stop: stop, Pushed: "feat/93", Main: "main", Line: "read the design"},
			change:  func(_ *Server, routes map[string]string) { clear(routes) },
			want:    []string{"on 2026-12-28 10:00 UTC", "found no branch with its work", "  - read the design\n"},
			without: []string{"Start from"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			routes := resumeRoutes(saved)
			app := resumeApp(t, routes, saved)
			if tc.change != nil {
				tc.change(app, routes)
			}
			res := assignedTo("#93", nil)
			res.Past = tc.past
			for from, out := range map[string]any{"API": handout(app, context.Background(), "acme/app", res, ""), "connector": assignedAnswer(app, context.Background(), "acme/app", res, "")} {
				b, err := json.Marshal(out)
				if err != nil {
					t.Fatal(err)
				}
				var got struct {
					ResumeNote   string `json:"resume_note"`
					ResumeStart  string `json:"resume_start"`
					Instructions string `json:"instructions"`
				}
				if err := json.Unmarshal(b, &got); err != nil {
					t.Fatal(err)
				}
				if has := tc.past != nil; (got.ResumeNote != "") != has || strings.HasPrefix(got.Instructions, resumeLine) != has || strings.Contains(string(b), "resume_note") != has {
					t.Fatalf("%s: note %q, instructions %q", from, got.ResumeNote, got.Instructions)
				}
				// The start that stopped, so a worker finds its folder (#1474).
				if want := map[bool]string{true: "s-7f3c01a9b2"}[tc.past != nil]; got.ResumeStart != want {
					t.Errorf("%s: resume_start %q, want %q", from, got.ResumeStart, want)
				}
				for _, w := range tc.want {
					if !strings.Contains(got.ResumeNote, w) {
						t.Errorf("%s: the note lacks %q:\n%s", from, w, got.ResumeNote)
					}
				}
				for _, w := range tc.without {
					if strings.Contains(got.ResumeNote, w) {
						t.Errorf("%s: the note has %q:\n%s", from, w, got.ResumeNote)
					}
				}
			}
		})
	}
	if p := (&Server{}).resumeOf(context.Background(), "acme/app", route.Result{Status: route.Wait, Past: &interrupted.Past{Stop: stop}}, savedPart{}); p != (resumePart{}) {
		t.Errorf("an answer with no task has a note: %+v", p)
	}
}
