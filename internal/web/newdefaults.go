package web

// Settings that became on by default (defaults design, section 3; #1916):
// a feature on only because nobody set it writes nothing in a repository
// before its people were told. The first time it would write there,
// Mergepace saves a notice line for it (NewDefaultsStore) and writes
// nothing; Needs you shows the notice to the people who may change the
// repository's settings, with a Turn off for each line and one Keep them
// on. The feature starts newdefaults.Wait after the line was saved, or at
// once on Keep them on. What can't be read or saved counts as not told:
// nothing is written (fail closed). The list and its words are in
// internal/newdefaults.

import (
	"context"
	"html/template"
	"net/http"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/newdefaults"
	"github.com/mergepace/mergepace/internal/settings"
)

// NewDefaultsStore keeps what each repository was told about the settings
// that became on by default (store.DB's methods of the same names).
type NewDefaultsStore interface {
	NewDefaultsTold(ctx context.Context, repo string) ([]newdefaults.Told, error)
	TellNewDefault(ctx context.Context, repo, setting string, at time.Time) (newdefaults.Told, error)
	AnswerNewDefaults(ctx context.Context, repo string, settings []string, answer string, at time.Time) (int, error)
}

// newDefaultsWait bounds one read or save of what a repository was told.
const newDefaultsWait = 2 * time.Second

// newDefaultsPath is the notice's buttons' route, under the repository's.
const newDefaultsPath = "/new-defaults"

// branchUpdatesTold reports whether Mergepace may update a branch in repo
// as far as being told goes: always when a person set branch_updates (here
// or in the server's file), else only once the repository was told
// (newDefaultReady). Callers have checked the setting is on and agents may
// take tasks there (branchUpdatesAllowed).
func (s *Server) branchUpdatesTold(ctx context.Context, repo string) bool {
	base := s.Config
	var st settings.Settings
	if s.Settings != nil {
		base, st = s.Settings.Base, s.Settings.For(repo)
	}
	if !st.Apply(base).BranchUpdatesDefault() {
		return true
	}
	return s.newDefaultReady(ctx, repo, newdefaults.BranchUpdates)
}

// branchUpdatesComing reports whether a branch update on by default in
// repo (cfg, the settings in force) will come, reading only what is saved:
// always when a person set it; with nothing told yet, the first update
// tells the repository and comes after the wait; not once the notice was
// answered off, nor while what was told can't be read (nothing is claimed).
func (s *Server) branchUpdatesComing(ctx context.Context, repo string, cfg config.Config) bool {
	if !cfg.BranchUpdatesDefault() {
		return true
	}
	if s.NewDefaults == nil {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, pageWait(newDefaultsWait))
	defer cancel()
	told, err := s.NewDefaults.NewDefaultsTold(ctx, repo)
	if err != nil {
		return false
	}
	t, ok := newdefaults.Find(told, newdefaults.BranchUpdates)
	return !ok || t.Answer == "" || t.Answer == newdefaults.AnswerKept
}

// newDefaultReady reports whether setting, on in repo only because nobody
// set it, may act now. The first time it is asked for a repository it
// saves the notice line, so the 24 hours count from then, and answers no.
// Where the repository's list of changes shows that a person turned it off
// last (an "off" saved as nothing, before "off" was always saved), the
// line is saved as answered off and it never acts.
func (s *Server) newDefaultReady(ctx context.Context, repo, setting string) bool {
	db, d, ok := s.NewDefaults, newdefaults.Def{}, false
	if d, ok = newdefaults.Lookup(setting); !ok || db == nil {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, newDefaultsWait)
	defer cancel()
	told, err := db.NewDefaultsTold(ctx, repo)
	if err != nil {
		s.Log.Warn("new defaults: couldn't read what the repository was told; nothing is written", "repo", repo, "err", err)
		return false
	}
	now := s.Now()
	if t, ok := newdefaults.Find(told, setting); ok {
		return newdefaults.Ready(t, true, now)
	}
	offBefore := newdefaults.TurnedOffIn(s.changeLines(repo), d)
	if _, err := db.TellNewDefault(ctx, repo, setting, now); err != nil {
		s.Log.Warn("new defaults: couldn't save the notice; nothing is written", "repo", repo, "setting", setting, "err", err)
		return false
	}
	if offBefore {
		if _, err := db.AnswerNewDefaults(ctx, repo, []string{setting}, newdefaults.AnswerOff, now); err != nil {
			s.Log.Warn("new defaults: couldn't save an earlier off", "repo", repo, "setting", setting, "err", err)
		}
		return false
	}
	s.Log.Info("new defaults: the repository is told before the first write", "repo", repo, "setting", setting)
	return false
}

