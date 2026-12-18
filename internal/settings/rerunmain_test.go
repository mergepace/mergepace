package settings

import (
	"testing"

	"github.com/mergepace/mergepace/internal/config"
)

func TestRerunFailedOnMainLooser(t *testing.T) {
	t.Parallel()
	var off, on config.Config
	on.CI.RerunFailedOnMain = true
	if got := RerunFailedOnMainLooser(off, on); len(got) != 1 {
		t.Errorf("off to on: %v", got)
	}
	for _, c := range [][2]config.Config{{on, off}, {on, on}, {off, off}} {
		if got := RerunFailedOnMainLooser(c[0], c[1]); got != nil {
			t.Errorf("%v: %v", c, got)
		}
	}
}
