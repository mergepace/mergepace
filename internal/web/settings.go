package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/mergepace/mergepace/internal/access"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/web/merging"
)

type settingsLimits struct {
	MaxLabel, MaxAgents, MinClaim, MaxClaim, MaxInstructions, MaxDailyStarts int
	MinHours, MaxHours                                                       float64
}

// canEdit reports whether the person may change repo's settings: its admins
// when people sign in with GitHub; whoever runs the server otherwise. It is
// for showing pages (the answer may be a few minutes old); changes use
// mayEdit.
func (s *Server) canEdit(ctx context.Context, r *http.Request, repo string) bool {
	// Every settings page asks this before it reads the settings, so the
	// page shown right after a save reads them fresh here.
	s.freshAfterSave(r, repo)
	ok, _ := s.editAccess(ctx, r, repo, false)
	return ok
}

// freshAfterSave reads repo's saved settings from the database again for
// the page shown right after a save (a GET whose address carries saved=):
// the save may have been made a moment ago on another server copy, whose
// change this copy would otherwise take in only at its next check, and
// the page would show the old values (#1520). A row that can't be read
// leaves memory as it is (settings.Store.ReadFresh), so the page is never
// looser than what was saved.
func (s *Server) freshAfterSave(r *http.Request, repo string) {
	if s.Settings == nil || r == nil || r.Method != http.MethodGet || r.URL.Query().Get("saved") == "" || !s.settingsReady() {
		return
	}
	s.Settings.ReadFresh(repo)
}

// mayEdit is canEdit for making a change: GitHub is asked again rather than
// trusting an older answer. When GitHub can't answer, problem says so and
// the change is refused.
func (s *Server) mayEdit(ctx context.Context, r *http.Request, repo string) (ok bool, problem string) {
	ok, err := s.editAccess(ctx, r, repo, true)
	if err != nil {
		return false, accessProblem(err)
	}
	return ok, ""
}

// accessProblem is what a person is told when the access check for a change
// failed: when they were refused too often lately, that and when to try
// again; otherwise accessCheckFailed. Either way the change is refused.
func accessProblem(err error) string {
	if msg, ok := refusedTooOftenMsg(err); ok {
		return msg
	}
	return accessCheckFailed
}

func (s *Server) editAccess(ctx context.Context, r *http.Request, repo string, fresh bool) (bool, error) {
	if s.Auth == nil {
		return true, nil
	}
	u := s.Auth.Current(r)
	if u == nil || s.App == nil {
		return false, nil
	}
	who := access.Who{Login: u.Login, AccountID: u.ID}
	check := s.accessCheck().Shown
	if fresh {
		check = s.accessCheck().Can
	}
	if keptHost(ctx) && !fresh {
		// A page drawn from kept state (#5658): only the answers kept.
		check = (access.Checker{Roles: keptRoles{s}}).Shown
	}
	ok, why := check(ctx, who, access.EditSettings, access.Repo(repo))
	if why.Reason == access.NotAnswered {
		if !errors.Is(why.Err, errNoKeptRole) { // not asked: nothing went wrong
			s.Log.Warn("settings: access check", "repo", repo, "err", why.Err)
		}
		return false, why.Err
	}
	return ok, nil
}

// The "saved" values that say which Rules form was just saved, so its
// notice shows on that form.
const (
	savedRules    = "rules"    // the merge rules
	savedSettings = "settings" // how work is handed out
	savedAll      = "all"      // both, with the Rules page's one Save
)

// settingsMoved leads the old Settings page to Rules.
func (s *Server) settingsMoved(w http.ResponseWriter, r *http.Request) {
	s.moveToRules(w, r, savedSettings)
}

// mergeMoved leads the old Merge rules page to Rules.
func (s *Server) mergeMoved(w http.ResponseWriter, r *http.Request) {
	s.moveToRules(w, r, savedRules)
}

// moveToRules redirects an old settings address to the Rules tab, keeping
// saved, cleared, required and pr. The old "saved=1" becomes savedAs, so
// the notice shows on the form that was saved.
func (s *Server) moveToRules(w http.ResponseWriter, r *http.Request, savedAs string) {
	repo, ok := s.pathRepo(w, r)
	if !ok {
		return
	}
	in, out := r.URL.Query(), url.Values{}
	for _, k := range []string{"saved", "cleared", "required", "pr"} {
		if v := in.Get(k); v != "" {
			out.Set(k, v)
		}
	}
	if out.Get("saved") == "1" {
		out.Set("saved", savedAs)
	}
	to := repoPath(repo) + "/rules"
	if len(out) > 0 {
		to += "?" + out.Encode()
	}
	http.Redirect(w, r, to, http.StatusFound)
}

