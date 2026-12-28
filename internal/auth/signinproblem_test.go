package auth

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// said is what a Problem or LinkProblem was asked to show.
type said struct {
	code          int
	next, problem string
}

// problemWorld is a linkWorld that keeps what its sign-ins (signIn) and
// links (link) were told to say, whose GitHub refuses the code "bad" and
// doesn't say whose the code "nobody" is.
type problemWorld struct {
	*linkWorld
	signIn, link *said
}

func newProblemWorld(t *testing.T) *problemWorld {
	t.Helper()
	mem := &memBackend{rows: map[string]SavedSession{}}
	pw := &problemWorld{linkWorld: newLinkWorld(t, mem, mem)}
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		switch {
		case r.URL.Path == "/login/oauth/access_token" && r.Form.Get("code") == "bad":
			fmt.Fprint(w, `{"error":"bad_verification_code","error_description":"words from GitHub"}`)
		case r.URL.Path == "/login/oauth/access_token":
			fmt.Fprintf(w, `{"access_token":"gho_%s","expires_in":28800}`, r.Form.Get("code"))
		case r.Header.Get("Authorization") == "Bearer gho_nobody":
			http.Error(w, "words from GitHub", http.StatusInternalServerError)
		default:
			fmt.Fprint(w, `{"login":"octo","id":7}`)
		}
	}))
	t.Cleanup(gh.Close)
	pw.s.cfg.GitHubURL, pw.s.cfg.APIURL, pw.s.cfg.HTTP = gh.URL, gh.URL, gh.Client()
	pw.s.Problem = func(w http.ResponseWriter, _ *http.Request, code int, next, problem string) {
		pw.signIn = &said{code, next, problem}
		w.WriteHeader(code)
	}
	pw.s.LinkProblem = func(w http.ResponseWriter, _ *http.Request, code int, problem string) {
		pw.link = &said{code: code, problem: problem}
		w.WriteHeader(code)
	}
	return pw
}

// login starts a sign-in going to /connect: the answer, with its cookie,
// and its state.
func (pw *problemWorld) login(t *testing.T) (*httptest.ResponseRecorder, string) {
	t.Helper()
	w := httptest.NewRecorder()
	pw.s.Login(w, httptest.NewRequest(http.MethodGet, "/login/github?next=%2Fconnect", nil))
	return w, stateIn(t, w.Header().Get("Location"))
}

func stateIn(t *testing.T, to string) string {
	t.Helper()
	u, err := url.Parse(to)
	if err != nil || !ValidID(u.Query().Get("state")) {
		t.Fatalf("no state in %q", to)
	}
	return u.Query().Get("state")
}

// A GitHub sign-in that fails says why through Problem, with its status
// and the page asked for first, and never in GitHub's words.
func TestSignInProblems(t *testing.T) {
	t.Parallel()
	const words = "error_description=words+from+GitHub&next=%2Fevil&state="
	for name, c := range map[string]struct {
		query string
		after time.Duration
		db    func(*memBackend, time.Time) // what the database is like then
		code  int
		says  string
	}{
		"expired":           {"code=x&", stateTTL + time.Second, nil, http.StatusBadRequest, "This sign-in has expired"},
		"cancelled":         {"error=access_denied&", 0, nil, http.StatusForbidden, "cancelled on GitHub"},
		"no code":           {"", 0, nil, http.StatusBadRequest, "didn't send a sign-in code"},
		"GitHub refuses it": {"code=bad&", 0, nil, http.StatusBadGateway, "Couldn't finish signing in with GitHub"},
		"nobody's account":  {"code=nobody&", 0, nil, http.StatusBadGateway, "Couldn't read your GitHub account"},
		"signed out since":  {"code=x&", 0, func(m *memBackend, now time.Time) { m.endedAt = now }, http.StatusConflict, MsgSignedOutSince},
		"no database":       {"code=x&", 0, func(m *memBackend, _ time.Time) { m.fail = true }, http.StatusServiceUnavailable, MsgCantSignIn},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pw := newProblemWorld(t)
			start, state := pw.login(t)
			*pw.now = pw.now.Add(c.after)
			if c.db != nil {
				c.db(pw.db, *pw.now)
			}
			w := httptest.NewRecorder()
			pw.s.Callback(w, req(http.MethodGet, "/auth/callback?"+c.query+words+state, "", start))
			got := pw.signIn
			if got == nil || got.code != c.code || got.next != "/connect" || !strings.Contains(got.problem, c.says) || strings.Contains(got.problem, "words from") {
				t.Fatalf("said %+v (answered %d); want %d %q, back to /connect", got, w.Code, c.code, c.says)
			}
			if cookieOf(w, "mp_session") != "" || cookieOf(w, "mp_state") != "" {
				t.Fatal("a failed sign-in signed in, or can be used again")
			}
		})
	}
}

