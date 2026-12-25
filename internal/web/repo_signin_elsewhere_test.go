package web

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/hostsignin"
)

// Signing in with another code host forgets the no kept for the person
// before it, so the first page after the sign-in asks again.
func TestHostSignInForgetsKeptNo(t *testing.T) {
	t.Parallel()
	site, _, app := signinAppWith(t, fakeOAuth(t), nil)
	c, _ := signIn(t, site, "good")
	req := httptest.NewRequest(http.MethodGet, site.URL+hostsignin.FinishPath, nil)
	for _, k := range c.Jar.Cookies(req.URL) {
		req.AddCookie(k)
	}
	key, ok := app.accessKey(req, "forge.example:acme/mine")
	if !ok {
		t.Fatal("no key for the signed-in person")
	}
	a := &app.accessSeen
	a.mu.Lock()
	a.entryLocked(key, true).no = app.Now()
	a.entryLocked("u999 other/repo", true).no = app.Now()
	a.mu.Unlock()

	finishHostSignIn(app, &hostsignin.Handler{})(httptest.NewRecorder(), req)

	a.mu.Lock()
	defer a.mu.Unlock()
	if got := a.entryLocked(key, false).no; !got.Equal(time.Time{}) {
		t.Errorf("the person's no is kept: %v", got)
	}
	if got := a.entryLocked("u999 other/repo", false).no; got.IsZero() {
		t.Error("another person's no was forgotten")
	}
}
