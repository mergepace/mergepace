package help

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/operator"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/web/ui"
	"github.com/mergepace/mergepace/internal/wording"
)

// FormView is the form: what was typed (kept when sending fails), the page
// it is about and the names a ticked box sends.
type FormView struct {
	From               string
	Happened, Expected string
	// Route is the page's route pattern, as Mergepace adds it.
	Route string
	// Names are what the box sends; none: no box. Send says it is ticked.
	Names []string
	Send  bool
	// TextMax is the most characters of each answer.
	TextMax int
}

// ReportView is one of the person's reports.
type ReportView struct {
	ID int64
	// Sent says when; State whose turn it is, or that it is closed.
	Sent  string
	State *ui.Pill
	// Happened and Expected are the person's words, drawn as text only,
	// keeping their lines.
	Happened, Expected string
	// Route is the page it came from (its route pattern); Names what the
	// ticked box sent, none when it wasn't.
	Route string
	Names []string
	// Messages are the answers both ways, oldest first.
	Messages []MessageView
}

// MessageView is one message on a report.
type MessageView struct {
	Who, When, Text string
}

// Words of the pages.
const (
	msgSendSignIn = "Sending a report needs you signed in. Sign in, then press Send again: what you typed is lost, so copy it first."
	msgSendFailed = "Mergepace couldn't send your report just now. Nothing was sent, and what you typed is still here: press Send again in a minute."
	msgNamesNo    = "Mergepace couldn't confirm that you can open %s right now, so its names can't go with the report. Untick the box and press Send again, or try again in a minute."
	msgSent       = "Sent. %s answers on this page, and Mergepace tells you in your notifications when they do."
	teamName      = "Mergepace's team"
	// formMax bounds a send's form: two answers of operator.TextMax
	// characters, each up to 4 bytes, and the rest.
	formMax = 8*operator.TextMax*2 + 4096
	// listMax is how many of the person's reports the form shows.
	listMax = 20
	// titleMax is the most characters of a report's words in its row.
	titleMax = 80
)

// textRefusals are the refusals of a report's text, as the page says them.
var textRefusals = []struct {
	err  error
	text string
}{
	{operator.ErrNoHappened, "Say what happened, then press Send again."},
	{operator.ErrNoExpected, "Say what you expected to happen, then press Send again."},
	{operator.ErrTooLong, "That is longer than " + strconv.Itoa(operator.TextMax) + " characters: shorten it, then press Send again."},
	{operator.ErrNotUTF8Text, "That text has characters Mergepace can't read: type it again, then press Send."},
}

// form draws the form f with the person's reports below it; problem is
// what went wrong when they sent (the answer then has code).
func (h *handler) form(w http.ResponseWriter, r *http.Request, db Store, f *FormView, problem string, code int) {
	pg := h.page(f.From)
	f.Route, f.TextMax = pg.Route, operator.TextMax
	if pg.Repo != "" && h.MayOpen != nil && h.MayOpen(r, pg.Repo) {
		f.Names = pg.Names
	}
	v := &View{Page: PageForm, Code: code, Form: f, Problem: problem, Head: ui.PageHead{Title: "Report a problem",
		Line: "Tell " + h.who() + " what went wrong. The answer comes back here."}}
	ctx, cancel := h.ctx(r)
	defer cancel()
	_, person := h.person(r)
	list, err := db.ReportsOf(ctx, person, 0, listMax)
	if err != nil {
		h.Log.Warn("report a problem: reading the person's reports", "err", err)
		v.Unread = true
	}
	now := h.Now()
	for _, rep := range list {
		v.Reports = append(v.Reports, ui.Row{
			Title: wording.Shorten(firstLine(rep.Happened), titleMax),
			Href:  "/support/" + strconv.FormatInt(rep.Case, 10),
			Line:  "Sent " + wording.Time(now, rep.Sent) + ".",
			Pill:  statePill(rep),
		})
	}
	h.render(w, r, v)
}

