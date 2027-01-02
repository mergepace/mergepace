package web

// "Pause everything" (trust design, section 4; launch design, "From 1 agent
// to 1,000 or more", step 9; #724): one switch per repository that stops
// merging, starting agents and handing out work. Anyone with write access
// may pause; only admins may resume or change "until"; a key never
// resumes. A key made for agents pauses for at most an hour (#1687). The pause is a repository setting (settings.Settings.Paused),
// so it survives a restart, and each change goes in the event log.

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/mcp"
	"github.com/mergepace/mergepace/internal/pauseall"
	"github.com/mergepace/mergepace/internal/quiethours"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/stats"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/web/ui"
)

// Event kinds of "Pause everything" (events.PausedEverything and the
// others say what each holds).
const (
	eventPaused     = events.PausedEverything
	eventResumed    = events.ResumedEverything
	eventPauseUntil = events.PauseUntilChanged
)

// WhyPaused is the Why code of next_task's and claim_task's answer while
// everything is paused.
const WhyPaused = "paused"

// pauseLoading is the answer while saved settings (where a pause is kept)
// are still loading: a pause Mergepace can't read yet counts as on.
const pauseLoading = "Saved settings are still loading, so Mergepace can't tell yet whether this repository is paused. Try again in a minute."

// pauseState remembers the expired pauses being ended, so each is ended
// (and recorded) once.
type pauseState struct {
	mu     sync.Mutex
	ending map[string]bool // lower-case repository → an expired pause is being cleared
}

// pauseOf is repo's pause in force now (nil when it isn't paused), and
// whether it could be read: while saved settings load, or while the
// repository's ID can't be checked (pauseChecked), it can't, and a caller
// then holds work as if paused (fail closed). A pause whose "until" came
// is ended here, once, in the background.
func (s *Server) pauseOf(repo string) (p *settings.Pause, known bool) {
	p, _, err := s.pauseChecked(repo)
	return p, err == nil
}

// errPauseLoading is pauseChecked's error while saved settings load.
var errPauseLoading = errors.New(pauseLoading)

// pauseChecked is pauseOf with the settings it was read from and, when
// the pause can't be read, why: errPauseLoading, or the repository's ID
// can't be checked (settingsStop: settings.ErrRepoIDUnknown or
// settings.ErrNoRepoID), so neither its saved settings nor the defaults
// may be used and everything holds (no work, nothing merged, starts
// paused). A replaced repository (settings.ErrReplaced) has the defaults:
// the old repository's pause isn't its own.
func (s *Server) pauseChecked(repo string) (p *settings.Pause, st settings.Settings, err error) {
	return pauseCheckedIn(context.Background(), s, repo)
}

// pauseCheckedIn is pauseChecked for a page or a panel, which waits for the
// repository's ID no longer than ctx: past that the pause can't be told. What
// holds work asks pauseChecked.
func pauseCheckedIn(ctx context.Context, s *Server, repo string) (p *settings.Pause, st settings.Settings, err error) {
	if s.Settings == nil {
		return nil, settings.Settings{}, nil
	}
	if !s.settingsReady() {
		return nil, settings.Settings{}, errPauseLoading
	}
	st, _, err = s.settingsChecked(ctx, repo)
	if settingsStop(err) {
		return nil, settings.Settings{}, err
	}
	if st.Paused == nil {
		return nil, st, nil
	}
	now := s.Now()
	if st.Paused.Ended(now) {
		s.endExpiredPause(repo, *st.Paused)
		return nil, st, nil
	}
	return st.PausedAt(now), st, nil
}

// endExpiredPause clears repo's pause p, whose "until" came, and records
// that it ended by itself. It changes nothing if the saved pause is
// another one by then (paused again since).
func (s *Server) endExpiredPause(repo string, p settings.Pause) {
	k := strings.ToLower(repo)
	s.pauses.mu.Lock()
	if s.pauses.ending == nil {
		s.pauses.ending = map[string]bool{}
	}
	if s.pauses.ending[k] {
		s.pauses.mu.Unlock()
		return
	}
	s.pauses.ending[k] = true
	s.pauses.mu.Unlock()
	s.goBackground("pause ends", func() {
		defer func() {
			s.pauses.mu.Lock()
			delete(s.pauses.ending, k)
			s.pauses.mu.Unlock()
		}()
		before, after, err := s.Settings.Update(repo, func(st *settings.Settings) {
			if st.Paused != nil && st.Paused.Since.Equal(p.Since) && st.Paused.Until.Equal(p.Until) {
				st.Paused = nil
			}
		})
		if err != nil {
			// Still not in force (its until came); tried again on the next read.
			s.Log.Warn("pause: ending a pause whose time came", "repo", repo, "err", err)
			return
		}
		if before.Paused != nil && after.Paused == nil {
			s.Events.Add(eventResumedBy(repo, "", "until reached"))
			s.afterResume(repo)
		}
	})
}

// eventResumedBy is the event of a resume.
func eventResumedBy(repo, who, detail string) events.Event {
	return events.Event{Repo: repo, Kind: eventResumed, Agent: who, Detail: detail}
}

// pauseWords is a pause in plain words, for answers and the log:
// "Everything is paused in acme/app by octo since Mon Jan 2, 15:04 UTC,
// until Tue Jan 3, 09:00 UTC."
func pauseWords(repo string, p *settings.Pause) string {
	by := p.By
	if by == "" {
		by = "someone"
	}
	until := "until a person resumes it"
	if !p.Until.IsZero() {
		until = "until " + whenText(p.Until)
	}
	return fmt.Sprintf("Everything is paused in %s by %s since %s, %s.", repo, by, whenText(p.Since), until)
}

// StartsPausedWhy says why starting agents is paused for repo, in plain
// words, or "" when it isn't (StartsPaused): a pause that can't be read
// (settings loading, or the repository's ID can't be checked) comes
// first, then everything paused, then Watch only, then the older switch
// that pauses only starts. They are StartsHold's words, from the same one
// read; a caller that also needs the hold's code calls StartsHold.
func (s *Server) StartsPausedWhy(repo string) string {
	why, _ := s.StartsHold(repo)
	return why
}

// pausedResult is next_task's and claim_task's answer while repo is
// paused (or its pause can't be read: settings loading, or its ID can't
// be checked), or in Watch only (watchResult); ok false when work may be
// handed out.
func (s *Server) pausedResult(repo string) (res route.Result, ok bool) {
	p, st, err := s.pauseChecked(repo)
	return s.pausedResultFrom(repo, p, st, err)
}

// pausedResultFrom is pausedResult with repo's pause and settings already
// read (pauseChecked's p, st, err), so a caller that needs them again
// (handoutHeldBy) reads them once.
func (s *Server) pausedResultFrom(repo string, p *settings.Pause, st settings.Settings, err error) (res route.Result, ok bool) {
	switch {
	case errors.Is(err, errPauseLoading):
		return route.Result{Status: route.Wait, Reason: pauseLoading}, true
	case err != nil:
		return route.Result{Status: route.Wait, Reason: err.Error() + " Nothing is handed out until then: ask again in a few minutes."}, true
	case p == nil:
		m, known := s.modeFrom(st, err)
		return watchResultFor(repo, m, known)
	}
	return route.Result{Status: route.Wait, Why: WhyPaused,
		Reason: pauseWords(repo, p) + " Nothing is handed out, started or merged. Stop now: your claims are kept. Ask again after it's resumed."}, true
}