// A sign-in may take 30 minutes, once. A state that isn't this browser's,
// or a cookie this server didn't sign, never says which page to go to.
func TestSignInLastsAndIsBound(t *testing.T) {
	t.Parallel()
	pw := newProblemWorld(t)
	start, state := pw.login(t)
	*pw.now = pw.now.Add(29 * time.Minute)
	w := httptest.NewRecorder()
	pw.s.Callback(w, req(http.MethodGet, "/auth/callback?code=x&state="+state, "", start))
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/connect" || cookieOf(w, "mp_session") == "" {
		t.Fatalf("a sign-in of 29 minutes: %d to %q, said %+v", w.Code, w.Header().Get("Location"), pw.signIn)
	}
	if cookieOf(w, "mp_state") != "" {
		t.Fatal("the sign-in can be used again")
	}

	start, state = pw.login(t)
	own := cookieOf(start, "mp_state")
	forged := own[:len(own)-1] + map[bool]string{true: "1", false: "0"}[strings.HasSuffix(own, "0")]
	for name, c := range map[string]struct{ cookie, state string }{
		"another browser's state": {own, strings.Repeat("b", 64)},
		"no state":                {own, ""},
		"no cookie":               {"", state},
		"a forged cookie":         {forged, state},
	} {
		pw.signIn = nil
		r := req(http.MethodGet, "/auth/callback?code=x&next=%2Fevil&state="+c.state, "")
		if c.cookie != "" {
			r.AddCookie(&http.Cookie{Name: "mp_state", Value: c.cookie})
		}
		w := httptest.NewRecorder()
		pw.s.Callback(w, r)
		if pw.signIn == nil || pw.signIn.code != http.StatusBadRequest || pw.signIn.next != "" || cookieOf(w, "mp_session") != "" {
			t.Errorf("%s: said %+v; want 400 and no page", name, pw.signIn)
		}
	}
}

// A link that fails says so through LinkProblem, that nothing was linked,
// and never in GitHub's words; one may take 30 minutes too.
func TestLinkProblems(t *testing.T) {
	t.Parallel()
	const words = "error_description=words+from+GitHub&state="
	for name, c := range map[string]struct {
		query string
		after time.Duration
		sid   string // the session it comes back to; "" for the one that started it
		code  int
		says  string
	}{
		"in time":           {"code=x&", 29 * time.Minute, "", http.StatusSeeOther, ""},
		"too late":          {"code=x&", stateTTL, "", http.StatusBadRequest, "took too long"},
		"signed out":        {"code=x&", 0, strings.Repeat("e", 64), http.StatusBadRequest, "no longer signed in"},
		"cancelled":         {"error=access_denied&", 0, "", http.StatusForbidden, "cancelled on GitHub"},
		"no code":           {"", 0, "", http.StatusBadRequest, "didn't send a sign-in code"},
		"GitHub refuses it": {"code=bad&", 0, "", http.StatusBadGateway, "Couldn't finish"},
		"nobody's account":  {"code=nobody&", 0, "", http.StatusBadGateway, "Couldn't read your GitHub account"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pw := newProblemWorld(t)
			start := httptest.NewRecorder()
			to, err := pw.s.StartLink(start, req(http.MethodPost, "/account/link/github", pw.sid))
			if err != nil {
				t.Fatal(err)
			}
			*pw.now = pw.now.Add(c.after)
			sid := c.sid
			if sid == "" {
				sid = pw.sid
			}
			w := httptest.NewRecorder()
			pw.s.Callback(w, req(http.MethodGet, "/auth/callback?"+c.query+words+stateIn(t, to), sid, start))
			if w.Code != c.code || pw.signIn != nil {
				t.Fatalf("answered %d, sign-in said %+v; want %d", w.Code, pw.signIn, c.code)
			}
			if c.says == "" {
				if pw.link != nil || cookieOf(w, "mp_link_proof") == "" {
					t.Fatalf("a link in time: said %+v", pw.link)
				}
				return
			}
			if pw.link == nil || !strings.Contains(pw.link.problem, c.says) || !strings.Contains(pw.link.problem, "Nothing was linked.") ||
				strings.Contains(pw.link.problem, "words from") || cookieOf(w, "mp_link_proof") != "" {
				t.Fatalf("said %+v; want %q and nothing linked", pw.link, c.says)
			}
		})
	}
}
