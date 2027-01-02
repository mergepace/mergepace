package web

import (
	"net/url"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/agenttoken"
)

// TestAddAgentBeforeYouStart: adding an agent on a computer says first what
// the picked agent needs there, with its own sign-in and install commands
// (from its adapter's Setup), each with Copy (#1798).
func TestAddAgentBeforeYouStart(t *testing.T) {
	t.Parallel()
	srv, app, _, c, _, _ := routineSite(t)
	settleBackground(t, app)
	app.Tokens, _ = agenttoken.NewSigner(testKey)
	_, page := getHX(t, c, srv.URL+"/r/acme/app/panel/addagent?agent=codex&how=computer")
	has(t, page, `id="before-start">Before you start: on that computer, sign in to Codex with`,
		`value="codex login" aria-label="Command to sign in to the agent" id="before-signin"><button type="button" data-copy="before-signin">Copy</button>`,
		`Not there yet? Install it with`, `value="npm install -g @openai/codex" aria-label="Command to install the agent" id="before-install"`)
	if i, j := strings.Index(page, `id="before-start"`), strings.Index(page, "Make the line to copy"); i < 0 || j < i {
		t.Errorf("Before you start isn't before the button (%d, %d)", i, j)
	}
	// No agent picked: the same step, in general words.
	if got := beforeStartOf("no-such-agent"); got != nil {
		t.Errorf("unknown agent: %+v", got)
	}
}

// TestInstallLineSaysWhat: under the line, three short sentences say what it
// installs and where, how it keeps running and stops, and how to remove it
// (#1798).
func TestInstallLineSaysWhat(t *testing.T) {
	t.Parallel()
	srv, app, h, c := signedInMergeSite(t)
	app.Tokens, _ = agenttoken.NewSigner(testKey)
	h.mu.Lock()
	h.perm = "write"
	h.mu.Unlock()
	makeSetupCode(t, c, srv.URL, url.Values{"repo": {"acme/app"}, "role": {"builder"}})
	_, page := get(t, c, srv.URL+"/cli/setup?repo=acme/app")
	has(t, page, "It installs Mergepace's small program, mergepace, in ~/.local/bin on that computer.",
		"It then keeps running in that window, waiting for work: Ctrl-C stops it.",
		"To remove it, run <code>~/.local/bin/mergepace uninstall</code> there.")
	lacks(t, page, "It then runs by itself")
	makeSetupCode(t, c, srv.URL, url.Values{"repo": {"acme/app"}, "role": {"reviewer"}, "service": {"1"}})
	_, page = get(t, c, srv.URL+"/cli/setup?repo=acme/app")
	has(t, page, "It then runs by itself, also after the computer restarts.")
}
