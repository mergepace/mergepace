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
		`class="mp-stack"`, `class="mp-strip"`, `class="mp-junction"`, `class="mp-junction live"`, `class="chip stop"`, `class="bar"`, `class="mp-dialog"`, `class="mp-section"`, `class="stepper"`,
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

// The Team page's parts (App 9): pictured choice cards, the lane picture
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
