package web

import (
	"context"
	"errors"
	"html"
	"io"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/codehost/gitlab"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/route"
)

// labRepo reads a repository on GitLab with one open change; its reads fail
// with err when set.
type labRepo struct{ err error }

func (labRepo) Info() (codehost.Info, bool) { return (&gitlab.Adapter{}).Info(), true }

func (r labRepo) DefaultBranch(context.Context, string, string) (string, error) { return "main", r.err }

func (r labRepo) OpenChanges(context.Context, string, string) ([]codehost.Change, error) {
	return []codehost.Change{{Number: 5, Title: "Faster search", HeadSHA: "abc123"}}, r.err
}

func (r labRepo) PullFiles(context.Context, string, string, int) ([]string, error) {
	return []string{"main.go"}, r.err
}

func (r labRepo) ChangesActiveSince(context.Context, string, string, time.Time) ([]codehost.Change, error) {
	return nil, r.err
}

func (r labRepo) CIRuns(context.Context, string, string, string, int) ([]codehost.Run, error) {
	return nil, r.err
}

func (r labRepo) QueuedRuns(context.Context, string, string) (int, error) { return 0, r.err }

// pageFrame is what every page shares around its content: its scripts, its
// menus and the list to pick a repository from, whose words are about the
// server's own app, not about the repository shown.
var pageFrame = regexp.MustCompile(`(?s)<script.*?</script>|<style.*?</style>|<p class="hint" id="repo-menu-missing">.*?</p>|<[^>]*>`)

// namesHost is each line of page's text that says word.
func namesHost(page, word string) (out []string) {
	for l := range strings.SplitSeq(html.UnescapeString(pageFrame.ReplaceAllString(page, "\n")), "\n") {
		if strings.Contains(l, word) {
			out = append(out, strings.TrimSpace(l))
		}
	}
	return out
}

// ownHostSite is a server with acme/app on the main host and awayRepo on
// GitLab, each read failing with err when set, and its pages' text by path.
func ownHostSite(t *testing.T, err error) (*Server, func(repo, path string) string) {
	t.Helper()
	app, _ := appCountingHost(t)
	leases, _ := lease.Open("")
	app.Router = &route.Router{Src: labRepo{err}, Leases: leases, Config: app.Config, Now: time.Now, SourceOf: func(repo string) route.Source {
		if repo == awayRepo {
			return labRepo{err}
		}
		return nil
	}}
	// The Report's saved facts come from the router, which reads the host
	// and so would answer "it is answering" before the page says it isn't.
	app.readReportFactsFn = func(context.Context, string) (reportFacts, bool) { return reportFacts{}, false }
	srv := newSite()
	t.Cleanup(srv.Close)
	mountApp(t, srv, app)
	return app, func(repo, path string) string {
		t.Helper()
		resp, err := http.Get(srv.URL + "/r/" + repo + path)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusNotFound {
			t.Fatalf("%s%s: %d, %v", repo, path, resp.StatusCode, err)
		}
		return string(b)
	}
}

// ownHostPages are the repository's page, Work and Report, with the parts
// they read behind them.
var ownHostPages = []string{"/today", "/live", "/tasks", "/tasks/board", "/report", "/report/part?days=7"}

