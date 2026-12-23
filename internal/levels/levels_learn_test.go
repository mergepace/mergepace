package levels

import (
	"slices"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/settings"
)

// rp is suggestions.ranges with only a range for reviewers at once.
func rp(lo, hi int) config.TrialRanges {
	return config.TrialRanges{ReviewParallel: config.TrialRange{Fewest: lo, Most: hi}}
}

// A range's limits are the settings' own: a range can't reach past what
// the setting itself may be.
func TestTrialLimitsMatchSettings(t *testing.T) {
	t.Parallel()
	if config.MaxTrialReviewParallel != settings.MaxReviewParallel || config.MaxTrialAgents != settings.MaxAgents ||
		config.MaxMaxOpenPerFolder != settings.MaxMaxOpenPerFolder {
		t.Errorf("trial limits %d, %d, %d; settings %d, %d, %d", config.MaxTrialReviewParallel, config.MaxTrialAgents, config.MaxMaxOpenPerFolder,
			settings.MaxReviewParallel, settings.MaxAgents, settings.MaxMaxOpenPerFolder)
	}
}

// suggestions.ranges is inherited; a "stricter" level above keeps each
// range below inside its own (narrower is stricter), a number it doesn't
// try isn't tried below, and with no value of its own it lets nothing be
// tried. A range that can't be read, or is upside down, is refused when set
// and means that number isn't tried when already saved, never the range
// from above.
func TestSuggestionsRanges(t *testing.T) {
	t.Parallel()
	get := func(c Chain) config.TrialRanges {
		r, _ := resolveOK(t, c, server()).Get(SuggestionsRanges).Value.(config.TrialRanges)
		return r
	}
	both := config.TrialRanges{ReviewParallel: config.TrialRange{Fewest: 2, Most: 4}, Agents: config.TrialRange{Fewest: 3, Most: 6}}
	for _, tc := range []struct {
		name string
		c    Chain
		want config.TrialRanges
	}{
		{"not set anywhere", Chain{Repo: level(repoRef, nil)}, config.TrialRanges{}},
		{"inherited", Chain{Org: level(orgRef, one(SuggestionsRanges, set(both))), Repo: level(repoRef, nil)}, both},
		{"own wins while open", Chain{Org: level(orgRef, one(SuggestionsRanges, set(both))), Repo: level(repoRef, one(SuggestionsRanges, set(rp(1, 8))))}, rp(1, 8)},
		{"stricter: narrowed", Chain{Org: level(orgRef, one(SuggestionsRanges, setLock(both, Stricter))), Repo: level(repoRef, one(SuggestionsRanges, set(rp(1, 3))))}, rp(2, 3)},
		{"stricter: wider kept inside", Chain{Org: level(orgRef, one(SuggestionsRanges, setLock(rp(2, 4), Stricter))), Repo: level(repoRef, one(SuggestionsRanges, set(rp(1, 9))))}, rp(2, 4)},
		{"stricter: a number above doesn't try", Chain{Org: level(orgRef, one(SuggestionsRanges, setLock(rp(2, 4), Stricter))),
			Repo: level(repoRef, one(SuggestionsRanges, set(config.TrialRanges{Agents: config.TrialRange{Fewest: 1, Most: 4}})))}, config.TrialRanges{}},
		{"stricter: no overlap", Chain{Org: level(orgRef, one(SuggestionsRanges, setLock(rp(2, 3), Stricter))), Repo: level(repoRef, one(SuggestionsRanges, set(rp(5, 6))))}, config.TrialRanges{}},
		{"stricter without a value", Chain{Org: level(orgRef, one(SuggestionsRanges, Entry{Lock: Stricter})), Repo: level(repoRef, one(SuggestionsRanges, set(rp(1, 3))))}, config.TrialRanges{}},
		{"locked", Chain{Org: level(orgRef, one(SuggestionsRanges, setLock(rp(2, 2), Locked))), Repo: level(repoRef, one(SuggestionsRanges, set(rp(1, 9))))}, rp(2, 2)},
		{"upside down below: not tried", Chain{Org: level(orgRef, one(SuggestionsRanges, set(both))), Repo: level(repoRef, one(SuggestionsRanges, set(rp(4, 2))))}, config.TrialRanges{}},
	} {
		if got := get(tc.c); got != tc.want {
			t.Errorf("%s: %+v, want %+v", tc.name, got, tc.want)
		}
	}
	for _, bad := range []config.TrialRanges{rp(4, 2), rp(0, 2), rp(1, settings.MaxReviewParallel+1)} {
		if err := (Level{Ref: repoRef, Settings: one(SuggestionsRanges, set(bad))}).Validate(); err == nil || !strings.Contains(err.Error(), "the fewest and the most") {
			t.Errorf("Validate(%+v): %v, want a refusal saying what a range is", bad, err)
		}
	}
	if err := (Level{Ref: orgRef, Settings: one(SuggestionsRanges, setLock(both, Stricter))}).Validate(); err != nil {
		t.Errorf("stricter lock: %v", err)
	}
}

