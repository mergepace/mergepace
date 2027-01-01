package workerstate

import (
	"strings"
	"testing"
	"time"
)

// A state Mergepace doesn't know, or that only the server gives, is never
// read as ready.
func TestReadFailsClosed(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{"": "", " trying ": Trying, "failed": Failed, "not_installed": NotInstalled,
		"not_signed_in": NotSignedIn, "maybe": NotSignedIn, "turned_off": NotSignedIn, "ready": NotSignedIn} {
		if got := Read(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

// The agent's words cross as one header and are cleaned on both sides.
func TestWhyIsCleanedOnBothSides(t *testing.T) {
	t.Parallel()
	token := "ghp_" + strings.Repeat("a1B2", 9)
	sent := Why("Can't  reach\nhttps://x é with token " + token)
	if strings.ContainsAny(sent, "\r\n ") || strings.Contains(sent, "ghp_") {
		t.Fatalf("header %q", sent)
	}
	if got := ReadWhy(sent); got != "Can't reach https://x é with token [hidden]" {
		t.Errorf("read %q", got)
	}
	if got := ReadWhy("key+" + token); strings.Contains(got, "ghp_") {
		t.Errorf("a worker that cleans nothing: %q", got)
	}
	if ReadWhy("%zz") != "" || ReadWhy(strings.Repeat("a", 5<<10)) != "" {
		t.Error("a header that can't be read says something")
	}
}

func TestReadNextAndMachine(t *testing.T) {
	t.Parallel()
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	for in, want := range map[string]time.Duration{"300": 5 * time.Minute, "": 0, "-3": 0, "99999999999": 0, "20000": 0, "x": 0} {
		got := ReadNext(in, now)
		if want == 0 && !got.IsZero() || want != 0 && !got.Equal(now.Add(want)) {
			t.Errorf("%q: %s", in, got)
		}
	}
	if got := Machine(" Serge's <b>Mac</b>\n.home "); got != "Serges bMacb.home" {
		t.Errorf("machine %q", got)
	}
	if got := Machine(strings.Repeat("é", 99)); got != strings.Repeat("é", machineMax) {
		t.Errorf("long name %q", got)
	}
}

func TestAgentWords(t *testing.T) {
	t.Parallel()
	a := Agent{Title: "Codex", Machine: "build-1", State: Failed, Why: "no model"}
	if a.Name() != "Codex on build-1" || a.Line() != "It can't work yet: Codex stopped without doing anything. It said: “no model”. Fix that on the computer." {
		t.Errorf("%s: %s", a.Name(), a.Line())
	}
	if got := (Agent{State: Trying}).Line(); !strings.Contains(got, "the account it is signed in with") || !strings.Contains(got, "the agent") {
		t.Errorf("trying: %s", got)
	}
	if (Agent{}).Line() != "" || (Agent{}).Name() != "" || (Agent{Machine: "b"}).Name() != "The worker on b" || (Agent{Title: "Codex"}).Name() != "Codex on a computer" {
		t.Error("names of an agent that says less")
	}
}
