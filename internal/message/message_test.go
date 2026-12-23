package message

import (
	"slices"
	"strings"
	"testing"
)

// Text from outside can't notify anyone or link an issue, in any place.
func TestQuoteNeutralisesAtAndHash(t *testing.T) {
	t.Parallel()
	title := "Fix @octocat's login, closes #12 `x`\nnext line"
	q := Quote(title, 200)
	if !strings.HasPrefix(q, "`") || !strings.HasSuffix(q, "`") || strings.Count(q, "`") != 2 {
		t.Fatalf("not one code span: %q", q)
	}
	if strings.Contains(q, "@o") || strings.Contains(q, "#1") || strings.Contains(q, "\n") {
		t.Errorf("Quote left a mention, an issue link or a line break: %q", q)
	}
	m := Message{State: Blocked, What: "tests failed on " + q, Why: "The title is " + q + ".", Next: "A person looks."}
	for _, p := range Places {
		r := Render(p, m)
		all := r.Title + "\n" + r.Body
		if strings.Contains(all, "@o") || strings.Contains(all, "#1") {
			t.Errorf("%s: outside text can notify or link: %q", p, all)
		}
	}
	if got := Quote("  ", 10); got != "(nothing)" {
		t.Errorf("empty quote = %q", got)
	}
	if got := Quote(strings.Repeat("a", 50), 10); got != "`aaaaaaaaaa…`" {
		t.Errorf("long quote = %q", got)
	}
}

func TestTitleUsesTheStateWord(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		m    Message
		want string
	}{
		{Message{State: Ready}, "Ready to merge"},
		{Message{State: Blocked, What: "tests failed"}, "Blocked: tests failed"},
		{Message{State: NeedsPerson, What: "approve it"}, "Needs a person: approve it"},
		{Message{State: Merged}, "Merged"},
		{Message{What: "Flaky test: `X`"}, "Flaky test: `X`"},
	} {
		if got := c.m.Title(); got != c.want {
			t.Errorf("Title() = %q, want %q", got, c.want)
		}
	}
}

func TestSharedErrorsSayWhatStateAndNext(t *testing.T) {
	t.Parallel()
	for got, want := range map[string]string{
		CouldntSave("the address").Text():                     "Couldn't save the address. Nothing changed. Try again in 1 minute.",
		CouldntReach("the host", "Your claim is kept").Text(): "Couldn't reach the host. Your claim is kept. Try again in 1 minute.",
		NotAllowed("an admin", "change the rules").Text():     "Only an admin can change the rules. Ask one of them.",
		Changed("This rule").Text():                           "This rule has changed since you opened this page. Reload to see it as it is.",
	} {
		if got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}

// Every message of the catalogue keeps the design's limits and words. A
// problem that is still to be fixed sits in KnownWords; the list only
// shrinks, so a line that no longer applies fails here.
func TestCatalogueKeepsTheDesign(t *testing.T) {
	t.Parallel()
	seen := map[string]bool{}
	for _, e := range Catalogue() {
		if seen[e.Name] {
			t.Errorf("%q is in the catalogue twice", e.Name)
		}
		seen[e.Name] = true
		got := Problems(e)
		for _, p := range got {
			if !slices.Contains(KnownWords[e.Name], p) {
				t.Errorf("%s: %s", e.Name, p)
			}
		}
		for _, p := range KnownWords[e.Name] {
			if !slices.Contains(got, p) {
				t.Errorf("%s: %q is listed in KnownWords but no longer applies: remove the line", e.Name, p)
			}
		}
	}
	for name := range KnownWords {
		if !seen[name] {
			t.Errorf("KnownWords names %q, which is not in the catalogue", name)
		}
	}
}

// The check itself fails each rule it should: a message that breaks one is
// reported, so the catalogue test proves something.
func TestProblemsCatchesBrokenMessages(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("word ", 21)
	for name, c := range map[string]struct {
		e    Entry
		want string
	}{
		"no next step":  {Entry{Message: Message{State: Blocked, What: "tests failed"}, Places: []Place{PlaceCheck}}, "no next step"},
		"long title":    {Entry{Message: Message{State: Blocked, What: strings.Repeat("x", 70), Next: "Do it."}, Places: []Place{PlaceCheck}}, "title is"},
		"long sentence": {Entry{Message: Message{What: "Stopped", Why: long + ".", Next: "Do it."}, Places: []Place{PlaceComment}}, "a sentence is"},
		"CI word":       {Entry{Message: Message{State: Blocked, What: "CI failed", Next: "Do it."}, Places: []Place{PlaceCheck}}, `"CI"`},
		"bare address":  {Entry{Message: Message{What: "Stopped", Why: "See https://example.com now.", Next: "Do it."}, Places: []Place{PlaceComment}}, "bare address"},
		"mention":       {Entry{Message: Message{What: "Stopped by @octocat", Next: "Do it."}, Places: []Place{PlaceComment}}, "@"},
		"long note":     {Entry{Message: Message{What: strings.Repeat("x", 95), Next: "Do it."}, Places: []Place{PlaceNotification}}, "notification"},
	} {
		found := false
		for _, p := range Problems(c.e) {
			found = found || strings.Contains(p, c.want)
		}
		if !found {
			t.Errorf("%s: Problems = %v, want one with %q", name, Problems(c.e), c.want)
		}
	}
	// The finished states need no next step, and "CI" in the fold is fine.
	ok := Entry{Message: Message{State: Merged, Why: "It merged.", Detail: []string{"CI job `main`"}}, Places: []Place{PlaceCheck}}
	if p := Problems(ok); len(p) != 0 {
		t.Errorf("a merged message with CI in the fold has problems: %v", p)
	}
}
