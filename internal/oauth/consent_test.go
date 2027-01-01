package oauth

import (
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// consentFor opens the consent page on s for an app named name that goes
// back to redirect, signed in as octo, and returns its body.
func consentFor(t *testing.T, s *Server, name, redirect string) string {
	t.Helper()
	s.Check = func(*http.Request) (*User, Refusal) { return &User{Login: "octo", ID: 1}, RefusalEnded }
	s.LoginURL = func(next string) string { return "/login?next=" + url.QueryEscape(next) }
	client, err := s.seal(sealed{Kind: "client", ID: randomID(), Name: name, URIs: []string{redirect}})
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(strings.Repeat("v", 43)))
	q := url.Values{"client_id": {client}, "redirect_uri": {redirect}, "response_type": {"code"},
		"code_challenge": {base64.RawURLEncoding.EncodeToString(sum[:])}, "code_challenge_method": {"S256"}}
	w := httptest.NewRecorder()
	s.authorize(w, httptest.NewRequest(http.MethodGet, "/oauth/authorize?"+q.Encode(), nil))
	if w.Code != http.StatusOK {
		t.Fatalf("consent page: %d %s", w.Code, w.Body)
	}
	return w.Body.String()
}

// #1799: the consent page says what the wired server's words say the app
// may do, for the person signed in; without words, a sentence that names
// no tool, never the old short list.
func TestConsentSaysWhatTheServerAllows(t *testing.T) {
	t.Parallel()
	s := New("https://m.example", []byte("0123456789abcdef0123456789abcdef"))
	body := consentFor(t, s, "Claude", "https://app.example/cb")
	if !strings.Contains(body, allowsUnknown) || strings.Contains(body, "claim and release them") {
		t.Fatalf("without words the page should say %q:\n%s", allowsUnknown, body)
	}

	var asked User
	s.Words = func(_ *http.Request, u User) ConsentWords {
		asked = u
		return ConsentWords{Allows: "It acts as you <everywhere>.", Repo: "acme/app"}
	}
	body = consentFor(t, s, "Claude", "https://app.example/cb")
	if asked.Login != "octo" {
		t.Fatalf("words asked for %+v, want octo", asked)
	}
	if !strings.Contains(body, "It acts as you &lt;everywhere&gt;.") {
		t.Fatalf("the server's words aren't on the page (escaped):\n%s", body)
	}
	if strings.Contains(body, "Next, ") {
		t.Fatalf("an app on another site gets no next step for a program on this computer:\n%s", body)
	}
	// Allow and Cancel stay as they were.
	if strings.Count(body, `name="decision"`) != 2 || !strings.Contains(body, `value="allow">Allow</button>`) || !strings.Contains(body, `value="deny">Cancel</button>`) {
		t.Fatalf("Allow and Cancel changed:\n%s", body)
	}
}

// #1799: for a program on the person's own computer, the page says under
// the buttons what comes after Allow, naming the app and the repository
// when they are known.
func TestConsentSaysWhatComesNextOnThisComputer(t *testing.T) {
	t.Parallel()
	s := New("https://m.example", []byte("0123456789abcdef0123456789abcdef"))
	s.Words = func(*http.Request, User) ConsentWords { return ConsentWords{Repo: "acme/app"} }
	body := consentFor(t, s, "Claude Code", "http://127.0.0.1:5555/callback")
	want := "Next, Claude Code shows a plain page that says you can close it. Close it, go back to Claude Code and say: Get your next task from Mergepace in acme/app."
	if !strings.Contains(body, want) {
		t.Fatalf("missing %q:\n%s", want, body)
	}
	if i, j := strings.Index(body, want), strings.Index(body, "</form>"); i < j {
		t.Fatal("the next step should be under the buttons")
	}
	if !strings.Contains(body, allowsUnknown) {
		t.Fatal("empty Allows should keep the sentence that names no tool")
	}

	s.Words = nil
	body = consentFor(t, s, "", "http://localhost:5555/callback")
	want = "Next, the app shows a plain page that says you can close it. Close it, go back to the app and say: Get your next task from Mergepace."
	if !strings.Contains(body, want) {
		t.Fatalf("missing %q:\n%s", want, body)
	}
}
