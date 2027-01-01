package settings

import (
	"context"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/config"
)

// A mode Mergepace can't read counts as Watch only; none is Full.
func TestCleanMode(t *testing.T) {
	for in, want := range map[string]string{"": ModeFull, "full": ModeFull, " Watch_Only ": ModeWatch, "hand_out_work": ModeHandOut, "turbo": ModeWatch} {
		if got := CleanMode(in); got != want {
			t.Errorf("CleanMode(%q) = %s, want %s", in, got, want)
		}
	}
	st := Settings{Mode: "turbo"}.Clean()
	if st.Mode != ModeWatch || st.ModeNow() != ModeWatch {
		t.Fatalf("Clean kept an unreadable mode: %q", st.Mode)
	}
	if (Settings{}).Clean().Mode != "" {
		t.Fatal("Clean set a mode where none was saved")
	}
	if StricterMode(ModeFull, ModeHandOut) != ModeHandOut || StricterMode(ModeWatch, ModeFull) != ModeWatch {
		t.Fatal("StricterMode")
	}
	if ModeName("") != "Full" || ModeName(ModeHandOut) != "Hand out work" || ModeName("x") != "Watch only" {
		t.Fatal("ModeName")
	}
}

// Only a change towards Full has "Looser:" lines.
func TestModeLooser(t *testing.T) {
	if l := ModeLooser(ModeWatch, ModeFull); len(l) != 3 || !strings.HasPrefix(l[0], "Looser: ") || !strings.Contains(l[1], "merges the pull requests") {
		t.Fatalf("watch to full: %v", l)
	}
	if l := ModeLooser(ModeWatch, ModeHandOut); len(l) != 1 || strings.Contains(l[0], "merge the pull requests") {
		t.Fatalf("watch to hand out: %v", l)
	}
	if l := ModeLooser(ModeHandOut, ModeFull); len(l) != 2 || !strings.Contains(l[0], "merge") {
		t.Fatalf("hand out to full: %v", l)
	}
	for _, c := range [][2]string{{ModeFull, ModeWatch}, {ModeFull, ModeHandOut}, {ModeHandOut, ModeWatch}, {ModeFull, ModeFull}} {
		if l := ModeLooser(c[0], c[1]); len(l) != 0 {
			t.Errorf("%s to %s: %v", c[0], c[1], l)
		}
	}
}

// A stricter mode is saved even while the repository's ID can't be read;
// a looser one isn't.
func TestModeStricterWhileIDUnknown(t *testing.T) {
	s := &Store{Base: config.Default()}
	if _, _, err := s.Update("acme/app", func(st *Settings) { st.Mode = ModeHandOut }); err != nil {
		t.Fatal(err)
	}
	s.CurrentID = func(context.Context, string) (string, string) { return "", "" }
	if _, _, err := s.Update("acme/app", func(st *Settings) { st.Mode = ModeWatch }); err != nil {
		t.Fatalf("stricter refused: %v", err)
	}
	if _, _, err := s.Update("acme/app", func(st *Settings) { st.Mode = ModeFull }); err == nil {
		t.Fatal("looser saved while the ID can't be read")
	}
	if got, _ := s.Get("acme/app"); got.ModeNow() != ModeWatch {
		t.Fatalf("mode %s", got.ModeNow())
	}
}
