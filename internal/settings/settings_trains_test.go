package settings

import (
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/config"
)

// A repository's merge.trains_at_once (#1170) lays over the server's; a new
// value that isn't one is refused on save, and more trains is looser.
func TestTrainsAtOnceSetting(t *testing.T) {
	t.Parallel()
	base := config.Default()
	if got := (Settings{}).Apply(base).TrainsAtOnce(); got != config.AutoTrainsAtOnce {
		t.Errorf("not set: %d, want the server's %d", got, config.AutoTrainsAtOnce)
	}
	if got := (Settings{TrainsAtOnce: "1"}).Apply(base).TrainsAtOnce(); got != 1 {
		t.Errorf("1: %d", got)
	}
	if err := (Settings{TrainsAtOnce: "9"}).validateTrain(); err == nil || !strings.Contains(err.Error(), "Groups tested at once") {
		t.Errorf("9: %v, want it refused", err)
	}
	if err := (Settings{Train: "maybe"}).validateTrain(); err == nil || !strings.Contains(err.Error(), "Merge changes together") || strings.Contains(err.Error(), "train") {
		t.Errorf("bad mode: %v, want the page's words", err)
	}
	if err := (Settings{TrainSize: 99}).validateTrain(); err == nil || !strings.Contains(err.Error(), "Most changes together") {
		t.Errorf("bad size: %v, want the page's words", err)
	}
	if err := (Settings{TrainsAtOnce: "4"}).validateTrain(); err != nil {
		t.Errorf("4: %v", err)
	}
	one, three := (Settings{TrainsAtOnce: "1"}).Apply(base), (Settings{TrainsAtOnce: "3"}).Apply(base)
	if got := TrainsAtOnceLooser(one, three); len(got) != 1 || !strings.HasPrefix(got[0], "Looser: up to 3 groups of pull requests") {
		t.Errorf("1 to 3: %v", got)
	}
	if got := TrainsAtOnceLooser(three, one); got != nil {
		t.Errorf("3 to 1: %v", got)
	}
	// The server's lock holds it: stricter lets a repository only lower it.
	base.Lock = config.Lock{Modes: map[string]string{"merge.trains_at_once": config.LockStricter}}
	if got := (Settings{TrainsAtOnce: "4"}).Apply(base).TrainsAtOnce(); got != config.AutoTrainsAtOnce {
		t.Errorf("4 under a stricter lock: %d", got)
	}
}