// pauseMerge turns ans into "don't merge" while its repository is paused
// (or its pause can't be read: settings loading, or its ID can't be
// checked): can_merge never says yes then. The merge rules check is left
// as it is, so people can still merge by hand (trust design, section 5:
// "Never lock people out"). Not paused, the mode may still hold it
// (modeMerge). It reports whether the pause held the answer (paused, or
// the pause can't be read), so the holds after it and the hand-outs agree
// with its words without reading the pause again.
func (s *Server) pauseMerge(ans *mergeAnswer) (paused bool) {
	p, _, err := s.pauseChecked(ans.Repo)
	if err == nil && p == nil {
		s.modeMerge(ans)
		return false
	}
	why, needs := pauseLoading, "An admin resumes it on the repository's Today page."
	switch {
	case p != nil:
		why = pauseWords(ans.Repo, p) + " Nothing merges until it's resumed."
	case !errors.Is(err, errPauseLoading):
		why, needs = err.Error()+" Nothing merges until then.", "Ask again in a few minutes."
	}
	ans.wasAllowed = ans.wasAllowed || ans.Allowed
	ans.Allowed, ans.MergeWith, ans.WaitsForCI = false, "", false
	ans.Why, ans.Needs = why, needs
	return true
}

// mergesPaused says whether Mergepace's own merges wait in repo: paused,
// or a pause that can't be read (settings loading, or its ID can't be
// checked).
func (s *Server) mergesPaused(repo string) bool {
	p, known := s.pauseOf(repo)
	return !known || p != nil
}

// afterPause is what follows any change of a pause: cached merge
// decisions, saved-settings dependents and the dispatcher hear of it.
func (s *Server) afterPause(repo string) {
	s.forgetMerge(repo)
	s.afterSettings(repo)
	s.Launch.kick(repo)
}

// pauseErr is a refused pause change in words.
type pauseErr struct {
	code int
	msg  string
}

func (e *pauseErr) Error() string { return e.msg }

// pauseAsk is a change that waits for a yes: the question is msg, Button says
// what the yes does, and Fields are what the button sends (the same form,
// with was naming the pause it is about now, or none). A change from a page
// that knew another pause than the one in force is asked, never made.
type pauseAsk struct {
	pauseErr
	Button string
	Fields url.Values
	// Ended: the pause the form was opened with ended. Otherwise Cur is the
	// pause in force that the form didn't know. Until is the end asked for.
	Ended bool
	Cur   settings.Pause
	Until time.Time
}

// pauseEnded is the answer to a change of a pause that has ended.
func pauseEnded(until time.Time) *pauseAsk {
	a := &pauseAsk{Ended: true, Until: until}
	a.fill(quiethours.Clock{}, nil)
	return a
}

// pauseAlready is the question when another pause than the form's is in force.
func pauseAlready(cur *settings.Pause, until time.Time) *pauseAsk {
	a := &pauseAsk{Cur: *cur, Until: until}
	a.fill(quiethours.Clock{}, nil)
	return a
}

// fill words the question on clock c and sets what its button sends: send
// are the form's own fields (tz), kept so the yes is read in the same zone.
func (a *pauseAsk) fill(c quiethours.Clock, send url.Values) {
	a.code = http.StatusConflict
	a.Fields = url.Values{"until": {untilNone}}
	for _, k := range []string{"tz"} {
		if v := send.Get(k); v != "" {
			a.Fields.Set(k, v)
		}
	}
	if !a.Until.IsZero() {
		a.Fields.Set("until", untilDate)
		a.Fields.Set("date", a.Until.In(zoneOf(c)).Format(datetimeLocal))
	}
	if a.Ended {
		a.msg, a.Button = "Nothing was changed: the pause already ended. Pause again?", "Pause again"
		a.Fields.Set("was", "")
		return
	}
	by := cmp.Or(a.Cur.By, "someone")
	cur := "until someone resumes"
	if !a.Cur.Until.IsZero() {
		cur = "until " + onClock(c, a.Cur.Until)
	}
	a.msg = fmt.Sprintf("Already paused %s by %s. Pause until someone resumes instead?", cur, by)
	a.Button = "Pause until someone resumes"
	if !a.Until.IsZero() {
		a.msg = fmt.Sprintf("Already paused %s by %s. End it at %s instead?", cur, by, onClock(c, a.Until))
		a.Button = "End it at " + onClock(c, a.Until)
	}
	a.Fields.Set("was", pauseWas(&a.Cur))
}

// pauseFrom is the pause a page form was opened with (pausePage): Given says
// the form named one; Since is its start, zero when it was opened with none.
// A change through the API or the connector gives none (zero pauseFrom).
type pauseFrom struct {
	Given bool
	Since time.Time
	// Stamp, when set, is the "since" of a pause this change makes: Pause
	// all gives every repository of one press the same one (pauseall.Stamp),
	// so Resume all finds them again.
	Stamp time.Time
}

// pauseWas is a pause's start as a form carries it, "" for none.
func pauseWas(p *settings.Pause) string {
	if p == nil {
		return ""
	}
	return strconv.FormatInt(p.Since.UnixMilli(), 10)
}

