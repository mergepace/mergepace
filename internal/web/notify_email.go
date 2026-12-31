package web

// Alert emails (#6495, first part of #4080): when main stays red for over
// an hour, or nothing has merged for two hours while work waits, or
// recovery told about stuck work (#140, folded over 10 minutes), the
// server's alert address (MERGEPACE_ALERT_EMAIL) gets one email per
// problem. The owner chose one server-wide address for now (owner,
// 2026-12-14). Each person's own choice (#45) is at the end of the file.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/mergepace/mergepace/internal/digest"
	"github.com/mergepace/mergepace/internal/emailchoice"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/notifier"
	"github.com/mergepace/mergepace/internal/notify"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/stuck"
	"github.com/mergepace/mergepace/internal/web/operator"
	"github.com/mergepace/mergepace/internal/web/panels"
	"github.com/mergepace/mergepace/internal/wording"
)

// When a problem is worth an email, and how much one email holds.
const (
	// alertMainRedAfter: main's tests have failed this long (a main_red
	// notification still open, no main_green since).
	alertMainRedAfter = time.Hour
	// alertNoMergesAfter: nothing merged this long while an agent pull
	// request is open or a task is claimed.
	alertNoMergesAfter = 2 * time.Hour
	// alertEmailMost bounds the problems one email lists; the rest come in
	// the next one.
	alertEmailMost = 20
	// alertKeyRepo is the repository the sent keys are saved under: one
	// email covers many repositories.
	alertKeyRepo = "mergepace/alert-email"
)

// AlertEmailKeys saves which problems were emailed (store.DB's event_once
// keys), so a restart or another server copy never sends one twice.
// ClaimEventOnce says whether this call is the first for key; while there
// is no database it returns ErrNoDatabase. ForgetEventOnce gives a claim
// back after a send failed, so the next round tries again.
type AlertEmailKeys interface {
	ClaimEventOnce(ctx context.Context, repo, key string, now time.Time) (bool, error)
	ForgetEventOnce(ctx context.Context, repo, key string) error
}

// AlertEmail is the server's email set-up: the email notifier (on), the one
// address the alert emails go to ("": no alert emails), and where sent
// problems are saved. Server.AlertEmail nil: no email at all.
type AlertEmail struct {
	Notifier notifier.Notifier
	To       string
	Keys     AlertEmailKeys
	// sending: a round of the emails people chose runs on this copy.
	sending atomic.Bool
	// inviteWait, when set (tests), is how long the invite form waits for
	// its emails (inviteSendWaitOf); noWait answers at once.
	inviteWait time.Duration
}

// alertProblem is one problem worth an email: Mergepace's own words, the
// repository's page on Mergepace, and the key it is sent once under.
// Subject names the problem for the email's subject ("tests failing on main
// in acme/app") and Action is its link's words ("See what failed"); both
// have a plain default for a problem that sets neither.
type alertProblem struct {
	Repo, Text, Link, Key string
	Subject, Action       string
}

// mainRedProblem: repo's newest word on main (from evs, newest first) is a
// main_red at least alertMainRedAfter before now. Its key is the main_red
// notification's, so it is one problem until main passes again.
func mainRedProblem(repo string, evs []events.Event, now time.Time, l notify.Links) (alertProblem, bool) {
	for _, e := range evs {
		switch e.Kind {
		case events.MainGreen, events.MainFixed:
			return alertProblem{}, false
		case events.MainRed:
			if now.Sub(e.At) < alertMainRedAfter {
				return alertProblem{}, false
			}
			d, ok := notify.FromEvent(e, "", l)
			if !ok {
				return alertProblem{}, false
			}
			return alertProblem{Repo: repo, Link: d.Link, Key: d.Key,
				Subject: "tests failing on main in " + repo, Action: "See what failed",
				Text: fmt.Sprintf("Tests have been failing on main in %s for %s. Nothing merges until they pass.", repo, stuck.Duration(now.Sub(e.At)))}, true
		}
	}
	return alertProblem{}, false
}

// lastMergeOf is when repo last merged, from evs: the newest pr_merged,
// else the oldest event kept (nothing merged since then). The key part
// names the merge ("none" when no merge is kept), so the problem is one
// until the next merge.
func lastMergeOf(evs []events.Event) (since time.Time, part string) {
	for _, e := range evs {
		if e.Kind == events.PRMerged {
			return e.At, fmt.Sprint(e.At.UTC().Unix())
		}
		if e.Kind != events.Flaky && (since.IsZero() || e.At.Before(since)) {
			since = e.At
		}
	}
	return since, "none"
}

