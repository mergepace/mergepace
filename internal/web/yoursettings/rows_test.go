package yoursettings_test

import (
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/emailchoice"
	"github.com/mergepace/mergepace/internal/web/yoursettings"
)

func TestRowsSayWhatIsInForce(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	week := []time.Time{now.Add(-time.Hour), now.Add(-48 * time.Hour)}
	for want, got := range map[string]yoursettings.Say{
		"No email":            yoursettings.Email(emailchoice.Saved{}, true),
		"Once a day":          yoursettings.Email(emailchoice.Saved{Choice: emailchoice.Digest}, false),
		"Never":               yoursettings.Email(emailchoice.Saved{Choice: emailchoice.Nothing, Pending: "a@example.com"}, false),
		"Right away":          yoursettings.Email(emailchoice.Saved{Choice: emailchoice.Needs, Address: "a@example.com"}, false),
		"Confirm it":          yoursettings.Email(emailchoice.Saved{Choice: emailchoice.Needs, Pending: "a@example.com"}, false),
		"1 place":             yoursettings.SignedIn("octo", 1),
		"":                    yoursettings.SignedIn("octo", -1),
		"Checking":            yoursettings.Setup(false, false, 0, 0, false),
		"Done":                yoursettings.Setup(true, true, 1, 0, false),
		"2 left":              yoursettings.Setup(true, false, 3, 2, true),
		"1 left":              yoursettings.Setup(true, false, 0, 0, false),
		"None yet":            yoursettings.Changed(nil, now, true),
		"None this week":      yoursettings.Changed([]time.Time{now.Add(-200 * time.Hour)}, now, true),
		"2 this week":         yoursettings.Changed(week, now, true),
		"2 or more this week": yoursettings.Changed(week, now, false),
	} {
		if got.Value != want {
			t.Errorf("%+v, want %q", got, want)
		}
	}
	if got := yoursettings.Setup(true, true, 1, 0, false).Line; got != "Every needed step is done. 1 optional step is left." {
		t.Errorf("line %q", got)
	}
	if got := yoursettings.Setup(true, false, 3, 2, true).Line; got != "2 steps are left. 1 optional step is left. One is put off." {
		t.Errorf("line %q", got)
	}
}
