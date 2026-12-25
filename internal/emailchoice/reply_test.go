package emailchoice

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
)

// onceKeys is a claim on each key shared by every copy that holds it, as the
// database's is.
type onceKeys struct {
	mu   sync.Mutex
	keys map[string]bool
	down bool
}

func (o *onceKeys) claim(_ context.Context, key string) (bool, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.down {
		return false, errors.New("down")
	}
	if o.keys == nil {
		o.keys = map[string]bool{}
	}
	if o.keys[key] {
		return false, nil
	}
	o.keys[key] = true
	return true, nil
}

// replyRig is person 1, who chose c, with me@example.com confirmed when
// confirm, and Replies on the same store.
func replyRig(t *testing.T, c Choice, confirm bool) (Replies, *outbox, *onceKeys) {
	t.Helper()
	ctx := context.Background()
	s, o := newService()
	if err := s.Save(ctx, 1, Needs, "me@example.com", start); err != nil {
		t.Fatal(err)
	}
	if confirm {
		if err := s.Confirm(ctx, 1, o.link(t), start); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Store.SetEmailChoice(ctx, 1, c, start); err != nil {
		t.Fatal(err)
	}
	o.to, o.msgs = nil, nil
	keys := &onceKeys{}
	return Replies{Store: s.Store, Notifier: o, Once: keys.claim, SettingsURL: "https://m.example.com/notifications#email-me"}, o, keys
}

var answer = Answer{Person: 1, Key: "report_answer_email:5", Text: "Open Work, then press Retry.\r\nIt moves again.", Link: "https://m.example.com/support/9"}

// No confirmed address, or Nothing chosen: no email, and nothing claimed,
// so it can't count as sent.
func TestReplyGoesOnlyToAConfirmedAddress(t *testing.T) {
	t.Parallel()
	for name, rig := range map[string]struct {
		c       Choice
		confirm bool
	}{
		"nothing":       {Nothing, true},
		"not confirmed": {Needs, false},
	} {
		r, o, keys := replyRig(t, rig.c, rig.confirm)
		got, err := r.Send(context.Background(), answer)
		if got != NotChosen || err != nil || len(o.msgs) != 0 || len(keys.keys) != 0 {
			t.Errorf("%s: %v %v, %d emails, %d claims", name, got, err, len(o.msgs), len(keys.keys))
		}
	}
	r, o, _ := replyRig(t, Needs, true)
	o.off = true
	if got, err := r.Send(context.Background(), answer); got != NotChosen || err != nil || len(o.msgs) != 0 {
		t.Errorf("email off: %v %v, %d emails", got, err, len(o.msgs))
	}
}

// Both choices that send something get the answer, once, however many
// copies or tries send it. The email is plain text: Mergepace's words, the
// answer and the link, nothing else.
func TestReplyGoesOnce(t *testing.T) {
	t.Parallel()
	for _, c := range []Choice{Needs, Digest} {
		r, o, _ := replyRig(t, c, true)
		other := r // another server copy, on the same database
		ctx := context.Background()
		if got, err := r.Send(ctx, answer); got != Emailed || err != nil {
			t.Fatalf("%s: %v %v", c, got, err)
		}
		for range 2 {
			if got, err := other.Send(ctx, answer); got != EmailedAlready || err != nil {
				t.Fatalf("%s again: %v %v", c, got, err)
			}
		}
		if len(o.msgs) != 1 || o.to[0] != "me@example.com" {
			t.Fatalf("%s: %d emails to %q", c, len(o.msgs), o.to)
		}
		m := o.msgs[0]
		want := "Mergepace's team answered your report:\n\nOpen Work, then press Retry.\nIt moves again.\nOpen it: https://m.example.com/support/9\n\n" +
			"You get this because you sent a report and chose emails from Mergepace.\nChange or stop these emails: https://m.example.com/notifications#email-me\n"
		if m.Subject != "Mergepace: an answer to your report" || m.Body != want {
			t.Errorf("%s: the email:\n%+v", c, m)
		}
		next := answer
		next.Key = "report_answer_email:6"
		if got, _ := r.Send(ctx, next); got != Emailed || len(o.msgs) != 2 {
			t.Errorf("%s: a second answer: %v, %d emails", c, got, len(o.msgs))
		}
	}
}

// A send that fails says so, keeps its claim (it may have gone part way, so
// it isn't sent twice) and its error names neither the address nor the
// words. A claim that can't be made sends nothing.
func TestReplyThatFails(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r, o, _ := replyRig(t, Needs, true)
	o.fail = errors.New("550 me@example.com: no such mailbox, Open Work")
	got, err := r.Send(ctx, answer)
	if got != NotEmailed || err == nil || strings.Contains(err.Error(), "me@example.com") || strings.Contains(err.Error(), "Open Work") {
		t.Fatalf("failed: %v %v", got, err)
	}
	o.fail = nil
	if got, _ := r.Send(ctx, answer); got != EmailedAlready || len(o.msgs) != 1 {
		t.Errorf("tried again: %v, %d tries", got, len(o.msgs))
	}

	r, o, keys := replyRig(t, Needs, true)
	keys.down = true
	if got, err := r.Send(ctx, answer); got != NotEmailed || err == nil || len(o.msgs) != 0 {
		t.Errorf("no claim: %v %v, %d emails", got, err, len(o.msgs))
	}
	for _, a := range []Answer{{Key: "k", Text: "t", Link: "l"}, {Person: 1, Text: "t", Link: "l"}, {Person: 1, Key: "k", Text: " ", Link: "l"}, {Person: 1, Key: "k", Text: "t"}} {
		if got, err := r.Send(ctx, a); got != NotEmailed || !errors.Is(err, ErrNoAnswer) {
			t.Errorf("%+v: %v %v", a, got, err)
		}
	}
}
