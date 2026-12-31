package emailchoice

// Sending what people chose (#46): what needs a person soon after it opens,
// several at once in one email, and the daily digest in their morning. Each
// thing is sent to each person once, across restarts and server copies.

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/notifier"
	"github.com/mergepace/mergepace/internal/notify"
)

// When emails go out, and how many.
const (
	// FoldFor is how long the first of several items waits for the others,
	// so a burst is one email.
	FoldFor = 5 * time.Minute
	// FreshFor: an item not sent within this long is not sent any more.
	FreshFor = 24 * time.Hour
	// MostADay is the most emails one person gets in a day; what comes
	// after waits for the next day's first.
	MostADay = 20
	// listed is the most items one email lists; the rest are "and N more".
	listed = 20
	// DigestFrom and DigestUntil are the hours, in the person's own time,
	// the daily digest goes out between.
	DigestFrom, DigestUntil = 8, 12
	// maxZone bounds a browser's minutes east of UTC.
	maxZone = 14 * 60
)

// Person is someone who gets emails: their account, confirmed address, when
// they chose, and their time zone in minutes east of UTC.
type Person struct {
	ID          int64
	Address     string
	Since       time.Time
	ZoneMinutes int
}

// Sends keeps who gets what and what was sent.
type Sends interface {
	// SetEmailZone saves the person's time zone.
	SetEmailZone(ctx context.Context, person int64, minutes int) error
	// EmailPeople are the people who chose c, with a confirmed address.
	EmailPeople(ctx context.Context, c Choice) ([]Person, error)
	// EmailRepos are the repositories person opened since, newest first.
	EmailRepos(ctx context.Context, person int64, since time.Time, limit int) ([]notify.Viewer, error)
	// UnsentEmails are those of items not emailed to person yet.
	UnsentEmails(ctx context.Context, person int64, items []int64) ([]int64, error)
	// ClaimEmail marks items as sent in one email, before the send, and
	// gives back those that are this call's to send.
	ClaimEmail(ctx context.Context, p Person, c Choice, items []int64, now time.Time) ([]int64, error)
	// ReleaseEmail takes back a claim whose send failed.
	ReleaseEmail(ctx context.Context, person int64, items []int64) error
	// SkipEmails marks items as done without an email (what was over by its
	// send, a quiet day's digest), so no later round builds or checks them
	// again. It doesn't count against the day's most.
	SkipEmails(ctx context.Context, person int64, items []int64, now time.Time) error
}

// Zone is the minutes east of UTC a browser sent, 0 for anything else.
func Zone(s string) int {
	n, err := strconv.Atoi(s)
	if err != nil || n < -maxZone || n > maxZone {
		return 0
	}
	return n
}

// RepoLine is one repository in a digest email: Mergepace's own words.
type RepoLine struct{ Repo, Text, Link string }

// Sender sends the emails people chose.
type Sender struct {
	Store    Sends
	Notifier notifier.Notifier
	// Needs are p's notifications, none older than since, from what is
	// saved only: it reads no other service, as it runs every round.
	Needs func(ctx context.Context, p Person, since time.Time) ([]notify.Item, error)
	// Check keeps those of items that still need p now, each about a
	// repository they can still open. It may read the git host, so it runs
	// only once something is due.
	Check func(ctx context.Context, p Person, items []notify.Item) ([]notify.Item, error)
	// Digest is a line for each of p's repositories where something
	// happened; none for a quiet day.
	Digest func(ctx context.Context, p Person) ([]RepoLine, error)
	// SettingsURL is where a person changes or stops their emails.
	SettingsURL string
	// Warn logs a failure; it never holds an address.
	Warn func(msg string, err error)
}

// Run sends everything due at now. What ctx cuts short waits for the next
// run.
func (s Sender) Run(ctx context.Context, now time.Time) {
	if s.Store == nil || s.Notifier == nil || !s.Notifier.On() {
		return
	}
	for _, c := range []Choice{Needs, Digest} {
		people, err := s.Store.EmailPeople(ctx, c)
		if err != nil {
			s.Warn("emails: couldn't read who gets them; trying again next round", err)
			return
		}
		for _, p := range people {
			if ctx.Err() != nil {
				return
			}
			send := s.needs
			if c == Digest {
				send = s.digest
			}
			if err := send(ctx, p, now); err != nil && ctx.Err() == nil {
				s.Warn("emails: one wasn't sent; trying again next round", err)
			}
		}
	}
}

