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
		"Checking":            yoursettings.Setup(false, yoursettings.SetupLeft{}),
		"Done":                yoursettings.Setup(true, yoursettings.SetupLeft{Need: 6, NeedDone: 6, Optional: 1}),
		"3 left":              yoursettings.Setup(true, yoursettings.SetupLeft{Need: 6, NeedDone: 4, Checks: 1}),
		"None yet":            yoursettings.Changed(nil, now, true),
		"None this week":      yoursettings.Changed([]time.Time{now.Add(-200 * time.Hour)}, now, true),
		"2 this week":         yoursettings.Changed(week, now, true),
		"2 or more this week": yoursettings.Changed(week, now, false),
	} {
		if got.Value != want {
			t.Errorf("%+v, want %q", got, want)
		}
	}
	for want, c := range map[string]yoursettings.SetupLeft{
		"Mergepace is checking what is left.":                                                  {},
		"Every needed step is done.":                                                           {Need: 6, NeedDone: 6},
		"Every needed step is done. 1 other check needs you. 1 optional step is left.":         {Need: 6, NeedDone: 6, Checks: 1, Optional: 1},
		"2 needed steps are left. 1 step is still being read. 1 step is blocked by your plan.": {Need: 6, NeedDone: 3, Reading: 1, Blocked: 1},
		"1 step is still being read.":                                                          {Need: 6, NeedDone: 5, Reading: 1},
	} {
		if got := yoursettings.Setup(true, c).Line; got != want {
			t.Errorf("%+v: line %q, want %q", c, got, want)
		}
	}
}
