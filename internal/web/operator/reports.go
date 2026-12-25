package operator

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/mergepace/mergepace/internal/operator"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/web/admin"
	"github.com/mergepace/mergepace/internal/web/ui"
)

// Reports on the operator's pages (docs/design/operator/README.md, "Screens",
// "Report a problem"; #862): a report's case shows the person's words, the
// page they sent it from, the names they agreed to send and the messages,
// and the operator answers it with Send answer. The words are outside
// text: drawn as text only, a line at a time, never as a link, a picture
// or formatting, and never logged. Sending writes a line in the operator's
// log without the answer's words, and tells the person once in the app.
// The person sees the answer as from Mergepace's team, never with the
// operator's login. Only a person signed in on the page can send: no key,
// the API or an agent reaches it.

// ReportView is a report's own part of its case page.
type ReportView struct {
	// CaseID is the case it is on.
	CaseID int64
	// From is who sent it and when; Page the page it came from (its route
	// pattern, never its address).
	From string
	Page string
	// Happened and Expected are the person's words, a line each.
	Happened, Expected []string
	// Names are what they agreed to send from the page; none when they
	// didn't tick the box.
	Names []string
	// Messages are the answers both ways, oldest first.
	Messages []MessageView
	// State is "Needs you." or "Waiting for them.".
	State string
	// After is the newest message's ID when drawn: Send answer adds the
	// answer only while it is still the newest, so a second press sends
	// nothing.
	After int64
	// Draft is the answer as typed, kept when sending it failed.
	Draft string
	// SignedOut: the operator isn't signed in on the page, so it can't
	// send.
	SignedOut bool
}

// MessageView is one message on a report.
type MessageView struct {
	Who   string
	When  string
	Lines []string
}

// Words of a report's case.
const (
	stateOurs       = "Needs you."
	stateTheirs     = "Waiting for them."
	msgSendSignIn   = "Sending an answer needs you signed in on this page. Sign in, then press Send answer again."
	msgSent         = "Answer sent. They see it in Mergepace, from Mergepace's team. The case comes back to you when they answer."
	msgSentAlready  = "Your answer was sent already. It's below."
	msgTheyWrote    = "A new message came while you were writing. Read it below, then press Send answer again: your answer is still in the box."
	msgSendReadFail = "Mergepace couldn't send your answer just now. Nothing was sent: press Send answer again in a minute."
)

// stateOf is a report's state line from whose turn it is.
func stateOf(t operator.Turn) string {
	if t == operator.TheirsTurn {
		return stateTheirs
	}
	return stateOurs
}

// turnPill is a report's state on the Cases list: red needs you, amber
// waits for someone else.
func turnPill(t operator.Turn) *ui.Pill {
	if t == operator.TheirsTurn {
		return &ui.Pill{Text: "Waiting for them", Tone: ui.ToneWarn}
	}
	return &ui.Pill{Text: "Needs you", Tone: ui.ToneBad}
}

// lines is s as its lines of text, without empty ones at either end: each
// is drawn as text, so nothing in it is a link or formatting.
func lines(s string) []string {
	out := strings.Split(strings.ReplaceAll(strings.TrimSpace(s), "\r\n", "\n"), "\n")
	if len(out) == 1 && out[0] == "" {
		return nil
	}
	return out
}

// reportView is the report rep of a case, for an operator.
func (h *handler) reportView(rep store.SavedReport) *ReportView {
	now := h.Now()
	rv := &ReportView{
		CaseID:   rep.Case,
		From:     "Sent by " + rep.Login + " " + when(rep.Sent, now),
		Page:     rep.Route,
		Happened: lines(rep.Happened),
		Expected: lines(rep.Expected),
		Names:    rep.Names,
		State:    stateOf(rep.Turn),
	}
	if rep.Owner != "" {
		rv.From = "Sent by " + rep.Login + ", in " + rep.Owner + ", " + when(rep.Sent, now)
	}
	rv.From += "."
	for _, m := range rep.Messages {
		who := rep.Login
		if m.FromTeam {
			who = m.By + ", for Mergepace's team"
		}
		rv.Messages = append(rv.Messages, MessageView{Who: who, When: when(m.At, now), Lines: lines(m.Text)})
		rv.After = m.ID
	}
	return rv
}

// reportEvents is what happened on a report, for its timeline: the report
// and each message. Their words aren't in it.
func reportEvents(rep store.SavedReport) []ui.Event {
	ev := []ui.Event{{At: rep.Sent, State: "done", What: "They sent the report", Why: "From " + cmp.Or(rep.Route, "a page") + "."}}
	for _, m := range rep.Messages {
		what := "They answered"
		if m.FromTeam {
			what = m.By + " answered, for Mergepace's team"
		}
		ev = append(ev, ui.Event{At: m.At, State: "done", What: what})
	}
	return ev
}

