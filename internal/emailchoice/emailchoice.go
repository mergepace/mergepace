// Package emailchoice is what each person wants Mergepace to email them
// (#45): one choice, and the one address it goes to. An address is used
// only after the person opened the one-time link sent to it, signed in as
// themself, and pressed Confirm. It knows nothing of the server or its
// pages; docs/email.md describes it for people.
package emailchoice

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/notifier"
	"github.com/mergepace/mergepace/internal/notifier/email"
)

// Choice is what a person gets by email.
type Choice string

// The choices. Nothing is the default: quiet until a person chooses.
const (
	Nothing Choice = "nothing"
	Needs   Choice = "needs"  // what needs them, as it opens
	Digest  Choice = "digest" // the daily digest
)

// Valid says c is one of the choices.
func (c Choice) Valid() bool { return c == Nothing || c == Needs || c == Digest }

// Limits. They keep a signed-in person from filling someone's inbox with
// confirmation emails.
const (
	// LinkLifetime is how long a confirmation link works.
	LinkLifetime = 24 * time.Hour
	// AskEvery is the least time between two confirmation emails to one
	// person, and AsksADay the most in a day.
	AskEvery = time.Minute
	AsksADay = 5
	// PeopleADay is the most people a day who can have a link sent to the
	// same address.
	PeopleADay = 3
	// MaxAddress is the longest email address (RFC 5321).
	MaxAddress = 254
	// maxLink bounds the token a link brings back.
	maxLink = 200
)

// SendWithin bounds the wait for the mail server while a page waits for
// the answer.
const SendWithin = 8 * time.Second

// Refusal is why something can't be done, in words for the person: what
// happened and what next. They can act on it, so it isn't logged.
type Refusal string

func (r Refusal) Error() string { return string(r) }

// The refusals.
const (
	ErrOff        Refusal = "Email isn't set up on this server."
	ErrChoice     Refusal = "Pick one of the three choices."
	ErrNoAddress  Refusal = "Type the email address to send them to."
	ErrAddress    Refusal = "That isn't one email address. Type it as name@example.com."
	ErrTooSoon    Refusal = "Mergepace sent you a link less than a minute ago. Check your inbox and spam folder, or try again in a minute."
	ErrTooMany    Refusal = "Mergepace already sent you 5 links today. Use the newest one, or try again tomorrow."
	ErrBusy       Refusal = "Mergepace can't send a link to that address today. Use another address, or try again tomorrow."
	ErrLink       Refusal = "This link doesn't work any more: each works once, for a day, and only for the person who asked for it. Press Send again to get a new one."
	ErrNothingOut Refusal = "No address is waiting to be confirmed."
)

// ErrNotSent is a link the mail server didn't take: a failure to log.
var ErrNotSent = errors.New("Mergepace couldn't send the link. Press Send again in a minute.")

// Saved is a person's choice as saved. Address is the confirmed address
// ("" before the first one); Pending is an address whose link was sent and
// not confirmed yet. The link works until PendingUntil; the address stays
// after that, so Send again can send a new one.
type Saved struct {
	Choice       Choice
	Address      string
	Pending      string
	PendingUntil time.Time
}

// Expired says the waiting address's link no longer works at now.
func (s Saved) Expired(now time.Time) bool { return s.Pending != "" && !now.Before(s.PendingUntil) }

// Store keeps the choices. person is the code host account ID.
type Store interface {
	// EmailChoice is person's choice; Nothing when none was saved.
	EmailChoice(ctx context.Context, person int64) (Saved, error)
	// SetEmailChoice saves only the choice.
	SetEmailChoice(ctx context.Context, person int64, c Choice, now time.Time) error
	// AskEmailAddress keeps address as waiting, with its link's hash, in
	// place of an earlier one. It answers ErrTooSoon, ErrTooMany or
	// ErrBusy, and keeps nothing, past a limit above. PeopleADay counts
	// the people sent a link to address in the last day, whatever they
	// did since (asked for another address, confirmed, dropped it).
	AskEmailAddress(ctx context.Context, person int64, address, hash string, now time.Time) error
	// DropEmailPending forgets person's waiting address.
	DropEmailPending(ctx context.Context, person int64) error
	// WaitingEmail is the address person's link of hash would confirm, or
	// ErrLink.
	WaitingEmail(ctx context.Context, person int64, hash string, now time.Time) (string, error)
	// ConfirmEmailAddress makes person's waiting address the confirmed
	// one, once, when hash is its link's and it hasn't expired; ErrLink
	// otherwise.
	ConfirmEmailAddress(ctx context.Context, person int64, hash string, now time.Time) error
}

