package improve

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"
)

type fakeStore struct {
	off   bool
	fail  error
	saves int
}

func (f *fakeStore) WeakOff(context.Context, string) (bool, error) { return f.off, f.fail }
func (f *fakeStore) SetWeakOff(_ context.Context, _ string, off bool, _ time.Time) error {
	if f.saves++; f.fail == nil {
		f.off = off
	}
	return f.fail
}

func TestSwitch(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		everyone, admin bool
		fail            error
		line            string // on the row, "" for no row
		button          bool
		code, saves     int
	}{
		"an admin":               {true, true, nil, "kept 90 days", true, 200, 1},
		"a member":               {true, false, nil, "An admin of the workspace can change this.", false, 403, 0},
		"the database is down":   {true, true, errors.New("down"), "couldn't read this just now", false, 503, 1},
		"not every one is asked": {false, true, nil, "", false, 404, 0},
	} {
		f := &fakeStore{fail: c.fail}
		s := Switch{Store: f, Everyone: c.everyone, ID: "w", Name: "FABRIKAM", Log: slog.New(slog.DiscardHandler)}
		rows := s.Row(context.Background(), c.admin, "/post")
		if len(rows) > 0 != (c.line != "") || len(rows) > 0 && (!strings.Contains(rows[0].Line, c.line) || (rows[0].Action != nil) != c.button) {
			t.Errorf("%s: row %+v", name, rows)
		}
		code, done, failed := s.Press(context.Background(), c.admin, true, "octo", time.Time{})
		if code != c.code || f.saves != c.saves || f.off != (code == 200) || (done == "") == (failed == "") {
			t.Errorf("%s: %d, saved %d times, off %v, %q %q", name, code, f.saves, f.off, done, failed)
		}
		if c.code != 200 {
			continue
		}
		code, done, failed = s.Press(context.Background(), c.admin, false, "octo", time.Time{})
		if code != 200 || f.off || failed != "" || !strings.Contains(done, "is on. Counting starts again tomorrow.") {
			t.Errorf("%s, on again: %d, off %v, %q %q", name, code, f.off, done, failed)
		}
	}
}

// The list says how settings are kept, and that a task can come from fewer
// than 3 workspaces when whoever runs the server makes one.
func TestSwitchSaysWhatIsKept(t *testing.T) {
	t.Parallel()
	s := Switch{Store: &fakeStore{}, Everyone: true, ID: "w", Name: "FABRIKAM", Log: slog.New(slog.DiscardHandler)}
	rows := s.Row(context.Background(), true, "/post")
	if len(rows) != 1 {
		t.Fatalf("rows %+v", rows)
	}
	all := strings.Join(rows[0].Details, "\n")
	for _, want := range []string{"up, down, on or off", "Never the number or text they were changed to", "Whoever runs this server can also make a public task of a problem fewer workspaces have"} {
		if !strings.Contains(all, want) {
			t.Errorf("the list doesn't say %q:\n%s", want, all)
		}
	}
	if strings.Contains(all, "never their values") {
		t.Errorf("the list still says values are never kept:\n%s", all)
	}
}
