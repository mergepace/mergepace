package web

import (
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

// backFromGitHub is GitHub's return for the sign-in start began, with
// query before its state, in c: the status and the page.
func backFromGitHub(t *testing.T, c *http.Client, site, start, query string) (int, string) {
	t.Helper()
	loc, err := url.Parse(start)
	if err != nil || loc.Query().Get("state") == "" {
		t.Fatalf("no sign-in to come back from: %q", start)
	}
	resp, err := c.Get(site + "/auth/callback?" + query + "&error_description=words+from+GitHub&state=" + loc.Query().Get("state"))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// A GitHub sign-in that fails ends on the Sign in page, with the reason
// and then Sign in with GitHub, going to the page asked for first.
func TestSignInProblemPage(t *testing.T) {
	t.Parallel()
	site, _, ahead := linkSite(t)
	for _, tc := range []struct {
		query string
		late  time.Duration
		code  int
		says  string
	}{
		{"code=good", 31 * time.Minute, http.StatusBadRequest, "This sign-in has expired"},
		{"error=access_denied", 0, http.StatusForbidden, "The sign-in was cancelled on GitHub."},
		{"code=bad", 0, http.StatusBadGateway, "finish signing in with GitHub"},
	} {
		c := noFollowT(t)
		resp, err := c.Get(site.URL + "/login/github?next=%2Fconnect")
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		ahead.Add(int64(tc.late))
		code, page := backFromGitHub(t, c, site.URL, resp.Header.Get("Location"), tc.query)
		_, after, said := strings.Cut(page, tc.says)
		if code != tc.code || !said || !strings.Contains(after, `href="/login/github?next=%2Fconnect"`) ||
			!strings.Contains(page, "<h1>Sign in or sign up</h1>") || strings.Contains(page, "words from") {
			t.Errorf("%s: %d, want %d saying %q above Sign in with GitHub:\n%s", tc.query, code, tc.code, tc.says, page)
		}
		// The same return again, its cookie used up, names no page.
		if code, page := backFromGitHub(t, c, site.URL, resp.Header.Get("Location"), tc.query+"&next=%2Fconnect"); code != http.StatusBadRequest ||
			!strings.Contains(page, `href="/login/github"`) {
			t.Errorf("%s again: %d", tc.query, code)
		}
	}
}

// A link that fails says so on the account page, or on the Sign in page
// when nobody is signed in any more.
func TestLinkProblemPage(t *testing.T) {
	t.Parallel()
	site, db, _ := linkSite(t)
	c, _ := signIn(t, site, "good")
	acc := sessionOf(t, site, db, c).User.AccountID

	_, start, _ := linkPost(t, c, site.URL, linkGitHubPath, nil, site.URL)
	code, page := backFromGitHub(t, c, site.URL, start, "error=access_denied")
	if code != http.StatusForbidden || !strings.Contains(page, "Linking was cancelled on GitHub. Nothing was linked.") ||
		!strings.Contains(page, "Sign-in methods") || strings.Contains(page, "words from") {
		t.Errorf("a cancelled link: %d\n%s", code, page)
	}

	_, start, _ = linkPost(t, c, site.URL, linkGitHubPath, nil, site.URL)
	if code, _, _ := linkPost(t, c, site.URL, "/logout", nil, site.URL); code != http.StatusSeeOther {
		t.Fatalf("sign out: %d", code)
	}
	code, page = backFromGitHub(t, c, site.URL, start, "code=two")
	_, after, said := strings.Cut(page, "no longer signed in here")
	if code != http.StatusBadRequest || !said || !strings.Contains(after, "Nothing was linked.") ||
		!strings.Contains(after, `href="/login/github?next=%2Fsettings%3Fopen%3Dsignin"`) {
		t.Errorf("a link after signing out: %d\n%s", code, page)
	}
	if n := len(identities(t, db, acc)); n != 1 {
		t.Errorf("%d sign-in methods, want 1", n)
	}
}
