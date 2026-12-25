package emailchoice

// The answer to a report by email (#864; docs/design/operator/README.md,
// "Report a problem"): when Mergepace's team answers a report, its sender
// also gets the answer by email, with a link to the report. Only to the
// address they confirmed, never when they chose Nothing, and once for each
// answer, however many server copies or tries send it.

import (
	"context"
	"errors"
	"strings"

	"github.com/mergepace/mergepace/internal/notifier"
)

// Answer is one answer to a person's report.
type Answer struct {
	// Person is who sent the report: their code host account ID.
	Person int64
	// Key is the answer's own: it is emailed once per Key.
	Key string
	// Text is the answer's words, as the team wrote them.
	Text string
	// Link opens the person's report.
	Link string
}

// Sent is what became of an answer's email.
type Sent int

// What became of it.
const (
	// NotChosen: no email goes, as the person chose (Nothing, no confirmed
	// address) or as this server can't send email.
	NotChosen Sent = iota
	// Emailed: the email went.
	Emailed
	// EmailedAlready: another copy or an earlier try took it.
	EmailedAlready
	// NotEmailed: it should have gone and didn't.
	NotEmailed
)

// Replies emails answers to reports.
type Replies struct {
	Store    Store
	Notifier notifier.Notifier
	// Once claims key, before the send: true for the first caller only,
	// across server copies and restarts.
	Once func(ctx context.Context, key string) (bool, error)
	// SettingsURL is where a person changes or stops their emails.
	SettingsURL string
}

// ErrNoAnswer is an answer with nothing to send.
var ErrNoAnswer = errors.New("emailchoice: an answer needs its person, key, words and link")

// Send emails a to its person, once. NotEmailed comes with why; the claim
// stays, so a send that may have gone part way is never sent twice. The
// error never holds the address or the answer's words.
func (r Replies) Send(ctx context.Context, a Answer) (Sent, error) {
	if r.Store == nil || r.Notifier == nil || !r.Notifier.On() || r.Once == nil {
		return NotChosen, nil
	}
	if a.Person <= 0 || a.Key == "" || strings.TrimSpace(a.Text) == "" || a.Link == "" {
		return NotEmailed, ErrNoAnswer
	}
	saved, err := r.Store.EmailChoice(ctx, a.Person)
	if err != nil {
		return NotEmailed, err
	}
	if saved.Choice == Nothing || !saved.Choice.Valid() || saved.Address == "" {
		return NotChosen, nil
	}
	first, err := r.Once(ctx, a.Key)
	switch {
	case err != nil:
		return NotEmailed, err // not claimed: sending could send twice
	case !first:
		return EmailedAlready, nil
	}
	sctx, cancel := context.WithTimeout(ctx, SendWithin)
	defer cancel()
	if err := r.Notifier.Send(sctx, saved.Address, r.message(a)); err != nil {
		return NotEmailed, errors.New("emailchoice: the mail server didn't take the answer's email")
	}
	return Emailed, nil
}

// message is the answer's email: plain text, Mergepace's own words, the
// team's answer and the link to the report. It names nothing else: no
// repository, unless the answer itself does.
func (r Replies) message(a Answer) notifier.Message {
	var b strings.Builder
	b.WriteString("Mergepace's team answered your report:\n\n")
	entry(&b, "", strings.TrimSpace(strings.ReplaceAll(a.Text, "\r\n", "\n")), a.Link)
	return Sender{SettingsURL: r.SettingsURL}.message("Mergepace: an answer to your report", b.String(),
		"You get this because you sent a report and chose emails from Mergepace.")
}