// noMergesProblem: nothing has merged in repo for alertNoMergesAfter while
// pulls agent pull requests are open or claims tasks are claimed. Not while
// everything is paused or away mode is on: a person chose that.
func (s *Server) noMergesProblem(ctx context.Context, repo string, evs []events.Event, now time.Time, l notify.Links) (alertProblem, bool) {
	since, part := lastMergeOf(evs)
	if since.IsZero() || now.Sub(since) < alertNoMergesAfter || s.Router == nil {
		return alertProblem{}, false
	}
	if s.pauseNow(repo) != stuck.PauseNone || s.notifyAway(repo).On {
		return alertProblem{}, false
	}
	st, err := s.Router.Status(ctx, repo)
	if err != nil {
		return alertProblem{}, false // not known: the next round looks again
	}
	pulls := st.AgentPulls + len(st.SetAsidePulls)
	var waits []string
	if pulls > 0 {
		waits = append(waits, fmt.Sprintf("%d %s", pulls, wording.Plural(pulls, "pull request", "pull requests")))
	}
	if st.Claims > 0 {
		waits = append(waits, wording.Count(st.Claims, "task an agent is working on", "tasks agents are working on"))
	}
	if len(waits) == 0 {
		return alertProblem{}, false
	}
	return alertProblem{Repo: repo, Link: l.Repo(repo), Key: stuck.NoMerges + ":" + part,
		Subject: "nothing has merged in " + repo, Action: "See what's waiting",
		Text: fmt.Sprintf("Nothing has merged in %s for %s, while %s %s.", repo, stuck.Duration(now.Sub(since)), wording.AndList(waits), wording.Plural(pulls+st.Claims, "waits", "wait"))}, true
}

// emailAlerts emails the alert address the problems in repos that weren't
// emailed yet: one email for all of them (at most alertEmailMost). Each
// problem's key is claimed before the send, so two server copies never
// both send it; a send that fails gives its keys back for the next round.
// It reads saved events and the router's kept status only.
func (s *Server) emailAlerts(ctx context.Context, repos []string) {
	a := s.AlertEmail
	if a == nil || a.Notifier == nil || !a.Notifier.On() || a.Keys == nil || a.To == "" || s.Events == nil {
		return
	}
	now := s.Now()
	links := s.notifyLinks()
	var found []alertProblem
	for _, repo := range repos {
		if ctx.Err() != nil {
			return
		}
		evs := s.Events.Recent(repo, events.KeepPerRepo) // newest first
		if p, ok := mainRedProblem(repo, evs, now, links); ok {
			found = append(found, p)
		}
		if p, ok := s.noMergesProblem(ctx, repo, evs, now, links); ok {
			found = append(found, p)
		}
	}
	to := alertAddrKey(a.To)
	var send []alertProblem
	var keys []string
	for _, p := range found {
		if len(send) == alertEmailMost {
			break
		}
		key := "alert_email:" + to + ":" + strings.ToLower(p.Repo) + ":" + p.Key
		first, err := a.Keys.ClaimEventOnce(ctx, alertKeyRepo, key, now)
		if err != nil {
			// Not known whether it was sent: never risk twice.
			if !errors.Is(err, ErrNoDatabase) {
				s.Log.Warn("alert email: couldn't check what was already sent; trying again next round", "err", err)
			}
			break
		}
		if first {
			send = append(send, p)
			keys = append(keys, key)
		}
	}
	// Recovery's told checks, folded (needsperson_recovery.go).
	more, moreKeys := s.recoveryEmailProblems(ctx, a, repos, alertEmailMost-len(send), now)
	send, keys = append(send, more...), append(keys, moreKeys...)
	if len(send) == 0 {
		return
	}
	if err := a.Notifier.Send(ctx, a.To, alertMessage(send)); err != nil {
		s.Log.Warn("alert email: not sent; trying again next round", "err", err)
		for _, k := range keys {
			if err := a.Keys.ForgetEventOnce(context.WithoutCancel(ctx), alertKeyRepo, k); err != nil {
				s.Log.Warn("alert email: couldn't give back a problem after a failed send; it won't be sent again", "err", err)
			}
		}
	}
}

// alertAddrKey names the address in a saved key without keeping the
// address itself.
func alertAddrKey(addr string) string {
	h := sha256.Sum256([]byte(strings.ToLower(strings.TrimSpace(addr))))
	return hex.EncodeToString(h[:8])
}

