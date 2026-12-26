package web

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/approvals"
	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/ghapp"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/settings"
)

// Stats: the merge facts say when changes were asked on the newest commit
// (#144), from reviews and from "Review on <head>: Request changes" lines.
func TestFactsChangesAsked(t *testing.T) {
	t.Parallel()

	_, app, h := mergeSite(t)
	const (
		asksHead  = `{"state":"CHANGES_REQUESTED","commit_id":"abc123","user":{"login":"rev"},"submitted_at":"2026-11-01T10:00:00Z"}`
		asksOld   = `{"state":"CHANGES_REQUESTED","commit_id":"old999","user":{"login":"rev"},"submitted_at":"2026-11-01T09:00:00Z"}`
		approves  = `{"state":"APPROVED","commit_id":"abc123","user":{"login":"rev"},"submitted_at":"2026-11-01T11:00:00Z"}`
		commented = `{"state":"COMMENTED","commit_id":"abc123","user":{"login":"rev"},"submitted_at":"2026-11-01T11:00:00Z"}`
		botAsks   = `{"state":"CHANGES_REQUESTED","commit_id":"abc123","user":{"login":"coderabbitai[bot]"},"submitted_at":"2026-11-01T10:00:00Z"}`
		botOK     = `{"state":"APPROVED","commit_id":"abc123","user":{"login":"coderabbitai[bot]"},"submitted_at":"2026-11-01T11:00:00Z"}`
	)
	commentAt := func(at, login, body string, edited bool) string {
		upd := at
		if edited {
			upd = "2026-11-01T12:05:00Z"
		}
		b, _ := json.Marshal(body)
		return `{"body":` + string(b) + `,"user":{"login":"` + login + `"},"created_at":"` + at + `","updated_at":"` + upd + `"}`
	}
	comment := func(login, body string, edited bool) string {
		return commentAt("2026-11-01T10:00:00Z", login, body, edited)
	}
	approveAt := func(at, login string, edited bool) string {
		return commentAt(at, login, "Review on abc123: Approve", edited)
	}
	list := func(items ...string) string { return "[" + strings.Join(items, ",") + "]" }
	cfg := app.Settings.Base
	cfg.Merge.Reviewers = []string{"coderabbitai[bot]"}
	app.Settings = &settings.Store{Base: cfg}

	for _, c := range []struct {
		name              string
		reviews, comments string
		want              bool
	}{
		{"nothing", `[]`, `[]`, false},
		{"a review asks for changes on the head", list(asksHead), `[]`, true},
		{"a review asks for changes on an older commit", list(asksOld), `[]`, false},
		{"a later approval by the same person", list(asksHead, approves), `[]`, false},
		{"a later plain comment doesn't clear it", list(asksHead, commented), `[]`, true},
		{"a trusted reviewer account asks", list(botAsks), `[]`, true},
		{"a trusted reviewer account approves later", list(botAsks, botOK), `[]`, false},
		{"a comment on the head from the author", `[]`, list(comment("octo", "**Review on abc123: Request changes**\n\n1. fix it", false)), true},
		{"a comment from a writer", `[]`, list(comment("rev", "Review on abc123: Request changes", false)), true},
		{"a comment from an account without write access", `[]`, list(comment("rando", "Review on abc123: Request changes", false)), false},
		{"an edited comment", `[]`, list(comment("rev", "Review on abc123: Request changes", true)), false},
		{"a comment on an older commit", `[]`, list(comment("rev", "Review on old999: Request changes", false)), false},
		{"the line inside a code block", `[]`, list(comment("rev", "```\nReview on abc123: Request changes\n```", false)), false},
		{"a second review asks on the head (#2703)", `[]`, list(comment("rev", "Review on abc123: Approve", false), commentAt("2026-11-01T10:30:00Z", "rev", "**Second review on abc123: Request changes**\n\n1. fix it", false)), true},
		{"a third review asks, by someone else", `[]`, list(comment("octo", "Review on abc123: Approve", false), commentAt("2026-11-01T10:30:00Z", "rev", "Third review on abc123: Request changes", false)), true},
		{"an edited second review doesn't", `[]`, list(comment("rev", "Second review on abc123: Request changes", true)), false},
		{"an edited later second review doesn't lift a request", `[]`, list(comment("octo", "Review on abc123: Request changes", false), commentAt("2026-11-01T10:30:00Z", "rev", "Second review on abc123: Request changes", true)), true},
		{"a second review from an account without write access doesn't", `[]`, list(comment("rando", "Second review on abc123: Request changes", false)), false},
		{"two words before review don't", `[]`, list(comment("rev", "A second review on abc123: Request changes", false)), false},
		{"a second review on an older commit doesn't", `[]`, list(comment("rev", "Second review on old999: Request changes", false)), false},
		{"a later Second review Approve doesn't clear a request", `[]`, list(comment("rev", "Review on abc123: Request changes", false), commentAt("2026-11-01T10:30:00Z", "octo", "Second review on abc123: Approve", false)), true},
		{"a later Approve line by someone else doesn't lift it (#37)", `[]`, list(comment("rev", "Review on abc123: Request changes", false), comment("octo", "Review on abc123: Approve", false)), true},
		{"a later Approve line by the same person lifts it", `[]`, list(comment("rev", "Review on abc123: Request changes", false), commentAt("2026-11-01T10:30:00Z", "rev", "Review on abc123: Approve", false)), false},
		{"a later edited verdict by the same person lifts it", `[]`, list(comment("rev", "Review on abc123: Request changes", false), commentAt("2026-11-01T10:30:00Z", "rev", "Review on abc123: Approve", true)), false},
		{"asked again after approving", `[]`, list(comment("rev", "Review on abc123: Request changes", false), commentAt("2026-11-01T10:30:00Z", "rev", "Review on abc123: Approve", false), commentAt("2026-11-01T10:40:00Z", "rev", "Second review on abc123: Request changes", false)), true},
		{"a later Approve line from someone without access doesn't", `[]`, list(comment("rev", "Review on abc123: Request changes", false), comment("rando", "Review on abc123: Approve", false)), true},
		{"a later Approve comment by the same person clears their review", list(asksHead), list(approveAt("2026-11-01T10:30:00Z", "rev", false)), false},
		{"an Approve comment written before the review doesn't", list(asksHead), list(approveAt("2026-11-01T09:30:00Z", "rev", false)), true},
		{"an edited later Approve comment doesn't", list(asksHead), list(approveAt("2026-11-01T10:30:00Z", "rev", true)), true},
		{"a later Approve comment on an older commit doesn't", list(asksHead), list(commentAt("2026-11-01T10:30:00Z", "rev", "Review on old999: Approve", false)), true},
		{"a later Approve comment by someone else doesn't", list(asksHead), list(approveAt("2026-11-01T10:30:00Z", "octo", false)), true},
		{"a trusted account's later Approve comment clears its review", list(botAsks), list(approveAt("2026-11-01T10:30:00Z", "coderabbitai[bot]", false)), false},
	} {
		h.mu.Lock()
		h.reviews, h.comments, h.reads = c.reviews, c.comments, 0
		h.mu.Unlock()
		f, err := app.prFacts(context.Background(), "acme/app", 42)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if f.ChangesAsked != c.want {
			t.Errorf("%s: ChangesAsked = %v, want %v", c.name, f.ChangesAsked, c.want)
		}
		h.mu.Lock()
		reads := h.reads
		h.mu.Unlock()
		if reads > 1 {
			t.Errorf("%s: the comments were read %d times, want at most once", c.name, reads)
		}
	}
}

