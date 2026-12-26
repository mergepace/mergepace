package web

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/auth"
	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/route"
)

const testKey = "00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff"

func tokenServer(t *testing.T) (*Server, *httptest.Server) {
	t.Helper()
	w := newWebTest(t, withGitHub(fakeHost(t)), withTokens())
	return w.App, w.Srv
}

func call(t *testing.T, method, u, token, body string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(method, u, strings.NewReader(body))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// keySite is a signed-in Mergepace whose GitHub fails reading acme/app
// while fail is set.
func keySite(t *testing.T) (app *Server, site *httptest.Server, c *http.Client, fail *atomic.Bool) {
	t.Helper()
	inner := fakeOAuth(t)
	t.Cleanup(inner.Close)
	u, _ := url.Parse(inner.URL)
	proxy := httputil.NewSingleHostReverseProxy(u)
	fail = new(atomic.Bool)
	gh := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// A failed read fails the repository's check and the person's list
		// of repositories alike: a yes kept from the list would let the page
		// paint without ever reading the repository.
		if fail.Load() && (r.URL.Path == "/repos/acme/app" || strings.HasPrefix(r.URL.Path, "/user/installations")) {
			http.Error(w, "try later", http.StatusBadGateway)
			return
		}
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(gh.Close)
	host := fakeHost(t)
	t.Cleanup(host.Close)
	client := &github.Client{BaseURL: host.URL, HTTP: host.Client()}
	app, err := New(client, config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	store, _ := lease.Open("")
	app.Router = &route.Router{Src: client, Leases: store, Config: config.Default(), Now: time.Now}
	app.Tokens, _ = agenttoken.NewSigner(testKey)
	site = httptest.NewUnstartedServer(nil)
	a, err := auth.New(auth.Config{ClientID: "cid", ClientSecret: "sec", PublicURL: "http://" + site.Listener.Addr().String(),
		GitHubURL: gh.URL, APIURL: gh.URL, HTTP: githubtest.HTTP(gh)})
	if err != nil {
		t.Fatal(err)
	}
	app.Auth = a
	mountApp(t, site, app)
	site.Start()
	t.Cleanup(site.Close)
	c, _ = signIn(t, site, "good")
	return app, site, c, fail
}

// plantKey keeps a just-made key for acme/app, made by user, and returns
// the browser's cookie value for it.
func plantKey(t *testing.T, app *Server, user string) string {
	t.Helper()
	rec := httptest.NewRecorder()
	app.keepNewKey(rec, httptest.NewRequest(http.MethodPost, "/connect/tokens", nil),
		newKey{Token: agenttoken.Prefix + "planted", Expires: time.Now().Add(time.Hour), Repo: "acme/app", User: user})
	for _, ck := range rec.Result().Cookies() {
		if ck.Name == newKeyCookie {
			return ck.Value
		}
	}
	t.Fatal("no cookie for the new key")
	return ""
}

func keyPage(t *testing.T, c *http.Client, method, u, id string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(method, u, nil)
	req.AddCookie(&http.Cookie{Name: newKeyCookie, Value: id})
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// tokenForm sends a form from this site (origin) with client c and, like a
// browser, follows a 303 answer to the page it leads to (with the cookies
// it set, also when c keeps none).
func tokenForm(t *testing.T, c *http.Client, u, origin string, v url.Values) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, u, strings.NewReader(v.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	once := *c
	once.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := once.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusSeeOther {
		next, err := req.URL.Parse(resp.Header.Get("Location"))
		if err != nil {
			t.Fatal(err)
		}
		get, _ := http.NewRequest(http.MethodGet, next.String(), nil)
		if c.Jar == nil {
			for _, ck := range resp.Cookies() {
				get.AddCookie(&http.Cookie{Name: ck.Name, Value: ck.Value})
			}
		}
		resp, err = once.Do(get)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
	}
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// keyHXPost posts form v to u as htmx does from the page (HX-Request), with
// origin when set, and follows no redirect.
func keyHXPost(t *testing.T, c *http.Client, u, origin string, v url.Values) (*http.Response, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, u, strings.NewReader(v.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Request", "true")
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	once := *c
	once.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := once.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

// keysBlock fails t unless resp is the "Access keys" block alone.
func keysBlock(t *testing.T, resp *http.Response, body string) {
	t.Helper()
	blockAlone(t, resp, body, `<section id="keys-card"`, `id="yours-card"`)
}

// blockAlone fails t unless resp is one block of a page, which starts with
// start: 200, never kept by the browser, with neither the rest of the page
// nor other in it.
func blockAlone(t *testing.T, resp *http.Response, body, start, other string) {
	t.Helper()
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Cache-Control") != "no-store" ||
		!strings.HasPrefix(body, start) || strings.Contains(body, "<html") || strings.Contains(body, other) {
		t.Fatalf("not %s alone: %d no-store=%q %.300s", start, resp.StatusCode, resp.Header.Get("Cache-Control"), body)
	}
}