// Moving to try gives a "Looser:" line, and one for each number Mergepace
// may then try, with its range; a wider range is looser, naming the number
// and both ranges; a narrower one, or a move back towards ask, isn't.
func TestTryLooserLines(t *testing.T) {
	t.Parallel()
	ranges := config.TrialRanges{ReviewParallel: config.TrialRange{Fewest: 2, Most: 4}, MaxOpenPerFolder: config.TrialRange{Fewest: 1, Most: 4}}
	withRanges := func(apply string, r config.TrialRanges) Chain {
		return Chain{Org: level(orgRef, map[Setting]Entry{SuggestionsApply: set(apply), SuggestionsRanges: set(r)}), Repo: level(repoRef, nil)}
	}
	auto, try, ask := config.SuggestionsAuto, config.SuggestionsTry, config.SuggestionsAsk

	got, err := SettingLooser(SuggestionsApply, withRanges(auto, ranges), withRanges(try, ranges), server())
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		`Looser: apply suggestions was "Safe ones by itself" (from organization fabrikam), now "Try changes and keep what helps" (from organization fabrikam).`,
		"Looser: Mergepace may try reviewers at once from 2 to 4, and keep it when it helps.",
		"Looser: Mergepace may try the most open pull requests per folder from 1 to 4, and keep it when it helps.",
	}
	if !slices.Equal(got, want) {
		t.Errorf("auto to try:\n got %q\nwant %q", got, want)
	}

	// No ranges: only the move itself is looser.
	got, _ = SettingLooser(SuggestionsApply, withRanges(auto, config.TrialRanges{}), withRanges(try, config.TrialRanges{}), server())
	if len(got) != 1 || !strings.Contains(got[0], "Try changes and keep what helps") {
		t.Errorf("try with no ranges: %q", got)
	}
	// ask to auto is looser too (ask, auto, try, strictest first).
	if got, _ := SettingLooser(SuggestionsApply, withRanges(ask, ranges), withRanges(auto, ranges), server()); len(got) != 1 {
		t.Errorf("ask to auto: %q, want one Looser: line", got)
	}
	for _, m := range [][2]string{{try, auto}, {auto, ask}, {try, ask}, {try, try}} {
		if got, _ := SettingLooser(SuggestionsApply, withRanges(m[0], ranges), withRanges(m[1], ranges), server()); len(got) != 0 {
			t.Errorf("%s to %s: %q, want nothing looser", m[0], m[1], got)
		}
	}

	// A wider range, and a number not tried before.
	wider := config.TrialRanges{ReviewParallel: config.TrialRange{Fewest: 1, Most: 4}, Agents: config.TrialRange{Fewest: 3, Most: 6}, MaxOpenPerFolder: config.TrialRange{Fewest: 1, Most: 4}}
	got, _ = SettingLooser(SuggestionsRanges, withRanges(try, ranges), withRanges(try, wider), server())
	want = []string{
		"Looser: reviewers at once may be tried from 1 to 4, instead of from 2 to 4 (from organization fabrikam).",
		"Looser: the most agents at once may be tried from 3 to 6, instead of not at all (from organization fabrikam).",
	}
	if !slices.Equal(got, want) {
		t.Errorf("wider:\n got %q\nwant %q", got, want)
	}
	if got, _ := SettingLooser(SuggestionsRanges, withRanges(try, wider), withRanges(try, ranges), server()); len(got) != 0 {
		t.Errorf("narrower: %q, want nothing looser", got)
	}

	// A move into a project that sets try lists the ranges too.
	p, err := MovePreview(Move{Repo: "fabrikam/app",
		Before: Chain{Org: level(orgRef, one(SuggestionsRanges, set(ranges))), Repo: level(repoRef, nil)},
		After:  Chain{Org: level(orgRef, one(SuggestionsRanges, set(ranges))), Project: level(projectRef, one(SuggestionsApply, set(try))), Repo: level(repoRef, nil)},
	}, server())
	if err != nil {
		t.Fatal(err)
	}
	if !p.Looser || !slices.Contains(p.Lines, "Looser: Mergepace may try reviewers at once from 2 to 4, and keep it when it helps.") {
		t.Errorf("move preview: %q", p.Lines)
	}
}