// Outsiders can't crowd out real approvals (#1651): approvals and "Review on
// <SHA>: Approve" comments from accounts with an outsider author_association
// (NONE, FIRST_TIMER…) are skipped without a permission lookup, so a
// collaborator's approval still counts behind 12 of them whose logins sort
// first (or that are newer). A member's approval whose lookup fails still
// fails the decision, and an approval with no association is still looked
// up. An outsider's review or comment asking for changes is still looked
// up, last (#2046).
func TestFactsOutsidersDontUseLookups(t *testing.T) {
	t.Parallel()
	review := func(login, assoc string) string {
		return `{"state":"APPROVED","commit_id":"abc123","user":{"login":"` + login + `"}` + jsonField("author_association", `"`+assoc+`"`) + `,"submitted_at":"2026-11-01T10:00:00Z"}`
	}
	verdict := func(login, assoc, at, says string) string {
		return `{"body":"Review on abc123: ` + says + `","user":{"login":"` + login + `"},"author_association":"` + assoc + `","created_at":"` + at + `","updated_at":"` + at + `"}`
	}
	comment := func(login, assoc, at string) string { return verdict(login, assoc, at, "Approve") }
	asksNone := func(login string) string {
		return `{"state":"CHANGES_REQUESTED","commit_id":"abc123","user":{"login":"` + login + `"},"author_association":"NONE","submitted_at":"2026-11-01T11:00:00Z"}`
	}
	outsiders := []string{"NONE", "FIRST_TIMER", "FIRST_TIME_CONTRIBUTOR", "MANNEQUIN"}
	var outReviews, outComments []string
	for i := range 12 {
		assoc := outsiders[i%len(outsiders)]
		login := fmt.Sprintf("a%02d", i)
		outReviews = append(outReviews, review(login, assoc))
		// Newer than rev's: looked at first today (newest first).
		outComments = append(outComments, comment(login, assoc, fmt.Sprintf("2026-11-01T11:%02d:00Z", i)))
	}
	revComment := comment("rev", "COLLABORATOR", "2026-11-01T10:00:00Z")
	// A writer GitHub shows as a contributor (a private organization
	// membership, #524) asks for changes, behind 12 newer outsiders' verdicts.
	// Outsiders asking for changes are looked up after it (#2046): for the
	// changes asked, not at all once lead's request is found; for the
	// review events (askingComments), last, newest first (#2326).
	leadAsks := verdict("lead", "CONTRIBUTOR", "2026-11-01T10:00:00Z", "Request changes") + "," +
		verdict("b00", "NONE", "2026-11-01T12:00:00Z", "Request changes") + "," +
		verdict("b01", "FIRST_TIMER", "2026-11-01T12:01:00Z", "Request changes")
	// The pull request's author or an agent account GitHub shows as NONE
	// (#524) asks for changes: the dispatcher still looks them up
	// (writerOwn), so the merge check does too, or it would drop the hold
	// (#881) the dispatcher set.
	ownAsks := verdict("lead", "NONE", "2026-11-01T10:00:00Z", "Request changes")
	for _, c := range []struct {
		name, reviews, comments, badPerm string
		author                           string
		agents                           []string
		approvals                        int
		reviewers                        string
		lookups                          string
		fails                            bool
		asked                            bool
	}{
		{name: "reviews", reviews: "[" + strings.Join(append(outReviews, review("rev", "COLLABORATOR")), ",") + "]", comments: `[]`,
			approvals: 1, reviewers: "rev", lookups: "rev"},
		{name: "comments", reviews: `[]`, comments: "[" + revComment + "," + strings.Join(outComments, ",") + "]",
			reviewers: "rev", lookups: "rev"},
		{name: "member lookup fails", reviews: "[" + review("rev", "MEMBER") + "]", comments: `[]`, badPerm: "rev",
			fails: true, lookups: "rev"},
		{name: "no association", reviews: "[" + review("rev", "") + "]", comments: `[]`,
			approvals: 1, reviewers: "rev", lookups: "rev"},
		// GitHub shows a writer whose organization membership is private as
		// a contributor (#524): still looked up, and counts.
		{name: "contributor with write access", reviews: "[" + review("rev", "CONTRIBUTOR") + "]", comments: `[]`,
			approvals: 1, reviewers: "rev", lookups: "rev"},
		{name: "contributor by comment", reviews: `[]`, comments: "[" + comment("rev", "CONTRIBUTOR", "2026-11-01T10:00:00Z") + "," + strings.Join(outComments, ",") + "]",
			reviewers: "rev", lookups: "rev"},
		// A contributor (a00, no write access) sorts first by login but is
		// looked up after the listed writer.
		{name: "contributors after listed writers", reviews: "[" + review("a00", "CONTRIBUTOR") + "," + review("rev", "MEMBER") + "]", comments: `[]`,
			approvals: 1, reviewers: "rev", lookups: "rev,a00"},
		// rev's newest review comes back as an outsider's: the older
		// approval doesn't stand in for it, and the request for changes is
		// still looked up (a writer can show as NONE, #524).
		{name: "newest review counts", reviews: "[" + review("rev", "COLLABORATOR") + "," + asksNone("rev") + "]",
			comments: `[]`, lookups: "rev", asked: true},
		// A writer GitHub shows as NONE (#524) asks for changes by review,
		// behind 12 outsiders' approvals: the outsiders' approvals use no
		// lookups, and the request is looked up and holds (#881), as the
		// dispatcher does (changeRequest).
		{name: "writer asks by review as NONE", reviews: "[" + strings.Join(append(outReviews, asksNone("lead")), ",") + "]",
			comments: `[]`, lookups: "lead", asked: true},
		// Outsiders asking are looked up after everyone else (lead sorts
		// before rev by login).
		{name: "outsiders asking after the rest", reviews: "[" + asksNone("lead") + "," + review("rev", "MEMBER") + "]",
			comments: `[]`, approvals: 1, reviewers: "rev", lookups: "rev,lead", asked: true},
		{name: "changes asked behind outsiders", reviews: `[]`, comments: "[" + leadAsks + "," + strings.Join(outComments, ",") + "]",
			lookups: "lead,b01,b00", asked: true},
		{name: "agent account asks as NONE", reviews: `[]`, comments: "[" + ownAsks + "," + strings.Join(outComments, ",") + "]",
			agents: []string{"Lead"}, lookups: "lead", asked: true},
		{name: "author asks as NONE", reviews: `[]`, comments: "[" + ownAsks + "]",
			author: "lead", lookups: "lead", asked: true},
		// Someone else GitHub shows as NONE asks for changes by comment: a
		// writer can show as one (#524), so it is looked up, last, and
		// holds as the dispatcher's hold does (#2046).
		{name: "outsider asks as NONE", reviews: `[]`, comments: "[" + ownAsks + "]",
			lookups: "lead", asked: true},
	} {
		_, app, h := mergeSite(t)
		app.Settings.Base.Agents.Authors = c.agents
		h.mu.Lock()
		h.reviews, h.comments, h.badPerm, h.perm, h.author = c.reviews, c.comments, c.badPerm, "write", c.author
		h.mu.Unlock()
		f, err := app.prFacts(context.Background(), "acme/app", 42)
		lookups := failedOnce(h, c.badPerm)
		if lookups != c.lookups {
			t.Errorf("%s: permission lookups %q, want %q", c.name, lookups, c.lookups)
		}
		if c.fails {
			if err == nil {
				t.Errorf("%s: no error when the member's lookup fails", c.name)
			}
			continue
		}
		if err != nil || f.Approvals != c.approvals || strings.Join(f.Reviewers, ",") != c.reviewers {
			t.Errorf("%s: Approvals = %d, Reviewers = %v (%v), want %d and %s", c.name, f.Approvals, f.Reviewers, err, c.approvals, c.reviewers)
		}
		if f.ChangesAsked != c.asked {
			t.Errorf("%s: ChangesAsked = %v, want %v", c.name, f.ChangesAsked, c.asked)
		}
	}
}