// changeLines are repo's saved changes of settings, newest first, as their
// lines say them ("Name: was → now; …").
func (s *Server) changeLines(repo string) []string {
	if s.Events == nil {
		return nil
	}
	var out []string
	for _, e := range s.Events.KeptLonger(repo) { // newest first
		if e.Kind == events.SettingChanged {
			_, text := events.ParseSettingChanged(e.Detail)
			out = append(out, text)
		}
	}
	return out
}

// newDefaultsNeed is the notice in Needs you: what became on in the
// repository and nobody answered yet.
type newDefaultsNeed struct {
	Open []newdefaults.Told
	At   time.Time // when it was read
}

// newDefaultsNeedFor is repo's notice for a viewer who may change its
// settings; nil when there is none, or it can't be read.
func newDefaultsNeedFor(ctx context.Context, s *Server, r *http.Request, repo string) *newDefaultsNeed {
	if s.NewDefaults == nil {
		return nil
	}
	if ok, err := s.editAccess(ctx, r, repo, false); err != nil || !ok {
		return nil
	}
	c, cancel := context.WithTimeout(ctx, pageWait(newDefaultsWait))
	defer cancel()
	told, err := s.NewDefaults.NewDefaultsTold(c, repo)
	if err != nil {
		return nil
	}
	now := s.Now()
	if open := newdefaults.Open(told, now); len(open) > 0 {
		return &newDefaultsNeed{Open: open, At: now}
	}
	return nil
}

// newDefaultsRow is the notice as a Needs-you row: one Turn off for each
// line, and Keep them on.
func (d liveData) newDefaultsRow(n newDefaultsNeed) uiRow {
	nt := newdefaults.NoticeFor(d.Repo, n.Open, n.At)
	line := template.HTMLEscapeString(nt.Rest)
	if !nt.Starts.IsZero() {
		line = template.HTMLEscapeString(nt.Lead) + string(when(nt.Starts)) + line
	}
	r := uiRow{Title: nt.Title, LineHTML: template.HTML(line), Pill: &uiPill{Text: "Needs you", Tone: toneWarn},
		Action: d.needPost(nt.Keep, newDefaultsPath, "answer", newdefaults.AnswerKept)}
	r.Action.Primary = true
	for _, l := range nt.Lines {
		off := d.needPost("Turn off", newDefaultsPath, "answer", newdefaults.AnswerOff, "setting", l.Key)
		off.Beside, off.Aria = l.Line, "Turn off: "+l.Line
		r.Answers = append(r.Answers, off)
	}
	r.Details = []string{"Each can be turned off later too, in its own panel."}
	return r
}

