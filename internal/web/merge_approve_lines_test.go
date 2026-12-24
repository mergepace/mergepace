package web

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
)

// A writer's "Review on <head>: Approve" comment is recorded as an approved
// review event, once, so the stats count the pull request as reviewed
// (#2756). An outsider's is skipped without a lookup, an edited one proves
// nothing, a comment that also asks for changes is a request only, and a
// verdict on another head is no verdict on this one.
func TestApproveLineRecordedAsReview(t *testing.T) {
	t.Parallel()

	_, app, h := mergeSite(t)
	comment := func(login, assoc, body, at, updated string) string {
		return `{"body":"` + body + `","user":{"login":"` + login + `"},"author_association":"` + assoc + `","created_at":"` + at + `","updated_at":"` + updated + `"}`
	}
	list := []string{
		comment("rev", "MEMBER", "Review on abc123: Approve", "2026-11-01T11:00:00Z", "2026-11-01T11:00:00Z"),
		comment("ghost", "NONE", "Review on abc123: Approve", "2026-11-01T11:01:00Z", "2026-11-01T11:01:00Z"),
		comment("lead", "MEMBER", "Review on abc123: Approve", "2026-11-01T11:02:00Z", "2026-11-01T11:09:00Z"),
		comment("lead", "MEMBER", `Review on abc123: Approve\nReview on abc123: Request changes`, "2026-11-01T11:03:00Z", "2026-11-01T11:03:00Z"),
		comment("lead", "MEMBER", "Review on 0ldhead: Approve", "2026-11-01T11:04:00Z", "2026-11-01T11:04:00Z"),
	}
	for i := 0; i < 2; i++ {
		h.mu.Lock()
		h.comments = "[" + strings.Join(list, ",") + "]"
		h.mu.Unlock()
		app.forgetMerge("acme/app")
		app.forgetPR("acme/app", 42)
		if _, err := app.prFacts(context.Background(), "acme/app", 42); err != nil {
			t.Fatal(err)
		}
	}
	var who []string
	for _, e := range pendingOf(app) {
		if e.Kind == events.Review {
			who = append(who, e.Agent+"|"+e.Detail)
		}
	}
	if want := []string{"lead|changes_asked abc123", "rev|approved abc123"}; !reflect.DeepEqual(who, want) {
		t.Fatalf("review events %v, want %v", who, want)
	}
}

// verdictComments looks each person up once for both kinds, asking comments
// first, never looks an outsider up for an approval, and gives only the
// newest writer's approval: one is enough for the stats.
func TestVerdictCommentsLookups(t *testing.T) {
	t.Parallel()
	note := func(login, assoc, says string, min int) codehost.Note {
		var c codehost.Note
		c.Login, c.Standing, c.Body = login, github.Comment{AuthorAssociation: assoc}.Neutral().Standing, "Review on abc123: "+says
		c.At = time.Date(2026, 11, 1, 11, min, 0, 0, time.UTC)
		c.Unedited = true
		return c
	}
	comments := []codehost.Note{
		note("rev", "MEMBER", "Approve", 1), note("ghost", "NONE", "Approve", 2),
		note("lead", "MEMBER", "Approve", 3), note("rev", "MEMBER", "Request changes", 4),
		note("rando", "MEMBER", "Approve", 5),
	}
	var calls []string
	writer := func(login string) (bool, bool) {
		calls = append(calls, login)
		return login != "rando", true
	}
	asking, approving := verdictComments(comments, "abc123", nil, writer)
	if want := []string{"rev", "rando", "lead"}; !reflect.DeepEqual(calls, want) {
		// rando (newest, can't write), then lead; rev's older one isn't read.
		t.Fatalf("looked up %v, want %v", calls, want)
	}
	var got []string
	for _, c := range asking {
		got = append(got, "asks "+c.Login)
	}
	for _, c := range approving {
		got = append(got, "approves "+c.Login)
	}
	if want := []string{"asks rev", "approves lead"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("verdicts %v, want %v", got, want)
	}
}
