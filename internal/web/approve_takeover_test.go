package web

import (
	"net/http"
	"strings"
	"testing"
)

// #1474: rev's builder ran out of credits on #7 and lead's took the task
// over (docs/design/resume/README.md, section 5). Where a pull request's
// builder can't review it (review.other_person), both accounts built it:
// neither's reviewer key counts, though lead's did before. Where that isn't
// asked, nothing changes.
func TestBothAccountsOfATakenOverTaskBuiltIt(t *testing.T) {
	t.Parallel()
	o := newOtherPersonSite(t)
	o.set(func() { o.h.body = "Fixes #7" })
	o.claim(o.revBuilder, "#7", "web/app.ts")
	if code, out := o.approve(t, o.leadTok); code != http.StatusOK {
		t.Fatalf("lead before taking over: %d %v", code, out)
	}
	if out := o.ask(t); out["allowed"] != true {
		t.Fatalf("lead's approval before taking over doesn't count: %v", out)
	}
	o.claim(o.leadBuilder, "#7", "web/app.ts")
	if out := o.ask(t); out["allowed"] != false {
		t.Errorf("lead's approval still counts after building on it: %v", out)
	}
	for who, tok := range map[string]string{"rev": o.revTok, "lead": o.leadTok} {
		if code, out := o.approve(t, tok); code != http.StatusConflict || !strings.Contains(str(out["error"]), "review.other_person") {
			t.Errorf("%s, who built a part of it, approving: %d %v", who, code, out)
		}
	}
	o.rules(t, false)
	if code, out := o.approve(t, o.revTok); code != http.StatusOK {
		t.Errorf("with the option off: %d %v", code, out)
	}
}
