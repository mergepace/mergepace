package docsignin_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/auth"
	"github.com/mergepace/mergepace/internal/docsignin"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/integration/integrationtest"
)

const (
	docA = "1AbCdEfGhIjKlMnOpQrStUvWxYz0123"
	docB = "1ZyXwVuTsRqPoNmLkJiHgFeDcBa9876"
)

// sessions keeps one pending sign-in per person, as auth.Sessions binds
// it to the session: the person is the X-Person header.
type sessions struct {
	mu   sync.Mutex
	kept map[string][]byte
}

func (s *sessions) Account(r *http.Request) *auth.User {
	id, _ := strconv.ParseInt(r.Header.Get("X-Person"), 10, 64)
	if id == 0 {
		return nil
	}
	return &auth.User{Login: "ana", ID: id}
}

func (s *sessions) SetPending(_ http.ResponseWriter, r *http.Request, payload []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.kept == nil {
		s.kept = map[string][]byte{}
	}
	s.kept[r.Header.Get("X-Person")] = payload
	return nil
}

func (s *sessions) TakePending(_ http.ResponseWriter, r *http.Request) ([]byte, time.Time, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.kept[r.Header.Get("X-Person")]
	delete(s.kept, r.Header.Get("X-Person"))
	return p, time.Time{}, ok
}

// spec is a doc source with a sign-in whose token address and account read
// are the fake's.
func spec(f *integrationtest.Fake) integration.Spec {
	return integration.Spec{
		Name: "docs", Title: "Docs", Area: integration.AreaDocSource, Docs: "docs/doc-sources/docs.md",
		Scope: []integration.Option{{Key: "documents", Label: "Documents", Kind: integration.OptionList, Validate: func(v string) error {
			if len(v) < 20 {
				return errors.New("too short")
			}
			return nil
		}}},
		Reaches: func(integration.Request) (integration.Reach, bool) { return integration.Reach{}, false },
		Secrets: []integration.SecretSpec{{Key: "sign_in", Label: "Sign-in", SignedIn: true}},
		SignIn: &integration.SignIn{Label: "Connect with Docs", More: "Choose documents in Docs",
			AuthorizeURL: "https://auth.example/authorize", TokenURL: f.URL + "/token",
			Scopes: []string{"files.picked"}, Params: map[string]string{"chooser": "on"}, Secret: "sign_in", ScopeKey: "documents",
			Picked: func(q url.Values) []string { return strings.Split(q.Get("picked"), ",") },
			Who: func(ctx context.Context, c *integration.Client, token string) (string, error) {
				resp, err := c.Do(ctx, integration.Request{URL: f.URL + "/me", Header: http.Header{"Authorization": {"Bearer " + token}}})
				if err != nil || resp.Status != http.StatusOK {
					return "", errors.New("no account")
				}
				return string(resp.Body), nil
			}},
	}
}

// fixture is a handler on a fake service, and what Save and Done saw.
type fixture struct {
	h      *docsignin.Handler
	f      *integrationtest.Fake
	tokens atomic.Int32
	saved  []docsignin.Picked
	done   []docsignin.Outcome
	where  []string
	logs   bytes.Buffer
	answer docsignin.Outcome
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	x := &fixture{answer: docsignin.Saved}
	x.f = integrationtest.Start(t, integration.Spec{Name: "docs", Title: "Docs"})
	x.f.Serve(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/token":
			x.tokens.Add(1)
			r.ParseForm()
			switch r.PostForm.Get("code") {
			case "GOODCODE":
				w.Header().Set("Content-Type", "application/json")
				w.Write([]byte(`{"access_token":"ACCESSTOKEN","refresh_token":"REFRESHTOKEN","token_type":"Bearer","expires_in":3600}`))
			default:
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				w.Write([]byte(`{"error":"invalid_grant"}`))
			}
		case "/me":
			if r.Header.Get("Authorization") != "Bearer ACCESSTOKEN" {
				http.Error(w, "no", http.StatusUnauthorized)
				return
			}
			w.Write([]byte("ana@example.com"))
		}
	})
	app, err := docsignin.NewApp(spec(x.f), "client-1", func(context.Context) (string, error) { return "APPSECRET", nil }, "https://mergepace.example", x.f.Client)
	if err != nil {
		t.Fatal(err)
	}
	x.h = &docsignin.Handler{Apps: []docsignin.App{app}, Sessions: &sessions{}, Log: slog.New(slog.NewTextHandler(&x.logs, nil)),
		Save: func(_ context.Context, _ *http.Request, p docsignin.Picked) docsignin.Outcome {
			x.saved = append(x.saved, p)
			return x.answer
		},
		Done: func(_ http.ResponseWriter, _ *http.Request, _, workspace string, o docsignin.Outcome) {
			x.done, x.where = append(x.done, o), append(x.where, workspace)
		}}
	return x
}

