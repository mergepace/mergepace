package auth

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"
	"time"
)

// sideSite is a signed-in person with three installations, whose
// repositories repos answers by installation.
func sideSite(t *testing.T, repos func(w http.ResponseWriter, r *http.Request, id int)) (*Sessions, *http.Request) {
	t.Helper()
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/user/installations" {
			fmt.Fprint(w, `{"installations":[{"id":1},{"id":2},{"id":3}]}`)
			return
		}
		var id int
		if _, err := fmt.Sscanf(r.URL.Path, "/user/installations/%d/repositories", &id); err != nil {
			http.NotFound(w, r)
			return
		}
		repos(w, r, id)
	}))
	t.Cleanup(gh.Close)
	s, err := New(Config{ClientID: "c", ClientSecret: "s", PublicURL: "http://localhost:8080", APIURL: gh.URL, HTTP: gh.Client()})
	if err != nil {
		t.Fatal(err)
	}
	s.sessions[testSID] = &session{user: User{ID: 1}, token: "t", expires: time.Now().Add(time.Hour)}
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.AddCookie(&http.Cookie{Name: "mp_session", Value: testSID})
	return s, r
}

// The installations are read side by side: each answers only once all three
// are asked, so reading them one after another would never end (#1650).
func TestReposReadsInstallationsSideBySide(t *testing.T) {
	t.Parallel()
	var n atomic.Int32
	all := make(chan struct{}) // closed once the third is asked
	s, r := sideSite(t, func(w http.ResponseWriter, r *http.Request, id int) {
		if n.Add(1) == 3 {
			close(all)
		}
		select {
		case <-all:
		case <-r.Context().Done():
			return // a broken run
		}
		fmt.Fprintf(w, `{"repositories":[{"full_name":"org%d/app","private":%t,"permissions":{"push":%t}}]}`, id, id == 2, id == 3)
	})
	repos, err := s.Repos(context.Background(), r)
	if err != nil || !slices.Equal(repos, []string{"org1/app", "org2/app", "org3/app"}) {
		t.Fatalf("Repos = %v, %v", repos, err)
	}
	if !s.CanSeePrivate(r, "org2/app") || s.CanSeePrivate(r, "org1/app") {
		t.Error("only org2/app is private")
	}
	if !s.CanWrite(r, "org3/app") || s.CanWrite(r, "org2/app") {
		t.Error("only org3/app may be written to")
	}
}

// One installation that can't be read fails the list: never a shorter one
// that looks complete.
func TestReposFailsWhenOneInstallationFails(t *testing.T) {
	t.Parallel()
	s, r := sideSite(t, func(w http.ResponseWriter, r *http.Request, id int) {
		if id == 2 {
			http.Error(w, "down", http.StatusBadGateway)
			return
		}
		fmt.Fprintf(w, `{"repositories":[{"full_name":"org%d/app"}]}`, id)
	})
	if repos, err := s.Repos(context.Background(), r); err == nil {
		t.Fatalf("Repos = %v with one installation unread, want an error", repos)
	}
}
