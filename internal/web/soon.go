package web

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"sync"
	"time"
)

// Every page shows something within a second or two (AGENTS.md), however
// slow the code host is. A page of soonPages is built as always, off to the
// side: done within soonWait, it is the answer, as before. If not, the
// person gets the page's frame with "Reading…" at once, which says nothing
// about the repository, and the frame asks for the same page again (app.js,
// data-page-soon): that request waits for the build under way, so nothing
// is read twice, and swaps the page in. Every check of who may see what
// runs in the build, unchanged.

const (
	// soonWait is how long a page may take before its frame answers.
	soonWait = 900 * time.Millisecond
	// soonAskWait is how long the frame's own request waits for the build.
	soonAskWait = 50 * time.Second
	// soonBuildFor bounds one build.
	soonBuildFor = 2 * time.Minute
	// soonKeep is how long a finished build waits for the frame that asked.
	soonKeep = 10 * time.Second
	// soonMost bounds the builds kept or running; past it a page is built
	// as it was before, with its reader waiting.
	soonMost = 300
	// soonHeader marks the frame's own request.
	soonHeader = "Mp-Page-Soon"
)

// soonPages are the pages that read the code host before they can answer.
var soonPages = map[string]bool{
	"GET /{$}":                              true,
	"GET /r/{owner}/{name}/today":           true,
	"GET /r/{owner}/{name}/tasks":           true,
	"GET /r/{owner}/{name}/task/{id}":       true,
	"GET /r/{owner}/{name}/pr/{n}":          true,
	"GET /r/{owner}/{name}/team":            true,
	"GET /r/{owner}/{name}/rules":           true,
	"GET /r/{owner}/{name}/rules/customize": true,
	"GET /r/{owner}/{name}/rules/merge":     true,
	"GET /r/{owner}/{name}/rules/loaded":    true,
	"GET /r/{owner}/{name}/decisions":       true,
	"GET /r/{owner}/{name}/report":          true,
	"GET /r/{owner}/{name}/security":        true,
	"GET /r/{owner}/{name}/setup":           true,
	"GET /r/{owner}/{name}/stop":            true,
	"GET /w/{owner}":                        true,
	"GET /w/{owner}/rules":                  true,
	"GET /w/{owner}/projects":               true,
	"GET /w/{owner}/people":                 true,
	"GET /w/{owner}/team":                   true,
	"GET /w/{owner}/settings":               true,
	"GET /w/{owner}/model-key":              true,
	"GET /w/{owner}/p/{project}":            true,
	"GET /w/{owner}/p/{project}/rules":      true,
	"GET /w/{owner}/p/{project}/team":       true,
	"GET /w/{owner}/p/{project}/people":     true,
}

// soonBuild is one page being built for one person.
type soonBuild struct {
	done chan struct{}
	fw   *flightWriter
	at   time.Time // when it finished; zero while it runs
}

// over says the build has finished.
func (b *soonBuild) over() bool {
	select {
	case <-b.done:
		return true
	default:
		return false
	}
}

// soonSet is the builds, by address and credentials. The zero value is ready.
type soonSet struct {
	mu sync.Mutex
	m  map[string]*soonBuild
	// late, when set, says when the wait is over in place of soonWait and
	// soonAskWait (tests); nil is never.
	late func(asked bool) <-chan time.Time
}

// join is the build for key: the one there, or a new one the caller starts.
// It is nil when too many are kept.
func (b *soonSet) join(key string, now time.Time) (bd *soonBuild, start bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for k, x := range b.m {
		if !x.at.IsZero() && now.Sub(x.at) >= soonKeep {
			delete(b.m, k)
		}
	}
	if bd := b.m[key]; bd != nil {
		return bd, false
	}
	if len(b.m) >= soonMost {
		return nil, false
	}
	if b.m == nil {
		b.m = map[string]*soonBuild{}
	}
	bd = &soonBuild{done: make(chan struct{})}
	b.m[key] = bd
	return bd, true
}

// finish marks bd over at now.
func (b *soonSet) finish(bd *soonBuild, now time.Time) {
	b.mu.Lock()
	bd.at = now
	b.mu.Unlock()
	close(bd.done)
}

// take forgets bd: its page is handed over, once.
func (b *soonSet) take(key string, bd *soonBuild) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.m[key] == bd {
		delete(b.m, key)
	}
}

type soonKey struct{}

// soon answers h's page within soonWait, or its frame.
func (s *Server) soon(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || !soonPages[r.Pattern] || isHX(r) || r.Context().Value(soonKey{}) != nil {
			h(w, r)
			return
		}
		sum := sha256.Sum256([]byte(r.URL.RequestURI() + "\n" + r.Header.Get("Cookie") + "\n" + r.Header.Get("Authorization")))
		key := hex.EncodeToString(sum[:])
		bd, start := s.rulesFlights.soons.join(key, s.Now())
		if bd == nil {
			h(w, r)
			return
		}
		if start {
			ctx, cancel := context.WithTimeout(context.WithValue(context.WithoutCancel(r.Context()), soonKey{}, true), soonBuildFor)
			br := r.WithContext(ctx)
			s.goBackground("page", func() {
				defer cancel()
				fw := &flightWriter{h: http.Header{}}
				defer func() {
					if p := recover(); p != nil {
						s.Log.Error("page", "route", r.Pattern, "panic", p)
						fw = &flightWriter{h: http.Header{}, status: http.StatusInternalServerError}
						fw.b.WriteString("Something went wrong on this page. Reload it.")
					}
					if fw.status == 0 {
						fw.status = http.StatusOK
					}
					bd.fw = fw
					s.rulesFlights.soons.finish(bd, s.Now())
				}()
				h(fw, br)
			})
		}
		asked := r.Header.Get(soonHeader) != ""
		wait := pageWait(soonWait)
		if asked {
			wait = pageWait(soonAskWait)
		}
		t := time.NewTimer(wait)
		defer t.Stop()
		late := t.C
		if s.rulesFlights.soons.late != nil {
			late = s.rulesFlights.soons.late(asked)
		}
		if bd.over() {
			late = nil // the page is there: never its frame
		}
		select {
		case <-bd.done:
			s.rulesFlights.soons.take(key, bd)
			for k, v := range bd.fw.h {
				w.Header()[k] = v
			}
			w.WriteHeader(bd.fw.status)
			_, _ = w.Write(bd.fw.b.Bytes())
		case <-late:
			w.Header().Set("Cache-Control", "no-store")
			if asked {
				w.WriteHeader(http.StatusAccepted) // still building: the frame asks again
				return
			}
			s.renderSoon(w, r)
		case <-r.Context().Done():
		}
	}
}

// renderSoon draws the frame: the app bar, the repository's tabs when the
// address has one (its name is all it says), and "Reading…". It reads
// nothing from the code host.
func (s *Server) renderSoon(w http.ResponseWriter, r *http.Request) {
	repo := r.PathValue("owner") + "/" + r.PathValue("name")
	d := s.page(r, pageData{Title: "Reading…", Repos: s.repoListOf(r, true).repos, Error: "reading"})
	d.Error, d.SSO, d.SSOURL = "", false, ""
	if r.PathValue("name") != "" && validRepo(repo) {
		d.Title, d.Repo, d.Tab = repo, repo, firstPaintTabs[r.Pattern]
	}
	d.Checking = r.URL.RequestURI()
	s.render(w, "soon", "layout.html", d)
}
