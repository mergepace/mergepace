package notify

import (
	"strings"
	"testing"
	"time"
)

func TestGitHubLimitOutSaysWhatStoppedWhatTookMostAndWhenItGoesOn(t *testing.T) {
	t.Parallel()
	now := time.Date(2027, 1, 2, 12, 30, 0, 0, time.UTC)
	l := Links{Repo: func(r string) string { return "https://mp.example/" + r }}
	o := LimitOut{Owner: "Acme", Until: now.Add(27 * time.Minute), Top: "Dispatcher", TopCalls: 2100, Calls: 5000, Case: 7}
	d, ok := GitHubLimitOut("acme/app", o, now, l)
	if !ok || d.To != Admins || d.Kind != KindLimitOut {
		t.Fatalf("got %+v ok=%v, want an admins' limit-out notice", d, ok)
	}
	for _, want := range []string{"limit ran out", "stopped until 2 Jan 12:57 UTC", "dispatcher (42%)"} {
		if !strings.Contains(d.Text, want) {
			t.Fatalf("text %q lacks %q", d.Text, want)
		}
	}
	if d.Link != "https://mp.example/acme/app"+LimitOutPath {
		t.Fatalf("link %q, want Report › GitHub calls", d.Link)
	}
	// Each time it runs out is its own notice; the same one is the same key.
	again, _ := GitHubLimitOut("acme/other", o, now, l)
	o.Case = 8
	next, _ := GitHubLimitOut("acme/app", o, now, l)
	if d.Key != "github_limit_out:acme:7" || again.Key != d.Key || next.Key == d.Key {
		t.Fatalf("keys %q %q %q", d.Key, again.Key, next.Key)
	}
}

func TestGitHubLimitOutLeavesOutWhatItDoesNotKnow(t *testing.T) {
	t.Parallel()
	now := time.Date(2027, 1, 2, 12, 30, 0, 0, time.UTC)
	o := LimitOut{Owner: "acme", Until: now.Add(time.Minute), Case: 1}
	d, ok := GitHubLimitOut("acme/app", o, now, Links{})
	if !ok || strings.Contains(d.Text, "Most of it") || d.Link != "" {
		t.Fatalf("got %+v, want no top caller and no link", d)
	}
	for name, bad := range map[string]LimitOut{"no reset": {Owner: "acme", Case: 1}, "no case": {Owner: "acme", Until: now}} {
		if _, ok := GitHubLimitOut("acme/app", bad, now, Links{}); ok {
			t.Fatalf("%s: a notice was made", name)
		}
	}
	if _, ok := GitHubLimitOut("", o, now, Links{}); ok {
		t.Fatal("a notice was made without a repository")
	}
}
