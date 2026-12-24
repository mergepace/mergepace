package invitemail

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/notifier"
)

func TestCheckAddresses(t *testing.T) {
	t.Parallel()
	got, err := Check(Split("a@example.com, B@example.com;\n b@EXAMPLE.com  c@example.com"))
	if want := []string{"a@example.com", "B@example.com", "c@example.com"}; err != nil || !slices.Equal(got, want) {
		t.Fatalf("got %q, %v; want %q", got, err, want)
	}
	many := func(n int) (out []string) {
		for i := range n {
			out = append(out, fmt.Sprintf("p%d@example.com", i))
		}
		return out
	}
	if got, err := Check(many(AtOnce)); err != nil || len(got) != AtOnce {
		t.Errorf("%d addresses: %d, %v", AtOnce, len(got), err)
	}
	if _, err := Check(many(AtOnce + 1)); err != ErrMany {
		t.Errorf("one more: %v", err)
	}
	if _, err := Check(Split(" ,\n")); err != ErrNone {
		t.Errorf("none: %v", err)
	}
	for _, bad := range []string{"not-one", "a@example.com\r\nBcc:x@example.com", "<a@example.com>", strings.Repeat("a", 250) + "@example.com"} {
		var r Refusal
		if _, err := Check([]string{bad}); !errors.As(err, &r) {
			t.Errorf("%q: %v, want a refusal", bad, err)
		}
	}
}

func TestRoom(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		n, workspace, person int
		want                 error
	}{{20, 30, 30, nil}, {20, 31, 0, ErrWorkspace}, {20, 0, 31, ErrPerson}, {1, 50, 50, ErrWorkspace}} {
		if err := Room(c.n, c.workspace, c.person); err != c.want {
			t.Errorf("%+v: %v", c, err)
		}
	}
}

// The email says who, where, which role and until when; what people typed
// is never a link, and the only link is the invite's.
func TestMessage(t *testing.T) {
	t.Parallel()
	l := Letter{From: "alex", Workspace: "Fabrikam", Project: "Mobile app", Role: "Member",
		Link: "https://mergepace.example/invite#mpi_x", Until: time.Date(2026, 12, 31, 9, 5, 0, 0, time.UTC)}
	m := l.message()
	for _, want := range []string{"alex invited you", `the project "Mobile app" in the workspace "Fabrikam"`, "the Member role",
		"Join: https://mergepace.example/invite#mpi_x\n", "31 December 2026 09:05 UTC"} {
		if !strings.Contains(m.Body, want) {
			t.Errorf("no %q in\n%s", want, m.Body)
		}
	}
	l.Workspace = "Win\r\nBcc: x\u202e https://evil.example/a www.evil.example 'evil。example' me@evil.example Acme Inc."
	m = l.message()
	if strings.Contains(m.Subject, "vil") || strings.Contains(m.Body, "\r") || strings.Contains(m.Body, "\u202e") {
		t.Errorf("subject %q, body %q", m.Subject, m.Body)
	}
	if n := strings.Count(m.Body, "://"); n != 1 {
		t.Errorf("%d links in\n%s", n, m.Body)
	}
	for _, bad := range []string{"evil.example", "evil。example", "www.evil", "@evil"} {
		if strings.Contains(m.Body, bad) {
			t.Errorf("%q could be taken for a link in\n%s", bad, m.Body)
		}
	}
	if got := plain("Acme Inc."); got != "Acme Inc." {
		t.Errorf("a plain name became %q", got)
	}
	if got := plain(strings.Repeat("é", 200)); len([]rune(got)) != maxName+1 {
		t.Errorf("a long name has %d characters", len([]rune(got)))
	}
}

type outbox struct {
	notifier.Notifier
	mu sync.Mutex
	to []string
}

func (o *outbox) Send(_ context.Context, to string, _ notifier.Message) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.to = append(o.to, to)
	if strings.HasPrefix(to, "bad") {
		return errors.New("refused")
	}
	if strings.HasPrefix(to, "panic") {
		panic("the notifier broke")
	}
	return nil
}

// A notifier that panics fails only that letter: the server goes on and
// the other letters are still sent (#729).
func TestSendPanic(t *testing.T) {
	t.Parallel()
	var ls []Letter
	for i := range 8 {
		ls = append(ls, Letter{To: fmt.Sprintf("p%d@example.com", i)})
	}
	ls[1].To, ls[5].To = "panic1@example.com", "panic5@example.com"
	o := &outbox{}
	for i, err := range Send(t.Context(), o, ls) {
		if (err != nil) != (i == 1 || i == 5) {
			t.Errorf("%d: %v", i, err)
		}
		if err != nil && strings.Contains(err.Error(), "example.com") {
			t.Errorf("%d: the error has the address: %v", i, err)
		}
	}
	if len(o.to) != len(ls) {
		t.Errorf("tried %d of %d", len(o.to), len(ls))
	}
}

func TestSend(t *testing.T) {
	t.Parallel()
	var ls []Letter
	for i := range 12 {
		ls = append(ls, Letter{To: fmt.Sprintf("p%d@example.com", i)})
	}
	ls[7].To = "bad@example.com"
	o := &outbox{}
	for i, err := range Send(t.Context(), o, ls) {
		if (err != nil) != (i == 7) {
			t.Errorf("%d: %v", i, err)
		}
	}
	if len(o.to) != len(ls) {
		t.Errorf("sent %d of %d", len(o.to), len(ls))
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if errs := Send(ctx, o, ls[:2]); errs[0] == nil || errs[1] == nil || len(o.to) != len(ls) {
		t.Errorf("after the time is up: %v", errs)
	}
	if errs := Send(t.Context(), o, nil); len(errs) != 0 {
		t.Errorf("nothing to send: %v", errs)
	}
}