// newDefaultsPress is POST /r/{owner}/{name}/new-defaults: Turn off (answer
// off, with setting) or Keep them on (answer kept) on the notice. Only a
// person on the pages who may change the repository's settings may press
// it. Turn off saves the setting off first, as its panel would; the answer
// is saved only after that worked, so a failed save leaves the notice open.
func newDefaultsPress(s *Server) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			http.Error(w, "Only a person on Mergepace's pages can answer this notice: access keys and the connector can't. Open the repository's Today page and answer it under Needs you.", http.StatusForbidden)
			return
		}
		repo, ok := s.pathRepo(w, r)
		if !ok {
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
		if err := r.ParseForm(); err != nil {
			s.liveFail(w, r, repo, formTooLarge, http.StatusRequestEntityTooLarge)
			return
		}
		if agentCall(r) {
			s.liveFail(w, r, repo, msgAgentsCantChangeSettings, http.StatusForbidden)
			return
		}
		switch may, problem := s.mayEdit(r.Context(), r, repo); {
		case problem != "":
			w.Header().Set("Retry-After", "60")
			s.liveFail(w, r, repo, problem, http.StatusServiceUnavailable)
			return
		case !may:
			s.liveFail(w, r, repo, "Only people who may change "+repo+"'s settings can answer this. Ask one of them.", http.StatusForbidden)
			return
		}
		if s.NewDefaults == nil || s.Settings == nil {
			s.liveFail(w, r, repo, "This server keeps no settings, so nothing changed. Whoever runs it connects a database.", http.StatusServiceUnavailable)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), pageWait(heldSaveWait))
		defer cancel()
		told, err := s.NewDefaults.NewDefaultsTold(ctx, repo)
		if err != nil {
			w.Header().Set("Retry-After", "60")
			s.liveFail(w, r, repo, "Couldn't read the notice just now. Nothing changed: try again in a minute.", http.StatusServiceUnavailable)
			return
		}
		open := newdefaults.Open(told, s.Now())
		answer, keys := r.PostFormValue("answer"), []string{}
		switch answer {
		case newdefaults.AnswerKept:
			for _, t := range open {
				keys = append(keys, t.Setting)
			}
		case newdefaults.AnswerOff:
			if key := strings.TrimSpace(r.PostFormValue("setting")); hasTold(open, key) {
				keys = []string{key}
			}
		}
		if len(keys) == 0 {
			s.liveFail(w, r, repo, "That no longer waits for an answer. Nothing changed: reload the page to see it as it is.", http.StatusConflict)
			return
		}
		if answer == newdefaults.AnswerOff {
			if !s.newDefaultOff(ctx, w, r, repo, keys[0]) {
				return
			}
		}
		if _, err := s.NewDefaults.AnswerNewDefaults(ctx, repo, keys, answer, s.Now()); err != nil {
			s.Log.Warn("new defaults: couldn't save the answer", "repo", repo, "err", err)
			w.Header().Set("Retry-After", "60")
			s.liveFail(w, r, repo, "Couldn't save your answer just now. Try again in a minute.", http.StatusServiceUnavailable)
			return
		}
		s.Log.Info("new defaults answered", "repo", repo, "answer", answer, "settings", keys, "by", s.user(r))
		if s.liveApply(w, r, repo, func(d *liveData) {
			if d.NewDefaults != nil {
				d.Waiting = max(d.Waiting-1, 0)
				d.NewDefaults = nil
			}
		}) {
			return
		}
		http.Redirect(w, r, repoPath(repo), http.StatusSeeOther)
	}
}

// hasTold reports whether open lists setting.
func hasTold(open []newdefaults.Told, setting string) bool {
	_, ok := newdefaults.Find(open, setting)
	return ok
}

// newDefaultOff saves setting off for repo, as its panel would, with its
// line in What changed here. It answers a failure on w and reports false.
func (s *Server) newDefaultOff(ctx context.Context, w http.ResponseWriter, r *http.Request, repo, setting string) bool {
	if setting != newdefaults.BranchUpdates {
		s.liveFail(w, r, repo, "Nothing changed: turn it off in its own panel.", http.StatusUnprocessableEntity)
		return false
	}
	_, _, err := s.updateHeld(ctx, s.heldByOf(r), repo, func(st *settings.Settings) {
		st.BranchUpdates = "off"
		st.UpdatedBy, st.UpdatedAt = s.user(r), s.Now().UTC()
	})
	if err != nil {
		code, msg, held := heldRefused(err, saveErrCode(w, err))
		if !held {
			msg = "Nothing was turned off: " + msg
		}
		s.liveFail(w, r, repo, msg, code)
		return false
	}
	return true
}
