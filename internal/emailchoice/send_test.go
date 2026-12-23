package emailchoice

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/notify"
)

// sending is a Sender for person 1, who confirmed me@example.com at start,
// with what needs them and their digest as set.
type sending struct {
	Sender
	mail   *outbox
	needs  []notify.Item // newest first
	lines  []RepoLine
	warned []error
}

func newSending(t *testing.T, c Choice) *sending {
	t.Helper()
	ctx := context.Background()
	st := &MemorySends{}
	mail := &outbox{}
	svc := Service{Store: st, Notifier: mail, ConfirmURL: "https://m.example.com/confirm"}
	if err := svc.Save(ctx, 1, c, "me@example.com", start); err != nil {
		t.Fatal(err)
	}
	if err := svc.Confirm(ctx, 1, mail.link(t), start); err != nil {
		t.Fatal(err)
	}
	mail.to, mail.msgs = nil, nil
	s := &sending{mail: mail}
	s.Sender = Sender{Store: st, Notifier: mail, SettingsURL: "https://m.example.com/notifications#email-me",
		Needs: func(_ context.Context, _ Person, since time.Time) (out []notify.Item, _ error) {
			for _, it := range s.needs {
				if it.At.After(since) {
					out = append(out, it)
				}
			}
			return out, nil
		},
		Digest: func(context.Context, Person) ([]RepoLine, error) { return s.lines, nil },
		Warn:   func(_ string, err error) { s.warned = append(s.warned, err) },
	}
	return s
}

func (s *sending) add(id int64, at time.Time) {
	s.needs = append([]notify.Item{{ID: id, Repo: "acme/app", Text: fmt.Sprintf("Thing %d happened.", id), Link: "https://m.example.com/r/acme/app", At: at}}, s.needs...)
}

func (s *sending) want(t *testing.T, at time.Time, n int) {
	t.Helper()
	s.Run(context.Background(), at)
	if len(s.mail.msgs) != n {
		t.Fatalf("%s: %d emails, want %d", at.Sub(start), len(s.mail.msgs), n)
	}
}

// A burst is one email, five minutes after its first; each thing is sent
// once, and nothing from before the person chose.
func TestNeedsAreFoldedAndSentOnce(t *testing.T) {
	t.Parallel()
	s := newSending(t, Needs)
	s.add(1, start.Add(-time.Minute)) // before they chose
	s.want(t, start.Add(FoldFor), 0)
	s.add(2, start.Add(10*time.Minute))
	s.add(3, start.Add(13*time.Minute))
	s.want(t, start.Add(14*time.Minute), 0)
	s.want(t, start.Add(15*time.Minute), 1)
	m := s.mail.msgs[0]
	if m.Subject != "Mergepace: 2 things need you" || s.mail.to[0] != "me@example.com" {
		t.Errorf("%q to %q", m.Subject, s.mail.to[0])
	}
	for _, want := range []string{"acme/app\nThing 2 happened.\nOpen it: https://m.example.com/r/acme/app\n", "Thing 3 happened.", "Change or stop these emails: https://m.example.com/notifications#email-me"} {
		if !strings.Contains(m.Body, want) {
			t.Errorf("no %q in:\n%s", want, m.Body)
		}
	}
	if strings.Contains(m.Body, "Thing 1") {
		t.Errorf("something from before they chose:\n%s", m.Body)
	}
	s.want(t, start.Add(20*time.Minute), 1)
	s.add(4, start.Add(time.Hour))
	s.want(t, start.Add(time.Hour+FoldFor), 2)
	if m := s.mail.msgs[1]; m.Subject != "Mergepace: something needs you in acme/app" || strings.Contains(m.Body, "Thing 3") {
		t.Errorf("the next one: %q\n%s", m.Subject, m.Body)
	}
}

// A failed send is tried again, and stops counting against nothing: the
// day's most holds, and what waits goes out the next day.
func TestFailedSendAndDailyMost(t *testing.T) {
	t.Parallel()
	s := newSending(t, Needs)
	s.add(1, start.Add(time.Minute))
	s.mail.fail = errors.New("no answer")
	for i := range MostADay + 5 {
		s.Run(context.Background(), start.Add(10*time.Minute+time.Duration(i)*time.Minute))
	}
	if len(s.mail.msgs) != MostADay || len(s.warned) != MostADay {
		t.Fatalf("%d tries, %d warnings, want %d", len(s.mail.msgs), len(s.warned), MostADay)
	}
	s.mail.fail = nil
	s.want(t, start.Add(2*time.Hour), MostADay)
	s.want(t, start.Add(13*time.Hour), MostADay+1) // the next day, UTC
}

// A long list is cut, and says how many more there are.
func TestLongList(t *testing.T) {
	t.Parallel()
	s := newSending(t, Needs)
	for i := range int64(listed + 3) {
		s.add(i+1, start.Add(time.Minute))
	}
	s.want(t, start.Add(time.Hour), 1)
	if b := s.mail.msgs[0].Body; strings.Count(b, "Open it: ") != listed || !strings.Contains(b, "And 3 more, on Notifications.") {
		t.Errorf("the list:\n%s", b)
	}
	s.want(t, start.Add(2*time.Hour), 1)
}

// Nothing goes to someone who chose nothing, chose the other one, or whose
// new address isn't confirmed.
func TestNothingUnasked(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := newSending(t, Digest)
	s.add(1, start.Add(time.Minute))
	s.want(t, start.Add(time.Hour), 0)
	st := s.Store.(*MemorySends)
	if err := st.SetEmailChoice(ctx, 1, Needs, start); err != nil {
		t.Fatal(err)
	}
	if err := st.AskEmailAddress(ctx, 1, "new@example.com", "h", start.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	s.want(t, start.Add(time.Hour), 1)
	if s.mail.to[0] != "me@example.com" {
		t.Errorf("sent to %q", s.mail.to[0])
	}
	if err := st.SetEmailChoice(ctx, 1, Nothing, start); err != nil {
		t.Fatal(err)
	}
	s.add(2, start.Add(2*time.Hour))
	s.want(t, start.Add(3*time.Hour), 1)
}

// The digest goes out once a day, in the person's own morning; a quiet day
// sends nothing.
func TestDigestInTheirMorning(t *testing.T) {
	t.Parallel()
	s := newSending(t, Digest) // start is noon UTC
	if err := s.Store.SetEmailZone(context.Background(), 1, -300); err != nil {
		t.Fatal(err)
	}
	s.want(t, start.Add(65*time.Minute), 0) // 8:05 there, but nothing happened
	s.lines = []RepoLine{{Repo: "acme/app", Text: "2 merged, nothing needs you, main is green.", Link: "https://m.example.com/r/acme/app/digest"}}
	s.want(t, start.Add(50*time.Minute), 0) // 7:50 there
	s.want(t, start.Add(70*time.Minute), 1)
	s.want(t, start.Add(80*time.Minute), 1)
	s.want(t, start.Add(20*time.Hour), 1)                // 3 at night there
	s.want(t, start.Add(24*time.Hour+time.Minute*61), 2) // the next morning
	if m := s.mail.msgs[0]; m.Subject != "Mergepace: your daily digest" || !strings.Contains(m.Body, "acme/app\n2 merged") {
		t.Errorf("%q\n%s", m.Subject, m.Body)
	}
	s.want(t, start.Add(48*time.Hour+5*time.Hour), 2) // past noon there: too late for that day
}

func TestZone(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]int{"-300": -300, "840": 840, "": 0, "841": 0, "-9999": 0, "x": 0} {
		if got := Zone(in); got != want {
			t.Errorf("%q: %d, want %d", in, got, want)
		}
	}
}