// alertSubjectMost is the longest an alert email's subject may be (design,
// "Email").
const alertSubjectMost = 70

// alertMessage is the email: for each problem its sentences and one link on
// its own line, then a last line for the reader on why they get it and how
// to stop it. The subject is the problem itself, or how many problems.
func alertMessage(ps []alertProblem) notifier.Message {
	repos := map[string]bool{}
	for _, p := range ps {
		repos[strings.ToLower(p.Repo)] = true
	}
	repo := notify.CleanText(ps[0].Repo, 120)
	subject := alertSubject(ps[0], repo)
	if len(ps) > 1 {
		subject = fmt.Sprintf("Mergepace: %d things need you", len(ps))
	}
	var b strings.Builder
	for i, p := range ps {
		if i > 0 {
			b.WriteString("\n")
		}
		b.WriteString(p.Text + "\n")
		if strings.HasPrefix(p.Link, "https://") || strings.HasPrefix(p.Link, "http://") {
			action := p.Action
			if action == "" {
				action = "See why"
			}
			b.WriteString("\n" + action + ": " + p.Link + "\n")
		}
	}
	why := "You get this because alerts for " + repo + " are sent to this address."
	if len(repos) > 1 {
		why = "You get this because alerts for these repositories are sent to this address."
	}
	b.WriteString("\n" + why + "\nTo stop them, ask whoever runs this Mergepace server.\n")
	return notifier.Message{Subject: subject, Body: b.String()}
}

// alertSubject is "Mergepace: " and the problem with its repository; the
// problem alone when the repository's name is too long to fit.
func alertSubject(p alertProblem, repo string) string {
	what := p.Subject
	if what == "" {
		what = "work is stuck in " + repo
	}
	if s := "Mergepace: " + what; utf8.RuneCountInString(s) <= alertSubjectMost {
		return s
	}
	what, _, _ = strings.Cut(what, " in ")
	what, _, _ = strings.Cut(what, " for ")
	return "Mergepace: " + what
}

// ---- Each person's own choice (#45) --------------------------------------

// emailConfirmPath is the page a confirmation link opens.
const emailConfirmPath = "/notifications/email/confirm"

// emailRoutes adds the presses of "Email me" and the page its link opens.
func emailRoutes(mux *http.ServeMux, s *Server) {
	mux.Handle("POST /notifications/email", s.ui(func(w http.ResponseWriter, r *http.Request) { saveEmailChoice(s, w, r) }))
	mux.Handle("GET "+emailConfirmPath, s.ui(func(w http.ResponseWriter, r *http.Request) { emailConfirmPage(s, w, r, "") }))
	mux.Handle("POST "+emailConfirmPath, s.ui(func(w http.ResponseWriter, r *http.Request) { confirmEmail(s, w, r) }))
}

// emailService is the choices' service, off without a mail server, a public
// address for the link, or the database.
func emailService(s *Server) emailchoice.Service {
	var out emailchoice.Service
	out.Store, _ = s.Notify.(emailchoice.Store)
	if s.AlertEmail != nil && s.Auth != nil && s.Auth.PublicURL() != "" {
		out.Notifier = s.AlertEmail.Notifier
		out.ConfirmURL = strings.TrimSuffix(s.Auth.PublicURL(), "/") + emailConfirmPath
	}
	return out
}

// emailCard is "Email me" under What reaches you, and the page its link opens
// (Link set).
type emailCard struct {
	// Off: this server has no email.
	Off bool
	emailchoice.Saved
	// Late: the waiting address's link has expired.
	Late bool
	// Problem is why the last press didn't work; Done, that it did.
	Problem string
	Done    bool
	// Link is the token of the link just opened, for Address.
	Link string
}

// Picks are the three choices.
func (c *emailCard) Picks() *uiChoices {
	pick := func(v emailchoice.Choice, title, line string) uiChoice {
		return uiChoice{Value: string(v), Title: title, Line: line, On: c.Choice == v}
	}
	return &uiChoices{Name: "choice", Label: "What Mergepace emails you", Items: []uiChoice{
		pick(emailchoice.Needs, "What needs me", "When something needs you"),
		pick(emailchoice.Digest, "A daily digest", "One email a day"),
		pick(emailchoice.Nothing, "Nothing", "No emails"),
	}}
}

// Typed is the address in the box: the one that waits, or the confirmed one.
func (c *emailCard) Typed() string {
	if c.Pending != "" {
		return c.Pending
	}
	return c.Address
}

