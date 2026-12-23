package levels

import (
	"slices"
	"testing"
)

// skills_only (#180) locks and levels like routing.folders_first, with off
// the default: on is stricter, a "stricter" or locked floor keeps it on, and
// a value that isn't a yes or no is refused, never taken as off.
func TestSkillsOnlyLevels(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		c    Chain
		want bool
	}{
		{"off unless a level turns it on", Chain{}, false},
		{"repository turns it on", Chain{Repo: level(repoRef, one(SkillsOnly, set(true)))}, true},
		{"stricter floor keeps it on", Chain{Org: level(orgRef, one(SkillsOnly, setLock(true, Stricter))),
			Repo: level(repoRef, one(SkillsOnly, set(false)))}, true},
		{"locked level keeps it on", Chain{Org: level(orgRef, one(SkillsOnly, setLock(true, Locked))),
			Repo: level(repoRef, one(SkillsOnly, set(false)))}, true},
		{"locked off can't be turned on", Chain{Org: level(orgRef, one(SkillsOnly, setLock(false, Locked))),
			Repo: level(repoRef, one(SkillsOnly, set(true)))}, false},
		{"stricter floor that is off lets it be on", Chain{Org: level(orgRef, one(SkillsOnly, setLock(false, Stricter))),
			Repo: level(repoRef, one(SkillsOnly, set(true)))}, true},
	} {
		if got := resolveOK(t, tc.c, server()).Get(SkillsOnly).Value; got != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
	if _, err := Resolve(Chain{Repo: level(repoRef, one(SkillsOnly, set("off")))}, server()); err == nil {
		t.Error("unreadable value: resolved, want refused")
	}
}

// Turning skills_only off is looser and asks "Looser:"; turning it on never
// does.
func TestSkillsOnlyLooser(t *testing.T) {
	t.Parallel()
	on := Chain{Org: level(orgRef, one(SkillsOnly, set(true))), Repo: level(repoRef, nil)}
	off := Chain{Org: level(orgRef, one(SkillsOnly, set(false))), Repo: level(repoRef, nil)}
	lines, err := SettingLooser(SkillsOnly, on, off, server())
	if err != nil {
		t.Fatal(err)
	}
	if len(lines) != 1 || lines[0][:7] != "Looser:" {
		t.Errorf("turning it off: lines %q, want one Looser line", lines)
	}
	lines, err = SettingLooser(SkillsOnly, off, on, server())
	if err != nil {
		t.Fatal(err)
	}
	if len(lines) != 0 {
		t.Errorf("turning it on: lines %q, want none", lines)
	}
	p, err := MovePreview(Move{Repo: "fabrikam/app", Before: on, After: off}, server())
	if err != nil {
		t.Fatal(err)
	}
	if !p.Looser || !slices.ContainsFunc(p.Lines, func(l string) bool { return len(l) > 7 && l[:7] == "Looser:" }) {
		t.Errorf("move preview lines %q, want a Looser line", p.Lines)
	}
}
