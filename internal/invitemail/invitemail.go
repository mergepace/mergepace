// Package invitemail is an invite link sent by email (#655; workspace
// design, "Invites by email"): the rules for the addresses, how many may
// go out, what the email says and the sending. The invite itself is the
// store's (one link per address, works once, for 7 days). It knows nothing
// of the server or its pages, and never logs an address or a link.
package invitemail

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/mergepace/mergepace/internal/notifier"
	"github.com/mergepace/mergepace/internal/notifier/email"
	"github.com/mergepace/mergepace/internal/safe"
)

// Limits. They keep invites from being used to fill inboxes.
const (
	// AtOnce is the most addresses at a time.
	AtOnce = 20
	// ADay is the most invites emailed in 24 hours for one workspace, its
	// projects included, and the most by one person in all workspaces.
	ADay = 50
	// Day is how long an emailed invite counts for ADay.
	Day = 24 * time.Hour
	// SendWithin bounds the sending of one batch of invites, which goes on
	// behind the page once the page stops waiting.
	SendWithin = 15 * time.Second
	// sending is how many emails go out side by side.
	sending = 5
	// maxAddress is the longest email address (RFC 5321).
	maxAddress = 254
	// maxName bounds a workspace's or a project's name in the email.
	maxName = 80
)

// Refusal is why nothing was sent, in words for the person: what happened
// and what next.
type Refusal string

func (r Refusal) Error() string { return string(r) }

// The refusals.
const (
	ErrOff       Refusal = "Email isn't set up on this server. Make an invite link and send it yourself."
	ErrNone      Refusal = "Type at least one email address."
	ErrMany      Refusal = "Send at most 20 invites at a time. Take some addresses out, or make an invite link."
	ErrWorkspace Refusal = "A workspace can email 50 invites a day, and this would be more. Send fewer, try again tomorrow, or make an invite link."
	ErrPerson    Refusal = "You can email 50 invites a day, and this would be more. Send fewer, try again tomorrow, or make an invite link."
)

// NoRoom is the refusal when only free more invites can be open at a level
// that has at most most.
func NoRoom(free, most int) Refusal {
	return Refusal(fmt.Sprintf("At most %d invites can be open here, and there is room for %d more. Send fewer, or withdraw some first.", most, free))
}

// AlreadyOpen is the refusal when address has an open invite there.
func AlreadyOpen(address string) Refusal {
	return Refusal(address + " already has an open invite here. Withdraw it first to send a new one.")
}

// Split takes the addresses typed in one box apart: at commas, semicolons,
// spaces and new lines.
func Split(typed string) []string {
	return strings.FieldsFunc(typed, func(r rune) bool { return r == ',' || r == ';' || unicode.IsSpace(r) })
}

// Check returns the addresses to send to, each once (in any case), or the
// refusal: none, one that isn't an address, or more than AtOnce.
func Check(typed []string) ([]string, error) {
	var out []string
	seen := map[string]bool{}
	for _, a := range typed {
		a = strings.TrimSpace(a)
		if a == "" || seen[strings.ToLower(a)] {
			continue
		}
		if len(a) > maxAddress || !email.IsAddress(a) {
			return nil, Refusal(fmt.Sprintf("%q isn't an email address. Type each one as name@example.com.", short(a)))
		}
		if len(out) == AtOnce {
			return nil, ErrMany
		}
		seen[strings.ToLower(a)] = true
		out = append(out, a)
	}
	if len(out) == 0 {
		return nil, ErrNone
	}
	return out, nil
}

// Room refuses n more invites when the workspace or the person emailed
// too many in the last Day.
func Room(n, workspace, person int) error {
	switch {
	case workspace+n > ADay:
		return ErrWorkspace
	case person+n > ADay:
		return ErrPerson
	}
	return nil
}

// short cuts a for a sentence.
func short(a string) string {
	r := []rune(a)
	if len(r) > 60 {
		return string(r[:60]) + "…"
	}
	return a
}

// Letter is one invite to email.
type Letter struct {
	To   string
	From string // the login of who invites
	// Workspace is where, and Project the project in it ("" for the whole
	// workspace), as people named them.
	Workspace, Project string
	Role               string // as people read it: "Member"
	Link               string // the invite link: a credential
	Until              time.Time
}

// message is the email. The names people typed are shown as plain words
// (plain), so the only link in it is Mergepace's own, and none is in the
// subject.
func (l Letter) message() notifier.Message {
	where := `the workspace "` + plain(l.Workspace) + `"`
	if l.Project != "" {
		where = `the project "` + plain(l.Project) + `" in ` + where
	}
	return notifier.Message{
		Subject: "You're invited to a workspace on Mergepace",
		Body: plain(l.From) + " invited you to " + where + " on Mergepace, with the " + plain(l.Role) + " role.\n" +
			"Mergepace merges the pull requests of a team's coding agents, by the team's rules.\n" +
			"\nJoin: " + l.Link + "\n" +
			"\nThe link works once, until " + l.Until.UTC().Format("2 January 2006 15:04") + " UTC. Whoever opens it and signs in can join, so don't pass it on.\n" +
			"\nIf you don't know them, do nothing: you join only by opening the link and pressing Join.\n",
	}
}

// plain is text a person typed as words only: one line, no invisible
// characters, at most maxName, and a space after each character that makes
// mail programs take what follows for an address.
func plain(s string) string {
	var b strings.Builder
	n, split := 0, false
	for _, r := range strings.Join(strings.Fields(s), " ") {
		if !unicode.IsPrint(r) {
			continue
		}
		if split && r != ' ' {
			b.WriteByte(' ')
		}
		if n++; n > maxName {
			b.WriteRune('…')
			break
		}
		b.WriteRune(r)
		split = strings.ContainsRune(`.:/\@。．｡：／＠․`, r)
	}
	return b.String()
}

// Sending is the answer while the emails to addresses are still going
// out when the page can't wait any longer.
func Sending(addresses []string) string {
	return "Sending to " + strings.Join(addresses, ", ") + "; each one that can't be sent is withdrawn. Reload the page in a minute to see the invites."
}

// errPanicked is a letter's error when the notifier panicked sending it.
var errPanicked = errors.New("the email notifier failed while sending")

// Send emails the letters, a few side by side, for at most SendWithin in
// all, and returns each one's error in their order (nil when the mail
// server took it). An error never holds an address or a link. A panic in
// the notifier is that letter's error: it never stops the server, and the
// other letters are still sent.
func Send(ctx context.Context, n notifier.Notifier, letters []Letter) []error {
	ctx, cancel := context.WithTimeout(ctx, SendWithin)
	defer cancel()
	errs := make([]error, len(letters))
	next := make(chan int)
	var wg sync.WaitGroup
	for range min(sending, len(letters)) {
		wg.Add(1)
		safe.Go("invite emails", func() {
			defer wg.Done()
			for i := range next {
				errs[i] = sendOne(ctx, n, letters[i])
			}
		})
	}
	for i := range letters {
		next <- i
	}
	close(next)
	wg.Wait()
	return errs
}

// sendOne emails l, with a panic in n taken as its error.
func sendOne(ctx context.Context, n notifier.Notifier, l Letter) (err error) {
	if err = ctx.Err(); err != nil {
		return err
	}
	if safe.Do("invite email", func() { err = n.Send(ctx, l.To, l.message()) }) {
		return errPanicked
	}
	return err
}