// readWas is pauseWas read back: a form that names no pause gives zero.
// ok false: the field can't be read, and nothing is changed.
func readWas(v string) (from pauseFrom, ok bool) {
	if v == "" {
		return pauseFrom{Given: true}, true
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil || n <= 0 {
		return pauseFrom{}, false
	}
	return pauseFrom{Given: true, Since: time.UnixMilli(n)}, true
}

// sameStart says whether the pause in force is the one the form was opened with.
func (f pauseFrom) sameStart(p *settings.Pause) bool {
	return !f.Since.IsZero() && p.Since.UnixMilli() == f.Since.UnixMilli()
}

// Who may change a pause.
const (
	// mayPauseBriefly: a key made for agents (a start or worker key,
	// #1687): pause for at most agentPauseFor, and never change a pause in
	// force, so a prompt-injected agent can't hold a repository for long.
	mayPauseBriefly = 0
	mayPause        = 1 // write access: pause, or pause again with the same "until"
	mayResume       = 2 // admin: also resume and change "until"
)

// agentPauseFor is the longest a pause made with a key made for agents
// lasts: no "until", or a later one, ends it then.
const agentPauseFor = time.Hour

// agentPauseNote says why an agent key's pause ends by itself.
const agentPauseNote = "pauses made by an agent's key end by themselves within an hour"

// setPause pauses repo by who until until (zero: until a person
// resumes). access is mayPauseBriefly, mayPause or mayResume. Pausing a
// paused repository again changes nothing, unless until differs: changing
// it needs mayResume. With mayPauseBriefly, until is at most
// agentPauseFor away (none or a later one becomes that), and a pause in
// force is left as it is. It reports whether anything changed.
//
// A page form passes from, which pause it was opened with: changing a pause that ended saves nothing, and ending
// or moving one another person made, which the form didn't know, asks first
// (pauseAsk). Without from.Given nothing is asked: the API's and the
// connector's answers stay as they were.
func (s *Server) setPause(repo, who string, until time.Time, access int, forms ...pauseFrom) (bool, error) {
	var from pauseFrom
	if len(forms) > 0 {
		from = forms[0]
	}
	if s.Settings == nil {
		return false, &pauseErr{http.StatusServiceUnavailable, "This server keeps no repository settings, so it can't pause. Whoever runs it sets up the database."}
	}
	if !s.settingsReady() {
		return false, &pauseErr{http.StatusServiceUnavailable, "Settings are still loading. Try again in 1 minute."}
	}
	now := s.Now().UTC()
	if access < mayPause {
		if !until.IsZero() && !until.UTC().Truncate(time.Minute).After(now) {
			return false, &pauseErr{http.StatusUnprocessableEntity, "Pick an \"until\" in the future, or leave it out: " + agentPauseNote + "."}
		}
		if most := now.Add(agentPauseFor); until.IsZero() || until.After(most) {
			until = most
		}
	}
	if !until.IsZero() {
		until = until.UTC().Truncate(time.Minute)
		if !until.After(now) {
			return false, &pauseErr{http.StatusUnprocessableEntity, "Pick an \"until\" in the future, or none to pause until someone resumes."}
		}
		if until.Sub(now) > settings.MaxPauseFor {
			return false, &pauseErr{http.StatusUnprocessableEntity, fmt.Sprintf("Pick an \"until\" within %d days, or none to pause until someone resumes.", int(settings.MaxPauseFor.Hours()/24))}
		}
	}
	var refused error
	before, after, err := s.Settings.Update(repo, func(st *settings.Settings) {
		was := st.Paused
		cur := st.PausedAt(now)
		switch {
		case cur == nil && !from.Since.IsZero():
			refused = pauseEnded(until)
		case cur == nil:
			since := now
			if !from.Stamp.IsZero() {
				since = from.Stamp
			}
			st.Paused = &settings.Pause{By: who, Since: since, Until: until}
		case cur.Until.Equal(until):
			// Already paused so: nothing to change.
		case access < mayPause:
			// An agent's key leaves a pause in force as it is: it never
			// ends it sooner nor makes it last longer.
		case access < mayResume:
			refused = &pauseErr{http.StatusForbidden, pauseWords(repo, cur) + " Only an admin can change until when it ends, on the repository's Today page."}
		case from.Given && !from.sameStart(cur):
			refused = pauseAlready(cur, until)
		default:
			p := *cur
			p.Until = until
			st.Paused = &p
		}
		if !samePause(was, st.Paused) {
			st.UpdatedBy, st.UpdatedAt = who, now
		}
	})
	if refused != nil {
		return false, refused
	}
	if err != nil {
		return false, s.pauseSaveErr(repo, "Nothing was paused: ", err)
	}
	if samePause(before.Paused, after.Paused) {
		return false, nil
	}
	detail := ""
	if !until.IsZero() {
		detail = "until " + until.Format(time.RFC3339)
	}
	kind := eventPaused
	if before.PausedAt(now) != nil {
		kind = eventPauseUntil
		if detail == "" {
			detail = "until a person resumes"
		}
	}
	s.Events.Add(events.Event{Repo: repo, Kind: kind, Agent: who, Detail: detail})
	s.Log.Info("pause", "repo", repo, "by", who, "change", kind, "detail", detail)
	s.afterPause(repo)
	return true, nil
}

// resume ends repo's pause (who needs admin access: the caller checks).
// Resuming a repository that isn't paused changes nothing.
func (s *Server) resume(repo, who string) (bool, error) {
	if s.Settings == nil {
		return false, nil
	}
	if !s.settingsReady() {
		return false, &pauseErr{http.StatusServiceUnavailable, "Settings are still loading. Try again in 1 minute."}
	}
	now := s.Now().UTC()
	before, after, err := s.Settings.Update(repo, func(st *settings.Settings) {
		if st.Paused != nil {
			st.Paused = nil
			st.UpdatedBy, st.UpdatedAt = who, now
		}
	})
	if err != nil {
		return false, s.pauseSaveErr(repo, "Nothing was resumed: ", err)
	}
	if before.Paused == nil || after.Paused != nil {
		return false, nil
	}
	if before.PausedAt(now) != nil {
		s.Events.Add(eventResumedBy(repo, who, ""))
		s.Log.Info("pause", "repo", repo, "by", who, "change", eventResumed)
	}
	s.afterResume(repo)
	return true, nil
}

// afterResume is afterPause for a resume: the repository's open pull
// requests are checked again too, so those that went green while paused
// merge now rather than at the next event or sweep.
func (s *Server) afterResume(repo string) {
	s.afterPause(repo)
	s.queueRepoChecks(repo)
}

// pauseSaveErr is a refused save of a pause change: what was refused,
// then why (writePauseErr's cases). A repository with no saved settings
// fails on the server's defaults, so the answer says to fix those.
func (s *Server) pauseSaveErr(repo, what string, err error) error {
	switch {
	case errors.Is(err, settings.ErrRepoIDUnknown):
		return &pauseErr{http.StatusServiceUnavailable, what + err.Error()}
	case errors.Is(err, settings.ErrFull):
		return &pauseErr{http.StatusUnprocessableEntity, what + err.Error()}
	}
	if !s.savedOwn(context.Background(), repo) {
		return &pauseErr{http.StatusUnprocessableEntity, what + pauseDefaultsBroken + err.Error()}
	}
	return &pauseErr{http.StatusUnprocessableEntity, what + "the repository's saved settings need fixing first. " + err.Error()}
}

// savedOwn says whether repo has saved settings of its own, for the
// repository with its current ID (settingsChecked): a refused save is
// about those, not the server's defaults. Settings saved under the name
// before IDs were kept count (a save is what records the ID); a replaced
// repository's don't.
func (s *Server) savedOwn(ctx context.Context, repo string) bool {
	_, own, err := s.settingsChecked(ctx, repo)
	return own || errors.Is(err, settings.ErrNoRepoID)
}

// samePause reports whether a and b are the same pause (both nil, or the
// same fields).
func samePause(a, b *settings.Pause) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.By == b.By && a.Since.Equal(b.Since) && a.Until.Equal(b.Until)
}

// pauseUntilText is a pause event's Detail in words: " until Mon Jan 2,
// 09:00 UTC", " until someone resumes", or "" when it can't be read.
func pauseUntilText(detail string) string {
	v, ok := strings.CutPrefix(detail, "until ")
	switch {
	case detail == "", v == "a person resumes":
		return " until someone resumes"
	case !ok:
		return ""
	}
	t, err := time.Parse(time.RFC3339, v)
	if err != nil {
		return ""
	}
	return " until " + whenText(t)
}

// ---- Until -------------------------------------------------------------

// The "until" choices on the Overview.
const (
	untilNone     = ""        // until a person resumes
	untilHour     = "1h"      // an hour from now
	untilTonight  = "tonight" // 22:00 today, not offered once it has passed
	untilMorning  = "morning" // 09:00 tomorrow
	untilDate     = "date"    // the date and time picked
	maxTZOffset   = 14 * 60   // minutes east of UTC, the most any zone is
	tonightHour   = 22
	morningHour   = 9
	datetimeLocal = "2006-01-02T15:04"
)

// pickedZone is the time zone the "until" on r was picked in: the one the
// browser named (clockOf), which the choices were written in, or else tz
// (minutes east of UTC, filled in by the page's script; UTC without it).
// ok false: tz can't be read.
func pickedZone(r *http.Request, tz string) (zone *time.Location, ok bool) {
	if zone := clockOf(r, time.Time{}).Zone; zone != time.UTC {
		return zone, true
	}
	if tz == "" {
		return time.UTC, true
	}
	n, err := strconv.Atoi(tz)
	if err != nil || n < -maxTZOffset || n > maxTZOffset {
		return nil, false
	}
	return time.FixedZone("", n*60), true
}

// untilFrom works out the "until" picked on the Overview: choice, with
// date (a datetime-local value) for untilDate, in the viewer's time zone.
// ok false: the choice can't be read, or is tonight and tonight has passed.
func untilFrom(choice, date string, zone *time.Location, now time.Time) (until time.Time, ok bool) {
	local := now.In(zone)
	at := func(day time.Time, hour int) time.Time {
		return time.Date(day.Year(), day.Month(), day.Day(), hour, 0, 0, 0, zone)
	}
	switch choice {
	case untilNone:
		return time.Time{}, true
	case untilHour:
		return now.Add(time.Hour), true
	case untilTonight:
		t := at(local, tonightHour)
		return t, t.After(now) // never tomorrow's without saying so (#1575)
	case untilMorning:
		// Before 9:00 it is this morning's, never a day later (#1787).
		if local.Hour() < morningHour {
			return at(local, morningHour), true
		}
		return at(local.AddDate(0, 0, 1), morningHour), true
	case untilDate:
		t, err := time.ParseInLocation(datetimeLocal, strings.TrimSpace(date), zone)
		if err != nil {
			return time.Time{}, false
		}
		return t, true
	}
	return time.Time{}, false
}

// ---- Pages ---------------------------------------------------------------