// WaitRows is the line on the address that waits to be confirmed, with Send
// again; none when nothing waits.
func (c *emailCard) WaitRows() []uiRow {
	if c.Pending == "" {
		return nil
	}
	row := uiRow{Title: "Check your inbox", Line: "Open the link sent to " + c.Pending + " to confirm it.",
		Action: &uiAction{Label: "Send again", Post: "/notifications/email", Target: "#email-me", Fields: []uiField{{Name: "again", Value: "1"}}}}
	if c.Late {
		row.Title, row.Line = "Your link has expired", "The one sent to "+c.Pending+" worked for a day."
	}
	if c.Address != "" {
		row.Line += " Until you confirm, emails go to " + c.Address + "."
	}
	return []uiRow{row}
}

// newEmailCard is person's card. problem is why their last press failed.
// A nil card isn't drawn: the choice can't be read just now.
func newEmailCard(ctx context.Context, s *Server, person int64, problem error) *emailCard {
	svc := emailService(s)
	if !svc.On() {
		return &emailCard{Off: true}
	}
	saved, err := svc.Store.EmailChoice(ctx, person)
	if err != nil {
		if !errors.Is(err, ErrNoDatabase) {
			s.Log.Warn("email choice: couldn't read it", "err", err)
		}
		return nil
	}
	c := &emailCard{Saved: saved, Late: saved.Expired(s.Now())}
	if problem != nil {
		c.Problem = emailchoice.Text(problem)
	}
	return c
}

// saveEmailChoice is POST /notifications/email: Save, or Send again
// (again=1). htmx gets the card back; without script, the page.
func saveEmailChoice(s *Server, w http.ResponseWriter, r *http.Request) {
	_, person := s.notifyPerson(r)
	if person == 0 {
		http.Error(w, "Notifications need sign-in with GitHub and Mergepace's database.", http.StatusNotFound)
		return
	}
	svc := emailService(s)
	var err error
	if r.PostFormValue("again") != "" {
		err = svc.Again(r.Context(), person, s.Now())
	} else {
		err = svc.Save(r.Context(), person, emailchoice.Choice(r.PostFormValue("choice")), r.PostFormValue("address"), s.Now())
	}
	if z, ok := s.Notify.(emailchoice.Sends); ok && err == nil && r.PostFormValue("tz") != "" {
		err = z.SetEmailZone(r.Context(), person, emailchoice.Zone(r.PostFormValue("tz")))
	}
	if err != nil && !emailchoice.Known(err) && !errors.Is(err, ErrNoDatabase) {
		s.Log.Warn("email choice: not saved, or its link not sent", "err", err)
	}
	if !isHX(r) {
		if err != nil {
			settingsAgain(s, w, r, "", "told", panels.Result{Problem: emailchoice.Text(err)}, "")
			return
		}
		http.Redirect(w, r, settingsAt("", "told")+"#email-me", http.StatusSeeOther)
		return
	}
	card := newEmailCard(r.Context(), s, person, err)
	if card == nil {
		card = &emailCard{Problem: emailchoice.Text(err)}
	}
	card.Done = err == nil
	s.renderHX(w, r, "needs", "emailme", s.page(r, pageData{Notes: &notesPage{Email: card}}))
}

// emailConfirmPage is the page a confirmation link opens. It changes
// nothing: mail scanners open links too, so a person presses Confirm.
func emailConfirmPage(s *Server, w http.ResponseWriter, r *http.Request, problem string) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	card := &emailCard{Problem: problem}
	_, person := s.notifyPerson(r)
	if problem == "" {
		link := r.URL.Query().Get("link")
		addr, err := emailService(s).Look(r.Context(), person, link, s.Now())
		if err != nil {
			card.Problem = emailchoice.Text(err)
		} else {
			card.Address, card.Link = addr, link
		}
	}
	s.render(w, "needs", "layout.html", s.page(r, pageData{Title: "Confirm your email address", Notes: &notesPage{Confirm: card}}))
}

// confirmEmail is the page's Confirm.
func confirmEmail(s *Server, w http.ResponseWriter, r *http.Request) {
	_, person := s.notifyPerson(r)
	if err := emailService(s).Confirm(r.Context(), person, r.PostFormValue("link"), s.Now()); err != nil {
		if !emailchoice.Known(err) && !errors.Is(err, ErrNoDatabase) {
			s.Log.Warn("email choice: couldn't confirm the address", "err", err)
		}
		emailConfirmPage(s, w, r, emailchoice.Text(err))
		return
	}
	http.Redirect(w, r, settingsAt("", "told")+"#email-me", http.StatusSeeOther)
}

