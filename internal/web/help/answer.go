package help

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/mergepace/mergepace/internal/operator"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/web/ui"
	"github.com/mergepace/mergepace/internal/wording"
)

// Words of answering a report.
const (
	msgAnswered    = "Sent. We'll answer here."
	msgSolved      = "Closed. Glad it's solved. If it comes back, write here again and it opens again."
	msgAnswerFail  = "Mergepace couldn't send your answer just now. Nothing was sent, and what you typed is still here: press Send again in a minute."
	msgSolveFail   = "Mergepace couldn't close this report just now. Press \"It's solved\" again in a minute."
	msgReopenFirst = "This report is closed. Sending an answer opens it again."
)

// ReopenHint is said beside the answer box of a closed report, before
// the person writes.
func ReopenHint() string { return msgReopenFirst }

// answerBack is where a finished press goes: the report, with notice
// saying what happened (answered or solved).
func answerBack(id int64, notice string) string {
	return "/support/" + strconv.FormatInt(id, 10) + "?" + notice + "=1"
}

// reportID is the report's case ID in the address and the signed-in
// person; ok is false (after answering "not found") for anything else.
func (h *handler) reportID(w http.ResponseWriter, r *http.Request) (id, person int64, ok bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	_, person = h.person(r)
	if err != nil || id <= 0 || person <= 0 {
		h.NotFound(w, r)
		return 0, 0, false
	}
	return id, person, true
}

// readReport reads report id of person, answering for a missing one
// ("not found") or a failed read, as report does.
func (h *handler) readReport(w http.ResponseWriter, r *http.Request, id, person int64) (rep store.SavedReport, ok bool) {
	ctx, cancel := h.ctx(r)
	defer cancel()
	rep, found, err := h.store().ReportFor(ctx, person, id)
	switch {
	case err != nil:
		h.Log.Warn("report a problem: reading a report", "err", err)
		h.render(w, r, &View{Page: PageReport, Code: http.StatusServiceUnavailable, Head: ui.PageHead{Title: "Your report"},
			Problem: "Mergepace couldn't read this report just now. Reload in a minute."})
	case !found:
		h.NotFound(w, r)
	default:
		return rep, true
	}
	return rep, false
}

// refuse draws the report again with problem, keeping draft in the answer
// box.
func (h *handler) refuse(w http.ResponseWriter, r *http.Request, id, person int64, draft, problem string, code int) {
	rep, ok := h.readReport(w, r, id, person)
	if !ok {
		return
	}
	v := h.reportPage(rep)
	v.Code, v.Problem, v.Report.Draft = code, problem, draft
	h.render(w, r, v)
}

// answer is POST /support/{id}: the person's answer on their own report.
// A report that was closed opens again. Past the day's limit it says when
// they can write again, and what they typed stays.
func (h *handler) answer(w http.ResponseWriter, r *http.Request) {
	id, person, ok := h.reportID(w, r)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, formMax)
	if err := r.ParseForm(); err != nil {
		h.refuse(w, r, id, person, "", textRefusals[2].text, http.StatusRequestEntityTooLarge)
		return
	}
	text := r.PostFormValue("message")
	ctx, cancel := h.ctx(r)
	defer cancel()
	_, err := h.store().AddReportMessage(ctx, store.NewReportMessage{Case: id, Person: person, Text: text, At: h.Now()})
	switch {
	case err == nil:
		h.redirect(w, r, answerBack(id, "answered"))
	case errors.Is(err, store.ErrNoReport):
		h.NotFound(w, r)
	default:
		problem, code := answerProblem(err)
		if code == http.StatusServiceUnavailable {
			h.Log.Warn("report a problem: saving an answer", "err", err)
		}
		h.refuse(w, r, id, person, text, problem, code)
	}
}

// answerProblem is what a refused answer says, and its status.
func answerProblem(err error) (string, int) {
	var many *operator.TooMany
	if errors.As(err, &many) {
		return many.Error() + " What you typed is still here.", http.StatusTooManyRequests
	}
	if errors.Is(err, operator.ErrNoMessage) {
		return "Write your answer, then press Send again.", http.StatusBadRequest
	}
	for _, e := range textRefusals[2:] {
		if errors.Is(err, e.err) {
			return e.text, http.StatusBadRequest
		}
	}
	return msgAnswerFail, http.StatusServiceUnavailable
}

// solved is POST /support/{id}/solved: it closes the person's report at
// once. Pressing it on a closed report changes nothing.
func (h *handler) solved(w http.ResponseWriter, r *http.Request) {
	id, person, ok := h.reportID(w, r)
	if !ok {
		return
	}
	ctx, cancel := h.ctx(r)
	defer cancel()
	_, err := h.store().SolveReport(ctx, person, id, h.Now())
	switch {
	case err == nil:
		h.redirect(w, r, answerBack(id, "solved"))
	case errors.Is(err, store.ErrNoReport):
		h.NotFound(w, r)
	default:
		h.Log.Warn("report a problem: closing a report", "err", err)
		h.refuse(w, r, id, person, "", msgSolveFail, http.StatusServiceUnavailable)
	}
}

// live is GET /support/{id}/live: only the state and answers, for the
// open page to swap in while what the person is typing stays.
func (h *handler) live(w http.ResponseWriter, r *http.Request) {
	id, person, ok := h.reportID(w, r)
	if !ok {
		return
	}
	rep, ok := h.readReport(w, r, id, person)
	if !ok {
		return
	}
	v := h.reportPage(rep)
	v.Page = PageLive
	h.render(w, r, v)
}

// redirect opens to: with HX-Redirect for an htmx press.
func (h *handler) redirect(w http.ResponseWriter, r *http.Request, to string) {
	if h.IsHX != nil && h.IsHX(r) {
		w.Header().Set("HX-Redirect", to)
		w.WriteHeader(http.StatusOK)
		return
	}
	http.Redirect(w, r, to, http.StatusSeeOther)
}

// reportPage is the page of rep.
func (h *handler) reportPage(rep store.SavedReport) *View {
	now := h.Now()
	return &View{Page: PageReport, Head: ui.PageHead{Title: "Your report", Line: "Sent " + wording.Time(now, rep.Sent) + "."}, Report: reportView(rep, now)}
}