// pauseBanner is the banner on every page of a paused repository, and
// Today's control that opens the panel Pause.
type pauseBanner struct {
	Repo string
	// On: paused now. By, Since and Until (zero: until a person resumes)
	// say how. CanResume: the viewer may resume or change "until" (admin).
	On           bool
	By           string
	Since, Until time.Time
	CanResume    bool
	// Form: not paused, and the viewer may pause (write access): the
	// Overview shows "Pause".
	Form bool
	// Problem is why a change from the page didn't happen, said inside the
	// block (an htmx answer is swapped in only when it is a 200).
	Problem string
	// Today: the banner is Today's paused card (who, until, what waits),
	// not the other tabs' one line. Counted says Ready (pull requests that
	// could merge) and Tasks (tasks ready) were read, from the live cards
	// already kept: Resume lists them as "Looser:".
	Today, Counted bool
	Ready, Tasks   int
	// Swap sends the block beside a panel, for the page behind it.
	Swap bool
	// Clock is the viewer's, which the choices of Ends are written in.
	Clock quiethours.Clock
	// Ask is the question a change asked (Problem is its words), with its yes.
	Ask *pauseAsk
}

// Was is the pause the block's forms were drawn for: what they send back as was.
func (b pauseBanner) Was() string {
	if !b.On {
		return ""
	}
	return strconv.FormatInt(b.Since.UnixMilli(), 10)
}

// Ends are the ends "Change when it ends" offers, starting at the one set.
func (b pauseBanner) Ends() ui.Choices {
	c := pauseUntils(b.Clock)
	for i := range c.Items {
		c.Items[i].On = c.Items[i].Value == untilNone && b.Until.IsZero() || c.Items[i].Value == untilDate && !b.Until.IsZero()
	}
	return c
}

// EndAt is the end that is set as the form's date field holds it, "" for none.
func (b pauseBanner) EndAt() string {
	if b.Until.IsZero() {
		return ""
	}
	return b.Until.In(zoneOf(b.Clock)).Format(datetimeLocal)
}

func zoneOf(c quiethours.Clock) *time.Location { return cmp.Or(c.Zone, time.UTC) }

// pauseUntils are the ends of a pause to pick on the clock c, each with the
// day and time it means, in this order: until a person resumes, an hour,
// the morning (this one before 9:00, else tomorrow's), a day to pick, and
// last 22:00 today while it is ahead.
func pauseUntils(c quiethours.Clock) ui.Choices {
	morning := "Until tomorrow morning"
	if zoneOf(c).String() != "" && c.At.In(zoneOf(c)).Hour() < morningHour {
		morning = "Until this morning"
	}
	out := ui.Choices{Name: "until", Label: "Until", Items: []ui.Choice{{Value: untilNone, Title: "Until I resume", On: true}}}
	add := func(o ui.Choice) {
		if t, ok := untilFrom(o.Value, "", zoneOf(c), c.At); ok {
			o.Line = onClock(c, t)
			out.Items = append(out.Items, o)
		}
	}
	add(ui.Choice{Value: untilHour, Title: "For an hour"})
	add(ui.Choice{Value: untilMorning, Title: morning})
	out.Items = append(out.Items, ui.Choice{Value: untilDate, Title: "Until a day I pick"})
	add(ui.Choice{Value: untilTonight, Title: "Until 22:00 today"})
	return out
}

// onClock is t on the clock c: "Tue Dec 29, 09:00", with " UTC" while no
// browser has named a zone.
func onClock(c quiethours.Clock, t time.Time) string {
	if zoneOf(c).String() == "UTC" {
		return whenText(t)
	}
	return t.In(c.Zone).Format("Mon Jan 2, 15:04")
}

// pauseEnd is when p ends, on the clock c.
func pauseEnd(c quiethours.Clock, p *settings.Pause) string {
	if p.Until.IsZero() {
		return "until someone resumes"
	}
	return "until " + onClock(c, p.Until)
}

// pauseChanged says in the answer to a press that the pause is not what it
// was, so the parts of the page that speak of it ask again at once (app.js).
func pauseChanged(w http.ResponseWriter) { w.Header().Set("HX-Trigger", "mp:paused") }

// pausePanel is Pause's panel: until when, or Resume while it is on. Both
// post to the addresses below, which ask again who may.
func pausePanel(ctx context.Context, s *Server, r *http.Request, sp panelSpot, p *ui.Panel) {
	at, _, err := pauseCheckedIn(ctx, s, sp.repo)
	switch {
	case err != nil:
		p.Problem = "Mergepace can't tell just now if it is paused. Try again in a minute."
	case at.On(s.Now()):
		p.Row.Value, p.Now = "Paused", "Paused "+pauseEnd(clockOf(r, s.Now()), at)
		if !s.canEdit(ctx, r, sp.repo) {
			p.Locked = "Only the repository's admins can resume it. Ask one of them."
			return
		}
		p.Cost = resumeWords(s.pauseBannerFor(r, sp.repo, true))
		p.Save = &ui.Action{Label: "Resume", Post: sp.base + "/resume", Fields: []ui.Field{{Name: panelField, Value: sp.base + "/panel/" + p.ID}}}
		pauseAskMain(r, sp, p)
	default:
		p.Row.Value = "Running"
		if may, _, problem := s.pageAccess(ctx, r, sp.repo, false); !may {
			p.Locked = cmp.Or(problem, "Only people with write access to "+sp.repo+" can pause it. Ask someone who has it.")
			return
		}
		p.About = "" // the form says what stops
		p.Body = drawn(s, p, "repo", "pausefields", map[string]any{"Repo": sp.repo, "Until": pauseUntils(clockOf(r, s.Now())), "Was": ""})
		pauseAskMain(r, sp, p)
	}
}

// resumeWords says what starts again on Resume, with the counts when they
// were read (b.Counted), in plain words.
func resumeWords(b *pauseBanner) string {
	if b != nil && b.Counted {
		return "Merging and starting agents come back: " + plural(b.Ready, "pull request", "pull requests") + " can merge, and agents can start on " + plural(b.Tasks, "ready task", "ready tasks") + "."
	}
	return "Merging and starting agents come back."
}

// pauseAskKey carries the question a press of the panel asked (pauseAskFail)
// to the panel that is drawn again.
type pauseAskKey struct{}

// pauseAskMain puts the yes of a question a press asked first in the panel,
// as its filled button.
func pauseAskMain(r *http.Request, sp panelSpot, p *ui.Panel) {
	a, ok := r.Context().Value(pauseAskKey{}).(*pauseAsk)
	if !ok {
		return
	}
	fields := []ui.Field{{Name: panelField, Value: sp.base + "/panel/" + p.ID}}
	for _, k := range slices.Sorted(maps.Keys(a.Fields)) {
		fields = append(fields, ui.Field{Name: k, Value: a.Fields.Get(k)})
	}
	p.Main = &ui.Action{Label: a.Button, Post: sp.base + "/pause", Fields: fields}
}

// pauseBannerFor is what repo's pages show about its pause for r's
// viewer: the banner while paused, and on the Overview (form) the
// control "Pause"; nil when there's nothing to show. Pages use
// access answers a few minutes old; the change itself asks again. The
// pause is read as pauseShown reads it, never waiting on the code host.
func (s *Server) pauseBannerFor(r *http.Request, repo string, form bool) *pauseBanner {
	if s.Settings == nil {
		return nil
	}
	if p := s.pauseShown(r.Context(), repo); p != nil {
		b := &pauseBanner{Repo: repo, On: true, By: p.By, Since: p.Since, Until: p.Until,
			CanResume: s.canEdit(r.Context(), r, repo), Today: form, Clock: clockOf(r, s.Now())}
		if form && s.Router != nil {
			if res, has, _, _ := s.livePeek(repo); has && !res.unreadable {
				b.Counted, b.Tasks = true, res.d.Ready
				for _, o := range res.d.Over.Pulls {
					if o.Phase == stats.PhaseReady {
						b.Ready++
					}
				}
			}
		}
		return b
	}
	if !form {
		return nil
	}
	if may, _, _ := s.pageAccess(r.Context(), r, repo, false); !may {
		return nil
	}
	return &pauseBanner{Repo: repo, Form: true}
}