// send is POST /support: it saves the report as a case, tells the
// operators, and opens the report, where the answer will come. What was
// typed stays in the form when it fails, with why.
func (h *handler) send(w http.ResponseWriter, r *http.Request) {
	db := h.store()
	login, person := h.person(r)
	if person <= 0 {
		h.render(w, r, &View{Page: PageSignIn, Code: http.StatusForbidden, Problem: msgSendSignIn, Head: ui.PageHead{Title: "Report a problem"},
			SignIn: h.SignIn("/support")})
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, formMax)
	if err := r.ParseForm(); err != nil {
		h.form(w, r, db, &FormView{From: "/"}, textRefusals[2].text, http.StatusRequestEntityTooLarge)
		return
	}
	f := &FormView{From: CleanFrom(r.PostFormValue("from")), Happened: r.PostFormValue("happened"), Expected: r.PostFormValue("expected"),
		Send: r.PostFormValue("names") == "on"}
	pg := h.page(f.From)
	facts := operator.ReportFacts{PersonID: person, Login: login, Route: pg.Route, Version: h.version()}
	// The names go only with the box ticked, and only for a repository the
	// person can open now: asked again, never taken from the form.
	if f.Send && pg.Repo != "" {
		if h.CanOpen == nil || !h.CanOpen(r, pg.Repo) {
			h.form(w, r, db, f, strings.Replace(msgNamesNo, "%s", pg.Repo, 1), http.StatusForbidden)
			return
		}
		owner, _, _ := strings.Cut(pg.Repo, "/")
		facts.Owner, facts.Names = strings.ToLower(owner), pg.Names
	}
	ctx, cancel := h.ctx(r)
	defer cancel()
	id, err := db.SaveReport(ctx, facts, f.Happened, f.Expected, h.Now())
	if err != nil {
		problem, code := sendProblem(err)
		if code == http.StatusServiceUnavailable {
			h.Log.Warn("report a problem: saving a report", "err", err)
		}
		h.form(w, r, db, f, problem, code)
		return
	}
	if h.Told != nil {
		h.Told(ctx, id)
	}
	to := "/support/" + strconv.FormatInt(id, 10) + "?sent=1"
	if h.IsHX != nil && h.IsHX(r) {
		w.Header().Set("HX-Redirect", to)
		w.WriteHeader(http.StatusOK)
		return
	}
	http.Redirect(w, r, to, http.StatusSeeOther)
}

// sendProblem is what a refused send says, and its status.
func sendProblem(err error) (string, int) {
	var many *operator.TooMany
	if errors.As(err, &many) {
		return many.Error() + " What you typed is still here.", http.StatusTooManyRequests
	}
	for _, e := range textRefusals {
		if errors.Is(err, e.err) {
			return e.text, http.StatusBadRequest
		}
	}
	return msgSendFailed, http.StatusServiceUnavailable
}

// report is GET /support/{id}: one of the person's reports with its
// messages. Someone else's is "not found", as one that doesn't exist.
func (h *handler) report(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	_, person := h.person(r)
	if err != nil || id <= 0 || person <= 0 {
		h.NotFound(w, r)
		return
	}
	ctx, cancel := h.ctx(r)
	defer cancel()
	rep, found, err := h.store().ReportFor(ctx, person, id)
	if err != nil {
		h.Log.Warn("report a problem: reading a report", "err", err)
		h.render(w, r, &View{Page: PageReport, Code: http.StatusServiceUnavailable, Head: ui.PageHead{Title: "Your report"},
			Problem: "Mergepace couldn't read this report just now. Reload in a minute."})
		return
	}
	if !found {
		h.NotFound(w, r)
		return
	}
	now := h.Now()
	v := &View{Page: PageReport, Head: ui.PageHead{Title: "Your report", Line: "Sent " + wording.Time(now, rep.Sent) + "."}, Report: reportView(rep, now)}
	if r.URL.Query().Get("sent") == "1" {
		v.Notice = strings.Replace(msgSent, "%s", h.whoAnswers(), 1)
	}
	h.render(w, r, v)
}

func reportView(rep store.SavedReport, now time.Time) *ReportView {
	rv := &ReportView{ID: rep.Case, Sent: wording.Time(now, rep.Sent), State: statePill(rep), Happened: strings.TrimSpace(rep.Happened), Expected: strings.TrimSpace(rep.Expected),
		Route: rep.Route, Names: rep.Names}
	for _, m := range rep.Messages {
		who := "You"
		if m.FromTeam {
			who = teamName
		}
		rv.Messages = append(rv.Messages, MessageView{Who: who, When: wording.Time(now, m.At), Text: strings.TrimSpace(m.Text)})
	}
	return rv
}

// statePill is whose turn it is on rep, from the person's side: theirs
// needs them (red), ours waits on someone else (amber), closed is done.
func statePill(rep store.SavedReport) *ui.Pill {
	switch {
	case !rep.Open():
		return &ui.Pill{Text: "Closed", Tone: ui.ToneOK}
	case rep.Turn == operator.TheirsTurn:
		return &ui.Pill{Text: "Your turn: " + teamName + " answered", Tone: ui.ToneBad}
	}
	return &ui.Pill{Text: "Waiting for " + teamName, Tone: ui.ToneWarn}
}

func firstLine(s string) string {
	l, _, _ := strings.Cut(strings.TrimSpace(s), "\n")
	return strings.TrimSpace(l)
}
