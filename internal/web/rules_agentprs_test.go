package web

import (
	"os"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/mergerule"
)

// answerNameOf is the answer p's lines are, "" when none.
func answerNameOf(p mergerule.Policy) string { n, _ := answerOf(p); return n }

// undoPerHourLine is the "Looser:" line of undoPerHourSite's undo: the
// words a normal save of the same value shows (#4516).
const undoPerHourLine = "Looser: “Merges an hour” was 2 an hour (from this repository), now 5 an hour (from workspace acme)."

// perHourOwn is the repository's own “Merges an hour”, or nil.
func perHourOwn(hl *histLevels) any {
	hl.fakeLevels.mu.Lock()
	defer hl.fakeLevels.mu.Unlock()
	return hl.fakeLevels.repo.Level.Settings[levels.MaxPerHour].Value
}

// changedQuery names only the settings the save wrote, whatever else moved
// meanwhile (Save all uses it too).
func TestChangedQueryOnlyWritten(t *testing.T) {
	t.Parallel()

	before := map[levels.Setting]int64{levels.Merge: 1, levels.MaxPerHour: 1}
	after := map[levels.Setting]int64{levels.Merge: 2, levels.MaxPerHour: 3, levels.Label: 4}
	if got := changedQuery(before, after, []levels.Setting{levels.Merge}); got != "&changed=merge" {
		t.Errorf("wrote merge: %q", got)
	}
	if got := changedQuery(before, after, nil); got != "" {
		t.Errorf("wrote nothing: %q", got)
	}
	if got := changedQuery(before, after, []levels.Setting{levels.Label, levels.Merge, levels.Mode}); got != "&changed=label,merge" {
		t.Errorf("wrote label, merge, mode: %q", got)
	}
}

// One stepper markup: Customize draws its numbers with the "stepper" block, and none of them types a number
// box of its own.
func TestOneStepperMarkup(t *testing.T) {
	t.Parallel()

	for _, f := range []string{"customize.html"} {
		b, err := os.ReadFile("templates/" + f)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(b), `{{template "stepper" `) {
			t.Errorf("%s doesn't use the stepper block", f)
		}
		if strings.Contains(string(b), `type="number"`) {
			t.Errorf("%s draws a number box of its own", f)
		}
	}
}

// A choice setting's undo line uses the option's own title, not the saved
// word with underscores removed (#3271).
func TestUndoValueTextUsesOptionTitles(t *testing.T) {
	t.Parallel()
	mode, _ := levels.Lookup(levels.Mode)
	stop, _ := levels.Lookup(levels.StopAfterBreak)
	for _, c := range []struct {
		d    levels.Def
		v    string
		want string
	}{
		{mode, "hand_out_work", "Hand out work"},
		{mode, "watch_only", "Watch only"},
		{stop, "until_person", "stop until a person resumes it"},
		{stop, "off", "don't stop"},
	} {
		if got := undoValueText(c.d, c.v); got != c.want {
			t.Errorf("%s %q: got %q, want %q", c.d.Name, c.v, got, c.want)
		}
	}
}

// A name with no stepper fails to draw, rather than a value that saves
// nothing.
func TestUnknownStepperFails(t *testing.T) {
	t.Parallel()
	if _, err := (settingsForm{}).Stepper("max_agnets"); err == nil {
		t.Error("an unknown stepper was drawn")
	}
}
