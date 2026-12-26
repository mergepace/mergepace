package web

import (
	"net/http"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/agenttoken"
)

// "Start it on GitHub events" sits under Other ways with the builder's and
// the reviewer's own texts, and never sends people to the one-line task
// (#3090): runs from GitHub events have no start ID and would stop at once.
func TestAgentsScreenGitHubEvents(t *testing.T) {
	t.Parallel()

	srv, app, h, c := signedInMergeSite(t)
	app.Tokens, _ = agenttoken.NewSigner(testKey)
	h.mu.Lock()
	h.perm = "write"
	h.mu.Unlock()
	forgetPerms(app)
	code, b := getTeam(t, c, srv.URL+"/r/acme/app/agents")
	if code != http.StatusOK {
		t.Fatalf("agents page: %d", code)
	}
	if strings.Contains(b, "open your scheduled task") {
		t.Error("the card still points at the one-line scheduled task")
	}
	i := strings.Index(b, `<summary id="other">Other ways</summary>`)
	j := strings.Index(b, "For engineers: start it on GitHub events</summary>")
	if i < 0 || j < i {
		t.Fatalf("the card isn't under Other ways (other %d, card %d)", i, j)
	}
	for _, want := range []string{
		"You are a builder agent for acme/app", "You are a reviewer agent for acme/app",
		"no start ID", "<code>agent-ready</code>",
	} {
		if !strings.Contains(b[j:], want) {
			t.Errorf("the card lacks %q", want)
		}
	}
}
