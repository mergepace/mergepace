package emailchoice

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/notifier"
)

// outbox is a notifier that keeps what it was asked to send.
type outbox struct {
	off  bool
	fail error
	to   []string
	msgs []notifier.Message
}

func (*outbox) Name() string           { return "outbox" }
func (*outbox) Spec() integration.Spec { return integration.Spec{} }
func (o *outbox) On() bool             { return !o.off }
func (*outbox) Setup() string          { return "" }
func (o *outbox) Send(_ context.Context, to string, m notifier.Message) error {
	o.to, o.msgs = append(o.to, to), append(o.msgs, m)
	return o.fail
}

// link is the token of the newest link sent.
func (o *outbox) link(t *testing.T) string {
	t.Helper()
	body := o.msgs[len(o.msgs)-1].Body
	_, rest, ok := strings.Cut(body, "Confirm this address: ")
	line, _, _ := strings.Cut(rest, "\n")
	u, err := url.Parse(line)
	if !ok || err != nil || !strings.HasPrefix(line, "https://m.example.com/confirm?link=") {
		t.Fatalf("no link in:\n%s", body)
	}
	return u.Query().Get("link")
}

func newService() (Service, *outbox) {
	o := &outbox{}
	return Service{Store: &Memory{}, Notifier: o, ConfirmURL: "https://m.example.com/confirm"}, o
}

var start = time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)

// Nothing is the default. A choice that sends something needs an address,
// which is used only once its link is confirmed, by the person who asked,
// once.
func TestAddressIsUsedOnlyOnceConfirmed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, o := newService()
	saved := func() Saved { got, _ := s.Store.EmailChoice(ctx, 1); return got }
	if got := saved(); got != (Saved{Choice: Nothing}) {
		t.Fatalf("before any choice: %+v", got)
	}
	if err := s.Save(ctx, 1, Needs, " ", start); !errors.Is(err, ErrNoAddress) || saved().Choice != Nothing {
		t.Fatalf("no address: %v, %+v", err, saved())
	}
	if err := s.Save(ctx, 1, Needs, "me@example.com", start); err != nil {
		t.Fatal(err)
	}
	if got := saved(); got.Choice != Needs || got.Address != "" || got.Pending != "me@example.com" {
		t.Fatalf("before confirming: %+v", got)
	}
	link := o.link(t)
	for name, try := range map[string]func() error{
		"another person": func() error { return s.Confirm(ctx, 2, link, start) },
		"another link":   func() error { return s.Confirm(ctx, 1, link+"x", start) },
		"no link":        func() error { return s.Confirm(ctx, 1, "", start) },
		"a day later":    func() error { return s.Confirm(ctx, 1, link, start.Add(LinkLifetime)) },
	} {
		if err := try(); !errors.Is(err, ErrLink) || saved().Address != "" {
			t.Errorf("%s: %v, %+v", name, err, saved())
		}
	}
	if addr, err := s.Look(ctx, 1, link, start); err != nil || addr != "me@example.com" || saved().Address != "" {
		t.Fatalf("looking confirms nothing: %q %v %+v", addr, err, saved())
	}
	if err := s.Confirm(ctx, 1, link, start); err != nil || saved().Address != "me@example.com" || saved().Pending != "" {
		t.Fatalf("confirm: %v, %+v", err, saved())
	}
	if err := s.Confirm(ctx, 1, link, start); !errors.Is(err, ErrLink) {
		t.Fatalf("a second time: %v", err)
	}
}

// A new address waits while the confirmed one stays in use. Saving again
// sends no second link, and typing the confirmed address again drops the
// waiting one.
func TestChangingTheAddress(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, o := newService()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(s.Save(ctx, 1, Digest, "old@example.com", start))
	must(s.Confirm(ctx, 1, o.link(t), start))
	must(s.Save(ctx, 1, Needs, "new@example.com", start.Add(time.Hour)))
	must(s.Save(ctx, 1, Digest, "New@example.com", start.Add(2*time.Hour)))
	must(s.Save(ctx, 1, Digest, "", start.Add(2*time.Hour)))
	got, _ := s.Store.EmailChoice(ctx, 1)
	if got.Choice != Digest || got.Address != "old@example.com" || got.Pending != "new@example.com" || len(o.to) != 2 {
		t.Fatalf("%+v, %d sent", got, len(o.to))
	}
	link := o.link(t)
	must(s.Save(ctx, 1, Digest, "old@example.com", start.Add(3*time.Hour)))
	if got, _ := s.Store.EmailChoice(ctx, 1); got.Pending != "" || len(o.to) != 2 {
		t.Fatalf("back to the old one: %+v, %d sent", got, len(o.to))
	}
	if err := s.Confirm(ctx, 1, link, start.Add(3*time.Hour)); !errors.Is(err, ErrLink) {
		t.Fatalf("the dropped address's link: %v", err)
	}
	must(s.Save(ctx, 1, Nothing, "not an address", start.Add(4*time.Hour)))
	if got, _ := s.Store.EmailChoice(ctx, 1); got.Choice != Nothing || got.Address != "old@example.com" {
		t.Fatalf("nothing: %+v", got)
	}
}