// pauseShown is repo's pause in force for its pages' banner (nil when it
// isn't paused, or can't be told yet). It reads the repository's ID only
// as kept in memory (keptIDsOnly), so a page never waits on a slow code
// host (#3350): with the kept ID, the pause saved for that repository
// (none for a replaced one); while no ID is kept, or the saved row has
// none yet, the pause saved under the name, and the next page load reads
// it by ID again. Only the banner reads it so: merging, handing out and
// starting read it fresh (pauseChecked) and hold while it can't be read.
// A pause whose "until" came isn't shown; pauseChecked ends it.
func (s *Server) pauseShown(ctx context.Context, repo string) *settings.Pause {
	st, ok := s.settingsShown(ctx, repo)
	if !ok {
		return nil
	}
	return st.PausedAt(s.Now())
}

// settingsShown is repo's saved settings for what its pages show, read as
// pauseShown reads them (never waiting on the code host); ok false when
// they can't be told yet.
func (s *Server) settingsShown(ctx context.Context, repo string) (st settings.Settings, ok bool) {
	if s.Settings == nil || !s.settingsReady() {
		return settings.Settings{}, false
	}
	st, _, err := s.settingsAt(repo, s.readRepoID(keptIDsOnly(ctx), repo))
	if settingsUnknown(err) {
		st, _ = s.Settings.Get(repo)
	} else if settingsStop(err) {
		return settings.Settings{}, false
	}
	return st, true
}

// pageAccess is the viewer's access for a pause change on the pages:
// write access may pause (admin is canEdit). Without sign-in, whoever may
// open the pages may (as for "CI is fixed"). who is the login, "" without
// sign-in; problem says why when the check failed.
func (s *Server) pageAccess(ctx context.Context, r *http.Request, repo string, fresh bool) (ok bool, who, problem string) {
	if s.Auth == nil {
		return true, "", ""
	}
	u := s.Auth.Current(r)
	if u == nil || s.App == nil {
		return false, "", ""
	}
	perm, err := s.permission(ctx, u.Login, u.ID, repo, fresh)
	if err != nil {
		if !errors.Is(err, errNoKeptRole) { // not asked: nothing went wrong
			s.Log.Warn("pause: access check", "repo", repo, "err", err)
		}
		return false, u.Login, accessProblem(err)
	}
	return perm == "admin" || perm == "maintain" || perm == "write", u.Login, ""
}

// pagePauseBy is who a page change names: the login, or "someone on the
// pages" without sign-in.
func pagePauseBy(login string) string {
	if login == "" {
		return "someone on the pages"
	}
	return login
}

// pausePage is POST /r/{owner}/{name}/pause: "Pause everything" on the
// Overview (write access, asked fresh), with the "until" picked. On an
// already paused repository it changes "until" (admin).
func (s *Server) pausePage(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "" {
		http.Error(w, "Pause from the repository's Today page. An access key pauses with POST /api/v1/pause.", http.StatusForbidden)
		return
	}
	repo, ok := s.pathRepo(w, r)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	if err := r.ParseForm(); err != nil {
		s.pauseFail(w, r, repo, formTooLarge, http.StatusRequestEntityTooLarge)
		return
	}
	may, login, problem := s.pageAccess(r.Context(), r, repo, true)
	switch {
	case problem != "":
		s.pauseFail(w, r, repo, problem, http.StatusServiceUnavailable)
		return
	case !may:
		s.pauseFail(w, r, repo, "Only people with write access to "+repo+" can pause it. Ask someone who has it.", http.StatusForbidden)
		return
	}
	from, ok := readWas(r.PostFormValue("was"))
	if !ok {
		s.pauseFail(w, r, repo, "Reload the page and pick again: this form is out of date.", http.StatusUnprocessableEntity)
		return
	}
	var until time.Time
	zone, ok := pickedZone(r, r.PostFormValue("tz"))
	if ok {
		until, ok = untilFrom(r.PostFormValue("until"), r.PostFormValue("date"), zone, s.Now())
	}
	if !ok && r.PostFormValue("until") == untilTonight && zone != nil {
		s.pauseFail(w, r, repo, "It is past 22:00, so that time has passed. Pick another time.", http.StatusUnprocessableEntity)
		return
	}
	if !ok {
		msg := "Pick when the pause ends from the list, or a date and time. Go back and try again."
		if isHX(r) {
			// The answer shows inside the block: there is no page to go back to.
			msg = "Pick when the pause ends from the list, or a date and time. Then try again."
		}
		s.pauseFail(w, r, repo, msg, http.StatusUnprocessableEntity)
		return
	}
	if !until.IsZero() && !until.UTC().Truncate(time.Minute).After(s.Now()) {
		s.pauseFail(w, r, repo, "Pick a time in the future.", http.StatusUnprocessableEntity)
		return
	}
	// Changing "until" of a pause in force needs an admin: setPause
	// refuses it otherwise, also when GitHub can't say.
	access := mayPause
	if admin, _ := s.mayEdit(r.Context(), r, repo); admin {
		access = mayResume
	}
	if _, err := s.setPause(repo, pagePauseBy(login), until, access, from); err != nil {
		var ask *pauseAsk
		if errors.As(err, &ask) {
			ask.fill(clockOf(r, s.Now()), r.PostForm)
			pauseAskFail(s, w, r, repo, ask)
			return
		}
		s.pauseFailErr(w, r, repo, err)
		return
	}
	pauseChanged(w)
	if s.pauseHX(w, r, repo, "") {
		return
	}
	http.Redirect(w, r, repoPath(repo), http.StatusSeeOther)
}

// Headers a press in a panel answers a question with (panelAnswers): what the
// yes button sends and says. They never reach the browser.
const (
	pauseAskFields = "X-Pause-Ask"
	pauseAskButton = "X-Pause-Ask-Button"
)

// pauseAskFail answers a change that needs a yes: the question, with the button
// that says yes, in the pause block for an htmx post, in the panel that asked,
// and as plain text without script.
func pauseAskFail(s *Server, w http.ResponseWriter, r *http.Request, repo string, a *pauseAsk) {
	switch {
	case pressedInPanel(r):
		w.Header().Set(pauseAskFields, a.Fields.Encode())
		w.Header().Set(pauseAskButton, a.Button)
	case isHX(r):
		pauseHXAsk(s, w, r, repo, a)
		return
	}
	http.Error(w, a.msg+" Go back, then pick again.", a.code)
}

// pauseHXAsk is pauseHX with the question a change asks.
func pauseHXAsk(s *Server, w http.ResponseWriter, r *http.Request, repo string, a *pauseAsk) {
	b := s.pauseBannerFor(r, repo, fromOverview(r, repo))
	if b == nil {
		b = &pauseBanner{Repo: repo}
	}
	b.Problem, b.Ask = a.msg, a
	s.renderHX(w, r, "repo", "pauseblock", b)
}

// resumePage is POST /r/{owner}/{name}/resume: "Resume" on the banner
// (admins, asked fresh).
func (s *Server) resumePage(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "" {
		http.Error(w, "Only a person can resume, not an access key. An admin presses Resume on the repository's Today page.", http.StatusForbidden)
		return
	}
	repo, ok := s.pathRepo(w, r)
	if !ok {
		return
	}
	admin, problem := s.mayEdit(r.Context(), r, repo)
	switch {
	case problem != "":
		s.pauseFail(w, r, repo, problem, http.StatusServiceUnavailable)
		return
	case !admin:
		s.pauseFail(w, r, repo, "Only the repository's admins can resume "+repo+". Ask one of them.", http.StatusForbidden)
		return
	}
	if _, err := s.resume(repo, pagePauseBy(s.user(r))); err != nil {
		s.pauseFailErr(w, r, repo, err)
		return
	}
	pauseChanged(w)
	if s.pauseHX(w, r, repo, "") {
		return
	}
	http.Redirect(w, r, repoPath(repo), http.StatusSeeOther)
}

