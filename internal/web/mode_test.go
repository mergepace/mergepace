package web

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/settings"
)

// setModeForTest saves repo's mode directly, as an admin's change would.
func setModeForTest(t *testing.T, app *Server, repo, mode string) {
	t.Helper()
	if _, _, err := app.Settings.Update(repo, func(st *settings.Settings) { st.Mode = mode }); err != nil {
		t.Fatal(err)
	}
	app.forgetMerge(repo)
}

func posted(h *prHost) []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.posted...)
}

// mustStartText is the builder role text start_info would give for
// acme/app now.
func mustStartText(t *testing.T, app *Server) string {
	t.Helper()
	if _, known := app.modeOf("acme/app"); !known {
		t.Fatal("mode not known")
	}
	return app.builderText(context.Background(), "acme/app")
}

// lateMergeApp is a server in Hand out work at now whose git host has
// merged pull requests: #12 an agent's, merged by its own account an hour
// ago; #13 a person's; #14 an agent's merged 3 days ago; #15 an agent
// branch from a fork; #16 an agent's merged 10 minutes ago; #17 an
// agent's merged by a person an hour ago; #18 an agent's merged an hour
// ago by bot-b, another agent's account.
func lateMergeApp(t *testing.T, now time.Time) *Server {
	t.Helper()
	gh := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		pull := func(n int, ref, author, by, head string, at time.Time) {
			fmt.Fprintf(w, `{"number":%d,"state":"closed","merged":true,"merged_by":{"login":%q},"merged_at":%q,`+
				`"user":{"login":%q},"head":{"ref":%q,"sha":"abc","repo":{"full_name":%q}},"base":{"ref":"main","repo":{"full_name":"acme/app"}}}`,
				n, by, at.Format(time.RFC3339), author, ref, head)
		}
		switch r.URL.Path {
		case "/repos/acme/app":
			io.WriteString(w, `{"id":1,"full_name":"acme/app","default_branch":"main"}`)
		case "/repos/acme/app/pulls/12":
			pull(12, "claude/12-x", "bot-a", "bot-a", "acme/app", now.Add(-time.Hour))
		case "/repos/acme/app/pulls/13":
			pull(13, "fix-docs", "octo", "octo", "acme/app", now.Add(-time.Hour))
		case "/repos/acme/app/pulls/14":
			pull(14, "claude/14-x", "bot-a", "bot-a", "acme/app", now.Add(-72*time.Hour))
		case "/repos/acme/app/pulls/15":
			pull(15, "claude/15-x", "bot-a", "bot-a", "someone/app", now.Add(-time.Hour))
		case "/repos/acme/app/pulls/16":
			pull(16, "claude/16-x", "bot-a", "bot-a", "acme/app", now.Add(-10*time.Minute))
		case "/repos/acme/app/pulls/17":
			pull(17, "claude/17-x", "bot-a", "octo", "acme/app", now.Add(-time.Hour))
		case "/repos/acme/app/pulls/18":
			pull(18, "claude/18-x", "bot-a", "bot-b", "acme/app", now.Add(-time.Hour))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(gh.Close)
	app, err := New(&github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}, config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	app.Now = func() time.Time { return now }
	app.Settings = &settings.Store{Base: app.Config}
	setModeForTest(t, app, "acme/app", settings.ModeHandOut)
	return app
}

// readMerged makes the pull request read can_merge makes, for each of
// the numbers of the merged pull requests.
func readMerged(t *testing.T, app *Server, numbers ...int) {
	t.Helper()
	for _, n := range numbers {
		if _, _, _, err := app.prFactsListed(context.Background(), "acme/app", n); !errors.Is(err, errClosed) {
			t.Fatalf("#%d: %v", n, err)
		}
	}
}

// #1448 with the trust design's Watch only (#1016): a repository the app
// was installed on starts on Small and in Watch only from the installation
// event alone (#1771), and the first run, seeing it installed afterwards,
// changes nothing more.
func TestInstalledByWebhookStartsSmallAndWatching(t *testing.T) {
	t.Parallel()

	s, _, page, _, _ := watchApp(t)
	s.noteInstallation("installation", "created", []repoRef{{FullName: "acme/app"}}, nil, nil)
	usage := func() string {
		return settings.UsageOf(s.Settings.Config("acme/app"), s.Settings.For("acme/app").Reviewers())
	}
	waitUntil(t, "the usage to become small", func() bool { return usage() == settings.UsageSmall })
	if st, _ := s.Settings.Get("acme/app"); st.UpdatedBy != newRepoBy || st.Mode != settings.ModeWatch {
		t.Fatalf("after the event: %+v", st)
	}

	page("/installed?setup_action=install&installation_id=7")
	if m, known := s.modeOf("acme/app"); !known || m != settings.ModeWatch {
		t.Fatalf("mode %q (known %v), want Watch only", m, known)
	}
	if got := usage(); got != settings.UsageSmall {
		t.Fatalf("usage after Watch only: %q, want small", got)
	}
	if ch := modeChanges(s); len(ch) != 1 || ch[0].Agent != newRepoBy {
		t.Fatalf("mode changes: %+v", ch)
	}
}

// fileModeSite is mergeSite with the server file's mode: and lock.mode set
// (#1160).
func fileModeSite(t *testing.T, mode, lock string) *Server {
	t.Helper()
	_, app, _ := mergeSite(t)
	app.Config.Mode = mode
	app.Config.Lock.Modes = map[string]string{"mode": lock}
	return app
}
