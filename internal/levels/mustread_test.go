package levels

import (
	"slices"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/config"
)

// #1226: "When it wasn't received" passes down the levels: send_back from
// the server by default, a stricter level above keeps the levels below
// from moving towards warn but lets them move towards block_merge, a lock
// holds, and a value Mergepace can't read counts as block_merge.
func TestMustReadNotReceivedLevels(t *testing.T) {
	t.Parallel()
	block, back, warn := "block_merge", "send_back", "warn"
	s := MustReadNotReceived
	for _, tc := range []struct {
		name string
		c    Chain
		want string
	}{
		{"server's default", Chain{}, back},
		{"repository's own", Chain{Repo: level(repoRef, one(s, set(warn)))}, warn},
		{"organization's inherited", Chain{Org: level(orgRef, one(s, set(block))), Repo: level(repoRef, nil)}, block},
		{"stricter above holds", Chain{Org: level(orgRef, one(s, setLock(back, Stricter))), Repo: level(repoRef, one(s, set(warn)))}, back},
		{"stricter above lets it go stricter", Chain{Org: level(orgRef, one(s, setLock(back, Stricter))), Repo: level(repoRef, one(s, set(block)))}, block},
		{"locked holds", Chain{Org: level(orgRef, one(s, setLock(warn, Locked))), Repo: level(repoRef, one(s, set(block)))}, warn},
		{"unreadable is block_merge", Chain{Org: level(orgRef, one(s, set(warn))), Repo: level(repoRef, one(s, set("ignore")))}, block},
	} {
		if got := resolveOK(t, tc.c, server()).Get(s); got.Value != tc.want {
			t.Errorf("%s: %+v, want %s", tc.name, got, tc.want)
		}
	}
	if d, ok := Lookup(s); !ok || !d.CanBeStricter() {
		t.Fatal("not a setting with a stricter direction")
	}
	if err := level(orgRef, one(s, set("maybe"))).Validate(); err == nil || !strings.Contains(err.Error(), "block_merge, send_back or warn") {
		t.Errorf("Validate: %v", err)
	}
}

// #1226: any move towards warn asks "Looser:" first, at every level's save
// and move; a move towards block_merge doesn't. Not set counts as
// send_back.
func TestMustReadNotReceivedLooser(t *testing.T) {
	t.Parallel()
	srv := Level{Ref: serverRef}
	at := func(v string) Chain {
		if v == "" {
			return Chain{Repo: level(repoRef, nil)}
		}
		return Chain{Repo: level(repoRef, one(MustReadNotReceived, set(v)))}
	}
	for _, tc := range []struct {
		was, now string
		looser   bool
	}{
		{"block_merge", "send_back", true}, {"block_merge", "warn", true}, {"send_back", "warn", true}, {"", "warn", true},
		{"block_merge", "", true}, {"garbled", "send_back", true},
		{"warn", "send_back", false}, {"send_back", "block_merge", false}, {"", "block_merge", false}, {"", "send_back", false},
	} {
		got, err := SettingLooser(MustReadNotReceived, at(tc.was), at(tc.now), srv)
		if err != nil {
			t.Fatal(err)
		}
		if want := config.MustReadNotReceivedLooser(tc.was, tc.now); !slices.Equal(got, want) || (len(got) > 0) != tc.looser {
			t.Errorf("%q → %q: %q, want looser %v", tc.was, tc.now, got, tc.looser)
		}
	}
	// A move of the repository between levels says it too.
	before := withWS(Chain{Org: level(orgRef, nil), Repo: level(repoRef, nil)}, clientXRef, one(MustReadNotReceived, set("block_merge")))
	after := Chain{Org: level(orgRef, nil), Repo: level(repoRef, one(MustReadNotReceived, set("warn")))}
	p, err := MovePreview(Move{Repo: "fabrikam/app", Before: before, After: after}, server())
	if err != nil {
		t.Fatal(err)
	}
	want := config.MustReadNotReceivedLooser("block_merge", "warn")[0]
	if !slices.Contains(p.Lines, want) {
		t.Errorf("missing %q in:\n%s", want, strings.Join(p.Lines, "\n"))
	}
	back, err := MovePreview(Move{Repo: "fabrikam/app", Before: after, After: before}, server())
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range back.Lines {
		if strings.HasPrefix(l, "Looser:") && strings.Contains(l, "must-read") {
			t.Errorf("a stricter move shows %q", l)
		}
	}
}