// Asked is how often person was sent a link: the last time, and how many
// since Since.
type Asked struct {
	Last  time.Time
	Since time.Time
	Count int
}

// Next is a after one more link at now, or ErrTooSoon or ErrTooMany. Every
// Store counts with it, so the limits are the same everywhere.
func (a Asked) Next(now time.Time) (Asked, error) {
	if !a.Last.IsZero() && now.Sub(a.Last) < AskEvery {
		return a, ErrTooSoon
	}
	if a.Since.IsZero() || now.Sub(a.Since) >= 24*time.Hour {
		a.Since, a.Count = now, 0
	}
	if a.Count >= AsksADay {
		return a, ErrTooMany
	}
	return Asked{Last: now, Since: a.Since, Count: a.Count + 1}, nil
}

// Service saves choices and sends confirmation links.
type Service struct {
	Store    Store
	Notifier notifier.Notifier
	// ConfirmURL is the full address of the page a link opens.
	ConfirmURL string
}

// On says people can choose here: there is a store, and email is set up.
func (s Service) On() bool { return s.Store != nil && s.Notifier != nil && s.Notifier.On() }

// Save saves person's choice and, for a choice that sends something, the
// address: one that isn't confirmed yet gets a link. An empty address
// keeps the one there is. An address that already waits with a working
// link gets no second one (Again sends that).
func (s Service) Save(ctx context.Context, person int64, c Choice, address string, now time.Time) error {
	if !s.On() {
		return ErrOff
	}
	if !c.Valid() {
		return ErrChoice
	}
	if c == Nothing {
		return s.Store.SetEmailChoice(ctx, person, c, now)
	}
	have, err := s.Store.EmailChoice(ctx, person)
	if err != nil {
		return err
	}
	address = strings.TrimSpace(address)
	if address == "" && have.Address == "" && have.Pending == "" {
		return ErrNoAddress
	}
	if address != "" && (len(address) > MaxAddress || !email.IsAddress(address)) {
		return ErrAddress
	}
	if err := s.Store.SetEmailChoice(ctx, person, c, now); err != nil {
		return err
	}
	switch {
	case address == "":
		return nil
	case strings.EqualFold(address, have.Address):
		if have.Pending == "" {
			return nil
		}
		return s.Store.DropEmailPending(ctx, person)
	case strings.EqualFold(address, have.Pending) && !have.Expired(now):
		return nil
	}
	return s.ask(ctx, person, address, now)
}

// Again sends a new link to the address that waits.
func (s Service) Again(ctx context.Context, person int64, now time.Time) error {
	if !s.On() {
		return ErrOff
	}
	have, err := s.Store.EmailChoice(ctx, person)
	if err != nil {
		return err
	}
	if have.Pending == "" {
		return ErrNothingOut
	}
	return s.ask(ctx, person, have.Pending, now)
}

// Look is the address the link of token would confirm for person.
func (s Service) Look(ctx context.Context, person int64, token string, now time.Time) (string, error) {
	if s.Store == nil {
		return "", ErrOff
	}
	if token == "" || len(token) > maxLink {
		return "", ErrLink
	}
	return s.Store.WaitingEmail(ctx, person, hashOf(token), now)
}

// Confirm makes the address the link of token was sent to person's own.
func (s Service) Confirm(ctx context.Context, person int64, token string, now time.Time) error {
	if s.Store == nil {
		return ErrOff
	}
	if token == "" || len(token) > maxLink {
		return ErrLink
	}
	return s.Store.ConfirmEmailAddress(ctx, person, hashOf(token), now)
}

// ask keeps address as waiting and emails its link. The address stays
// waiting when the send fails, so Send again has it.
func (s Service) ask(ctx context.Context, person int64, address string, now time.Time) error {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return err
	}
	link := base64.RawURLEncoding.EncodeToString(b)
	if err := s.Store.AskEmailAddress(ctx, person, address, hashOf(link), now); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, SendWithin)
	defer cancel()
	if err := s.Notifier.Send(ctx, address, confirmMessage(s.ConfirmURL+"?link="+url.QueryEscape(link))); err != nil {
		return errors.Join(ErrNotSent, err)
	}
	return nil
}