// The reads and lookups done only for ChangesAsked run under their own short
// deadline: a comment list that answers slowly on an approved pull request
// still gives the facts quickly, with no error, and ChangesAsked stays false.
func TestFactsChangesAskedHasItsOwnDeadline(t *testing.T) {
	t.Parallel()
	_, app, h := mergeSite(t)
	app.ChangesAskedFor = 100 * time.Millisecond
	h.mu.Lock()
	h.reviews = `[{"state":"APPROVED","commit_id":"abc123","user":{"login":"rev"},"submitted_at":"2026-11-01T10:00:00Z"},` +
		`{"state":"CHANGES_REQUESTED","commit_id":"abc123","user":{"login":"lead"},"submitted_at":"2026-11-01T10:00:00Z"}]`
	h.comments = `[]`
	h.slowList = 20 * time.Second
	h.mu.Unlock()
	start := time.Now()
	f, err := app.prFacts(context.Background(), "acme/app", 42)
	if took := time.Since(start); took > 5*time.Second {
		t.Errorf("the facts took %v: a slow comment list for the stats held up the decision", took)
	}
	if err != nil {
		t.Fatalf("a slow read for the stats failed the facts: %v", err)
	}
	if f.ChangesAsked {
		t.Error("ChangesAsked = true although its reads ran out of time")
	}
	if f.Approvals != 1 || len(f.Reviewers) != 1 || f.Reviewers[0] != "rev" {
		t.Errorf("Approvals = %d, Reviewers = %v, want 1 and [rev]", f.Approvals, f.Reviewers)
	}
}