// needs emails p what needs them and wasn't sent yet, once the first of it
// has waited FoldFor. Only then is it checked (access, whether it is over):
// a round with nothing due reads nothing but the database. What the check
// drops is marked done, so it isn't checked again.
func (s Sender) needs(ctx context.Context, p Person, now time.Time) error {
	since := now.Add(-FreshFor)
	if p.Since.After(since) {
		since = p.Since
	}
	items, err := s.Needs(ctx, p, since)
	if err != nil || len(items) == 0 {
		return err
	}
	ids := make([]int64, len(items))
	for i, it := range items {
		ids[i] = it.ID
	}
	unsent, err := s.Store.UnsentEmails(ctx, p.ID, ids)
	if err != nil {
		return err
	}
	waiting := slices.DeleteFunc(items, func(it notify.Item) bool { return !slices.Contains(unsent, it.ID) })
	if !slices.ContainsFunc(waiting, func(it notify.Item) bool { return now.Sub(it.At) >= FoldFor }) {
		return nil
	}
	kept, err := s.Check(ctx, p, waiting)
	if err != nil || ctx.Err() != nil {
		return err // not known: the next round checks again
	}
	keep := make([]int64, len(kept))
	for i, it := range kept {
		keep[i] = it.ID
	}
	var over []int64
	for _, it := range waiting {
		if !slices.Contains(keep, it.ID) {
			over = append(over, it.ID)
		}
	}
	if len(over) > 0 {
		if err := s.Store.SkipEmails(ctx, p.ID, over, now); err != nil {
			return err
		}
	}
	if len(kept) == 0 {
		return nil
	}
	return s.send(ctx, p, Needs, keep, now, func(mine []int64) notifier.Message {
		return s.needsMessage(slices.DeleteFunc(slices.Clone(kept), func(it notify.Item) bool { return !slices.Contains(mine, it.ID) }))
	})
}

// digest emails p their daily digest, once a day, in their morning. A quiet
// day sends nothing, and is marked done so it is built once.
func (s Sender) digest(ctx context.Context, p Person, now time.Time) error {
	local := now.UTC().Add(time.Duration(p.ZoneMinutes) * time.Minute)
	if h := local.Hour(); h < DigestFrom || h >= DigestUntil {
		return nil
	}
	day, _ := strconv.ParseInt(local.Format("20060102"), 10, 64)
	if unsent, err := s.Store.UnsentEmails(ctx, p.ID, []int64{-day}); err != nil || len(unsent) == 0 {
		return err
	}
	lines, err := s.Digest(ctx, p)
	if err != nil || ctx.Err() != nil {
		return err // half built: the next round builds it whole
	}
	if len(lines) == 0 {
		return s.Store.SkipEmails(ctx, p.ID, []int64{-day}, now)
	}
	return s.send(ctx, p, Digest, []int64{-day}, now, func([]int64) notifier.Message { return s.digestMessage(lines) })
}

// send claims items, then sends the message about those that are ours. A
// failed send gives them back.
func (s Sender) send(ctx context.Context, p Person, c Choice, items []int64, now time.Time, message func(mine []int64) notifier.Message) error {
	mine, err := s.Store.ClaimEmail(ctx, p, c, items, now)
	if err != nil || len(mine) == 0 {
		return err
	}
	sctx, cancel := context.WithTimeout(ctx, SendWithin)
	defer cancel()
	if err := s.Notifier.Send(sctx, p.Address, message(mine)); err != nil {
		return errors.Join(err, s.Store.ReleaseEmail(context.WithoutCancel(ctx), p.ID, mine))
	}
	return nil
}

// subjectMost is the longest subject, in characters (design, "Emails").
const subjectMost = 70

// oneSubject is the subject of an email about one item: what the item says,
// first sentence only, so the inbox tells the news.
func oneSubject(it notify.Item) string {
	news, _, _ := strings.Cut(strings.Join(strings.Fields(it.Text), " "), ". ")
	news = strings.TrimSuffix(news, ".")
	if news == "" {
		news = "something needs you"
	}
	if it.Repo != "" && !strings.Contains(news, it.Repo) { // an operator's case names no repository
		news += " in " + it.Repo
	}
	s := []rune("Mergepace: " + news)
	if len(s) > subjectMost {
		s = append(s[:subjectMost-1], '…')
	}
	return string(s)
}

// needsMessage is the email about items: each one's own words and link.
func (s Sender) needsMessage(items []notify.Item) notifier.Message {
	subject := oneSubject(items[0])
	if len(items) > 1 {
		subject = fmt.Sprintf("Mergepace: %d things need you", len(items))
	}
	var b strings.Builder
	for i, it := range items {
		if i == listed {
			fmt.Fprintf(&b, "And %d more, on Needs you.\n\n", len(items)-listed)
			break
		}
		entry(&b, it.Repo, it.Text, it.Link)
	}
	return s.message(subject, b.String(), "You get this because you chose emails about what needs you.")
}