// confirmMessage is the confirmation email: Mergepace's own words and the
// link, nothing the person typed or is called.
func confirmMessage(link string) notifier.Message {
	return notifier.Message{
		Subject: "Mergepace: confirm your email address",
		Body: "Someone signed in to Mergepace asked for its emails at this address. If that was you, confirm it.\n" +
			"\nConfirm this address: " + link + "\n" +
			"\nThe link works once, for a day.\n" +
			"\nIf it wasn't you, do nothing: Mergepace sends nothing else here until the address is confirmed.\n",
	}
}

// hashOf is what is saved of a link's token.
func hashOf(token string) string {
	h := sha256.Sum256([]byte(token))
	return hex.EncodeToString(h[:])
}

// Known says err is a refusal a person can act on, not a failure to log.
func Known(err error) bool {
	var r Refusal
	return errors.As(err, &r)
}

// Text is the plain words for err: a refusal's own, or a general line that
// never shows what failed inside.
func Text(err error) string {
	var r Refusal
	switch {
	case errors.As(err, &r):
		return r.Error()
	case errors.Is(err, ErrNotSent):
		return ErrNotSent.Error()
	}
	return "Couldn't save that. Try again in a minute."
}

// Memory is a Store in memory, for tests and a server without a database.
type Memory struct {
	mu   sync.Mutex
	rows map[int64]memoryRow
	// sent is each link sent in the last day, for PeopleADay.
	sent []memorySent
}

type memorySent struct {
	address string // lowercase
	person  int64
	at      time.Time
}

type memoryRow struct {
	Saved
	hash  string
	asked Asked
}

// change runs f on person's row and keeps it when f answers nil.
func (m *Memory) change(person int64, f func(r *memoryRow) error) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.rows[person]
	if !ok {
		r.Choice = Nothing
	}
	if err := f(&r); err != nil {
		return err
	}
	if m.rows == nil {
		m.rows = map[int64]memoryRow{}
	}
	m.rows[person] = r
	return nil
}

// EmailChoice is Store's.
func (m *Memory) EmailChoice(_ context.Context, person int64) (out Saved, err error) {
	err = m.change(person, func(r *memoryRow) error { out = r.Saved; return nil })
	return out, err
}

// SetEmailChoice is Store's.
func (m *Memory) SetEmailChoice(_ context.Context, person int64, c Choice, _ time.Time) error {
	return m.change(person, func(r *memoryRow) error { r.Choice = c; return nil })
}

// AskEmailAddress is Store's.
func (m *Memory) AskEmailAddress(_ context.Context, person int64, address, hash string, now time.Time) error {
	return m.change(person, func(r *memoryRow) error {
		next, err := r.asked.Next(now)
		if err != nil {
			return err
		}
		lower := strings.ToLower(address)
		kept, people := m.sent[:0], map[int64]bool{}
		for _, a := range m.sent {
			if now.Sub(a.at) >= 24*time.Hour {
				continue
			}
			kept = append(kept, a)
			if a.address == lower && a.person != person {
				people[a.person] = true
			}
		}
		m.sent = kept
		if len(people) >= PeopleADay {
			return ErrBusy
		}
		m.sent = append(m.sent, memorySent{address: lower, person: person, at: now})
		r.asked, r.hash = next, hash
		r.Pending, r.PendingUntil = address, now.Add(LinkLifetime)
		return nil
	})
}

// DropEmailPending is Store's.
func (m *Memory) DropEmailPending(_ context.Context, person int64) error {
	return m.change(person, func(r *memoryRow) error {
		r.Pending, r.PendingUntil, r.hash = "", time.Time{}, ""
		return nil
	})
}

// WaitingEmail is Store's.
func (m *Memory) WaitingEmail(_ context.Context, person int64, hash string, now time.Time) (out string, err error) {
	err = m.change(person, func(r *memoryRow) error {
		if r.Pending == "" || r.hash != hash || r.Expired(now) {
			return ErrLink
		}
		out = r.Pending
		return nil
	})
	return out, err
}

// ConfirmEmailAddress is Store's.
func (m *Memory) ConfirmEmailAddress(ctx context.Context, person int64, hash string, now time.Time) error {
	addr, err := m.WaitingEmail(ctx, person, hash, now)
	if err != nil {
		return err
	}
	return m.change(person, func(r *memoryRow) error {
		if r.hash != hash {
			return ErrLink
		}
		r.Address, r.Pending, r.PendingUntil, r.hash = addr, "", time.Time{}, ""
		return nil
	})
}