// A failed lookup for one person asking doesn't stop the others: the question
// is whether anyone asks (#164).
func TestFactsChangesAskedGoesPastAFailedLookup(t *testing.T) {
	t.Parallel()

	_, app, h := mergeSite(t)
	h.mu.Lock()
	h.reviews = `[{"state":"CHANGES_REQUESTED","commit_id":"abc123","user":{"login":"lead"},"submitted_at":"2026-11-01T10:00:00Z"},` +
		`{"state":"CHANGES_REQUESTED","commit_id":"abc123","user":{"login":"rev"},"submitted_at":"2026-11-01T10:00:00Z"}]`
	h.badPerm = "lead" // looked up first (sorted), and fails
	h.mu.Unlock()
	f, err := app.prFacts(context.Background(), "acme/app", 42)
	if err != nil || !f.ChangesAsked {
		t.Errorf("ChangesAsked = %v (%v), want true: rev can write and asks", f.ChangesAsked, err)
	}

	// The same through changesAsked: the first lookup fails or is capped, a
	// later known writer asks.
	asks := func(login string) codehost.Review {
		var r codehost.Review
		r.Verdict, r.SHA, r.Login = codehost.RequestChanges, "abc123", login
		return r
	}
	latest := map[string]codehost.Review{"a": asks("a"), "b": asks("b")}
	writer := func(login string) (bool, bool) { return login == "b", login == "b" }
	none := func() ([]codehost.Note, bool) { return nil, true }
	if ok, _, _ := changesAsked(nil, []string{"a", "b"}, latest, nil, "abc123", nil, writer, none); !ok {
		t.Error("changesAsked stopped at the first unchecked person")
	}
}

