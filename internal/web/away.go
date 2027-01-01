package web

// Away mode's screen (launch design, "Away mode"; #861, part 2): the panel Go
// away, opened from Today next to Pause, the one-line notice on every repository page while it is on, "I'm back" that ends it, and the
// way back: the "Looser:" question that undoes what away mode chose, which
// loosens nothing until an admin presses the yes button. The setting and what it
// holds back are internal/settings (SetAway, EndAway, AwayLooser) and
// internal/notify (AwayKeeps); only admins change any of it.

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/looser"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/web/ui"
)

// awayDefaultDays is how far ahead the date starts: a week.
const awayDefaultDays = 7

// awayDay is the form's date format.
const awayDay = "2006-01-02"

// awayBlock is the header's away block (templates/repohead.html "awayblock"):
// the notice while away mode is on, the control that opens Go away's panel
// for an admin when it isn't, and the "Looser:" question once it has ended with a choice
// still in force.
type awayBlock struct {
	Repo string
	// On: away mode is on until Until. CanEdit: the viewer is an admin, so
	// "I'm back" shows.
	On    bool
	Until time.Time
	// Day is Until's day as the notice says it ("Fri Dec 4"): the day
	// picked, on the clock of the person who left.
	Day     string
	CanEdit bool
	// Form: an admin, away mode off: the sheet shows, with Default (a week
	// ahead) and Max (60 days ahead) as dates.
	Form         bool
	Default, Max string
	// NoLink leaves the control out: it lives on Today and in
	// Settings (docs/design/app), not above every page's content.
	NoLink bool
	// Looser: what an admin loosens by pressing the yes button after away mode
	// ended (only for an admin).
	Looser []string
	// Problem says why a change didn't happen, inside the block.
	Problem string
	// Swap sends the block beside a panel, for the page behind it.
	Swap bool
}

// awayOpenHref is where Go away (Today, Settings) leads for repo: its panel.
func awayOpenHref(repo string) string { return repoPath(repo) + "/today?open=away" }

// awayBlockFor is what repo's pages show about away mode for r's viewer;
// nil when there is nothing to show. Read as the pause banner is read
// (settingsShown), and the viewer's access from an answer already kept
// (keptCanEdit): never waiting on the code host, so the pages that hold
// their reads (Setup) stay as fast. Only the choices to change are for
// admins; the notice is for everyone who sees the page. The change itself
// asks again.
func (s *Server) awayBlockFor(r *http.Request, repo string) *awayBlock {
	st, ok := s.settingsShown(r.Context(), repo)
	if !ok {
		return nil
	}
	now := s.Now()
	admin := s.keptCanEdit(r, repo)
	b := &awayBlock{Repo: repo, CanEdit: admin}
	switch {
	case st.AwayOn(now) != nil:
		b.On, b.Until = true, st.Away.Ends()
		b.Day = b.Until.In(st.Away.Location()).Format("Mon Jan 2")
	case admin:
		b.Form = true
		zone := clockOf(r, now).Zone
		b.Default = now.In(zone).AddDate(0, 0, awayDefaultDays).Format(awayDay)
		b.Max = now.Add(settings.MaxAwayFor).In(zone).Format(awayDay)
		for _, l := range st.AwayLooser(now) {
			b.Looser = append(b.Looser, awayLooserLine(l))
		}
	}
	if !b.On && !b.Form {
		return nil
	}
	return b
}

