package web

import (
	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/mergepace/mergepace/internal/github"
)

// stallRouter points app's router at a copy of its GitHub that stalls,
// while stall is on, until release closes (or the caller gives up): only
// the router's reads of the repository stall, not sign-in or access checks.
// reads counts the router's reads.
type stalledHost struct {
	mu      sync.Mutex
	stall   bool
	release chan struct{}
	reads   int
}

func stallRouter(t *testing.T, app *Server) *stalledHost {
	t.Helper()
	sh := &stalledHost{release: make(chan struct{})}
	to, err := url.Parse(app.GitHub.BaseURL)
	if err != nil {
		t.Fatal(err)
	}
	fwd := httputil.NewSingleHostReverseProxy(to)
	fwd.Transport = app.GitHub.HTTP.Transport
	host := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sh.mu.Lock()
		sh.reads++
		stall := sh.stall
		sh.mu.Unlock()
		if stall {
			select {
			case <-sh.release:
			case <-r.Context().Done():
				return
			}
		}
		fwd.ServeHTTP(w, r)
	}))
	t.Cleanup(host.Close)
	t.Cleanup(sh.free)
	app.Router.Src = &github.Client{BaseURL: host.URL, HTTP: githubtest.HTTP(host)}
	return sh
}

func (sh *stalledHost) on() { sh.mu.Lock(); sh.stall = true; sh.mu.Unlock() }

func (sh *stalledHost) free() {
	sh.mu.Lock()
	defer sh.mu.Unlock()
	select {
	case <-sh.release:
	default:
		close(sh.release)
	}
}

func (sh *stalledHost) count() int { sh.mu.Lock(); defer sh.mu.Unlock(); return sh.reads }

// postFor posts a page form without script: the answer's status and
// where it goes.
func postFor(t *testing.T, c *http.Client, site, path string, v url.Values) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, site+path, strings.NewReader(v.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", site)
	cc := *c
	cc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := cc.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, resp.Body)
	return resp.StatusCode, resp.Header.Get("Location")
}

// needsCard is the "What this repository needs" card in page.
func needsCard(t *testing.T, page string) string {
	t.Helper()
	i := strings.Index(page, `<section class="card" id="needs-card"`)
	if i < 0 {
		t.Fatalf("no needs card:\n%s", page)
	}
	j := strings.Index(page[i:], "</section>")
	return page[i : i+j+len("</section>")]
}

// #3173: after Pause or Resume the router reads the repository again
// (Invalidate). The redirected Agents page doesn't wait for that read
// while GitHub stalls: it shows the last plan known at once, and asks the
// needs part for the fresh one, which waits for the read and asks no more.
func TestAgentsPageDoesntWaitOnSlowReads(t *testing.T) {
	t.Parallel()

	srv, app, _, c := signedInMergeSite(t)
	sh := stallRouter(t, app)
	const loadPart = `hx-get="/r/acme/app/agents/needs" hx-trigger="load"`

	// A first load reads the repository and keeps what it read.
	code, page := getTeamWarm(t, c, app, srv.URL+"/r/acme/app/agents")
	if code != http.StatusOK || sh.count() == 0 {
		t.Fatalf("first load: %d, %d reads", code, sh.count())
	}
	first := needsCard(t, page)
	if strings.Contains(first, loadPart) || strings.Contains(first, "can't work this out") || !strings.Contains(first, "<h2 id=\"needs\">Needs you</h2>") {
		t.Fatalf("first load's card:\n%s", first)
	}
	_, kept, ok := app.agentsPlanCache().last("Acme/App")
	if !ok {
		t.Fatal("the first load's plan wasn't kept")
	}

	sh.on()
	for _, step := range []struct{ path, agent string }{{"pause", "octo/builder-a"}, {"resume", "octo/builder-a"}} {
		code, loc := postFor(t, c, srv.URL, "/r/acme/app/agents/"+step.path, url.Values{"agent": {step.agent}})
		if code != http.StatusSeeOther || loc != "/r/acme/app/agents" {
			t.Fatalf("%s: %d to %q", step.path, code, loc)
		}
		// The page it goes back to, while the read after it stalls.
		code, page := get(t, c, srv.URL+onTeam(loc))
		if code != http.StatusOK {
			t.Fatalf("after %s: %d", step.path, code)
		}
		card := needsCard(t, page)
		if !strings.Contains(card, loadPart) {
			t.Errorf("after %s the card doesn't ask for the fresh read:\n%s", step.path, card)
		}
		if strings.Replace(card, " "+loadPart+` hx-target="this" hx-swap="outerHTML"`, "", 1) != first {
			t.Errorf("after %s the card isn't the last one known:\n%s\nwant\n%s", step.path, card, first)
		}
	}

	// Once GitHub answers, the part shows the fresh read and asks no more.
	sh.free()
	_, part := getHX(t, c, srv.URL+"/r/acme/app/agents/needs")
	if !strings.HasPrefix(part, `<section class="card" id="needs-card"`) || strings.Contains(part, "hx-get") || strings.Contains(part, "<html") ||
		strings.Contains(part, "can't work this out") || !strings.Contains(part, "Needs you") {
		t.Fatalf("needs part:\n%s", part)
	}
	if _, at, _ := app.agentsPlanCache().last("acme/app"); !at.After(kept) {
		t.Errorf("the part didn't keep the fresh plan: made %v, first %v", at, kept)
	}
	// Without script the part's address is the page.
	nc := *c
	nc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	if resp, err := nc.Get(srv.URL + "/r/acme/app/agents/needs"); err != nil || resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/r/acme/app/agents" {
		t.Fatalf("needs part without script: %v %v", resp, err)
	} else {
		resp.Body.Close()
	}
}