// On a GitHub App server the server-wide access key can't approve, so an approval
// through it saved before that (#423) doesn't count either; without the App
// it does. One with no maker is already dropped by mergepaceApprovals on an
// App server; this covers one that names a maker with write access, which
// only the shared-token check in prFactsRead stops.
func TestFactsIgnoreSharedTokenOnApp(t *testing.T) {
	t.Parallel()

	_, app, _ := mergeSite(t)
	app.AgentClaimed = func(context.Context, string, string) (bool, error) { return false, nil }
	app.KeyClaimed = func(context.Context, string, string) (bool, error) { return false, nil }
	app.Approvals.Add(approvals.Approval{Repo: "acme/app", PR: 42, SHA: "abc123", Agent: "rev/rev2", At: time.Now(), TokenNonce: approvals.SharedToken, MakerID: 5})
	f, err := app.prFacts(context.Background(), "acme/app", 42)
	if err != nil || len(f.Reviewers) != 1 {
		t.Fatalf("without the App: Reviewers = %v (%v), want the server-wide access key's approval", f.Reviewers, err)
	}
	// With the App on, rev (id 5) still has write access: the maker check
	// passes, so only the shared-token check stops this approval.
	key := testAppKey(t)
	app.App = ghapp.New(99, key, app.GitHub.BaseURL)
	app.App.HTTP = app.GitHub.HTTP
	app.forgetMerge("acme/app")
	app.forgetPR("acme/app", 42)
	f, err = app.prFacts(context.Background(), "acme/app", 42)
	if err != nil || len(f.Reviewers) != 0 {
		t.Errorf("with the App: Reviewers = %v (%v), want none", f.Reviewers, err)
	}
	// Another key's approval by the same maker still counts: the check is
	// about the server-wide access key only.
	signer, _ := agenttoken.NewSigner(testKey)
	_, c, _ := signer.MakeBy("acme/app", "rev", 5, time.Now())
	if err := app.Issued.Add(c, time.Now()); err != nil {
		t.Fatal(err)
	}
	app.Approvals.Add(approvals.Approval{Repo: "acme/app", PR: 42, SHA: "abc123", Agent: "rev/rev3", At: time.Now(), TokenNonce: c.Nonce, MakerID: 5})
	app.forgetMerge("acme/app")
	app.forgetPR("acme/app", 42)
	f, err = app.prFacts(context.Background(), "acme/app", 42)
	if err != nil || len(f.Reviewers) != 1 || !strings.Contains(f.Reviewers[0], "rev3") {
		t.Errorf("with the App, a key made by rev: Reviewers = %v (%v), want rev3's approval", f.Reviewers, err)
	}
}

// approvedLater: the same login (in any letter case) approving by an
// unedited comment after the review; a full list can't tell, so it says yes.
func TestApprovedLater(t *testing.T) {
	t.Parallel()

	at := time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)
	var r codehost.Review
	r.Verdict, r.SHA, r.Login, r.At = codehost.RequestChanges, "abc123", "rev", at
	comment := func(login string, after time.Duration) codehost.Note {
		var c codehost.Note
		c.Login, c.Body, c.At, c.Unedited = login, "Review on abc123: Approve", at.Add(after), true
		return c
	}
	if !approvedLater([]codehost.Note{comment("Rev", time.Minute)}, r, "abc123") {
		t.Error("a later Approve comment by Rev should clear rev's review")
	}
	if approvedLater([]codehost.Note{comment("rev", -time.Minute)}, r, "abc123") {
		t.Error("an Approve comment before the review shouldn't clear it")
	}
	// The comments' order isn't relied on: a later Approve is found
	// wherever it sits in the list.
	other := comment("lead", -time.Hour)
	if !approvedLater([]codehost.Note{comment("rev", time.Minute), other}, r, "abc123") {
		t.Error("a later Approve comment listed before an older comment should still clear the review")
	}
	full := make([]codehost.Note, commentsMax)
	if !approvedLater(full, r, "abc123") {
		t.Error("a full comment list can't tell, so the review should ask nothing")
	}
}

// The changes-asked lookups come after every approval, so they never use up
// the permission lookups an approval needs (review findings on #163).
func TestFactsChangesAskedLeavesLookupsToApprovals(t *testing.T) {
	t.Parallel()

	_, app, h := mergeSite(t)
	var reviews []string
	for i := range 12 { // more change requests from accounts without write access than the cap
		reviews = append(reviews, `{"state":"CHANGES_REQUESTED","commit_id":"abc123","user":{"login":"a`+itoa(i)+`"},"submitted_at":"2026-11-01T10:00:00Z"}`)
	}
	h.mu.Lock()
	h.reviews = "[" + strings.Join(reviews, ",") + "]"
	h.comments = `[{"body":"Review on abc123: Approve","user":{"login":"rev"},"created_at":"2026-11-01T11:00:00Z","updated_at":"2026-11-01T11:00:00Z"}]`
	h.mu.Unlock()
	f, err := app.prFacts(context.Background(), "acme/app", 42)
	if err != nil {
		t.Fatal(err)
	}
	if len(f.Reviewers) != 1 || f.Reviewers[0] != "rev" {
		t.Errorf("Reviewers = %v, want [rev]: the comment approval must still count", f.Reviewers)
	}
	if f.ChangesAsked {
		t.Error("ChangesAsked: none of the accounts asking can write")
	}
}