// resumeStartsPage is POST /r/{owner}/{name}/resume-starts: "Resume
// starts" beside the "Starting agents is paused" note on Rules (admins,
// asked fresh: anyone else, or an access check that fails, is refused).
// It ends the older starts-only pause, as POST
// /api/v1/launchers/resume-all does.
func (s *Server) resumeStartsPage(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "" {
		http.Error(w, "Resume starts from the repository's Agents page. An access key resumes with POST /api/v1/launchers/resume-all.", http.StatusForbidden)
		return
	}
	repo, ok := s.pathRepo(w, r)
	if !ok {
		return
	}
	admin, problem := s.mayEdit(r.Context(), r, repo)
	switch {
	case problem != "":
		http.Error(w, problem, http.StatusServiceUnavailable)
		return
	case !admin:
		http.Error(w, "Only the repository's admins can resume starts for "+repo+". Ask one of them.", http.StatusForbidden)
		return
	case s.Settings == nil:
		http.Error(w, "Starts can't be resumed: this server keeps no settings. Ask whoever runs the server to set up the database.", http.StatusServiceUnavailable)
		return
	case !s.settingsReady():
		w.Header().Set("Retry-After", "60")
		http.Error(w, "Settings are still loading. Try again in 1 minute.", http.StatusServiceUnavailable)
		return
	}
	if _, err := s.setStartsPaused(repo, pagePauseBy(s.user(r)), false); err != nil {
		var held *heldSaveError
		if errors.As(err, &held) {
			// Refused at levels: paused above, or they can't be read.
			writePagePauseErr(w, &pauseErr{held.code, "Starts weren't resumed: " + held.msg})
			return
		}
		writePagePauseErr(w, s.pauseSaveErr(repo, "Starts weren't resumed: ", err))
		return
	}
	http.Redirect(w, r, repoPath(repo)+"/agents?open=z_nostart", http.StatusSeeOther)
}

// pauseHX answers an htmx post of the pause or resume forms with the
// header's pause block only (templates/repohead.html "pauseblock"), as the
// page would show it now, with problem said inside it when there is one.
// The "Pause" form belongs to the Overview only: it is shown when the post
// came from there (HX-Current-URL). It reports false, writing nothing, for
// any other request: the caller answers as without script.
func (s *Server) pauseHX(w http.ResponseWriter, r *http.Request, repo, problem string) bool {
	if !isHX(r) {
		return false
	}
	b := s.pauseBannerFor(r, repo, fromOverview(r, repo))
	if b == nil {
		b = &pauseBanner{Repo: repo}
	}
	b.Problem = problem
	return s.renderHX(w, r, "repo", "pauseblock", b)
}

// fromOverview says whether an htmx request was sent from repo's Today: at
// its own address, or the repository's, which opens it.
func fromOverview(r *http.Request, repo string) bool {
	u, err := url.Parse(r.Header.Get("HX-Current-URL"))
	if err != nil {
		return false
	}
	at := strings.TrimSuffix(u.Path, "/")
	return strings.EqualFold(at, todayPath(repo)) || strings.EqualFold(at, repoPath(repo))
}

// pauseFail refuses a page change: as text with its status without script,
// and inside the pause block for an htmx post (pauseHX).
func (s *Server) pauseFail(w http.ResponseWriter, r *http.Request, repo, msg string, code int) {
	if s.pauseHX(w, r, repo, msg) {
		return
	}
	http.Error(w, msg, code)
}

// pauseFailErr is pauseFail for an error from setPause or resume.
func (s *Server) pauseFailErr(w http.ResponseWriter, r *http.Request, repo string, err error) {
	var pe *pauseErr
	if errors.As(err, &pe) {
		s.pauseFail(w, r, repo, pe.msg, pe.code)
		return
	}
	s.pauseFail(w, r, repo, err.Error(), http.StatusInternalServerError)
}

// writePagePauseErr answers a refused page change.
func writePagePauseErr(w http.ResponseWriter, err error) {
	var pe *pauseErr
	if errors.As(err, &pe) {
		http.Error(w, pe.msg, pe.code)
		return
	}
	http.Error(w, err.Error(), http.StatusInternalServerError)
}

// ---- API and connector -----------------------------------------------------

// pauseView is the API's and connector's answer about a pause.
type pauseView struct {
	Repo   string `json:"repo"`
	Paused bool   `json:"paused"`
	// Held: nothing merges, starts or is handed out now, paused or not
	// (the pause can't be read: everything holds as if paused).
	Held  bool       `json:"held"`
	By    string     `json:"by,omitempty"`
	Since *time.Time `json:"since,omitempty"`
	Until *time.Time `json:"until,omitempty"`
	Text  string     `json:"text"`
}

// pauseViewOf is repo's pause now, for an answer.
func (s *Server) pauseViewOf(repo string) pauseView {
	v := pauseView{Repo: repo, Text: "Not paused: work is handed out, agents start and merges go on as the rules say."}
	p, _, err := s.pauseChecked(repo)
	if err != nil {
		// Not readable: everything holds as if paused (pauseChecked).
		v.Held, v.Text = true, err.Error()+" Nothing merges, starts or is handed out until then."
	}
	if p != nil {
		since := p.Since
		v.Paused, v.Held, v.By, v.Since, v.Text = true, true, p.By, &since, pauseWords(repo, p)+" Nothing merges, starts or is handed out."
		if !p.Until.IsZero() {
			until := p.Until
			v.Until = &until
		}
	}
	return v
}

// parseUntil reads an API "until": empty, or an RFC 3339 time.
func parseUntil(v string) (time.Time, error) {
	if strings.TrimSpace(v) == "" {
		return time.Time{}, nil
	}
	t, err := time.Parse(time.RFC3339, strings.TrimSpace(v))
	if err != nil {
		return time.Time{}, errors.New(`"until" must be a time like 2026-11-09T09:00:00Z, or left out to pause until someone resumes.`)
	}
	return t, nil
}

// apiPause is POST /api/v1/pause with {"repo": "owner/name", "until":
// "<RFC 3339>"} ("until" optional): pause everything in the repository.
// Any key that may use the repository may pause (keys are made by people
// with write access); a key made for agents only for at most an hour
// (#1687); only the server-wide access key may change "until" of a pause
// in force.
func (s *Server) apiPause(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Repo  string `json:"repo"`
		Until string `json:"until"`
	}
	if !decodePauseReq(w, r, &req) {
		return
	}
	if !validRepo(req.Repo) {
		writeErr(w, http.StatusUnprocessableEntity, `"repo" must be owner/name, for example acme/app.`)
		return
	}
	if !inScope(w, r, req.Repo) {
		return
	}
	until, err := parseUntil(req.Until)
	if err != nil {
		writeErr(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	who, access := apiPauseBy(r)
	changed, err := s.setPause(req.Repo, who, until, access)
	if err != nil {
		writeAPIPauseErr(w, err)
		return
	}
	v := s.pauseViewOf(req.Repo)
	if changed && access < mayPause && v.Paused && v.Until != nil {
		v.Text = fmt.Sprintf("Paused until %s: %s. Nothing merges, starts or is handed out in %s until then, unless an admin resumes it sooner.", whenText(*v.Until), agentPauseNote, req.Repo)
	}
	writeJSON(w, http.StatusOK, v)
}

// apiResume is POST /api/v1/resume with {"repo": "owner/name"}: only the
// server-wide access key (whoever runs the server) may; keys never resume.
func (s *Server) apiResume(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Repo string `json:"repo"`
	}
	if !decodePauseReq(w, r, &req) {
		return
	}
	if !validRepo(req.Repo) {
		writeErr(w, http.StatusUnprocessableEntity, `"repo" must be owner/name, for example acme/app.`)
		return
	}
	if _, access := apiPauseBy(r); access < mayResume {
		writeErr(w, http.StatusForbidden, "Only a person can resume, not an access key. An admin presses Resume on the repository's Today page.")
		return
	}
	if _, err := s.resume(req.Repo, launcherBy); err != nil {
		writeAPIPauseErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, s.pauseViewOf(req.Repo))
}