// Work, Report and the repository's page name the repository's own code host,
// also after a failed read, while it can't be read and while it isn't
// answering. On the main host they say what they said.
func TestPagesNameTheRepositorysOwnHost(t *testing.T) {
	t.Parallel()
	const failed, busy = "Couldn't read this repository from %s just now.", "%s isn't answering."
	// seen keeps e as the last read of the host, too new to read again.
	seen := func(e hostEntry) func(*Server, string, *liveData) {
		return func(app *Server, repo string, _ *liveData) {
			app.mu.Lock()
			defer app.mu.Unlock()
			now := e // each subtest's own: they run side by side
			now.checked = app.Now().Add(time.Minute)
			app.hostSeen = map[string]hostEntry{repo: now}
		}
	}
	for name, c := range map[string]struct {
		err  error
		says map[string]string // by path, with %s for the host
		set  func(app *Server, repo string, d *liveData)
	}{
		"read": {says: map[string]string{"/report": "days from %s:"}},
		"a failed read": {err: errors.New("boom"), says: map[string]string{
			"/live": failed, "/tasks": "Couldn't read everything from %s just now", "/tasks/board": "Couldn't read everything from %s just now"}},
		"limited":       {says: map[string]string{"/live": "Waiting for %s"}, set: func(_ *Server, _ string, d *liveData) { d.Limited, d.Limit = true, "The limit is used up." }},
		"not answering": {says: map[string]string{"/today": busy, "/report": busy}, set: seen(hostEntry{slow: true})},
		"can't be read": {says: map[string]string{"/today": "open this repository. The likely reasons:"}, set: seen(hostEntry{unread: true})},
	} {
		for repo, host := range map[string]string{awayRepo: "GitLab", "acme/app": "GitHub"} {
			t.Run(name+"/"+host, func(t *testing.T) {
				t.Parallel()
				app, page := ownHostSite(t, c.err)
				d := liveData{Repo: repo}
				if c.set != nil {
					c.set(app, repo, &d)
				} else if d, _ = app.computeLive(context.Background(), repo); (d.Err != "") != (c.err != nil) {
					t.Fatalf("the cards' read: %q", d.Err)
				}
				seedCards(app, d)
				for _, path := range ownHostPages {
					body := page(repo, path)
					if repo == awayRepo {
						for _, l := range namesHost(body, "GitHub") {
							t.Errorf("%s says %q", path, l)
						}
						if strings.Contains(body, "github.com/"+repo) {
							t.Errorf("%s links to the main host's %s", path, repo)
						}
					}
					want := strings.ReplaceAll(c.says[path], "%s", host)
					if want != "" && len(namesHost(body, want)) == 0 {
						t.Errorf("%s doesn't say %q:\n%s", path, want, strings.Join(namesHost(body, host), "\n"))
					}
				}
			})
		}
	}
}

// The Report's sentences about its reads, in each state, name the
// repository's own host. The card for the calls to the main host's API isn't
// there for a connection whose calls aren't counted.
func TestReportNamesTheRepositorysOwnHost(t *testing.T) {
	t.Parallel()
	app, _ := ownHostSite(t, nil)
	lab := (&gitlab.Adapter{}).Info()
	for title, host := range map[string]*codehost.Info{"GitLab": &lab, "GitHub": nil, "its code host": {Title: "its code host"}} {
		noDB := &reportStatsView{host: host, NoDatabase: true}
		body := func(state string) *reportBody {
			return &reportBody{Repo: "acme/web", Days: 7, State: state, host: host}
		}
		newer := body("ready")
		newer.NewerSoon = true
		for want, part := range map[string]struct {
			name string
			data any
		}{
			"the read from %s stopped.":                 {"report-download", body("failed")},
			"reading from %s · About a minute":          {"report-download", body("reading")},
			"reading the newest numbers from %s ·":      {"report-download", newer},
			"The numbers below come from %s's history.": {"report-notes", noDB},
		} {
			var b strings.Builder
			if err := app.pageTemplates("report").ExecuteTemplate(&b, part.name, part.data); err != nil {
				t.Fatal(err)
			}
			if want = strings.ReplaceAll(want, "%s", title); len(namesHost(b.String(), want)) == 0 {
				t.Errorf("%s doesn't say %q:\n%s", part.name, want, b.String())
			}
			if host != nil && strings.Contains(b.String(), "GitHub") {
				t.Errorf("%s names GitHub:\n%s", part.name, b.String())
			}
		}
	}
	for repo, src := range map[string]route.Source{awayRepo: labRepo{}, "acme/app": app.GitHub} {
		app.Router.Src = app.GitHub
		if got := app.reportCallsFor(context.Background(), repo); (got != nil) != (src == route.Source(app.GitHub)) {
			t.Errorf("%s: calls card %+v", repo, got)
		}
	}
}