// start presses the button as person, and gives the state sent.
func (x *fixture) start(t *testing.T, person string) url.Values {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, "/w/acme/settings", nil)
	r.Header.Set("X-Person", person)
	w := httptest.NewRecorder()
	if err := x.h.Start(w, r, "docs", "acme"); err != nil {
		t.Fatal(err)
	}
	if w.Code != http.StatusSeeOther {
		t.Fatalf("start answered %d", w.Code)
	}
	u, err := url.Parse(w.Header().Get("Location"))
	if err != nil || u.Host != "auth.example" {
		t.Fatalf("sent to %v", w.Header().Get("Location"))
	}
	return u.Query()
}

// back comes back as person with query q.
func (x *fixture) back(person string, q url.Values) {
	r := httptest.NewRequest(http.MethodGet, docsignin.CallbackPath("docs")+"?"+q.Encode(), nil)
	r.SetPathValue("source", "docs")
	r.Header.Set("X-Person", person)
	x.h.Back(httptest.NewRecorder(), r)
}

// The button sends the person to the service's own page, asking only for
// what the sign-in names, with PKCE and a state, and its chooser on.
func TestStartAsksOnlyForPickedFiles(t *testing.T) {
	t.Parallel()
	x := newFixture(t)
	q := x.start(t, "7")
	if q.Get("scope") != "files.picked" || q.Get("chooser") != "on" || q.Get("code_challenge_method") != "S256" ||
		q.Get("code_challenge") == "" || len(q.Get("state")) < 40 || q.Get("client_id") != "client-1" ||
		q.Get("redirect_uri") != "https://mergepace.example/auth/docs/docs" {
		t.Errorf("sign-in address %v", q)
	}
	if strings.Contains(q.Encode(), "APPSECRET") {
		t.Error("the app's secret is in the address")
	}
	// Nobody signed in can't start one.
	r := httptest.NewRequest(http.MethodPost, "/w/acme/settings", nil)
	if err := x.h.Start(httptest.NewRecorder(), r, "docs", "acme"); err == nil {
		t.Error("started without a session")
	}
	if err := x.h.Start(httptest.NewRecorder(), r, "other", "acme"); err == nil {
		t.Error("started a source with no sign-in here")
	}
}

// The way back is saved only with the state of the session that started
// it, from the same person: anything else saves nothing and asks for no
// token.
func TestBackNeedsItsOwnState(t *testing.T) {
	t.Parallel()
	x := newFixture(t)
	q := x.start(t, "7")
	ok := url.Values{"state": {q.Get("state")}, "code": {"GOODCODE"}, "picked": {docA}}

	x.back("7", url.Values{"state": {"forged-state-forged-state-forged-state-xx"}, "code": {"GOODCODE"}, "picked": {docA}})
	x.back("7", ok) // the pending sign-in was used up by the forged try
	q2 := x.start(t, "7")
	ok.Set("state", q2.Get("state"))
	x.back("8", ok) // another person
	x.back("", ok)  // nobody
	if len(x.saved) != 0 || x.tokens.Load() != 0 {
		t.Fatalf("saved %d, %d token calls", len(x.saved), x.tokens.Load())
	}
	for _, o := range x.done {
		if o != docsignin.Expired {
			t.Errorf("outcomes %v, want each expired", x.done)
		}
	}
	if x.where[0] != "acme" {
		t.Errorf("came back to %q", x.where[0])
	}
}