// Reads and lookups done only for the stats never fail the decision; the
// comments read stays an error when approvals still need it.
func TestFactsChangesAskedNeverFails(t *testing.T) {
	t.Parallel()

	_, app, h := mergeSite(t)
	const approves = `{"state":"APPROVED","commit_id":"abc123","user":{"login":"rev"},"submitted_at":"2026-11-01T11:00:00Z"}`
	const leadAsks = `{"state":"CHANGES_REQUESTED","commit_id":"abc123","user":{"login":"lead"},"submitted_at":"2026-11-01T11:00:00Z"}`
	for _, c := range []struct {
		name             string
		reviews, perm    string
		badList, wantErr bool
		wantReviewers    int
	}{
		{"approved by review, the comments can't be read", "[" + approves + "]", "", true, false, 1},
		{"approved by review, a changes-asked lookup fails", "[" + approves + "," + leadAsks + "]", "lead", false, false, 1},
		{"approved by review, a comment author's lookup fails", "[" + approves + "]", "lead", false, false, 1},
		{"not approved, the comments can't be read", `[]`, "", true, true, 0},
	} {
		h.mu.Lock()
		h.reviews, h.badList, h.badPerm = c.reviews, c.badList, c.perm
		h.comments = `[{"body":"Review on abc123: Request changes","user":{"login":"lead"},"created_at":"2026-11-01T11:00:00Z","updated_at":"2026-11-01T11:00:00Z"}]`
		h.mu.Unlock()
		f, err := app.prFacts(context.Background(), "acme/app", 42)
		if (err != nil) != c.wantErr {
			t.Errorf("%s: err = %v, want error %v", c.name, err, c.wantErr)
			continue
		}
		if err == nil && (len(f.Reviewers) != c.wantReviewers || f.ChangesAsked) {
			t.Errorf("%s: Reviewers = %v, ChangesAsked = %v", c.name, f.Reviewers, f.ChangesAsked)
		}
	}
}

// #401: the merge facts also say when the newest verdict asking for changes
// on the head was given, and the decision keeps it (never sent).
func TestFactsChangesAskedAt(t *testing.T) {
	t.Parallel()

	_, app, h := mergeSite(t)
	cfg := app.Settings.Base
	cfg.Merge.Reviewers = []string{"coderabbitai[bot]"}
	app.Settings = &settings.Store{Base: cfg}
	review := func(login, at string) string {
		return `{"state":"CHANGES_REQUESTED","commit_id":"abc123","user":{"login":"` + login + `"},"submitted_at":"` + at + `"}`
	}
	comment := func(login, body, at string) string {
		return `{"body":"` + body + `","user":{"login":"` + login + `"},"created_at":"` + at + `","updated_at":"` + at + `"}`
	}
	when := func(s string) time.Time { t, _ := time.Parse(time.RFC3339, s); return t }
	for _, c := range []struct {
		name              string
		reviews, comments string
		want              string // "" for none
	}{
		{"nothing", `[]`, `[]`, ""},
		{"a person's review", "[" + review("rev", "2026-11-01T10:00:00Z") + "]", `[]`, "2026-11-01T10:00:00Z"},
		{"the newest of a trusted account's and a person's", "[" + review("coderabbitai[bot]", "2026-11-01T11:00:00Z") + "," + review("rev", "2026-11-01T10:00:00Z") + "]", `[]`, "2026-11-01T11:00:00Z"},
		{"a person's newer than a trusted account's", "[" + review("coderabbitai[bot]", "2026-11-01T09:00:00Z") + "," + review("rev", "2026-11-01T10:30:00Z") + "]", `[]`, "2026-11-01T10:30:00Z"},
		{"a verdict comment", `[]`, "[" + comment("rev", "Review on abc123: Request changes", "2026-11-01T12:00:00Z") + "]", "2026-11-01T12:00:00Z"},
		{"a review, then a newer verdict comment", "[" + review("rev", "2026-11-01T10:00:00Z") + "]", "[" + comment("lead", "Review on abc123: Request changes", "2026-11-01T12:00:00Z") + "]", "2026-11-01T12:00:00Z"},
		{"a verdict comment, then a newer review", "[" + review("rev", "2026-11-01T13:00:00Z") + "]", "[" + comment("lead", "Review on abc123: Request changes", "2026-11-01T12:00:00Z") + "]", "2026-11-01T13:00:00Z"},
		{"a trusted account's review, then a newer verdict comment", "[" + review("coderabbitai[bot]", "2026-11-01T10:00:00Z") + "]", "[" + comment("lead", "Review on abc123: Request changes", "2026-11-01T12:00:00Z") + "]", "2026-11-01T12:00:00Z"},
		{"a verdict comment, then Approve", `[]`, "[" + comment("rev", "Review on abc123: Request changes", "2026-11-01T12:00:00Z") + "," + comment("rev", "Review on abc123: Approve", "2026-11-01T12:30:00Z") + "]", ""},
	} {
		h.mu.Lock()
		h.reviews, h.comments = c.reviews, c.comments
		h.mu.Unlock()
		f, at, err := app.prFactsAsked(context.Background(), "acme/app", 42)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if f.ChangesAsked != (c.want != "") || !at.Equal(when(c.want)) {
			t.Errorf("%s: ChangesAsked %v at %v, want at %q", c.name, f.ChangesAsked, at, c.want)
		}
		app.forgetMerge("acme/app")
		ans, err := app.decideMerge(context.Background(), "acme/app", 42)
		if err != nil || ans.changesAsked != f.ChangesAsked || !ans.changesAskedAt.Equal(at) {
			t.Errorf("%s: decision keeps %v at %v (%v), want %v at %v", c.name, ans.changesAsked, ans.changesAskedAt, err, f.ChangesAsked, at)
		}
		if b, _ := json.Marshal(ans); strings.Contains(strings.ToLower(string(b)), "changes") {
			t.Errorf("%s: the answer sends changes asked: %s", c.name, b)
		}
	}
}

