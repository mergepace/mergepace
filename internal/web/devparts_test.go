package web

import (
	"net/http"
	"strings"
	"testing"
)

// The parts gallery (docs/design/app, "Shared parts") draws every part, so
// builders and reviewers compare a page with one place.
func TestDevPartsShowsEveryPart(t *testing.T) {
	t.Parallel()
	w := newWebTest(t) // no sign-in: the person at the screen runs the server
	code, body := get(t, w.Srv.Client(), w.Srv.URL+"/dev/parts")
	if code != http.StatusOK {
		t.Fatalf("GET /dev/parts = %d", code)
	}
	has(t, body,
		`class="mp-head"`, `class="mp-steps"`, `class="mp-timeline"`, `class="mp-column"`, `class="mp-card`,
		`class="mp-bars"`, `class="mp-spark"`, `class="mp-range"`,
		`class="status-card`, `class="ui-rows"`, `class="choices"`, `class="ui-fold"`, `class="ui-saved"`, `class="mp-said in-page"`,
		`role="img" aria-label="Merged per day: Sun 18`, `Merged per day, a quiet week: nothing yet.`,
		`class="mp-stack"`, `class="mp-strip"`, `class="mp-junction"`, `class="bar"`, `class="mp-dialog"`, `class="mp-section"`, `class="stepper"`,
		`No merges yet: nothing yet.`, `<ol class="mp-gates" aria-label="What happens to each change">`, `<li class="mp-gate off">`, `<span class="sr-only">Off. </span>`)
	// The bars' reference line and the stacked bar's unit (the Report's
	// charts, #196).
	has(t, body, `<line class="ref" x1="0"`, `daily average 19"`, `Writing · 22 min`)
	// Every state has a shape and a word, not colour alone (design, "Look").
	for _, part := range []string{`class="mp-event `, `class="mp-card `, `class="mp-step `} {
		for _, chunk := range strings.Split(body, part)[1:] {
			end := strings.Index(chunk, "</li>")
			if strings.HasPrefix(part, `class="mp-card`) {
				// A card is a link, or a plain card when it has no address.
				end = strings.Index(chunk, "</a>")
				if d := strings.Index(chunk, "</div>"); d >= 0 && (end < 0 || d < end) {
					end = d
				}
			}
			if end < 0 || !strings.Contains(chunk[:end], `class="mp-mark `) || !strings.Contains(chunk[:end], `class="sr-only"`) {
				t.Errorf("%s… has no shape mark or no word for screen readers", part)
				break
			}
		}
	}
	if c := strings.Count(body, "<h1"); c != 1 {
		t.Errorf("the gallery has %d h1, want 1", c)
	}
}

// Only server admins see the gallery; on the hosted server nobody else does.
func TestDevPartsHiddenFromOthers(t *testing.T) {
	t.Parallel()
	checkDevHiddenFromOthers(t, "/dev/parts")
}

// The Agents page's parts (App 9): pictured choice cards, the lane picture
// beside the stepper, and a card with no link (an agent's card), each in
// the gallery.
func TestDevPartsShowsTeamParts(t *testing.T) {
	t.Parallel()
	w := newWebTest(t)
	code, body := get(t, w.Srv.Client(), w.Srv.URL+"/dev/parts")
	if code != http.StatusOK {
		t.Fatalf("GET /dev/parts = %d", code)
	}
	has(t, body, `<svg class="mp-icon" viewBox="0 0 34 34" width="34" height="34" aria-hidden="true">`, `<span class="choice-title">A chat app</span>`,
		`<svg class="mp-lanes"`, `<rect class="hold"`, `<div class="mp-card now">`)
}

// The last-24-hours picture is in the gallery, with a mark of each shape.
func TestDevPartsShowsDayLanes(t *testing.T) {
	t.Parallel()
	w := newWebTest(t)
	code, body := get(t, w.Srv.Client(), w.Srv.URL+"/dev/parts")
	if code != http.StatusOK {
		t.Fatalf("GET /dev/parts = %d", code)
	}
	has(t, body, `class="mp-daylanes"`, `<rect class="stop"`, `<circle class="done"`, `Reports: 2`)
}

// The line's rows say their state in words beside the picture, a title is
// text and never markup, and a count that isn't known isn't drawn as 0.
func TestDevPartsShowsTheLine(t *testing.T) {
	t.Parallel()
	w := newWebTest(t)
	_, body := get(t, w.Srv.Client(), w.Srv.URL+"/dev/parts")
	has(t, body, `role="img" aria-label="Merging: next to merge"`, `role="img" aria-label="Review: needs you"`, `<li class="mp-line-row stop">`,
		`&lt;b&gt;and has a tag&lt;/b&gt;`, `<div class="mp-main red">`, `<strong>23</strong> merged today`, `<strong>30 tasks haven&#39;t started</strong>`, `2 more changes`)
	if strings.Contains(body, "<b>and has a tag") {
		t.Error("a title came out as markup")
	}
	red := body[strings.Index(body, `<div class="mp-main red">`):]
	if strings.Contains(red[:strings.Index(red, "</div>")], "merged today") {
		t.Error("an unknown count is shown")
	}
	if n := strings.Count(body, `<i></i>`); n < 30 {
		t.Errorf("%d squares and dots, want one for each of the 30 waiting tasks", n)
	}
}

// A feature's row is one button that says its value, and the side panel is in
// the gallery in each of its states: a value none of the choices offers is
// picked, a looser choice is asked first, a locked one has no button, and one
// that can't be undone has a red button and a name to type.
func TestDevPartsShowsThePanel(t *testing.T) {
	t.Parallel()
	w := newWebTest(t)
	_, body := get(t, w.Srv.Client(), w.Srv.URL+"/dev/parts")
	has(t, body, `<a class="mp-feature" id="feature-atonce"`, `<span class="mp-feature-value">6</span>`, `class="mp-panel in-page" data-panel="atonce"`,
		`name="example-busy" value="6" checked`, `Another number <span class="hint">(agents)</span>`, `Saved: Agents at once 8 → 6`, `Changed less often`,
		`id="example-looser-title">More agents may work at the same time.`, `name="example-locked" value="2" disabled`, `Only the repository&#39;s admins can change this.`,
		`<a class="button danger ui-act" href="/dev/parts">Delete it</a>`, `Type acme to go on.`, `<div id="panel" hidden></div>`,
		`<option value="a" selected>The wiki</option>`, `What agents get`)
	locked := body[strings.Index(body, `data-panel="atonce-locked"`):strings.Index(body, `data-panel="ws5"`)]
	if strings.Contains(locked, "<button") {
		t.Error("a panel nobody here can change has a button")
	}
}
