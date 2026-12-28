package levels

import (
	"slices"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/settings"
)

// merge.train and merge.train_size set on an organization, or by the
// workspace on a repository, apply to its repositories, nearest first; off is the stricter way, and a lock
// keeps a lower level from turning the train on (#5892).
func TestTrainAcrossLevels(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		c    Chain
		want string
	}{
		{"the server's train is auto", Chain{}, config.TrainAuto},
		{"organization turns it off", Chain{Org: level(orgRef, one(Train, set(config.TrainOff))), Repo: level(repoRef, nil)}, config.TrainOff},
		{"workspace turns it off", Chain{Repo: onRepo(one(Train, set(config.TrainOff)), nil)}, config.TrainOff},
		{"repository turns it back on under an open organization", Chain{Org: level(orgRef, one(Train, set(config.TrainOff))),
			Repo: level(repoRef, one(Train, set(config.TrainAuto)))}, config.TrainAuto},
		{"stricter off keeps a repository from turning it on", Chain{Org: level(orgRef, one(Train, setLock(config.TrainOff, Stricter))),
			Repo: level(repoRef, one(Train, set(config.TrainAuto)))}, config.TrainOff},
		{"stricter off keeps the workspace from turning it on", Chain{Org: level(orgRef, one(Train, setLock(config.TrainOff, Stricter))),
			Repo: onRepo(one(Train, set(config.TrainAuto)), nil)}, config.TrainOff},
		{"locked off keeps a repository from turning it on", Chain{Repo: onRepo(one(Train, setLock(config.TrainOff, Locked)), one(Train, set(config.TrainAuto)))}, config.TrainOff},
		{"stricter auto lets a repository turn it off", Chain{Org: level(orgRef, one(Train, setLock(config.TrainAuto, Stricter))),
			Repo: level(repoRef, one(Train, set(config.TrainOff)))}, config.TrainOff},
		{"a value it can't read counts as off", Chain{Repo: level(repoRef, one(Train, set("sometimes")))}, config.TrainOff},
		{"case and spaces are read as config reads them", Chain{Org: level(orgRef, one(Train, set(" Auto "))),
			Repo: onRepo(one(Train, set(config.TrainOff)), one(Train, set(" Auto ")))}, config.TrainAuto},
	} {
		if got := resolveOK(t, tc.c, server()).Get(Train).Value; got != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}

	for _, tc := range []struct {
		name string
		c    Chain
		want int
	}{
		{"the server's size", Chain{}, config.DefaultTrainSize},
		{"organization's size", Chain{Org: level(orgRef, one(TrainSize, set(3))), Repo: level(repoRef, nil)}, 3},
		{"workspace's size over the organization's", Chain{Org: level(orgRef, one(TrainSize, set(3))),
			Repo: onRepo(one(TrainSize, set(10)), nil)}, 10},
		{"locked size", Chain{Org: level(orgRef, one(TrainSize, setLock(4, Locked))), Repo: level(repoRef, one(TrainSize, set(12)))}, 4},
	} {
		if got := resolveOK(t, tc.c, server()).Get(TrainSize).Value; got != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
	// A size out of range is refused, never dropped for the level above's
	// (config counts the train off with it).
	if _, err := Resolve(Chain{Repo: level(repoRef, one(TrainSize, set(config.MaxTrainSize+1)))}, server()); err == nil {
		t.Error("size out of range: resolved, want refused")
	}
	if d, _ := Lookup(TrainSize); d.CanBeStricter() {
		t.Error("train size has no stricter way")
	}
	for _, l := range []Level{
		{Ref: orgRef, Settings: one(Train, set("on"))},
		{Ref: orgRef, Settings: one(Train, set(""))},
		{Ref: orgRef, Settings: one(TrainSize, set(0))},
		{Ref: orgRef, Settings: one(TrainSize, set(config.MinTrainSize-1))},
		{Ref: orgRef, Settings: one(TrainSize, set(config.MaxTrainSize+1))},
		{Ref: orgRef, Settings: one(TrainSize, setLock(4, Stricter))},
	} {
		if err := l.Validate(); err == nil {
			t.Errorf("%+v: saved", l.Settings)
		}
	}
	for _, l := range []Level{
		{Ref: orgRef, Settings: one(Train, setLock(config.TrainOff, Stricter))},
		{Ref: orgRef, Settings: map[Setting]Entry{Train: set(config.TrainAuto), TrainSize: setLock(config.MaxTrainSize, Locked)}},
	} {
		if err := l.Validate(); err != nil {
			t.Errorf("%+v: %v", l.Settings, err)
		}
	}
}

// Overlay gives a repository's saved settings the train its level sets, and
// the server's where it sets none; KeepHeld keeps the saved row's copies.
func TestTrainOverlayAndKeepHeld(t *testing.T) {
	t.Parallel()
	base := config.Default()
	st := settings.From("fabrikam/app", base)
	st.Train, st.TrainSize = config.TrainOff, 9
	back := Overlay(st, Level{Ref: repoRef, Settings: map[Setting]Entry{}}, base)
	if back.Train != "" || back.TrainSize != 0 {
		t.Errorf("level sets none: %q/%d, want the server's", back.Train, back.TrainSize)
	}
	back = Overlay(settings.From("fabrikam/app", base), Level{Ref: repoRef, Settings: map[Setting]Entry{Train: set(config.TrainOff), TrainSize: set(4)}}, base)
	if c := back.Apply(base); c.TrainOn() || c.Train.Size != 4 {
		t.Errorf("level off and 4: %+v", c.Train)
	}
	kept := KeepHeld(settings.Settings{Train: config.TrainAuto, TrainSize: 2}, st)
	if kept.Train != config.TrainOff || kept.TrainSize != 9 {
		t.Errorf("KeepHeld: %q/%d, want the kept off/9", kept.Train, kept.TrainSize)
	}
	if !slices.Contains(Later, Train) || !slices.Contains(Later, TrainSize) {
		t.Errorf("Later %v: a repository moved to levels before the train joined them keeps its own", Later)
	}
	lvl := CopyLater(repoRef, st, base, func(Setting) bool { return true })
	if lvl.Settings[Train].Value != config.TrainOff || lvl.Settings[TrainSize].Value != 9 {
		t.Errorf("CopyLater: %+v", lvl.Settings)
	}
}

// Turning the train on is listed as looser; turning it off isn't.
func TestMovePreviewTrain(t *testing.T) {
	t.Parallel()
	// The repository sets nothing itself: it moves to an organization whose
	// own value is looser.
	other := Ref{Kind: Org, ID: "github.com:200", Name: "contoso"}
	before := Chain{Org: level(orgRef, one(Train, set(config.TrainOff))), Repo: level(repoRef, nil)}
	after := Chain{Org: level(other, one(Train, set(config.TrainAuto))), Repo: level(repoRef, nil)}
	p, err := MovePreview(Move{Repo: "fabrikam/app", Before: before, After: after}, server())
	if err != nil {
		t.Fatal(err)
	}
	want := `Looser: “Merge changes together” was "off" (from workspace fabrikam), now "auto" (from workspace contoso).`
	if !slices.Contains(p.Lines, want) {
		t.Errorf("lines %q, want %q", p.Lines, want)
	}
	p, err = MovePreview(Move{Repo: "fabrikam/app", Before: after, After: before}, server())
	if err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(p.Lines, func(l string) bool { return strings.HasPrefix(l, "Looser:") }) {
		t.Errorf("turning the train off listed as looser: %q", p.Lines)
	}
	if got := valueText(TrainSize, 6); got != "6 pull requests" {
		t.Errorf("size in words: %q", got)
	}
}