// No reloads (#2971): the Rules page's saves (Save, Use it, Use the
// defaults, Resume merging) swap the page's body (rulesBodyID), not the
// whole page: a save changes the versions its forms send (rule lines,
// hand-out, levels), so the forms come back with it. The handlers still
// answer as without script (a redirect when saved, a status and the page
// when refused); rulesBodyWriter turns that answer into the body alone.
const rulesBodyID = "rules-body"

// rulesBodyWriter answers an htmx save that targets the Rules body: a
// refusal (4xx, 5xx) keeps its page but gets 200, as htmx drops any other
// answer and the problem is said inside the body; a redirect to the Rules
// page becomes that page's body, read now (so it says "Saved." and the
// new values); the page stays where the person is, and app.js shows what was
// saved on screen. A plain-text error (a form too large) keeps its status.
type rulesBodyWriter struct {
	http.ResponseWriter
	s     *Server
	r     *http.Request
	moved bool
}

func (w *rulesBodyWriter) WriteHeader(code int) {
	if w.moved {
		return
	}
	switch {
	case code >= 300 && code < 400 && w.Header().Get("Location") != "":
		loc, err := url.Parse(w.Header().Get("Location"))
		onMerging := w.r.Header.Get("HX-Target") == mergingBodyID
		if err == nil && (!onMerging && strings.HasSuffix(loc.Path, merging.Page) || strings.Contains(loc.Path, "/pr/")) {
			// Said on another page now: it opens whole, never inside this one.
			w.Header().Del("Location")
			w.Header().Set("HX-Redirect", loc.String())
			w.moved = true
			w.ResponseWriter.WriteHeader(http.StatusOK)
			return
		}
		if err == nil && onMerging && strings.HasSuffix(loc.Path, merging.Page) {
			w.Header().Del("Location")
			w.moved = true
			next := w.r.Clone(w.r.Context())
			next.Method, next.Body, next.ContentLength = http.MethodGet, http.NoBody, 0
			next.Form, next.PostForm = nil, nil
			next.URL = &url.URL{Path: loc.Path, RawQuery: loc.RawQuery}
			next.RequestURI = next.URL.RequestURI()
			drawMerging(w.s, w.ResponseWriter, next, w.r.PathValue("owner")+"/"+w.r.PathValue("name"), http.StatusOK)
			return
		}
	case code == http.StatusOK && w.Header().Get("Content-Type") == "",
		code >= 400 && !strings.HasPrefix(w.Header().Get("Content-Type"), "text/plain"):
		// Not sent: the body that follows (renderHX) sets its headers
		// first (no-store among them) and answers 200.
		return
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *rulesBodyWriter) Write(b []byte) (int, error) {
	if w.moved {
		return len(b), nil
	}
	return w.ResponseWriter.Write(b)
}

// mergingBodyID is Merging's body, which its own buttons swap likewise.
const mergingBodyID = "merging"

// hxRulesBody wraps w when r is an htmx save targeting the Rules body, or
// Merging's.
func (s *Server) hxRulesBody(w http.ResponseWriter, r *http.Request) http.ResponseWriter {
	if isHX(r) && r.Header.Get("HX-Target") == mergingBodyID {
		return &rulesBodyWriter{ResponseWriter: w, s: s, r: r}
	}
	return w
}

// saveSettings is POST /r/<owner>/<name>/settings: Work's "Hand it out first"
// and its Remove (settings_handout.go). Anything else posted here came from
// the old Rules page, which is gone (oldrules.go): it saves nothing.
func (s *Server) saveSettings(w http.ResponseWriter, r *http.Request) {
	if s.Settings == nil {
		http.NotFound(w, r)
		return
	}
	repo, ok := s.pathRepo(w, r)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, formTooLarge, http.StatusRequestEntityTooLarge)
		return
	}
	if action := r.PostFormValue("action"); (action == firstAdd || action == firstRemove) && !fromOldRules(r) {
		s.saveFirst(w, r, repo, action)
		return
	}
	movedOn(w, r, mergingPath(repo))
}

// saveErrCode is the status of a refused save: 503 with Retry-After when
// the repository's ID couldn't be read just then (nothing to fix: try
// again, as the start budget's API answers), else 422 (a setting to fix).
func saveErrCode(w http.ResponseWriter, err error) int {
	var held *heldSaveError
	if errors.As(err, &held) {
		if held.code == http.StatusServiceUnavailable {
			w.Header().Set("Retry-After", "60")
		}
		return held.code
	}
	if errors.Is(err, settings.ErrRepoIDUnknown) {
		w.Header().Set("Retry-After", "60")
		return http.StatusServiceUnavailable
	}
	return http.StatusUnprocessableEntity
}

