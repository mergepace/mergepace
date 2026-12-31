package notify

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/mergepace/mergepace/internal/events"
)

// Rows saved before the wording changed (a launcher's line with its reason,
// "starts again" in the old sentence) still show and fold into one line that
// names the repository, with no cutting of the sentence.
func TestFoldOldSavedLauncherRows(t *testing.T) {
	t.Parallel()
	at := func(m int) time.Time { return t0.Add(time.Duration(m) * time.Minute) }
	broken := func(m int) Item {
		return Item{Repo: "acme/app", Kind: KindLauncherBroken, Key: "launcher_broken:l-1a:" + at(m).Format(time.RFC3339), At: at(m),
			Text: "The reviewer agent stopped starting in acme/app: its last 3 runs never called Mergepace."}
	}
	fixed := Item{Repo: "acme/app", Kind: KindLauncherFixed, Key: "launcher_fixed:l-1a:x", At: at(9), New: true,
		Text: "The reviewer agent starts again in acme/app."}
	got := Fold([]Item{fixed, broken(5), broken(1)})
	if len(got) != 1 || got[0].Text != "Agents stopped starting in acme/app 2 times, each fixed." || !got[0].New {
		t.Fatalf("old rows: %+v", got)
	}
	// One old problem and its fix keep the fix's own words.
	if got := Fold([]Item{fixed, broken(1)}); len(got) != 1 || got[0].Text != fixed.Text {
		t.Fatalf("one old row: %+v", got)
	}
	// An old "still open" line keeps its words and says how often.
	short := func(m int) Item {
		it := broken(m)
		it.Text = "The reviewer agent stopped starting in acme/app."
		return it
	}
	open := Fold([]Item{short(5), short(1)})
	if len(open) != 1 || !strings.HasSuffix(open[0].Text, "It has failed 2 times lately.") {
		t.Fatalf("open rows: %+v", open)
	}
}

// Every notification is one sentence of at most 90 characters, with the
// repository's name, even when what it names is long.
func TestDraftsFitNinetyCharacters(t *testing.T) {
	t.Parallel()
	long := "acme-corp/payments-app-eu"
	var texts []string
	for _, k := range []string{events.PRMerged, events.PRClosed, events.Review, events.CIFailed, events.MainRed, events.PausedEverything,
		events.LauncherBroken, events.LauncherFixed, events.MainGreen, events.CIHoldStarted, events.AgentMergedInHandOut, events.AutoReverted} {
		e := events.Event{Repo: long, Kind: k, PR: 7, At: t0, Agent: strings.Repeat("a", 60), Detail: "changes_asked abc"}
		if k == events.AutoReverted {
			e.Detail = "51"
		}
		if k == events.LauncherBroken || k == events.LauncherFixed {
			e.Detail = "l-1a (webhook builder+reviewer, hooks.example): " + strings.Repeat("why ", 60)
		}
		if d, ok := FromEvent(e, "", links); ok {
			texts = append(texts, d.Text)
		}
	}
	for _, it := range []Stuck{
		{Kind: "x", Ref: "PR #12", Since: t0, Why: strings.Repeat("It waits. ", 30)},
		{Kind: "x", Ref: "PR #12", Since: t0, NoRunner: true},
		{Kind: "x", Ref: "PR #12", Since: t0, OtherApp: strings.Repeat("App", 40)},
	} {
		if d, ok := FromStuck(long, it, links); ok {
			texts = append(texts, d.Text)
		}
	}
	for _, code := range []string{heldBudgetNear, heldBudget, heldReviewParallel, heldCodeHostLimit} {
		h := Held{Code: code, Role: "builder", Why: strings.Repeat("why ", 80), Since: t0.Add(-3 * time.Hour), Used: 20, Limit: 24, Resets: t0.Add(time.Hour)}
		if d, ok := FromHeldNotice(long, h, t0, links); ok {
			texts = append(texts, d.Text)
		}
	}
	if d, ok := SuggestionApplied(long, "r", "t", strings.Repeat("did ", 40), strings.Repeat("because ", 40), t0, links); ok {
		texts = append(texts, d.Text)
	}
	if d, ok := Recovery(long, "k", []string{"main", "PR #12", "PR #13", "PR #14", "PR #15", "PR #16", "PR #17"}, strings.Repeat("did ", 40), t0, links); ok {
		texts = append(texts, d.Text)
	}
	if d, ok := DeployMissing(long, strings.Repeat("b", 80), "abcdef0123456789", links); ok {
		texts = append(texts, d.Text)
	}
	if d, ok := SettingsLooser(long, strings.Repeat("w", 60), "Agent starts a day", strings.Repeat("c", 200), t0, links); ok {
		texts = append(texts, d.Text)
	}
	if len(texts) < 20 {
		t.Fatalf("only %d texts checked", len(texts))
	}
	for _, s := range texts {
		if n := utf8.RuneCountInString(s); n > maxText {
			t.Errorf("%d characters: %q", n, s)
		}
		if !strings.Contains(s, long) && !strings.Contains(s, "acme") {
			t.Errorf("no repository named: %q", s)
		}
	}
}

// The notification of a held limit is one short sentence; FromHeld keeps the
// longer words the Overview's banners and the status issue show.
func TestHeldNoticeIsShortAndPageKeepsItsWords(t *testing.T) {
	t.Parallel()
	why := "acme/app already has 1 reviewer at work (at most 1 at once): #8 waits for one of them."
	h := Held{Code: heldReviewParallel, Role: "reviewer", Why: why, Since: t0.Add(-45 * time.Minute)}
	page, _ := FromHeld("acme/app", h, t0, links)
	note, _ := FromHeldNotice("acme/app", h, t0, links)
	if page.Text != "Work in acme/app has waited 45 min: "+why {
		t.Errorf("page text %q", page.Text)
	}
	if note.Text != "Work in acme/app has waited 45 min because a limit is reached." || note.Key != page.Key || note.Kind != page.Kind {
		t.Errorf("notice %+v, page %+v", note, page)
	}
	b := Held{Code: heldBudget, Used: 24, Limit: 24, Resets: t0.Add(time.Hour)}
	if n, _ := FromHeldNotice("acme/app", b, t0, links); n.Text != "acme/app used all 24 agent starts of the last 24 hours. More from 8 Nov 13:00 UTC." {
		t.Errorf("budget notice %q", n.Text)
	}
	if n, _ := FromHeldNotice("acme/app", Held{Code: heldBudgetNear, Used: 20, Limit: 24}, t0, links); n.Text != "acme/app used 20 of its 24 agent starts a day." {
		t.Errorf("near notice %q", n.Text)
	}
}

// The code host in the notice is named by its adapter's title (Held.Host),
// never by this package; with none, the sentence has no name.
func TestHeldNoticeNamesTheHostItIsGiven(t *testing.T) {
	t.Parallel()
	h := Held{Code: heldCodeHostLimit, Role: "builder", Why: "why", Since: t0.Add(-45 * time.Minute), Resets: t0.Add(time.Hour)}
	for host, want := range map[string]string{
		"Forge": "Work in acme/app waits for Forge's limit. It resets 8 Nov 13:00 UTC.",
		"":      "Work in acme/app waits for an API limit. It resets 8 Nov 13:00 UTC.",
	} {
		h.Host = host
		if n, _ := FromHeldNotice("acme/app", h, t0, links); n.Text != want {
			t.Errorf("host %q: %q, want %q", host, n.Text, want)
		}
	}
}
