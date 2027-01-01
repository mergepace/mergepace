package config

import (
	"strings"
	"testing"
	"time"
)

func TestCleanLeftover(t *testing.T) {
	t.Parallel()
	cases := [][2]string{{"", LeftoverOff}, {"off", LeftoverOff}, {"On", Leftover7}, {" 7  DAYS ", Leftover7},
		{"14 days", Leftover14}, {"30 days", Leftover30}, {"3 days", LeftoverOff}, {"yes", LeftoverOff}}
	for _, c := range cases {
		if got := CleanLeftover(c[0]); got != c[1] {
			t.Errorf("%q reads as %q, want %q", c[0], got, c[1])
		}
	}
	if LeftoverWait("on") != 7*24*time.Hour || LeftoverWait("off") != 0 || LeftoverWait("nonsense") != 0 {
		t.Error("LeftoverWait reads on as 7 days and anything unknown as off")
	}
}

func TestLeftoverError(t *testing.T) {
	t.Parallel()
	for _, ok := range []string{"", "off", "on", "7 days", "14 days", "30 days"} {
		if err := LeftoverError(ok); err != nil {
			t.Errorf("LeftoverError(%q) = %v, want nil", ok, err)
		}
	}
	if err := LeftoverError("1 day"); err == nil || !strings.Contains(err.Error(), "Leave it out for off") {
		t.Errorf("LeftoverError(1 day) = %v, want the choices and what to do", err)
	}
	c := Default()
	c.LeftoverBranches = "always"
	if err := c.Validate(); err == nil {
		t.Error("a .mergepace.yml with an unknown leftover_branches is refused")
	}
	c.LeftoverBranches = "on"
	if err := c.Validate(); err != nil {
		t.Errorf("leftover_branches: on is taken, got %v", err)
	}
}

func TestLeftoverLooser(t *testing.T) {
	t.Parallel()
	if l := LeftoverLooser("off", "on"); len(l) != 1 || !strings.HasPrefix(l[0], "Looser:") {
		t.Errorf("turning it on is looser, got %v", l)
	}
	if l := LeftoverLooser("30 days", "7 days"); len(l) != 1 || !strings.Contains(l[0], "sooner") {
		t.Errorf("a shorter wait is looser, got %v", l)
	}
	for _, c := range [][2]string{{"on", "off"}, {"7 days", "30 days"}, {"on", "7 days"}, {"off", "off"}} {
		if l := LeftoverLooser(c[0], c[1]); l != nil {
			t.Errorf("LeftoverLooser(%q, %q) = %v, want nothing looser", c[0], c[1], l)
		}
	}
}