// awayPanel is Go away's panel: the day and the two choices, "I'm back"
// while it is on, and after it the question that undoes what it chose. It
// posts to the addresses above, which ask again who may.
func awayPanel(ctx context.Context, s *Server, r *http.Request, sp panelSpot, p *ui.Panel) {
	admin := s.canEdit(ctx, r, sp.repo)
	b := s.awayBlockFor(r.WithContext(ctx), sp.repo)
	press := func(label, to string) *ui.Action {
		return &ui.Action{Label: label, Post: sp.base + to, Target: "#panel", Fields: []ui.Field{{Name: panelField, Value: sp.base + "/panel/" + p.ID}}}
	}
	switch {
	case b != nil && b.On:
		p.Row.Value, p.Now = "Away", "Away until "+b.Day
		p.Locked = awayAdminsOnly
		if b.CanEdit {
			p.Locked, p.Save = "", press("I'm back", "/away/end")
		}
	case !admin:
		p.Row.Value, p.Locked = "Off", awayAdminsOnly
	case b == nil:
		p.Problem = "Mergepace can't tell just now if you are away. Try again in a minute."
	default:
		p.Row.Value = "Off"
		if len(b.Looser) > 0 {
			p.Looser = (&ui.Looser{ID: "away-back-panel", Title: "You're back. What you ticked before you left is still on:", Lines: b.Looser, Use: press("", "/away/use")}).In(looser.Of(looser.Back))
		}
		p.Body = drawn(s, p, "repo", "awayfields", b)
	}
}

const awayAdminsOnly = "Only the repository's admins can go away or come back here. Ask one of them."

// headBehind is what the pages say about pausing and being away as it is now,
// sent beside the panel whose press changed it.
func headBehind(s *Server, r *http.Request, repo string, p *ui.Panel) {
	d := pageData{Pause: s.pauseBannerFor(r, repo, fromOverview(r, repo)), Away: s.awayBlockFor(r, repo)}
	if d.Pause == nil {
		d.Pause = &pauseBanner{Repo: repo}
	}
	if d.Away == nil {
		d.Away = &awayBlock{Repo: repo}
	}
	d.Pause.Swap, d.Away.Swap = true, true
	p.Body += drawn(s, p, "repo", "head-behind", d)
}

// awayLooserLine is a line of settings.AwayLooser as the "Looser:" question
// words it.
func awayLooserLine(l string) string {
	if l == settings.AwayLooserMerge {
		if lines := settings.ModeLooser(settings.ModeHandOut, settings.ModeFull); len(lines) > 0 {
			return lines[len(lines)-1]
		}
	}
	return "Looser: merging and starting agents come back."
}

// awayUntil is the end of the day picked on the clock in zone (the person
// who left), so it is the same evening wherever that person is and when the
// clocks change meanwhile; on the last day allowed (60 days ahead) it is the
// latest moment allowed, and a later day is left for SetAway to refuse in
// words. ok false when the date can't be read.
func awayUntil(date string, zone *time.Location, now time.Time) (time.Time, bool) {
	d, err := time.ParseInLocation(awayDay, date, zone)
	if err != nil {
		return time.Time{}, false
	}
	until := time.Date(d.Year(), d.Month(), d.Day(), 23, 59, 0, 0, zone)
	if most := now.Add(settings.MaxAwayFor); until.After(most) && d.Format(awayDay) == most.In(zone).Format(awayDay) {
		until = most
	}
	return until, true
}

// awayHX answers an htmx post with the away block as the page shows it now,
// with problem said inside it; false (nothing written) for any other
// request.
func (s *Server) awayHX(w http.ResponseWriter, r *http.Request, repo, problem string) bool {
	if !isHX(r) {
		return false
	}
	b := s.awayBlockFor(r, repo)
	if b == nil {
		b = &awayBlock{Repo: repo}
	}
	b.Problem = problem
	return s.renderHX(w, r, "repo", "awayblock", b)
}

// awayFail refuses a change: inside the block for an htmx post, as text
// otherwise.
func (s *Server) awayFail(w http.ResponseWriter, r *http.Request, repo, msg string, code int) {
	if s.awayHX(w, r, repo, msg) {
		return
	}
	http.Error(w, msg, code)
}

