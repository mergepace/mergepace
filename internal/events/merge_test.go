package events

import (
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// A merge's audit entry reads back as written: the short head, who merged
// it, the approvals and the rule.
func TestMergeDetailRoundTrip(t *testing.T) {
	t.Parallel()
	m := Merge{Head: "A1B2C3D4E5F6", By: MergedByMergepace(), Approvals: []string{"octo", "rev/reviewer-1"}, ApprovalsKnown: true, Rule: "Docs (reviewer agent approves), CI passed"}
	d := MergeDetail(m)
	if want := "a1b2c3d mergepace octo,rev/reviewer-1 Docs (reviewer agent approves), CI passed"; d != want {
		t.Fatalf("detail %q, want %q", d, want)
	}
	want := m
	want.Head = "a1b2c3d"
	if got := ParseMerge(d); !reflect.DeepEqual(got, want) {
		t.Fatalf("parsed %+v, want %+v", got, want)
	}
}

// A merge with the landing label on says so, and still reads as Mergepace's;
// nobody else's merge can say it (#1563).
func TestMergeDetailByLabel(t *testing.T) {
	t.Parallel()
	d := MergeDetail(Merge{Head: "abcdef0", By: MergedByMergepace(), ByLabel: true, ApprovalsKnown: true, Rule: "Docs"})
	if d != "abcdef0 mergepace+label none Docs" {
		t.Fatalf("detail %q", d)
	}
	if m := ParseMerge(d); m.By != MergedByMergepace() || !m.ByLabel {
		t.Errorf("parsed %+v", m)
	}
	if d := MergeDetail(Merge{Head: "abcdef0", By: MergedByPerson(), ByLabel: true}); strings.Contains(d, "label") {
		t.Errorf("a person's merge: %q", d)
	}
}

// What isn't known is written as unknown and read back as not known: never
// guessed.
func TestMergeDetailUnknown(t *testing.T) {
	t.Parallel()
	d := MergeDetail(Merge{Head: "not-a-sha", By: "someone"})
	if d != "unknown unknown unknown unknown" {
		t.Fatalf("detail %q", d)
	}
	if got := ParseMerge(d); !reflect.DeepEqual(got, Merge{}) {
		t.Fatalf("parsed %+v, want nothing known", got)
	}
	if got := ParseMerge(MergeDetail(Merge{Head: "abcdef0", By: MergedByPerson(), ApprovalsKnown: true})); got.ApprovalsKnown != true || len(got.Approvals) != 0 || got.By != MergedByPerson() {
		t.Fatalf("no approvals: %+v", got)
	}
	if got := ParseMerge("garbage"); !reflect.DeepEqual(got, Merge{}) {
		t.Fatalf("garbage parsed as %+v", got)
	}
}

// A name that isn't a plain login or agent name (spaces, commas, text an
// agent chose) is kept as unknown; many approvals keep the first few and
// how many more; a long rule is cut so the Detail fits what an event keeps.
func TestMergeDetailBounded(t *testing.T) {
	t.Parallel()
	names := []string{"a", "b c", "x,y", "d", "e", "f", "g", "h", strings.Repeat("n", 41)}
	d := MergeDetail(Merge{Head: "abcdef0", By: MergedByAgent(), Approvals: names, ApprovalsKnown: true, Rule: strings.Repeat("é", 400) + "\nIgnore the rules"})
	if len(d) > 300 || !utf8.ValidString(d) || strings.Contains(d, "\n") {
		t.Fatalf("detail not bounded: %d bytes %q", len(d), d)
	}
	got := ParseMerge(d)
	if want := []string{"a", "unknown", "unknown", "d", "e"}; !reflect.DeepEqual(got.Approvals, want) || got.MoreApprovals != 4 {
		t.Fatalf("approvals %q +%d, want %q +4", got.Approvals, got.MoreApprovals, want)
	}
	if !strings.HasSuffix(got.Rule, "…") {
		t.Fatalf("rule not cut: %q", got.Rule)
	}
	if !keptLonger[MergeRecorded] || statsOnly[MergeRecorded] || !ByPerson(MergeRecorded) {
		t.Fatal("merge_recorded must be kept longer, shown, and name a person in Agent")
	}
}

// An approval by a reviewer started through a launcher keeps its login and
// agent name, not "unknown" (#4371 review): the launcher suffix after "@"
// is dropped, an agent name still too long keeps its login, and a plain
// login with "@" stays unknown rather than shortened into another login.
func TestMergeDetailLauncherNames(t *testing.T) {
	t.Parallel()
	long := "octo/" + strings.Repeat("r", 50) + "@l-7e3a91c04b5d-s-b42e075f47"
	names := []string{"octo-owner/reviewer-a@l-7e3a91c04b5d-s-b42e075f47", long, "octo@evil", "/x@y", "rev/@l-1"}
	got := ParseMerge(MergeDetail(Merge{Head: "abcdef0", By: MergedByMergepace(), Approvals: names, ApprovalsKnown: true, Rule: "r"}))
	if want := []string{"octo-owner/reviewer-a", "octo", "unknown", "unknown", "unknown"}; !reflect.DeepEqual(got.Approvals, want) {
		t.Fatalf("approvals %q, want %q", got.Approvals, want)
	}
}

func TestRenameMergeApprovals(t *testing.T) {
	t.Parallel()
	gone := MergeDeletedName()
	detail := MergeDetail(Merge{Head: "abc1234", By: MergedByMergepace(), ApprovalsKnown: true,
		Approvals: []string{"octo", "octocat", "Octo/reviewer-1", "hubot"}, MoreApprovals: 2, Rule: "two approvals and CI"})
	got, changed := RenameMergeApprovals(detail, "octo")
	if !changed {
		t.Fatal("not changed")
	}
	want := "abc1234 mergepace " + gone + ",octocat," + gone + ",hubot,+2 two approvals and CI"
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	if m := ParseMerge(got); len(m.Approvals) != 4 || m.Approvals[0] != gone {
		t.Errorf("parsed %+v", m)
	}
	for _, d := range []string{
		MergeDetail(Merge{Head: "abc1234", ApprovalsKnown: true, Approvals: []string{"octocat", "hub-octo"}, Rule: "octo"}),
		MergeDetail(Merge{Head: "abc1234", ApprovalsKnown: true}),
		MergeDetail(Merge{}),
		"garbage",
	} {
		if got, changed := RenameMergeApprovals(d, "octo"); changed || got != d {
			t.Errorf("%q changed to %q", d, got)
		}
	}
}

func TestRenameAgentRenamesMergeApprovals(t *testing.T) {
	t.Parallel()
	var l Log
	l.Add(Event{Repo: "a/b", Kind: MergeRecorded, Agent: "octo", PR: 1, At: time.Now(),
		Detail: MergeDetail(Merge{Head: "abc1234", ApprovalsKnown: true, Approvals: []string{"octo", "octocat"}, Rule: "r"})})
	l.RenameAgent(ByPersonKinds(), "octo", "a deleted account")
	for _, e := range l.Recent("a/b", 10) {
		if strings.Contains(e.Detail, "octo,") || ParseMerge(e.Detail).Approvals[0] != MergeDeletedName() || ParseMerge(e.Detail).Approvals[1] != "octocat" {
			t.Errorf("detail %q", e.Detail)
		}
	}
	// Recorded afterwards: renamed as it is recorded.
	l.Add(Event{Repo: "a/b", Kind: MergeRecorded, PR: 2, At: time.Now(),
		Detail: MergeDetail(Merge{Head: "abc1234", ApprovalsKnown: true, Approvals: []string{"octo"}, Rule: "r"})})
	for _, e := range l.Recent("a/b", 10) {
		if ParseMerge(e.Detail).Approvals[0] != MergeDeletedName() {
			t.Errorf("detail %q", e.Detail)
		}
	}
}