// ---- Sending what people chose (#46) --------------------------------------

// chosenEmailsFor bounds one round of the emails people chose; what is left
// waits for the next.
const chosenEmailsFor = 2 * time.Minute

// sendChosenEmails starts sending what is due now (emailchoice.Sender), one
// round at a time. It runs beside the notifications' watch, so building a
// digest or a slow mail server never holds up a notification.
func sendChosenEmails(ctx context.Context, s *Server) {
	svc := emailService(s)
	sends, ok := s.Notify.(emailchoice.Sends)
	if !ok || !svc.On() || !s.AlertEmail.sending.CompareAndSwap(false, true) {
		return
	}
	mail, now := s.AlertEmail, s.Now()
	sender := emailchoice.Sender{
		Store: sends, Notifier: svc.Notifier,
		SettingsURL: emailSettingsURL(s),
		Needs: func(ctx context.Context, p emailchoice.Person, since time.Time) ([]notify.Item, error) {
			return emailNeeds(ctx, s, p, since)
		},
		Check: func(ctx context.Context, p emailchoice.Person, items []notify.Item) ([]notify.Item, error) {
			return emailStillNeeds(ctx, s, sends, p, items)
		},
		Digest: func(ctx context.Context, p emailchoice.Person) ([]emailchoice.RepoLine, error) {
			return emailDigest(ctx, s, sends, p)
		},
		Warn: s.notifyErr,
	}
	s.goBackground("chosen emails", func() {
		defer mail.sending.Store(false)
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), chosenEmailsFor)
		defer cancel()
		sender.Run(ctx, now)
	})
}

// emailSettingsURL is where a person changes or stops their emails; only
// for a service that is on, which has a public address.
func emailSettingsURL(s *Server) string {
	return strings.TrimSuffix(s.Auth.PublicURL(), "/") + settingsAt("", "told") + "#email-me"
}

// The answer to a report by email (#864).
const (
	// answerEmailFor bounds the email of one answer.
	answerEmailFor = time.Minute
	// answerEmailRepo and answerEmailKey are the claim that sends each
	// answer once, across server copies and tries.
	answerEmailRepo = "mergepace/report-answer-email"
	answerEmailKey  = "report_answer_email:"
)

// emailReportAnswer emails team message msg on the report of case caseID
// to its sender, person, with link to the report, when they chose emails
// and confirmed an address (emailchoice.Replies). When it should have gone
// and didn't, the case says so in its log; the answer stays saved and
// shown either way. Nothing of the address or the answer's words is
// logged.
func emailReportAnswer(ctx context.Context, s *Server, person, caseID, msg int64, link string) {
	svc := emailService(s)
	db := operatorStoreOf(s.Launch.Store)
	if !svc.On() || db == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, answerEmailFor)
	defer cancel()
	rep, found, err := db.ReportOfCase(ctx, caseID)
	if err == nil && (!found || rep.PersonID != person) {
		return
	}
	sent := emailchoice.NotEmailed
	if err == nil {
		r := emailchoice.Replies{Store: svc.Store, Notifier: svc.Notifier, SettingsURL: emailSettingsURL(s),
			Once: func(ctx context.Context, key string) (bool, error) {
				return db.ClaimEventOnce(ctx, answerEmailRepo, key, s.Now())
			}}
		text := ""
		for _, m := range rep.Messages {
			if m.ID == msg && m.FromTeam {
				text = m.Text
			}
		}
		if text == "" {
			return // not the team's message: nothing to send
		}
		sent, err = r.Send(ctx, emailchoice.Answer{Person: person, Key: answerEmailKey + strconv.FormatInt(msg, 10), Text: text, Link: link})
	}
	if sent != emailchoice.NotEmailed {
		return
	}
	s.Log.Warn("report answer: its email didn't go; its case says so", "case", caseID, "err", err)
	act := store.OperatorAct{At: s.Now(), Owner: rep.Owner, What: operator.AnswerEmailAct, Why: operator.AnswerEmailWhy, Case: caseID}
	if _, err := db.LogOperatorAct(context.WithoutCancel(ctx), act); err != nil {
		s.Log.Warn("report answer: its email didn't go, and its case couldn't say so", "case", caseID, "err", err)
	}
}

