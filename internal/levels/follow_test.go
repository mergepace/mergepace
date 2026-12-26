package levels

import (
	"reflect"
	"testing"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/settings"
)

// A repository follows what its workspace sets, for all its repositories or
// on this one, whatever value it has of its own; the server's values and
// the settings with their own way (the merge rules) aren't listed.
func TestFollowed(t *testing.T) {
	t.Parallel()

	server := Level{Ref: Ref{Kind: Server}, Settings: map[Setting]Entry{ClaimMinutes: {Value: 120}, AimHours: {Value: 2.0}}}
	chain := Chain{
		Org: &Level{Ref: Ref{Kind: Org, ID: "o"}, Settings: map[Setting]Entry{ClaimMinutes: {Value: 33}, Reviewers: {Value: []string{"octo"}}}},
		Repo: &Level{Ref: Ref{Kind: Repo, ID: "r"}, Settings: map[Setting]Entry{
			ClaimMinutes: {Value: 44},
			AimHours:     {Value: 5.0},
			Ideas:        {Value: config.IdeasAsk, Workspace: &FromWorkspace{SetBy: SetByWorkspace, Value: config.IdeasDecide}},
		}},
	}
	got, err := Followed(chain, server)
	if want := map[Setting]any{ClaimMinutes: 33, Ideas: config.IdeasDecide}; err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("Followed = %v, %v; want %v", got, err, want)
	}
	if v := chain.Repo.Settings[ClaimMinutes].Value; v != 44 {
		t.Errorf("Followed changed the chain: claim minutes %v", v)
	}

	over := Over(Level{Settings: map[Setting]Entry{ClaimMinutes: {Value: 44}}}, got)
	if over.Settings[ClaimMinutes].Value != 44 || over.Settings[Ideas].Value != config.IdeasDecide {
		t.Errorf("Over = %+v, want the own value kept and the followed one added", over.Settings)
	}
}

// Every followable setting survives Overlay: a page that shows the
// workspace's value and a save that starts from it agree on it.
func TestFollowableSettingsReachOverlay(t *testing.T) {
	t.Parallel()

	for _, s := range followable {
		if _, ok := Lookup(s); !ok {
			t.Errorf("%s isn't a setting", s)
		}
	}
	base := config.Default()
	st := Overlay(settings.From("acme/app", base), Over(Level{}, map[Setting]any{ClaimMinutes: 33, SkillsOnly: true, Train: config.TrainOff}), base)
	if v, ok := Picked(ClaimMinutes, st, base); !ok || v != 33 {
		t.Errorf("claim minutes = %v, %v", v, ok)
	}
	if v, ok := Picked(SkillsOnly, st, base); !ok || v != true {
		t.Errorf("only these skills = %v, %v", v, ok)
	}
	if v, ok := Picked(Instructions, st, base); ok {
		t.Errorf("a text not set counts as picked: %v", v)
	}
	if _, ok := Picked(Merge, st, base); ok {
		t.Error("the merge rules count as picked here; they keep their own way")
	}
}
