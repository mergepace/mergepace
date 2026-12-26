package improve

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"
)

type fakeStore struct {
	off              bool
	readErr, saveErr error
	sets             int
}

func (f *fakeStore) WeakOff(context.Context, string) (bool, error) { return f.off, f.readErr }

func (f *fakeStore) SetWeakOff(_ context.Context, _ string, off bool, _ time.Time) error {
	f.sets++
	if f.saveErr != nil {
		return f.saveErr
	}
	f.off = off
	return nil
}

func newSwitch(st *fakeStore) Switch {
	return Switch{Store: st, Everyone: true, ID: "org-1", Name: "Acme", Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
}

var now = time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)

func TestRowMemberSeesNoButton(t *testing.T) {
	t.Parallel()
	rows := newSwitch(&fakeStore{}).Row(context.Background(), false, "/post")
	if len(rows) != 1 {
		t.Fatalf("rows = %d, want 1", len(rows))
	}
	if rows[0].Action != nil {
		t.Errorf("a member got a button: %+v", rows[0].Action)
	}
	if !strings.Contains(rows[0].Line, "An admin of the workspace can change this.") {
		t.Errorf("line = %q, want it to say an admin can change it", rows[0].Line)
	}
}

func TestRowAdminGetsButton(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		off       bool
		label, ac string
	}{{false, "Turn it off", Off}, {true, "Turn it on", On}} {
		rows := newSwitch(&fakeStore{off: tc.off}).Row(context.Background(), true, "/post")
		if len(rows) != 1 || rows[0].Action == nil {
			t.Fatalf("off=%v: rows = %+v, want one row with a button", tc.off, rows)
		}
		a := rows[0].Action
		if a.Label != tc.label || a.Post != "/post" || len(a.Fields) != 1 || a.Fields[0].Value != tc.ac {
			t.Errorf("off=%v: action = %+v, want %q posting act=%s", tc.off, a, tc.label, tc.ac)
		}
		if strings.Contains(rows[0].Line, "An admin of the workspace") {
			t.Errorf("off=%v: an admin was told to ask an admin: %q", tc.off, rows[0].Line)
		}
	}
}

func TestRowReadFails(t *testing.T) {
	t.Parallel()
	rows := newSwitch(&fakeStore{readErr: errors.New("down")}).Row(context.Background(), true, "/post")
	if len(rows) != 1 || rows[0].Action != nil || !strings.Contains(rows[0].Line, "couldn't read") {
		t.Fatalf("rows = %+v, want the couldn't-read row with no button", rows)
	}
}

func TestRowNothingToTurnOff(t *testing.T) {
	t.Parallel()
	s := newSwitch(&fakeStore{})
	s.Everyone = false
	if rows := s.Row(context.Background(), true, "/post"); rows != nil {
		t.Errorf("rows = %+v, want none when the server counts no workspace", rows)
	}
}

func TestPressMemberRefused(t *testing.T) {
	t.Parallel()
	st := &fakeStore{}
	code, done, failed := newSwitch(st).Press(context.Background(), false, true, "member", now)
	if code != http.StatusForbidden || done != "" || failed != "Only an admin of Acme can change this." {
		t.Errorf("Press = %d %q %q, want 403 and the admin-only words", code, done, failed)
	}
	if st.sets != 0 || st.off {
		t.Errorf("SetWeakOff called %d times (off=%v), want never", st.sets, st.off)
	}
}

func TestPressSaveFails(t *testing.T) {
	t.Parallel()
	st := &fakeStore{saveErr: errors.New("down")}
	code, done, failed := newSwitch(st).Press(context.Background(), true, true, "admin", now)
	if code != http.StatusServiceUnavailable || done != "" || !strings.Contains(failed, "nothing changed") {
		t.Errorf("Press = %d %q %q, want 503 saying nothing changed", code, done, failed)
	}
	if st.off {
		t.Error("the switch changed though saving failed")
	}
}

func TestPressAdmin(t *testing.T) {
	t.Parallel()
	st := &fakeStore{}
	code, done, failed := newSwitch(st).Press(context.Background(), true, true, "admin", now)
	if code != http.StatusOK || failed != "" || !strings.Contains(done, "is deleted") || !st.off {
		t.Errorf("off: Press = %d %q %q (off=%v), want 200, deleted, off", code, done, failed, st.off)
	}
	code, done, _ = newSwitch(st).Press(context.Background(), true, false, "admin", now)
	if code != http.StatusOK || !strings.Contains(done, "is on") || st.off {
		t.Errorf("on: Press = %d %q (off=%v), want 200 and on", code, done, st.off)
	}
}

func TestPressNothingToChange(t *testing.T) {
	t.Parallel()
	st := &fakeStore{}
	s := newSwitch(st)
	s.Everyone = false
	if code, _, _ := s.Press(context.Background(), true, true, "admin", now); code != http.StatusNotFound || st.sets != 0 {
		t.Errorf("code = %d, sets = %d, want 404 and no save", code, st.sets)
	}
}