// apiPauseBy is who an API pause names, and what it may do: the shared
// token is whoever runs the server (it may resume); a key is its maker's
// (it may only pause); a key made for agents (start or worker key) may
// only pause briefly (#1687).
func apiPauseBy(r *http.Request) (string, int) {
	c, key := keyClaims(r)
	if !key && scope(r) == "" {
		return launcherBy, mayResume
	}
	access := mayPause
	if key && (c.Kind == agenttoken.KindStart || c.Kind == agenttoken.KindWorker) {
		access = mayPauseBriefly
	}
	if by := keyOwner(r); by != "" {
		return by + " (access key)", access
	}
	return "an access key", access
}

// decodePauseReq reads a small JSON body into v.
func decodePauseReq(w http.ResponseWriter, r *http.Request, v any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	if err := json.NewDecoder(r.Body).Decode(v); err != nil {
		writeErr(w, http.StatusBadRequest, `Send a JSON body: {"repo": "owner/name"}.`)
		return false
	}
	return true
}

// writeAPIPauseErr answers a refused API change.
func writeAPIPauseErr(w http.ResponseWriter, err error) {
	var pe *pauseErr
	if errors.As(err, &pe) {
		writeErr(w, pe.code, pe.msg)
		return
	}
	writeErr(w, http.StatusInternalServerError, "Couldn't change the pause. Nothing changed. Try again in 1 minute.")
}

// mcpPause is the connector's pause_everything: the person needs write
// access to the repository (pickRepo checks). repo is required: a pause
// stops everything, so it never falls back to the repository used last.
// It never resumes: an admin does that on the Overview.
func (s *Server) mcpPause(ctx context.Context, args json.RawMessage) (any, error) {
	var a struct{ Repo, Until string }
	if err := decode(args, &a); err != nil {
		return nil, err
	}
	if strings.TrimSpace(a.Repo) == "" {
		return nil, &mcp.UserError{Msg: "Say which repository to pause: repo as owner/name, e.g. acme/app (my_repos lists yours)."}
	}
	repo, err := s.pickRepo(ctx, a.Repo, "", true)
	if err != nil {
		return nil, err
	}
	until, err := parseUntil(a.Until)
	if err != nil {
		return nil, &mcp.UserError{Msg: err.Error()}
	}
	if _, err := s.setPause(repo, mcpUser(ctx).Login, until, mayPause); err != nil {
		var pe *pauseErr
		if errors.As(err, &pe) {
			return nil, &mcp.UserError{Msg: pe.msg}
		}
		return nil, err
	}
	return s.pauseViewOf(repo), nil
}

// ---- Starting agents paused at levels (#3673) -------------------------------
//
// The pause of starts in force is the saved row's (the repository's own
// switch, which pausing writes whatever is locked above: pausing is never
// blocked) or any level's (levels.StartsPaused: paused wins at every
// level). settingsChecked gives it to every reader of the pause; resuming
// takes the repository's own pause off its level too, and a pause from a
// level above can only be resumed there.

// startsPausedAbove names the level above repo that pauses its starts
// ("organization acme"), or "" when none does, the saved row pauses them
// itself, or this copy doesn't read levels: for the hold's words only, so
// a read that fails gives "" (the pause itself is read by pauseChecked,
// which fails closed).
func (s *Server) startsPausedAbove(repo string) string {
	if s.Settings == nil {
		return ""
	}
	if row, ok := s.Settings.Get(repo); ok && row.StartsPaused {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), pageWait(levelsReadWait))
	defer cancel()
	if !s.levelsOn(ctx) {
		return ""
	}
	lv, err := s.readLevels(ctx, repo, s.readRepoID(ctx, repo))
	if err != nil || lv == nil {
		return ""
	}
	r := lv.eff.Get(levels.StartsPaused)
	if on, _ := r.Value.(bool); !on || r.From.Kind == levels.Repo {
		return ""
	}
	return heldPlace(r.From)
}

// resumeAtLevels is resuming starts for repo at its levels, before the
// saved row's switch is turned off: the repository's own pause at its level
// (a copied one, levels.Copy) is removed, in who's name. It refuses
// (nothing changed) while a level above pauses starts (paused wins: only
// that level can resume them), while the repository's settings are still
// being moved to levels, and, once this copy reads levels, while they can't
// be read or resolved. Until this copy reads levels, decisions read the
// row alone: a level that can't be read or written then doesn't stop the
// resume. cleared reports whether the level had a pause of its own.
func (s *Server) resumeAtLevels(repo, who string) (cleared bool, err error) {
	db := s.levelsStore()
	if db == nil {
		return false, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), pageWait(heldSaveWait))
	defer cancel()
	on := s.levelsOn(ctx)
	r, err := s.levelsRepo(ctx, repo, s.readRepoID(ctx, repo))
	var chain store.StoredChain
	if err == nil {
		chain, err = db.ReadChain(ctx, r)
	}
	if err != nil {
		if !on {
			return false, nil
		}
		s.Log.Warn("levels: couldn't read the repository's settings, so starts aren't resumed", "repo", repo, "err", err)
		return false, heldUnreadable
	}
	trial := chain.Chain()
	var own levels.Entry
	if trial.Repo != nil {
		own = trial.Repo.Settings[levels.StartsPaused]
		lvl := *trial.Repo
		lvl.Settings = maps.Clone(lvl.Settings)
		delete(lvl.Settings, levels.StartsPaused)
		trial.Repo = &lvl
	}
	server, _ := s.serverLevel()
	eff, rerr := levels.Resolve(trial, server)
	switch {
	case rerr != nil && on:
		return false, &heldSaveError{http.StatusServiceUnavailable, "the settings above this repository can't be used just now (" + rerr.Error() + ")", false}
	case rerr == nil && on:
		if res := eff.Get(levels.StartsPaused); res.Value == true {
			return false, &heldSaveError{http.StatusConflict, fmt.Sprintf("starting agents is paused for every repository in %s, so it can't be resumed here. %s",
				heldPlace(res.From), resumeAbove(res.From)), true}
		}
	}
	if !own.IsSet() {
		return false, nil
	}
	moving, merr := s.levelsMoving(ctx, repo)
	switch {
	case merr != nil && on:
		return false, heldUnreadable
	case moving && on:
		return false, errStillMoving
	case merr != nil || moving:
		return false, nil
	}
	change := store.Change{Setting: levels.StartsPaused, Op: store.UseParent, Version: chain.Repo.Version(levels.StartsPaused),
		Summary: "Starting agents paused: resumed for this repository."}
	if _, err := heldSave(ctx, db, r, chain.Repo.Level.Ref, heldBy{login: who}, []store.Change{change}); err != nil {
		if !on {
			s.Log.Warn("levels: couldn't take the repository's own pause off its level; the saved row is resumed", "repo", repo, "err", err)
			return false, nil
		}
		return false, heldSaveErr(s, repo, err)
	}
	s.LevelsChanged()
	return true, nil
}

// resumeAbove says who can resume starts paused at r.
func resumeAbove(r levels.Ref) string {
	switch r.Kind {
	case levels.Server:
		return "Whoever runs the server can resume them in its settings."
	case levels.Org:
		return "A workspace admin can resume them on the workspace's page."
	}
	return "A workspace admin can resume them on the workspace's page."
}

// "Pause all" and "Resume all" on Home (#1814): the repository's own Pause,
// pressed once for every repository the person may pause. Each one is paused
// by setPause as if the person had done it there, with its own line in its
// history. The walk is internal/pauseall's. Every pause of one press carries
// the same "since" (pauseall.Stamp), so Resume all ends those and no others.

const (
	pauseAllPath  = "/pause-all"
	resumeAllPath = "/resume-all"
)