// awayAdmin checks that r is a page post by an admin of its repository
// (asked fresh: keys never change away mode). It answers the refusal and
// reports false otherwise.
func (s *Server) awayAdmin(w http.ResponseWriter, r *http.Request) (repo string, ok bool) {
	if r.Header.Get("Authorization") != "" {
		http.Error(w, "Only a person can change away mode, not an access key. An admin changes it on the repository's Today page.", http.StatusForbidden)
		return "", false
	}
	repo, ok = s.pathRepo(w, r)
	if !ok {
		return "", false
	}
	if s.Settings == nil || !s.settingsReady() {
		s.awayFail(w, r, repo, "Saved settings are still loading. Try again in a minute.", http.StatusServiceUnavailable)
		return "", false
	}
	admin, problem := s.mayEdit(r.Context(), r, repo)
	switch {
	case problem != "":
		s.awayFail(w, r, repo, problem, http.StatusServiceUnavailable)
	case !admin:
		s.awayFail(w, r, repo, "Only the repository's admins can change away mode for "+repo+". Ask one of them.", http.StatusForbidden)
	default:
		return repo, true
	}
	return "", false
}

// awayDone ends a change: the block for htmx, else back to the repository.
func (s *Server) awayDone(w http.ResponseWriter, r *http.Request, repo string) {
	s.afterPause(repo)
	if s.awayHX(w, r, repo, "") {
		return
	}
	http.Redirect(w, r, repoPath(repo), http.StatusSeeOther)
}

// awaySave is POST /r/{owner}/{name}/away: "Save" on the sheet. It sets
// away mode until the day picked, with the two choices ticked, and changes
// nothing else.
func (s *Server) awaySave(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.awayAdmin(w, r)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	if err := r.ParseForm(); err != nil {
		s.awayFail(w, r, repo, formTooLarge, http.StatusRequestEntityTooLarge)
		return
	}
	now := s.Now().UTC()
	zone, ok := pickedZone(r, r.PostFormValue("tz"))
	var until time.Time
	if ok {
		until, ok = awayUntil(r.PostFormValue("date"), zone, now)
	}
	if !ok {
		s.awayFail(w, r, repo, "Pick the day you're back from the calendar. Then save again.", http.StatusUnprocessableEntity)
		return
	}
	who := pagePauseBy(s.user(r))
	c := settings.AwayChoices{PauseNewWork: r.PostFormValue("pause") != "", OnlyPeopleMerge: r.PostFormValue("merge") != "", Zone: settings.ZoneName(zone)}
	var refused error
	_, _, err := s.Settings.Update(repo, func(st *settings.Settings) {
		if refused = settings.SetAway(st, who, until, c, now); refused == nil {
			st.UpdatedBy, st.UpdatedAt = who, now
		}
	})
	switch {
	case refused != nil:
		s.awayFail(w, r, repo, refused.Error(), http.StatusUnprocessableEntity)
		return
	case err != nil:
		var pe *pauseErr
		if e := s.pauseSaveErr(repo, "Away mode wasn't saved: ", err); errors.As(e, &pe) {
			s.awayFail(w, r, repo, pe.msg, pe.code)
		}
		return
	}
	s.Log.Info("away", "repo", repo, "by", who, "until", until.Format(time.RFC3339), "pause", c.PauseNewWork, "only_people_merge", c.OnlyPeopleMerge)
	s.addAudit(repo, events.AwayStarted, who, awayStartedDetail(until, c))
	s.awayDone(w, r, repo)
}

// awayEnd is POST /r/{owner}/{name}/away/end: "I'm back". It ends away
// mode now and loosens nothing: a pause or mode it set stays until the yes button.
func (s *Server) awayEnd(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.awayAdmin(w, r)
	if !ok {
		return
	}
	now, who := s.Now().UTC(), pagePauseBy(s.user(r))
	ended := false
	_, _, err := s.Settings.Update(repo, func(st *settings.Settings) {
		if ended = settings.EndAway(st, now); ended {
			st.UpdatedBy, st.UpdatedAt = who, now
		}
	})
	if err != nil {
		if e := s.pauseSaveErr(repo, "Away mode wasn't ended: ", err); e != nil {
			s.awayFailErr(w, r, repo, e)
		}
		return
	}
	s.Log.Info("away", "repo", repo, "by", who, "change", "ended")
	if ended {
		s.addAudit(repo, events.AwayEnded, who, "")
	}
	s.awayDone(w, r, repo)
}