// Two start IDs of one reviewer name are one reviewer: the start ID a run
// Mergepace started carries is ignored (sameAgent). Through the connector,
// different names of one account, such as reviewer and reviewer-2, are one
// reviewer too (#1633), listed together.
func TestReviewerTallyIgnoresStartID(t *testing.T) {
	t.Parallel()

	var tl reviewerTally
	tl.addSession("rev/reviewer-s-1111")
	tl.addSession("rev/reviewer-s-2222")
	tl.addSession("rev/Reviewer")
	if tl.count() != 1 {
		t.Fatalf("one reviewer under three start IDs: %d %v", tl.count(), tl.list())
	}
	tl.addSession("rev/reviewer-2")
	tl.addSession("rev/reviewer-2-s-abcd")
	if tl.count() != 1 {
		t.Fatalf("reviewer and reviewer-2 of one account: %d %v", tl.count(), tl.list())
	}
	// Through one token too, the names sent are listed once per stable name.
	tl.addApproval(approvals.Approval{Agent: "lead/x-s-1111", TokenNonce: "n1", MakerID: 5})
	tl.addApproval(approvals.Approval{Agent: "lead/x-s-2222", TokenNonce: "n1", MakerID: 5})
	want := []string{"rev/reviewer-s-1111, rev/reviewer-2 (through Mergepace)", "x-s-1111 (through an access key made by lead)"}
	if got := tl.list(); tl.count() != 2 || strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("list: %d %v", tl.count(), got)
	}
}

// review.other_person is a checkbox on the rules page; turning it off is
// shown as looser after saving (#481).
func TestRulesReviewOtherPerson(t *testing.T) {
	t.Parallel()

	srv, app, _ := mergeSite(t)
	c := noFollow()
	save := func(on bool) (string, string) {
		v := rulesForm()
		v.Set("action", "save")
		if on {
			v.Set("review_other_person", "1")
		}
		resp, _ := sendMergeConfirmed(t, c, srv.URL, v)
		if resp.StatusCode != http.StatusSeeOther {
			t.Fatalf("save: %d", resp.StatusCode)
		}
		loc := resp.Header.Get("Location")
		_, body := get(t, c, srv.URL+loc)
		return loc, body
	}
	loc, body := save(true)
	if st, _ := app.Settings.Get("acme/app"); st.Merge == nil || !st.Merge.Review.OtherPerson {
		t.Fatalf("not saved: %+v", st.Merge)
	}
	if !strings.Contains(loc, "review=stricter") || !strings.Contains(body, "Stricter: an approval through Mergepace counts only from another person") ||
		!strings.Contains(body, `name="review_other_person" value="1" checked`) {
		t.Fatalf("turned on: %s\n%s", loc, body)
	}
	if loc, _ := save(true); strings.Contains(loc, "review=") {
		t.Fatalf("saved again unchanged: %s", loc)
	}
	// Picking a preset keeps the box as ticked: it isn't part of a preset.
	// (people_approve: the page offers only the new names since #137.)
	v := rulesForm()
	v.Set("action", "preset:people_approve")
	v.Set("review_other_person", "1")
	if _, body := sendMerge(t, c, srv.URL, v); !strings.Contains(body, `name="review_other_person" value="1" checked`) {
		t.Fatalf("a preset cleared the box:\n%s", body)
	}
	loc, body = save(false)
	if !strings.Contains(loc, "review=looser") || !strings.Contains(body, "Looser: an approval through Mergepace from the person who built the pull request") {
		t.Fatalf("turned off: %s\n%s", loc, body)
	}
}

