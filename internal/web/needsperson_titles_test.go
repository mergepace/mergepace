package web

import (
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/stuck"
)

// Every Needs-you title names its pull request or task, is at most 6 words,
// and carries no state word or word the design keeps off screen
// (docs/design/messages, "Needs-you item").
func TestNeedsYouTitlesAreShort(t *testing.T) {
	t.Parallel()
	for _, kind := range stuck.Kinds {
		title := needKindTitles[kind]
		if title == "" {
			continue
		}
		withRef := title + " #12"
		if n := len(strings.Fields(withRef)); n > 6 {
			t.Errorf("%s: %q has %d words, want at most 6", kind, withRef, n)
		}
		for _, w := range append([]string{"Waiting"}, neverOnScreen...) {
			if strings.Contains(strings.ToLower(title), strings.ToLower(w)) {
				t.Errorf("%s: %q shows %q", kind, title, w)
			}
		}
	}
}

// The busy repository's pages keep the design's off-screen words away too:
// an almost empty repository hides them.
func TestBusyPagesShowNoOffScreenWords(t *testing.T) {
	t.Parallel()
	base := filledSite(t)
	for _, p := range filledPages {
		_, body := get(t, noFollow(), base+p.Path)
		if got := shownWords(body); len(got) > 0 {
			t.Errorf("%s shows %v", p.Name, got)
		}
	}
}

// A question's title is the question, on one line; a held item says what is
// held; the pill names the kind, not "Stuck" for all (#1069).
func TestNeedsYouRowSaysWhatItIsAbout(t *testing.T) {
	t.Parallel()
	d := liveData{Repo: "acme/app"}
	mk := func(kind, ref string) stuckLine {
		return stuckLine{Item: stuck.Item{Kind: kind, Ref: ref}}
	}
	q := mk(stuck.NeedsAnswer, "#3051")
	q.Question = "Should the cap\nbe 5 or 10?"
	r := d.stuckRowBase(0, q)
	if r.Title != "Should the cap be 5 or 10?" || r.Pill.Text != "Question" {
		t.Errorf("question row = %q / %q", r.Title, r.Pill.Text)
	}
	if r := d.stuckRowBase(0, mk(stuck.NeedsAnswer, "#3051")); r.Title != "A question waits for you #3051" {
		t.Errorf("question without text = %q", r.Title)
	}
	if r := d.stuckRowBase(0, mk(stuck.Held, "#40")); r.Title != "Task held #40" || r.Pill.Text != "Task" {
		t.Errorf("held row = %q / %q", r.Title, r.Pill.Text)
	}
	if r := d.stuckRowBase(0, mk(stuck.Held, "acme/app")); r.Title != "New work is held" {
		t.Errorf("held repository row = %q", r.Title)
	}
	for kind, want := range map[string]string{stuck.MainRed: "Test", stuck.MergeConflict: "Pull request", stuck.NoMerges: "Stuck"} {
		ref := "PR #7"
		if kind == stuck.NoMerges {
			ref = "acme/app"
		}
		if got := d.stuckRowBase(0, mk(kind, ref)).Pill.Text; got != want {
			t.Errorf("%s pill = %q, want %q", kind, got, want)
		}
	}
}