// awayUse is POST /r/{owner}/{name}/away/use: the yes button on the "Looser:"
// question. Only now are the pause and the mode away mode set undone, and
// only those still in force as it set them (AwayLooser).
func (s *Server) awayUse(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.awayAdmin(w, r)
	if !ok {
		return
	}
	now, who := s.Now().UTC(), pagePauseBy(s.user(r))
	var resumed bool
	_, _, err := s.Settings.Update(repo, func(st *settings.Settings) {
		for _, l := range st.AwayLooser(now) {
			switch l {
			case settings.AwayLooserResume:
				st.Paused, resumed = nil, true
			case settings.AwayLooserMerge:
				st.Mode = settings.ModeFull
			}
		}
		if st.Away != nil {
			// What it chose is undone: a pause or mode set later is a
			// person's own, never listed as away mode's.
			a := *st.Away
			a.Paused, a.HandOut = false, false
			st.Away = &a
		}
		st.UpdatedBy, st.UpdatedAt = who, now
	})
	if err != nil {
		s.awayFailErr(w, r, repo, s.pauseSaveErr(repo, "Nothing was changed: ", err))
		return
	}
	s.Log.Info("away", "repo", repo, "by", who, "change", "looser", "resumed", resumed)
	if resumed {
		s.Events.Add(eventResumedBy(repo, who, "away mode's pause undone"))
		s.afterResume(repo)
	}
	s.awayDone(w, r, repo)
}

// awayFailErr is awayFail for an error from pauseSaveErr.
func (s *Server) awayFailErr(w http.ResponseWriter, r *http.Request, repo string, err error) {
	var pe *pauseErr
	if errors.As(err, &pe) {
		s.awayFail(w, r, repo, pe.msg, pe.code)
		return
	}
	s.awayFail(w, r, repo, err.Error(), http.StatusInternalServerError)
}

// awayRoutes registers away mode's page posts.
func (s *Server) awayRoutes(mux *http.ServeMux) {
	mux.Handle("POST /r/{owner}/{name}/away", s.ui(s.awaySave))
	mux.Handle("POST /r/{owner}/{name}/away/end", s.ui(s.awayEnd))
	mux.Handle("POST /r/{owner}/{name}/away/use", s.ui(s.awayUse))
}

// awayStartedDetail is an AwayStarted event's Detail: when away mode ends
// (RFC 3339, UTC) and what it holds back.
func awayStartedDetail(until time.Time, c settings.AwayChoices) string {
	d := "until " + until.UTC().Format(time.RFC3339)
	if c.PauseNewWork {
		d += "; pauses new work"
	}
	if c.OnlyPeopleMerge {
		d += "; only people merge"
	}
	return d
}

// addAudit records one person action in the audit log (trust design,
// section 6), after it succeeded. who is the signed-in login or
// pagePauseBy's words; detail never holds a secret or outside text.
func (s *Server) addAudit(repo, kind, who, detail string) {
	if s.Events == nil {
		return
	}
	s.Events.Add(events.Event{At: s.now(), Repo: repo, Kind: kind, Agent: who, Detail: detail})
}

// awayStartedWords turns an AwayStarted Detail (awayStartedDetail) into
// words for What happened: "until Monday 30 November, 09:00 UTC (pauses new
// work)". A Detail it can't read is shown as it is.
func awayStartedWords(detail string) string {
	parts := strings.Split(detail, "; ")
	when, ok := strings.CutPrefix(parts[0], "until ")
	if !ok {
		return detail
	}
	t, err := time.Parse(time.RFC3339, when)
	if err != nil {
		return detail
	}
	out := "until " + t.UTC().Format("Monday 2 January, 15:04 MST")
	if len(parts) > 1 {
		out += " (" + strings.Join(parts[1:], ", ") + ")"
	}
	return out
}