// #2326 item 5: askingComments looks each person up once, at their newest
// asking comment, outsiders after the rest; every asking comment of a writer
// is still given, oldest first.
func TestAskingCommentsOneLookupPerPerson(t *testing.T) {
	t.Parallel()
	note := func(login, assoc string, min int) codehost.Note {
		var c codehost.Note
		c.Login, c.Standing, c.Body = login, github.Comment{AuthorAssociation: assoc}.Neutral().Standing, "Review on abc123: Request changes"
		c.At = time.Date(2026, 11, 1, 11, min, 0, 0, time.UTC)
		c.Unedited = true
		return c
	}
	comments := []codehost.Note{
		note("ghost", "NONE", 1), note("rev", "MEMBER", 2), note("ghost", "NONE", 3),
		note("Ghost", "NONE", 4), note("rev", "MEMBER", 5), note("rando", "NONE", 6),
	}
	var calls []string
	writer := func(login string) (bool, bool) {
		calls = append(calls, login)
		return login != "rando", true
	}
	got := askingComments(comments, "abc123", nil, writer)
	if want := []string{"rev", "rando", "Ghost"}; !reflect.DeepEqual(calls, want) {
		t.Fatalf("looked up %v, want %v", calls, want)
	}
	var who []string
	for _, c := range got {
		who = append(who, c.Login)
	}
	if want := []string{"ghost", "rev", "ghost", "Ghost", "rev"}; !reflect.DeepEqual(who, want) {
		t.Fatalf("asking comments %v, want %v", who, want)
	}
}

// Every person's approval the merge check counts (Facts.Approvals) also
// counts as a reviewer agent's (Facts.Reviewers). mergerule's looserThan
// rests on it: "N people approve" is looser than "M reviewer agents
// approve" only when N < M (#283).
func TestFactsPersonApprovalAlsoCountsAsReviewer(t *testing.T) {
	t.Parallel()

	_, app, h := mergeSite(t)
	for _, c := range []struct {
		reviews string
		people  int
	}{
		{`[{"state":"APPROVED","commit_id":"abc123","user":{"login":"lead"}}]`, 1},
		{`[{"state":"APPROVED","commit_id":"abc123","user":{"login":"lead"}},{"state":"APPROVED","commit_id":"abc123","user":{"login":"rev"}}]`, 2},
	} {
		h.mu.Lock()
		h.perm, h.reviews = "write", c.reviews
		h.mu.Unlock()
		app.forgetMerge("acme/app")
		app.forgetPR("acme/app", 42)
		f, err := app.prFacts(context.Background(), "acme/app", 42)
		if err != nil {
			t.Fatal(err)
		}
		if f.Approvals != c.people || len(f.Reviewers) < f.Approvals {
			t.Errorf("%s: %d people, reviewers %v; every person's approval must count as a reviewer agent's too", c.reviews, f.Approvals, f.Reviewers)
		}
	}
}

// #2326 item 6: the merge decision counts an outsider's request for changes
// after their own later approving review, as the dispatcher holds it
// (TestOutsiderRequestStandsAfterOwnApproval): one rule in both.
func TestChangesAskedOutsiderAfterOwnApproval(t *testing.T) {
	t.Parallel()

	at := time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)
	var c codehost.Note
	c.Login, c.Standing, c.Body = "ghost", codehost.StandingOutsider, "Review on abc123: Request changes"
	c.At, c.Unedited = at, true
	var r codehost.Review
	r.Verdict, r.SHA, r.Login, r.At = codehost.Approve, "abc123", "ghost", at.Add(time.Hour)
	latest := map[string]codehost.Review{"ghost": r}
	comments := func() ([]codehost.Note, bool) { return []codehost.Note{c}, true }
	writer := func(login string) (bool, bool) { return login == "ghost", true }
	ok, when, _ := changesAsked(nil, []string{"ghost"}, latest, nil, "abc123", nil, writer, comments)
	if !ok || !when.Equal(at) {
		t.Fatalf("changesAsked = %v at %v, want the outsider's request at %v", ok, when, at)
	}
}

// failedOnce is h's permission lookups, in order, with the repeated
// attempts of a failing lookup of bad (GitHub's client tries a failing
// read again) counted once.
func failedOnce(h *prHost, bad string) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []string
	for _, l := range h.lookups {
		if l == bad && len(out) > 0 && out[len(out)-1] == bad {
			continue
		}
		out = append(out, l)
	}
	return strings.Join(out, ",")
}
