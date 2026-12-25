package web

import (
	"context"
	"net/http"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/store"
)

// Rules › Rules for agents › "What agents know about your code"
// (docs/design/prompts/README.md, "What a person sees"): part 2 as start_info
// sends it, with one button, Turn off or Turn on. It reads only saved
// data (the kept file list, saved findings and saved settings): no code host
// call on the page's request path.

const (
	aboutCodeID       = "about-code"
	aboutCodeNoTree   = "Mergepace hasn't read this repository's file list yet. Agents work as usual until then."
	aboutCodeNothing  = "Mergepace has nothing true to say about this repository's code yet. Agents work as usual until then."
	aboutCodeOffText  = "Agents aren't told this."
	aboutCodeUnread   = "This setting can't be read just now, so agents aren't told this. Try again in a minute."
	aboutCodeValue    = "value"
	aboutCodeLevelOff = "Saved settings are off on this server, so this can't be changed here."
)

// aboutCodeView is the block: Text is what agents get (empty when they get
// none), Words says why when it is empty, Action is the one button (nil
// when the viewer can't press it or it is locked), Locked says who locked
// it and Looser asks first when turning it on.
type aboutCodeView struct {
	ID, Post, Text, Words, Locked, Problem, Saved string
	On                                            bool
	Action                                        *uiAction
	Looser                                        *uiLooser
}

// aboutCodeBlock reads the block for repo from what is saved. canEdit
// says the viewer is an admin of repo.
func (s *Server) aboutCodeBlock(ctx context.Context, repo string, canEdit bool) *aboutCodeView {
	v := &aboutCodeView{ID: aboutCodeID, Post: repoPath(repo) + "/rules/about-code"}
	if s.Router == nil {
		return nil
	}
	var lv *levelsRead
	var readErr error
	read := func() (*levelsRead, error) {
		if lv == nil && readErr == nil {
			lv, readErr = s.readLevels(ctx, repo, s.readRepoID(ctx, repo))
		}
		return lv, readErr
	}
	v.On = aboutCodeOn(s.Router, repo, s.Settings != nil, read)
	if _, err := read(); err != nil {
		v.Words = aboutCodeUnread
		return v
	}
	switch tree, ok := s.trees().Cached(repo); {
	case !v.On:
		v.Words = aboutCodeOffText
	case !ok:
		v.Words = aboutCodeNoTree
	default:
		v.Text = aboutCodeText(tree.Files, s.briefFindings(repo))
		if v.Text == "" {
			v.Words = aboutCodeNothing
		}
	}
	if lv != nil {
		if by := lv.eff.Get(levels.AboutCode).LockedBy; by != nil && by.Kind != levels.Repo {
			v.Locked = "Locked by " + heldPlace(*by) + ": " + heldUnlocker(*by)
			return v
		}
	}
	if canEdit && lv != nil {
		v.Action = aboutCodeButton(v.Post, v.On, "")
	}
	return v
}

// aboutCodeButton is the one button: Turn off when it is on, else Turn on.
// confirm carries the "Looser:" lines' key back.
func aboutCodeButton(post string, on bool, confirm string) *uiAction {
	to, label := config.AboutCodeOff, "Turn off"
	if !on {
		to, label = config.AboutCodeOn, "Turn on"
	}
	fields := []uiField{{Name: aboutCodeValue, Value: to}}
	if confirm != "" {
		fields = append(fields, uiField{Name: "confirm", Value: confirm})
	}
	return &uiAction{Label: label, Post: post, Fields: fields, Primary: !on, Target: "#" + aboutCodeID}
}

// saveAboutCode is POST /r/<owner>/<name>/rules/about-code: sets
// prompts.about_code at the repository's level to value. Admin access is
// checked here, whatever the page showed; a level above that locks it
// refuses it. Turning it on lists the "Looser:" lines first and saves only
// when "Use it" sends their key back.
func (s *Server) saveAboutCode(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.pathRepo(w, r)
	if !ok {
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, formTooLarge, http.StatusRequestEntityTooLarge)
		return
	}
	ctx := r.Context()
	if ok, p := s.mayEdit(ctx, r, repo); !ok {
		if p == "" {
			http.Error(w, "Nothing was saved: only the repository's admins can change this.", http.StatusForbidden)
			return
		}
		s.aboutCodeAnswer(w, r, repo, http.StatusServiceUnavailable, func(v *aboutCodeView) { v.Problem = p })
		return
	}
	to := r.PostFormValue(aboutCodeValue)
	if to != config.AboutCodeOn && to != config.AboutCodeOff {
		http.Error(w, "Nothing was saved. Reload the page and try again.", http.StatusUnprocessableEntity)
		return
	}
	s.aboutCodeAnswer(w, r, repo, http.StatusOK, s.setAboutCode(ctx, r, repo, to))
}

// setAboutCode makes the save and returns what the block then shows.
func (s *Server) setAboutCode(ctx context.Context, r *http.Request, repo, to string) func(v *aboutCodeView) {
	stop := func(msg string) func(*aboutCodeView) {
		return func(v *aboutCodeView) { v.Problem = "Nothing was saved: " + msg }
	}
	db := s.levelsStore()
	if db == nil || !s.levelsOn(ctx) {
		return stop(aboutCodeLevelOff)
	}
	c := &levelCall{db: db}
	if err := s.loadRepoLevel(ctx, c, repo); err != nil {
		return stop(levelReadFailedText)
	}
	d, _ := levels.Lookup(levels.AboutCode)
	ck, p := s.checkLevelChange(ctx, c, d, store.Change{Setting: d.Setting, Op: store.SetValue, Value: to, Version: c.own.Version(d.Setting)})
	if p != nil {
		return stop(p.detail)
	}
	if lines := ck.allLooser(); len(lines) > 0 && postedConfirm(r) != looserKey(lines) {
		return func(v *aboutCodeView) {
			v.Looser = &uiLooser{ID: "about-code-looser", Title: "Nothing is saved yet. This change is looser:", Lines: lines,
				Use:  aboutCodeButton(v.Post, false, looserKey(lines)),
				Keep: &uiAction{Label: "Cancel", Href: repoPath(repo) + "/rules?open=" + agentRulesJump + "#" + aboutCodeID}}
			v.Looser.Use.Label, v.Looser.Use.Primary = "Use it", true
		}
	}
	if p, _ := s.commitLevelChange(ctx, r, c, d, ck); p != nil {
		return stop(p.detail)
	}
	return func(v *aboutCodeView) { v.Saved = "Saved." }
}

// aboutCodeAnswer answers with the block as saved, after edit: for htmx the
// block alone, else a redirect back to the section.
func (s *Server) aboutCodeAnswer(w http.ResponseWriter, r *http.Request, repo string, code int, edit func(v *aboutCodeView)) {
	v := s.aboutCodeBlock(r.Context(), repo, true)
	if v == nil {
		http.NotFound(w, r)
		return
	}
	if edit != nil {
		edit(v)
	}
	if s.renderHX(w, r, "rules", "about-code", v) {
		return
	}
	http.Redirect(w, r, repoPath(repo)+"/rules?open="+agentRulesJump+"#"+aboutCodeID, http.StatusSeeOther)
}
