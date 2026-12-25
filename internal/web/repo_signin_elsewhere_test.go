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

// A live check asked before a no that was forgotten at sign-in, and ended
// with a yes after it, allows nothing and keeps no yes.
func TestForgottenNoStillOvertakesEarlierYes(t *testing.T) {
	t.Parallel()
	var a accessSeen
	const key = "u1 acme/app"
	t1 := time.Unix(1000, 0)
	t2 := t1.Add(time.Minute)
	run := &accessRun{asked: t1, ok: true}
	a.mu.Lock()
	e := a.entryLocked(key, true)
	e.no = t2
	a.mu.Unlock()

	a.forgetNos("u1 ")

	a.mu.Lock()
	defer a.mu.Unlock()
	e = a.entryLocked(key, false)
	if run.yesLocked(e) {
		t.Error("a yes asked before the forgotten no counted")
	}
	if !e.yes.IsZero() {
		t.Errorf("a yes asked before the forgotten no was kept: %v", e.yes)
	}
	if !e.no.IsZero() {
		t.Error("the no was not forgotten")
	}
	if !(&accessRun{asked: t2.Add(time.Second), ok: true}).yesLocked(e) {
		t.Error("a check asked after the sign-in should count")
	}
}