// pauseAllView is the page Pause all: the ends to pick, which repositories it
// pauses and which it leaves out, Resume all while a press's pauses are on,
// and what the last press did.
type pauseAllView struct {
	Until   ui.Choices
	Pauses  []string // the repositories this person may pause
	LeftOut []string // the others, named
	// Resumable are the repositories of the person's latest press that are
	// still paused (Resume all ends them, for those they may resume).
	Resumable []string
	// Result is what the last press did, in plain words, one line each.
	Result  []string
	Problem string
}

// registerPauseAll adds the routes of Pause all.
func registerPauseAll(s *Server, mux *http.ServeMux) {
	mux.Handle("GET "+pauseAllPath, s.ui(func(w http.ResponseWriter, r *http.Request) { pauseAllPage(s, w, r) }))
	mux.Handle("POST "+pauseAllPath, s.ui(func(w http.ResponseWriter, r *http.Request) { pauseAllPress(s, w, r) }))
	mux.Handle("POST "+resumeAllPath, s.ui(func(w http.ResponseWriter, r *http.Request) { resumeAllPress(s, w, r) }))
}

// pauseAllRepos is the repositories Home lists for this person, read as Home
// reads them (never waiting on the code host).
func pauseAllRepos(s *Server, r *http.Request) []string {
	return slices.Clone(s.repoListOf(r, true).repos)
}

// pauseAllView is the page as it is now. Access is read as pages read it
// (a few minutes old); each press asks again.
func pauseAllViewOf(s *Server, r *http.Request) *pauseAllView {
	ctx := r.Context()
	v := &pauseAllView{Until: pauseUntils(clockOf(r, s.Now()))}
	by := pagePauseBy(s.user(r))
	var marks []pauseall.Mark
	for _, repo := range pauseAllRepos(s, r) {
		if may, _, _ := s.pageAccess(ctx, r, repo, false); may {
			v.Pauses = append(v.Pauses, repo)
		} else {
			v.LeftOut = append(v.LeftOut, repo)
		}
		if p := s.pauseShown(ctx, repo); p != nil {
			marks = append(marks, pauseall.Mark{Repo: repo, By: p.By, Since: p.Since})
		}
	}
	v.Resumable = pauseall.Group(marks, by)
	return v
}

func pauseAllRender(s *Server, w http.ResponseWriter, r *http.Request, v *pauseAllView, code int) {
	if code != 0 {
		w.WriteHeader(code)
	}
	s.render(w, "home", "layout.html", pageData{Title: "Pause all", PauseAll: v})
}

// pauseAllGate refuses what an access key or a missing sign-in does: only a
// person pauses all.
func pauseAllGate(s *Server, w http.ResponseWriter, r *http.Request) bool {
	if r.Header.Get("Authorization") != "" {
		http.Error(w, "Pause all is for people on the pages. An access key pauses one repository with POST /api/v1/pause.", http.StatusForbidden)
		return false
	}
	return true
}

func pauseAllPage(s *Server, w http.ResponseWriter, r *http.Request) {
	if pauseAllGate(s, w, r) {
		pauseAllRender(s, w, r, pauseAllViewOf(s, r), 0)
	}
}

// pauseAllPress is POST /pause-all.
func pauseAllPress(s *Server, w http.ResponseWriter, r *http.Request) {
	if !pauseAllGate(s, w, r) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, formTooLarge, http.StatusRequestEntityTooLarge)
		return
	}
	fail := func(msg string, code int) {
		v := pauseAllViewOf(s, r)
		v.Problem = msg
		pauseAllRender(s, w, r, v, code)
	}
	var until time.Time
	zone, ok := pickedZone(r, r.PostFormValue("tz"))
	if ok {
		until, ok = untilFrom(r.PostFormValue("until"), r.PostFormValue("date"), zone, s.Now())
	}
	switch {
	case !ok && r.PostFormValue("until") == untilTonight && zone != nil:
		fail("It is past 22:00, so that time has passed. Pick another time.", http.StatusUnprocessableEntity)
		return
	case !ok:
		fail("Pick when the pause ends from the list, or a date and time. Then try again.", http.StatusUnprocessableEntity)
		return
	case !until.IsZero() && !until.UTC().Truncate(time.Minute).After(s.Now()):
		fail("Pick a time in the future.", http.StatusUnprocessableEntity)
		return
	}
	stamp := pauseall.Stamp(s.Now())
	var left []string
	var mine []string
	for _, repo := range pauseAllRepos(s, r) {
		if may, _, _ := s.pageAccess(r.Context(), r, repo, false); may {
			mine = append(mine, repo)
		} else {
			left = append(left, repo)
		}
	}
	out := pauseall.Walk(r.Context(), mine, pauseall.Limit, func(ctx context.Context, repo string) (bool, error) {
		// Asked fresh, repository by repository, as a press on its own page is.
		may, login, problem := s.pageAccess(ctx, r, repo, true)
		switch {
		case problem != "":
			return false, errors.New(problem)
		case !may:
			return false, errors.New("Only people with write access can pause it. Ask someone who has it.")
		}
		// Write access only (mayPause): a repository paused already keeps its
		// own end, so a refusal to change it counts as "already".
		changed, err := s.setPause(repo, pagePauseBy(login), until, mayPause, pauseFrom{Stamp: stamp})
		var pe *pauseErr
		if errors.As(err, &pe) && pe.code == http.StatusForbidden {
			return false, nil
		}
		return changed, err
	})
	v := pauseAllViewOf(s, r)
	v.Result = pauseAllWords("paused", "Paused", out, left)
	pauseChanged(w)
	pauseAllRender(s, w, r, v, 0)
}

// resumeAllPress is POST /resume-all: it ends the pauses of this person's
// latest Pause all that are still on, in the repositories they may resume.
func resumeAllPress(s *Server, w http.ResponseWriter, r *http.Request) {
	if !pauseAllGate(s, w, r) {
		return
	}
	who := pagePauseBy(s.user(r))
	var marks []pauseall.Mark
	for _, repo := range pauseAllRepos(s, r) {
		if p := s.pauseShown(r.Context(), repo); p != nil {
			marks = append(marks, pauseall.Mark{Repo: repo, By: p.By, Since: p.Since})
		}
	}
	group := pauseall.Group(marks, who)
	since := map[string]time.Time{}
	for _, m := range marks {
		since[m.Repo] = m.Since
	}
	out := pauseall.Walk(r.Context(), group, pauseall.Limit, func(ctx context.Context, repo string) (bool, error) {
		admin, problem := s.mayEdit(ctx, r, repo)
		switch {
		case problem != "":
			return false, errors.New(problem)
		case !admin:
			return false, errors.New("Only the repository's admins can resume it. Ask one of them.")
		}
		// Still the pause this press made? Someone may have paused again since.
		if p := s.pauseShown(ctx, repo); p == nil || !p.Since.Equal(since[repo]) || p.By != who {
			return false, nil
		}
		return s.resume(repo, who)
	})
	v := pauseAllViewOf(s, r)
	v.Result = pauseAllWords("resumed", "Resumed", out, nil)
	if len(group) == 0 {
		v.Result = []string{"Nothing to resume: no pause of yours from Pause all is on."}
	}
	pauseChanged(w)
	pauseAllRender(s, w, r, v, 0)
}

// pauseAllWords says what a press did: how many repositories changed, which
// were left as they were, which couldn't be changed and why, and which were
// left out (no access).
func pauseAllWords(done, Done string, out pauseall.Outcome, left []string) []string {
	lines := []string{fmt.Sprintf("%s %s.", Done, plural(len(out.Changed), "repository", "repositories"))}
	if n := len(out.Already); n > 0 {
		lines = append(lines, fmt.Sprintf("%s needed nothing: %s", plural(n, "repository", "repositories"), strings.Join(out.Already, ", ")+". A repository that was paused already keeps its own end."))
	}
	for _, repo := range out.Failed {
		lines = append(lines, fmt.Sprintf("%s couldn't be %s: %s", repo, done, out.Reasons[repo]))
	}
	if len(left) > 0 {
		lines = append(lines, "Left out, as you can't pause them: "+strings.Join(left, ", ")+".")
	}
	return lines
}
