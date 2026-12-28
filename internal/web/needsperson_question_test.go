package web

import (
	"html"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/mergepace/mergepace/internal/notify"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/stuck"
)

// longAsk is a question too long for a title, with <b> to show it stays text.
const longAsk = "Where should a repository's file be refused, and who <b>sees</b> the refusal when nobody opens the page that shows it?"

// questionRow is the row of a question a planner asked in the words line.
func questionRow(line string) (uiRow, stuckLine) {
	now := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
	a := askedOf(route.Question{Ref: "#9", At: now.Add(-3 * time.Hour), Line: line, FullLine: line, URL: "https://github.com/acme/app/issues/9"})
	items := stuck.Find(stuck.Facts{Now: now, Asked: []stuck.Asked{a}, QuestionLabel: "needs-answer"})
	l := stuckLine{Item: items[0], Question: route.QuestionText(line), URL: a.Link}
	l.Options, l.Recommended = a.Options, a.Recommended
	return liveData{Repo: "acme/app", CanAnswer: true}.stuckRow(0, l), l
}

// A question's title ends at a whole word, in a language without spaces too,
// and the page, the email, the digest and the comment show the same one; the
// whole question is on the same card (#1584).
func TestQuestionTitleIsTheSameEverywhere(t *testing.T) {
	t.Parallel()
	noSpaces := strings.Repeat("どのファイルを断るべきですか", 10)
	for ask, title := range map[string]string{
		"Which way?": "Which way?",
		longAsk:      "Where should a repository's file be refused, and who <b>sees</b> the refusal when nobody…",
		noSpaces:     string([]rune(noSpaces)[:questionTitleMax-1]) + "…",
	} {
		row, l := questionRow("Needs a person: " + ask + " Options: (1) keep it (2) drop it Recommended: (2)")
		if row.Title != title || utf8.RuneCountInString(row.Title) > questionTitleMax {
			t.Errorf("title %q, want %q", row.Title, title)
		}
		_, needs := (&Server{}).digestLines("acme/app", liveData{Repo: "acme/app", Stuck: []stuckLine{l}})
		if len(needs) != 1 || !strings.HasSuffix(needs[0].Text, " for an answer: "+title) {
			t.Errorf("the email and the comment say %+v, want %q at the end", needs, title)
		}
		it := rowItem("acme/app", row)
		if cut := ask != title; cut != (it.Fold != nil) || cut && (it.Fold.Summary != "The whole question" || !strings.Contains(string(it.Fold.Extra), html.EscapeString(ask))) {
			t.Errorf("%q: the whole question on its card is %+v", title, it.Fold)
		}
	}
}

// The recommended answer comes first and is the one filled button, the others
// follow in their order, then what isn't an answer. With none recommended none
// is filled.
func TestRecommendedAnswerComesFirst(t *testing.T) {
	t.Parallel()
	for line, want := range map[string]string{
		"Question: Which? Options: (1) red (2) green (3) blue Recommended: (3)": "*Recommended: (3) blue|(1) red|(2) green",
		"Question: Which? Options: (1) red (2) green (3) blue":                  "(1) red|(2) green|(3) blue",
	} {
		row, _ := questionRow(line)
		it := rowItem("acme/app", row)
		var got []string
		for _, a := range it.Answers {
			mark := ""
			if a.Primary {
				mark = "*"
			}
			got = append(got, mark+a.Label)
		}
		if strings.Join(got, "|") != want {
			t.Errorf("%s: answers %q, want %q", line, got, want)
		}
		if it.Else == nil || it.Else.Label != "See all decisions" || it.Do == nil || it.Do.Label != "Open it" || it.Do.Primary {
			t.Errorf("the other buttons: %+v, %+v", it.Else, it.Do)
		}
	}
}

// Needs you draws them in that order, with one filled button on the card or,
// with none recommended, none.
func TestNeedsPageDrawsAnswersInOrder(t *testing.T) {
	t.Parallel()
	for options, filled := range map[string]int{" Options: (1) red (2) green Recommended: (2)": 1, " Options: (1) red (2) green": 0} {
		srv, app, c, _, _, _ := answerSite(t, "write", "Question: "+longAsk+options)
		app.Notify = notify.NewMemory()
		withMyRepos(t, app)
		needsYou(t, c, srv) // Today reads the question
		settleBackground(t, app)
		_, page := get(t, c, srv.URL+"/needs")
		_, card, ok := strings.Cut(html.UnescapeString(page), `<li class="needs-item">`)
		if !ok {
			t.Fatalf("no item:\n%s", page)
		}
		card, _, _ = strings.Cut(card, "</li>")
		if filled == 1 {
			inOrder(t, card, "when nobody…", "The whole question", longAsk, "Recommended: (2) green", "(1) red", "See all decisions", "Open it")
		} else {
			inOrder(t, card, "when nobody…", "The whole question", longAsk, "(1) red", "(2) green", "See all decisions", "Open it")
		}
		if n := strings.Count(card, "primary"); n != filled {
			t.Errorf("%d filled buttons, want %d:\n%s", n, filled, card)
		}
	}
}
