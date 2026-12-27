package approvals

import (
	"slices"
	"strings"
	"testing"
	"time"
)

// One kind's approval never counts as another's or as the general
// reviewer's (#1234): OfKind keeps only the kind asked for.
func TestOfKind(t *testing.T) {
	t.Parallel()
	list := []Approval{{Agent: "a"}, {Agent: "b", Kind: "Database"}, {Agent: "c", Kind: "Security"}, {Agent: "d", Kind: " database "}}
	names := func(l []Approval) []string {
		var out []string
		for _, a := range l {
			out = append(out, a.Agent)
		}
		return out
	}
	if got := names(OfKind(list, "")); !slices.Equal(got, []string{"a"}) {
		t.Errorf("general: %v", got)
	}
	if got := names(OfKind(list, "Database")); !slices.Equal(got, []string{"b", "d"}) {
		t.Errorf("database: %v", got)
	}
	if got := names(OfKind(list, "Tests")); len(got) != 0 {
		t.Errorf("tests: %v", got)
	}
}

// Decide compares an approval only with its own kind's: the same name may
// approve a commit as the general reviewer and for a kind, and the same
// kind again is the same approval.
func TestDecideByKind(t *testing.T) {
	t.Parallel()
	at := time.Now()
	general := Approval{SHA: "abc", Agent: "octo/rev-s-1", TokenNonce: "k1", Base: "main", At: at}
	kind := general
	kind.Kind, kind.TokenNonce = "Database", "k2"
	if act, _, _, clash := Decide([]Approval{general}, kind); act != Insert || clash {
		t.Fatalf("a kind beside the general approval: %v %v", act, clash)
	}
	if act, _, earlier, clash := Decide([]Approval{general, kind}, kind); act != Skip || clash || earlier.Kind != "Database" {
		t.Fatalf("the kind again: %v %+v %v", act, earlier, clash)
	}
	other := kind
	other.Kind, other.Agent = "Security", "octo/rev-s-2"
	if act, _, _, clash := Decide([]Approval{general, kind}, other); act != Insert || clash {
		t.Fatalf("another kind under a name of the same stable name: %v %v", act, clash)
	}
}

// KindLines says where each needed kind stands: approved by its own run,
// by a person (which counts for every kind), or waiting with its number of
// files; Waiting names those not in.
func TestKindLines(t *testing.T) {
	t.Parallel()
	called := []NeededKind{{Name: "Database", Files: []string{"**/*.sql"}}, {Name: "Security", Files: []string{"auth/**"}}}
	files := []string{"db/1.sql", "db/2.sql", "auth/login.go", "web/page.go"}
	lines := KindLines(called, files, true, false, func(k string) (bool, string) { return k == "Security", "" })
	if got := Waiting(lines); !slices.Equal(got, []string{"Database"}) {
		t.Fatalf("waiting: %v", got)
	}
	if lines[0].Text() != "Database: waiting for its review (2 of its files changed)" || lines[0].Mark() != '!' {
		t.Errorf("database line: %c %q", lines[0].Mark(), lines[0].Text())
	}
	if lines[1].Text() != "Security: approved" || lines[1].Mark() != '✓' {
		t.Errorf("security line: %c %q", lines[1].Mark(), lines[1].Text())
	}
	person := KindLines(called, files, true, true, nil)
	if len(Waiting(person)) != 0 || person[0].Text() != "Database: approved by a person" {
		t.Errorf("a person's approval: %+v", person)
	}
	cut := KindLines(called[:1], nil, false, false, nil)
	if cut[0].Text() != "Database: waiting for its review (not every changed file could be listed)" {
		t.Errorf("a list that isn't whole: %q", cut[0].Text())
	}
	if one := KindLines(called[1:], files, true, false, nil); one[0].Text() != "Security: waiting for its review (1 of its files changed)" {
		t.Errorf("one file: %q", one[0].Text())
	}
	// An earlier commit's approval that stays says which commit (#1235).
	stays := KindLines(called, files, true, true, func(k string) (bool, string) { return k == "Database", "4f2a91c0" + strings.Repeat("0", 32) })
	if len(Waiting(stays)) != 0 || stays[0].Text() != "Database: approved 4f2a91c, none of its files changed since" || stays[0].Mark() != '✓' {
		t.Errorf("an approval that stays: %c %q", stays[0].Mark(), stays[0].Text())
	}
	if got := Staying(stays); !slices.Equal(got, []string{"Database"}) || len(Staying(lines)) != 0 {
		t.Errorf("staying: %v, and %v with none", got, Staying(lines))
	}
}