// emailRepos are p's repositories lately, those they can still open now, by
// lower-case name.
func emailRepos(ctx context.Context, s *Server, sends emailchoice.Sends, p emailchoice.Person, only map[string]bool, limit int) ([]notify.Viewer, error) {
	seen, err := sends.EmailRepos(ctx, p.ID, s.Now().Add(-notify.SeenFor), notifyRepos)
	if err != nil {
		return nil, err
	}
	var out []notify.Viewer
	for _, v := range seen {
		if len(out) == limit {
			break
		}
		if only != nil && !only[strings.ToLower(v.Repo)] {
			continue
		}
		access, err := s.notifyAccess(ctx, v)
		if err != nil {
			return nil, err // not known: the next round asks again
		}
		if notify.Reads(access) {
			out = append(out, v)
		}
	}
	return out, nil
}

// emailNeeds are p's notifications since then, from the database only: it
// runs every round, for everyone who chose them.
func emailNeeds(ctx context.Context, s *Server, p emailchoice.Person, since time.Time) ([]notify.Item, error) {
	all, err := notify.List(ctx, s.Notify, p.ID, notifyShown, s.Now())
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(all, func(it notify.Item) bool { return !it.At.After(since) }), nil
}

// emailStillNeeds are those of items that still need p, as the
// Notifications page shows them, about repositories they can still open.
// It reads access and facts, so it runs only for what is due.
func emailStillNeeds(ctx context.Context, s *Server, sends emailchoice.Sends, p emailchoice.Person, items []notify.Item) ([]notify.Item, error) {
	now := s.Now()
	about := map[string]bool{}
	count := map[string]int{} // noteRows: every one may still be open
	var cases []notify.Item   // operator cases name no repository
	for _, it := range items {
		if it.Kind == notify.KindOperatorCase {
			cases = append(cases, it)
			continue
		}
		repo := strings.ToLower(it.Repo)
		about[repo] = true
		count[repo]++
	}
	cases = stillOperator(ctx, s, sends, p, cases)
	if len(about) == 0 {
		return cases, nil
	}
	repos, err := emailRepos(ctx, s, sends, p, about, len(about))
	if err != nil || len(repos) == 0 {
		return cases, err
	}
	open := map[string]bool{}
	for _, v := range repos {
		open[strings.ToLower(v.Repo)] = true
	}
	rows := noteRows(items, count, now)
	closeOver(rows, items, repos[0].Login, now, func(repo string) notify.Facts { return noteFacts(ctx, s, repo) })
	out := cases
	for _, r := range rows {
		if r.Open && open[strings.ToLower(r.Repo)] {
			out = append(out, r.Item)
		}
	}
	return out, nil
}

// operatorNow is the database's answer to "who are the operators who have
// signed in" (store.DB.OperatorPeople).
type operatorNow interface {
	OperatorPeople(ctx context.Context, logins []string, now time.Time) ([]int64, error)
}

// stillOperator keeps the operator-case notifications only while p is still
// one of the server's operators. A person who isn't, or an answer that
// can't be read, keeps none (fail closed): an email about a case never goes
// to someone who stopped being an operator.
func stillOperator(ctx context.Context, s *Server, sends emailchoice.Sends, p emailchoice.Person, items []notify.Item) []notify.Item {
	if len(items) == 0 {
		return nil
	}
	db, ok := sends.(operatorNow)
	if !ok {
		return nil
	}
	ids, err := db.OperatorPeople(ctx, s.ServerAdmins, s.Now())
	if err != nil || !slices.Contains(ids, p.ID) {
		return nil
	}
	return items
}

// emailDigest is a line for each of p's repositories where something
// happened, read as the installation, as the digest webhook is.
func emailDigest(ctx context.Context, s *Server, sends emailchoice.Sends, p emailchoice.Person) ([]emailchoice.RepoLine, error) {
	repos, err := emailRepos(ctx, s, sends, p, nil, digest.MaxAccountRepos)
	if err != nil {
		return nil, err
	}
	names := make([]string, len(repos))
	for i, v := range repos {
		names[i] = v.Repo
	}
	ctx = integration.WithPriority(integration.WithCaller(ctx, "digest"), integration.Background)
	var out []emailchoice.RepoLine
	for _, d := range s.accountDigest(ctx, nil, names).Repos {
		if !d.Quiet() {
			out = append(out, emailchoice.RepoLine{Repo: d.Repo, Text: d.Headline(), Link: s.notifyLinks().Repo(d.Repo) + "/digest"})
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err // half read: the next round builds it whole
	}
	return out, nil
}