// withReport adds case id's report to v when it is one. A report that
// can't be read leaves v as the case's facts, with a line saying so.
func (h *handler) withReport(ctx context.Context, db Store, v *View, id int64, r *http.Request) {
	if v.Case == nil {
		return // the case couldn't be read: the page says so
	}
	rep, found, err := db.ReportOfCase(ctx, id)
	switch {
	case err != nil:
		h.Log.Warn("operator page: couldn't read a report", "err", err)
		v.Problem = "Mergepace couldn't read this report's words just now. Reload in a minute."
		return
	case !found:
		return
	}
	v.Report = h.reportView(rep)
	v.Report.SignedOut = h.Login(r) == ""
	v.Head.Line = v.Case.Sentence + " " + v.Report.State
	// The report's own steps take the place of "The case opened".
	v.Timeline.Events = append(reportEvents(rep), v.Timeline.Events[min(1, len(v.Timeline.Events)):]...)
}

// answer is POST /admin/case/{id}/answer: Send answer on a report's case.
func (h *handler) answer(w http.ResponseWriter, r *http.Request) {
	if h.notFound(w, r) {
		return
	}
	id, ok := caseID(r)
	db := h.Store()
	if !ok || db == nil {
		http.NotFound(w, r)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	text := r.PostFormValue("text")
	ctx, cancel := h.ctx(r)
	defer cancel()
	rep, found, err := db.ReportOfCase(ctx, id)
	switch {
	case err != nil:
		h.Log.Warn("operator page: couldn't read a report to answer", "err", err)
		h.answerFail(w, r, ctx, db, id, http.StatusServiceUnavailable, msgSendReadFail, text)
		return
	case !found:
		http.NotFound(w, r)
		return
	}
	by := h.Login(r)
	if by == "" {
		h.answerFail(w, r, ctx, db, id, http.StatusForbidden, msgSendSignIn, text)
		return
	}
	if err := operator.CheckMessage(text); err != nil {
		h.answerFail(w, r, ctx, db, id, http.StatusBadRequest, asSentence(err), text)
		return
	}
	after, _ := strconv.ParseInt(r.PostFormValue("after"), 10, 64)
	now := h.Now()
	msg, err := db.AddReportMessage(ctx, store.NewReportMessage{Case: id, FromTeam: true, By: by, Text: text, At: now, After: after})
	switch {
	case errors.Is(err, store.ErrReportMoved):
		h.moved(w, r, ctx, db, id, by, text)
		return
	case errors.Is(err, store.ErrNoReport):
		http.NotFound(w, r)
		return
	case err != nil:
		h.Log.Warn("operator page: sending an answer to a report", "err", err)
		h.answerFail(w, r, ctx, db, id, http.StatusServiceUnavailable, msgSendReadFail, text)
		return
	}
	if _, err := db.LogOperatorAct(ctx, store.OperatorAct{At: now, By: by, Owner: rep.Owner, What: "Answered a report", Case: id}); err != nil {
		h.Log.Warn("operator page: the answer was sent but its log line wasn't saved", "err", err)
	}
	if h.Answered != nil {
		if err := h.Answered(ctx, rep.PersonID, id, msg); err != nil {
			h.Log.Warn("operator page: the answer was sent but its notification wasn't saved; they see it on their report", "err", err)
		}
	}
	if h.IsHX(r) {
		h.answerFail(w, r, ctx, db, id, http.StatusOK, msgSent, "")
		return
	}
	admin.GoTo(w, r, false, "/admin/case/"+strconv.FormatInt(id, 10)+"?done=sent")
}

// moved answers a Send answer that came after a newer message: the same
// answer sent already (a second press) says so; a message that came in
// between keeps the answer in the box.
func (h *handler) moved(w http.ResponseWriter, r *http.Request, ctx context.Context, db Store, id int64, by, text string) {
	rep, found, err := db.ReportOfCase(ctx, id)
	if err == nil && found && len(rep.Messages) > 0 {
		last := rep.Messages[len(rep.Messages)-1]
		if last.FromTeam && last.By == by && last.Text == strings.TrimSpace(text) {
			h.answerFail(w, r, ctx, db, id, http.StatusOK, msgSentAlready, "")
			return
		}
	}
	h.answerFail(w, r, ctx, db, id, http.StatusConflict, msgTheyWrote, text)
}

// asSentence is a refusal of operator.CheckMessage as a sentence.
func asSentence(err error) string {
	s := err.Error()
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:] + "."
}

// answerFail draws the case again with msg over it (a notice for status
// 200), and draft kept in the answer's box.
func (h *handler) answerFail(w http.ResponseWriter, r *http.Request, ctx context.Context, db Store, id int64, status int, msg, draft string) {
	h.redraw(w, r, ctx, db, id, status, msg, func(v *View) {
		if v.Report != nil {
			v.Report.Draft = draft
		}
	})
}

// redraw draws report case id again, with its parts, keep changing them
// first (what the operator typed), and msg over it: a notice for status
// 200, else a problem.
func (h *handler) redraw(w http.ResponseWriter, r *http.Request, ctx context.Context, db Store, id int64, status int, msg string, keep func(*View)) {
	v, found := h.caseView(ctx, db, id)
	if !found {
		http.NotFound(w, r)
		return
	}
	h.withReport(ctx, db, v, id, r)
	h.withTask(ctx, db, v, r)
	keep(v)
	if status == http.StatusOK {
		v.Notice = msg
	} else {
		v.Problem = msg
	}
	if h.IsHX(r) {
		status = http.StatusOK // htmx swaps in only a 2xx answer: the message is in the block
	}
	h.show(w, r, status, v)
}
