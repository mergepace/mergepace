package web

// Alert emails (#6495, first part of #4080): when main stays red for over
// an hour, or nothing has merged for two hours while work waits, or
// recovery told about stuck work (#140, folded over 10 minutes), the
// server's alert address (MERGEPACE_ALERT_EMAIL) gets one email per
// problem. The owner chose one server-wide address for now (owner,
// 2026-12-14); per-person addresses come with #4079.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/notifier"
	"github.com/mergepace/mergepace/internal/notify"
	"github.com/mergepace/mergepace/internal/stuck"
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

// AlertEmail is the alert emails' set-up: the email notifier (on), the one
// address they go to, and where sent problems are saved. Server.AlertEmail
// nil: no alert emails.
type AlertEmail struct {
	Notifier notifier.Notifier
	To       string
	Keys     AlertEmailKeys
}

// alertProblem is one problem worth an email: Mergepace's own words, the
// repository's page on Mergepace, and the key it is sent once under.
type alertProblem struct {
	Repo, Text, Link, Key string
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
				Text: fmt.Sprintf("Tests have been failing on main in %s for %s. Merges wait.", repo, stuck.Duration(now.Sub(e.At)))}, true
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
		waits = append(waits, fmt.Sprintf("%d claimed %s", st.Claims, wording.Plural(st.Claims, "task", "tasks")))
	}
	if len(waits) == 0 {
		return alertProblem{}, false
	}
	return alertProblem{Repo: repo, Link: l.Repo(repo), Key: stuck.NoMerges + ":" + part,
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

// alertMessage is the email: one line and a link for each problem, in
// Mergepace's own words.
func alertMessage(ps []alertProblem) notifier.Message {
	repos := map[string]bool{}
	for _, p := range ps {
		repos[strings.ToLower(p.Repo)] = true
	}
	subject := "Mergepace: " + notify.CleanText(ps[0].Repo, 120) + " needs a look"
	if len(repos) > 1 {
		subject = fmt.Sprintf("Mergepace: %d repositories need a look", len(repos))
	}
	var b strings.Builder
	b.WriteString("Mergepace needs a person to look:\n")
	for _, p := range ps {
		b.WriteString("\n- " + p.Text + "\n")
		if strings.HasPrefix(p.Link, "https://") || strings.HasPrefix(p.Link, "http://") {
			b.WriteString("  Open: " + p.Link + "\n")
		}
	}
	b.WriteString("\nEach problem is emailed once. This server sends these alerts to the address in MERGEPACE_ALERT_EMAIL.\n")
	return notifier.Message{Subject: subject, Body: b.String()}
}