func TestRefusals(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, o := newService()
	for _, addr := range []string{"me", "Me <me@example.com>", "a@example.com,b@example.com", "a@example.com\nBcc: b@example.com", strings.Repeat("a", 250) + "@example.com"} {
		if err := s.Save(ctx, 1, Needs, addr, start); !errors.Is(err, ErrAddress) {
			t.Errorf("%.40q: %v", addr, err)
		}
	}
	if err := s.Save(ctx, 1, "all", "me@example.com", start); !errors.Is(err, ErrChoice) {
		t.Errorf("an unknown choice: %v", err)
	}
	if err := s.Again(ctx, 1, start); !errors.Is(err, ErrNothingOut) {
		t.Errorf("nothing waits: %v", err)
	}
	o.off = true
	if err := s.Save(ctx, 1, Needs, "me@example.com", start); !errors.Is(err, ErrOff) {
		t.Errorf("email off: %v", err)
	}
	if len(o.to) != 0 {
		t.Errorf("sent to %v", o.to)
	}
	// A failed send says so in plain words, and the address stays for Send
	// again.
	o.off, o.fail = false, errors.New("dial tcp 10.0.0.1")
	err := s.Save(ctx, 1, Needs, "me@example.com", start)
	if !errors.Is(err, ErrNotSent) || Known(err) || Text(err) != ErrNotSent.Error() {
		t.Errorf("not sent: %v, %q", err, Text(err))
	}
	o.fail = nil
	if err := s.Again(ctx, 1, start.Add(time.Second)); !errors.Is(err, ErrTooSoon) || !Known(err) {
		t.Errorf("at once: %v", err)
	}
	if err := s.Again(ctx, 1, start.Add(AskEvery)); err != nil || o.to[1] != "me@example.com" {
		t.Errorf("again: %v, %v", err, o.to)
	}
	if got := Text(errors.New("pq: broken")); strings.Contains(got, "pq") {
		t.Errorf("an unknown error is shown: %q", got)
	}
}

// Five links a day; the sixth waits for the next day.
func TestAskedNext(t *testing.T) {
	t.Parallel()
	var a Asked
	var err error
	now := start
	for i := range AsksADay {
		if a, err = a.Next(now); err != nil || a.Count != i+1 {
			t.Fatalf("link %d: %+v, %v", i+1, a, err)
		}
		if _, err := a.Next(now.Add(AskEvery - 1)); !errors.Is(err, ErrTooSoon) {
			t.Fatalf("within the minute: %v", err)
		}
		now = now.Add(time.Hour)
	}
	if _, err := a.Next(now); !errors.Is(err, ErrTooMany) {
		t.Fatalf("a sixth: %v", err)
	}
	if a, err = a.Next(start.Add(24 * time.Hour)); err != nil || a.Count != 1 {
		t.Fatalf("the next day: %+v, %v", a, err)
	}
}

// At most PeopleADay people a day are sent a link to one address, even
// when one of them moved on to another address since.
func TestPeopleADayCountsSentLinks(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m := &Memory{}
	for p := int64(10); p < 10+PeopleADay; p++ {
		if err := m.AskEmailAddress(ctx, p, "Shared@example.com", "s", start); err != nil {
			t.Fatal(err)
		}
	}
	if err := m.AskEmailAddress(ctx, 10, "other@example.com", "o", start.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := m.DropEmailPending(ctx, 11); err != nil {
		t.Fatal(err)
	}
	if err := m.AskEmailAddress(ctx, 13, "shared@example.com", "s", start.Add(2*time.Minute)); !errors.Is(err, ErrBusy) {
		t.Fatalf("a crowded address after two people moved on: %v", err)
	}
	if err := m.AskEmailAddress(ctx, 12, "shared@example.com", "s", start.Add(3*time.Minute)); err != nil {
		t.Fatalf("a person who counts already: %v", err)
	}
	if err := m.AskEmailAddress(ctx, 13, "shared@example.com", "s", start.Add(25*time.Hour)); err != nil {
		t.Fatalf("the next day: %v", err)
	}
	if len(m.sent) != 1 {
		t.Fatalf("links older than a day kept: %d", len(m.sent))
	}
}