// questionLooser is the "Looser:" line for saving next over cur, when it
// changes the question label in force (renaming it, or clearing it back
// to the server's): issues with the old label would be handed out (launch
// design, "The question label"). next is the whole row that will be saved
// (with the plan label and other labels as they will be), so the label is
// checked against those. It is empty when next doesn't change the label
// in force, or when the question label itself won't save
// (settings.Settings.QuestionLabelProblem says why then); the rest of the
// row never hides it.
func (s *Server) questionLooser(cur, next settings.Settings) []string {
	if next.QuestionLabelProblem(cur, s.Settings.Base) != nil {
		return nil
	}
	was := cur.Apply(s.Settings.Base).Tasks.QuestionLabel
	return questionLooserLines(was, next.Clean().Apply(s.Settings.Base).Tasks.QuestionLabel)
}

// questionLooserLines is the "Looser:" line for the question label going
// from was to now, or nil when it stays (ignoring case, as labels do).
func questionLooserLines(was, now string) []string {
	if strings.EqualFold(was, now) {
		return nil
	}
	return []string{fmt.Sprintf("Looser: the question label was %q, now %q; issues with the %q label would be handed out to agents.", was, now, was)}
}

// looserKey is what "Use it" sends back to confirm exactly lines.
func looserKey(lines []string) string { return strings.Join(lines, "\n") }

// postedConfirm is the form's confirm value as looserKey writes it: a
// browser may send the hidden field's line breaks as "\r\n".
func postedConfirm(r *http.Request) string {
	return strings.ReplaceAll(r.PostFormValue("confirm"), "\r\n", "\n")
}

// formTooLarge answers a form post over its size limit.
const formTooLarge = "The form is too large. Reload the page and try again."

func (s *Server) settingsReady() bool { return s.SettingsReady == nil || s.SettingsReady() }

// afterSettings makes the router use new settings at once.
func (s *Server) afterSettings(repo string) {
	s.dropRules(repo)    // the Rules page shows them: no kept build may outlive a save (#4200)
	s.setupChanged(repo) // the Setup rows may show it (the label, who merges)
	if s.Router != nil {
		s.Router.Invalidate(repo)
	}
}

// settingsChecked is the settings in force for repo, for the repository
// with its current ID (Settings.Checked): own is true when they are its
// own saved ones. With settings.ErrReplaced they are the defaults (what is
// saved under the name was another repository's); with any other error
// they must not be used, nor the defaults: stop, and say err (fail closed).
// Without RepoIDs (no code host to read IDs from), the saved ones by name.
//
// Once this copy reads levels, the mode, Agent starts a day and Reviewers at
// once are the ones in force at levels: the saved row's copies stay as they
// were at the copy. Starting agents is paused when the row pauses it or the
// levels do (paused wins: pausing is never blocked). While levels can't be
// read, that is the error (nothing may be decided on the row's). Until this
// copy reads levels, it is the saved mode under the server file's mode: and
// its lock (fileMode).
func (s *Server) settingsChecked(ctx context.Context, repo string) (st settings.Settings, own bool, err error) {
	rid := s.readRepoID(ctx, repo)
	st, own, err = s.settingsAt(repo, rid)
	if settingsStop(err) {
		return st, own, err
	}
	if !s.levelsOn(ctx) {
		if m := fileMode(s.Config, st.Mode); m != st.ModeNow() {
			st.Mode = m
		}
		return st, own, err
	}
	lv, lerr := s.readLevels(ctx, repo, rid)
	if lerr != nil {
		return settings.Settings{}, false, lerr
	}
	if lv != nil {
		if m, ok := lv.eff.Get(levels.Mode).Value.(string); ok && m != st.ModeNow() {
			st.Mode = m
		}
		st = startsInForce(st, lv.eff)
	}
	return st, own, err
}

// startsInForce is st, a repository's saved settings, with Agent starts a
// day, Reviewers at once and Starting agents paused as in force at levels
// (eff): the levels' start budget and reviewers where they set them (else
// the server's: 0, as Settings reads it), and paused when the row or the
// levels pause starts.
func startsInForce(st settings.Settings, eff levels.Effective) settings.Settings {
	st.DailyStarts, st.ReviewParallel = 0, 0
	if r := eff.Get(levels.StartBudget); r.Set {
		st.DailyStarts, _ = r.Value.(int)
	}
	if r := eff.Get(levels.ReviewParallel); r.Set {
		st.ReviewParallel, _ = r.Value.(int)
	}
	if on, _ := eff.Get(levels.StartsPaused).Value.(bool); on {
		st.StartsPaused = true
	}
	return st
}