// digestMessage is the daily digest: one entry a repository.
func (s Sender) digestMessage(lines []RepoLine) notifier.Message {
	var b strings.Builder
	for _, l := range lines {
		entry(&b, l.Repo, l.Text, l.Link)
	}
	return s.message("Mergepace: your daily digest", b.String(), "You get this because you chose the daily digest.")
}

// entry adds one thing: its repository, its words and its link.
func entry(b *strings.Builder, repo, text, link string) {
	if repo != "" {
		b.WriteString(repo + "\n")
	}
	b.WriteString(text + "\n")
	if strings.HasPrefix(link, "https://") || strings.HasPrefix(link, "http://") {
		b.WriteString("Open it: " + link + "\n")
	}
	b.WriteString("\n")
}

// message ends body with why the person gets it and how to stop it.
func (s Sender) message(subject, body, why string) notifier.Message {
	return notifier.Message{Subject: subject, Body: body + why + "\nChange or stop these emails: " + s.SettingsURL + "\n"}
}

// MemorySends is a Store and Sends in memory, for tests.
type MemorySends struct {
	Memory
	// Repos is what each person opened, newest first.
	Repos map[int64][]notify.Viewer

	mu    sync.Mutex
	zones map[int64]int
	since map[int64]time.Time
	sent  map[int64]map[int64]bool
	count map[string]int // person and day → emails
}

// ConfirmEmailAddress is Store's; the person's emails count from now.
func (m *MemorySends) ConfirmEmailAddress(ctx context.Context, person int64, hash string, now time.Time) error {
	if err := m.Memory.ConfirmEmailAddress(ctx, person, hash, now); err != nil {
		return err
	}
	m.set(func() { m.since[person] = now })
	return nil
}

// set runs f with the maps made and the lock held.
func (m *MemorySends) set(f func()) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.since == nil {
		m.since, m.zones, m.count = map[int64]time.Time{}, map[int64]int{}, map[string]int{}
		m.sent = map[int64]map[int64]bool{}
	}
	f()
}

// SetEmailZone is Sends'.
func (m *MemorySends) SetEmailZone(_ context.Context, person int64, minutes int) error {
	m.set(func() { m.zones[person] = minutes })
	return nil
}

// EmailPeople is Sends'.
func (m *MemorySends) EmailPeople(ctx context.Context, c Choice) ([]Person, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []Person
	for id, since := range m.since {
		if s, _ := m.EmailChoice(ctx, id); s.Choice == c && s.Address != "" {
			out = append(out, Person{ID: id, Address: s.Address, Since: since, ZoneMinutes: m.zones[id]})
		}
	}
	return out, nil
}

// EmailRepos is Sends'.
func (m *MemorySends) EmailRepos(_ context.Context, person int64, _ time.Time, _ int) ([]notify.Viewer, error) {
	return m.Repos[person], nil
}

// UnsentEmails is Sends'.
func (m *MemorySends) UnsentEmails(_ context.Context, person int64, items []int64) ([]int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(items), func(id int64) bool { return m.sent[person][id] }), nil
}

// ClaimEmail is Sends'.
func (m *MemorySends) ClaimEmail(ctx context.Context, p Person, c Choice, items []int64, now time.Time) ([]int64, error) {
	if s, _ := m.EmailChoice(ctx, p.ID); s.Choice != c || s.Address != p.Address {
		return nil, nil
	}
	mine, _ := m.UnsentEmails(ctx, p.ID, items)
	day := fmt.Sprint(p.ID, now.UTC().Format(time.DateOnly))
	m.set(func() {
		if len(mine) == 0 || m.count[day] >= MostADay {
			mine = nil
			return
		}
		if m.sent[p.ID] == nil {
			m.sent[p.ID] = map[int64]bool{}
		}
		for _, id := range mine {
			m.sent[p.ID][id] = true
		}
		m.count[day]++
	})
	return mine, nil
}

// SkipEmails is Sends'.
func (m *MemorySends) SkipEmails(_ context.Context, person int64, items []int64, _ time.Time) error {
	m.set(func() {
		if m.sent[person] == nil {
			m.sent[person] = map[int64]bool{}
		}
		for _, id := range items {
			m.sent[person][id] = true
		}
	})
	return nil
}

// ReleaseEmail is Sends'.
func (m *MemorySends) ReleaseEmail(_ context.Context, person int64, items []int64) error {
	m.set(func() {
		for _, id := range items {
			delete(m.sent[person], id)
		}
	})
	return nil
}