// With its state, the code is traded for tokens, the account is read, and
// Save gets the documents picked (each checked), the tokens and the account.
func TestBackSavesWhatWasPicked(t *testing.T) {
	t.Parallel()
	x := newFixture(t)
	q := x.start(t, "7")
	x.back("7", url.Values{"state": {q.Get("state")}, "code": {"GOODCODE"}, "picked": {docA + ",short," + docB + "," + docA}})
	if len(x.saved) != 1 || !slices.Equal(x.done, []docsignin.Outcome{docsignin.Saved}) {
		t.Fatalf("saved %v, outcomes %v", x.saved, x.done)
	}
	p := x.saved[0]
	if !slices.Equal(p.Entries, []string{docA, docB}) || p.Workspace != "acme" || p.Account != "ana@example.com" ||
		p.Tokens.Access != "ACCESSTOKEN" || p.Tokens.Refresh != "REFRESHTOKEN" || p.Tokens.Expiry.IsZero() {
		t.Errorf("picked %+v", p)
	}
	// Taken once: the same way back again saves nothing.
	x.back("7", url.Values{"state": {q.Get("state")}, "code": {"GOODCODE"}, "picked": {docA}})
	if len(x.saved) != 1 || x.done[1] != docsignin.Expired {
		t.Errorf("used twice: %d saved, %v", len(x.saved), x.done)
	}
	// Save refusing (the person lost admin meanwhile) is said.
	x.answer = docsignin.NotAllowed
	q = x.start(t, "7")
	x.back("7", url.Values{"state": {q.Get("state")}, "code": {"GOODCODE"}, "picked": {docA}})
	if x.done[2] != docsignin.NotAllowed {
		t.Errorf("a refused save: %v", x.done)
	}
	for _, leak := range []string{"ACCESSTOKEN", "REFRESHTOKEN", "GOODCODE", "APPSECRET"} {
		if strings.Contains(x.logs.String(), leak) {
			t.Errorf("the log holds %s", leak)
		}
	}
}

// Coming back with nothing picked, cancelled or refused changes nothing.
func TestBackWithNothingChangesNothing(t *testing.T) {
	t.Parallel()
	x := newFixture(t)
	for _, c := range []struct {
		q    url.Values
		want docsignin.Outcome
	}{
		{url.Values{"code": {"GOODCODE"}}, docsignin.NonePicked},
		{url.Values{"code": {"GOODCODE"}, "picked": {"short,also-short"}}, docsignin.NonePicked},
		{url.Values{"error": {"access_denied"}}, docsignin.Cancelled},
		{url.Values{"error": {"server_error"}}, docsignin.Refused},
		{url.Values{"code": {"BADCODE"}, "picked": {docA}}, docsignin.Refused},
	} {
		q := x.start(t, "7")
		c.q.Set("state", q.Get("state"))
		x.back("7", c.q)
		if got := x.done[len(x.done)-1]; got != c.want {
			t.Errorf("%v: %s, want %s", c.q, got, c.want)
		}
	}
	if len(x.saved) != 0 {
		t.Errorf("saved %v", x.saved)
	}
	if x.tokens.Load() != 1 {
		t.Errorf("%d token calls, want only the refused code's", x.tokens.Load())
	}
}

// A server with no sign-in for a source offers no button for it.
func TestNoAppNoButton(t *testing.T) {
	t.Parallel()
	var h *docsignin.Handler
	if _, ok := h.App("docs"); ok {
		t.Error("a nil handler offers a sign-in")
	}
	x := newFixture(t)
	if _, ok := x.h.App("notion"); ok {
		t.Error("a source with no app here is offered")
	}
	if _, err := docsignin.NewApp(integration.Spec{Name: "x", Title: "X"}, "id", nil, "https://m.example", nil); err == nil {
		t.Error("an app for a source with no sign-in")
	}
}

func TestWords(t *testing.T) {
	t.Parallel()
	for _, o := range []docsignin.Outcome{docsignin.Saved, docsignin.NonePicked, docsignin.Cancelled, docsignin.Refused, docsignin.Expired, docsignin.NotAllowed, docsignin.Failed} {
		text, done := docsignin.Words(o, "Google Docs", "Choose documents in Google")
		if text == "" || done != (o == docsignin.Saved) {
			t.Errorf("%s: %q %v", o, text, done)
		}
	}
	if text, _ := docsignin.Words("<script>", "Google Docs", "x"); text != "" {
		t.Errorf("an unknown outcome says %q", text)
	}
	if !strings.Contains(func() string { t, _ := docsignin.Words(docsignin.Refused, "Google Docs", "x"); return t }(), "refused") {
		t.Error("a refused sign-in isn't shown as refused")
	}
}

func TestMergeAndAccount(t *testing.T) {
	t.Parallel()
	if got := docsignin.Merge(docA+"\n\n", []string{docB, docA}); got != docA+"\n"+docB {
		t.Errorf("merge %q", got)
	}
	login, account, ok := docsignin.AccountOf(docsignin.SignedBy("ana", "ana@example.com"))
	if !ok || login != "ana" || account != "ana@example.com" {
		t.Errorf("%q %q %v", login, account, ok)
	}
	if _, _, ok := docsignin.AccountOf("ana"); ok {
		t.Error("a plain login names an account")
	}
}
