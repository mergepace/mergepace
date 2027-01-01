package web

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"errors"
	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/agentrules/sources"
	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/docconnect"
	"github.com/mergepace/mergepace/internal/docpick"
	"github.com/mergepace/mergepace/internal/featurelist"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/looser"
	"github.com/mergepace/mergepace/internal/prchecks"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/setupcheck"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/web/knowledge"
	"github.com/mergepace/mergepace/internal/web/panels"
	"github.com/mergepace/mergepace/internal/web/reviewkindsui"
	"github.com/mergepace/mergepace/internal/web/ui"
)

// Knowledge (docs/design/lean/README.md, "Pages"): what agents read before
// every task. This file reads the saved facts and draws the page and its
// panels; what they show is worked out in internal/web/knowledge. Saves go
// through the handlers they always had (rulesagents.go, rulesprinciples.go,
// prchecklist, decisions.go), which answer in the panel (answerKnowledge).

const tabKnowledge = "knowledge"

// knowledgeAskWait bounds what a panel asks the code host for a pick it can do
// without: the questions a decision answers, who can own the code.
const knowledgeAskWait = 2 * time.Second

func knowledgePath(repo string) string { return repoPath(repo) + "/knowledge" }

// knowledgeAt is Knowledge with panel id open.
func knowledgeAt(repo, id string) string {
	return knowledgePath(repo) + "?open=" + url.QueryEscape(id)
}

// knowledgeView is the page.
type knowledgeView struct {
	Head ui.PageHead
	// Box adds something, for who may; First offers the ready-made sets and
	// Found what the files have.
	Box      *knowledge.Box
	First    knowledge.First
	Found    knowledge.Found
	Sections []ui.Features
	// Refresh is asked for once by the page itself, while something it shows
	// waits for the code host's answer.
	Refresh string
}

// movedToKnowledge are the parts of Rules (?open=) that are on Knowledge now,
// with the panel each is in.
var movedToKnowledge = map[string]string{"agent-rules": "addrule", "principles": "", "checklist": "r2"}

// knowledgeMoved is where a link to Rules that names one of those parts leads,
// "" for any other. The rest of its query is kept.
func knowledgeMoved(r *http.Request, repo string) string {
	q := r.URL.Query()
	id, moved := movedToKnowledge[q.Get("open")]
	if !moved {
		return ""
	}
	switch edit := q.Get("edit"); {
	case q.Get("changes") != "":
		id = "docs2"
	case edit == "new":
		id = "addrule"
	case edit != "":
		id = knowledge.Of(knowledge.CheckedID, edit)
	}
	q.Del("open")
	q.Del("edit")
	if id != "" {
		q.Set("open", id)
	}
	if len(q) == 0 {
		return knowledgePath(repo)
	}
	return knowledgePath(repo) + "?" + q.Encode()
}

// leanPage is GET on one of a repository's pages, for whoever may open the
// repository: draw answers with it.
func leanPage(s *Server, draw func(s *Server, w http.ResponseWriter, r *http.Request, repo string, code int)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if repo, ok := s.pathRepo(w, r); ok {
			s.rememberRepo(w, r, repo)
			draw(s, w, r, repo, http.StatusOK)
		}
	}
}

// drawKnowledge draws the page from what is saved, with the answers about the
// person's access Mergepace already has. Only its one refresh (?refreshed=1)
// may wait a moment for the code host.
func drawKnowledge(s *Server, w http.ResponseWriter, r *http.Request, repo string, code int) {
	again := r.URL.Query().Get("refreshed") != ""
	look := r
	if !again {
		rulesRoleReady(s, r, repo) // at most a moment, and only while no role is kept
		look = r.WithContext(withKeptHost(r.Context()))
	}
	ctx, cancel := context.WithTimeout(look.Context(), pageWait(heldSaveWait))
	defer cancel()
	k := readKnowledge(ctx, s, look, repo)
	v := &knowledgeView{Head: ui.PageHead{Title: "Knowledge", Line: "What do agents read before every task?"},
		Sections: knowledge.Sections(k.facts(ctx), (&panelValues{s: s}).Names(), knowledgeSpot(repo).at(featurelist.Feature{Page: featurelist.Knowledge}))}
	if k.view != nil && k.view.CanEdit {
		v.Box = &knowledge.Box{To: knowledgePath(repo) + "/add", Pick: &ui.Action{Label: "Browse files and pages", Href: knowledgeAt(repo, "docs2"), Get: repoPath(repo) + "/panel/docs2", Target: "#panel"}}
	}
	v.First, v.Found = firstNow(k), foundNow(ctx, k)
	if !again && s.Auth != nil && (!s.keptAccessKnown(r, repo) || k.view != nil && len(k.view.HiddenAbove) > 0) {
		v.Refresh = knowledgePath(repo) + "?refreshed=1"
	}
	d := pageData{Title: "Knowledge of " + repo, Repo: repo, Tab: tabKnowledge, Knowledge: v}
	w.Header().Set("Cache-Control", "no-store")
	if again && s.renderHX(w, r, "knowledge", "knowledge-body", d) {
		return
	}
	if code != http.StatusOK {
		w.WriteHeader(code)
	}
	s.render(w, "knowledge", "layout.html", s.page(look, d))
}

func knowledgeSpot(repo string) panelSpot { return panelSpot{repo: repo, base: repoPath(repo)} }

// settingsNow are repo's saved settings, or the server's while they can't be
// read.
func settingsNow(ctx context.Context, s *Server, repo string) settings.Settings {
	st, _, err := s.editChecked(ctx, repo)
	if settingsStop(err) {
		return settings.From(repo, s.Settings.Base)
	}
	return st
}

// answerKnowledge answers a press on Knowledge with panel id as it is now and
// what the press left.
func answerKnowledge(s *Server, w http.ResponseWriter, r *http.Request, repo, id string, code int, res panels.Result) {
	answerPage(s, w, r, repo, id, knowledgeAt(repo, id), code, res, drawKnowledge)
}

// answerPage answers a press on a page of repo at address at, in panel id (""
// for one on the page itself): the panel alone with script, else the page
// draw draws, with it.
func answerPage(s *Server, w http.ResponseWriter, r *http.Request, repo, id, at string, code int, res panels.Result, draw func(*Server, http.ResponseWriter, *http.Request, string, int)) {
	sp := panelSpot{repo: repo, base: repoPath(repo)}
	f, ok := sp.feature(r.Context(), s, id)
	if !ok && id != "" {
		http.Error(w, "There's nothing by that name here. Open it again from its page.", http.StatusNotFound)
		return
	}
	if code == http.StatusServiceUnavailable {
		w.Header().Set("Retry-After", "60")
	}
	page := r.Clone(context.WithValue(r.Context(), panelResultKey{}, res))
	page.Method, page.Body, page.ContentLength = http.MethodGet, http.NoBody, 0
	page.Form, page.PostForm = nil, nil
	page.URL, _ = url.Parse(at)
	page.RequestURI = page.URL.RequestURI()
	if isHX(r) && id != "" {
		renderPanel(s, w, page, sp, f, res)
		return
	}
	draw(s, w, page, repo, code)
}

// knowledgePress is the panel a refused press with script was made in, by its
// address, "" for a press anywhere else.
func knowledgePress(r *http.Request) string {
	if !isHX(r) || r.Header.Get("HX-Target") != "panel" || r.PathValue("name") == "" {
		return ""
	}
	path := strings.TrimPrefix(r.URL.Path, repoPath(r.PathValue("owner")+"/"+r.PathValue("name")))
	switch {
	case strings.HasPrefix(path, "/decisions"):
		return "dec"
	case strings.HasPrefix(path, "/proposals/"):
		return knowledge.SuggestedID
	}
	return ""
}

// knowledgeRead is what is saved about a repository's knowledge, as the
// person on r may see it.
type knowledgeRead struct {
	s    *Server
	r    *http.Request
	repo string
	st   settings.Settings
	// view are the told rules and the documents; nil on a server that keeps
	// no settings. above are the checked rules of the levels above.
	view  *agentRulesView
	above []agentrules.Rule
	note  string
}

func readKnowledge(ctx context.Context, s *Server, r *http.Request, repo string) *knowledgeRead {
	k := &knowledgeRead{s: s, r: r.WithContext(ctx), repo: repo}
	if s.Settings == nil {
		k.note = "This server keeps no repository settings, so nothing can be changed here. Whoever runs it sets up the database."
		return k
	}
	st, _, err := s.editChecked(ctx, repo)
	switch {
	case !s.settingsReady():
		k.note = "Saved settings are still loading, so your own rules don't show yet. Reload in a minute."
	case settingsStop(err):
		k.note = "The saved rules can't be read just now, so your own don't show. Reload in a minute."
	}
	if settingsStop(err) {
		st = settings.From(repo, s.Settings.Base)
		st.AgentRules, st.AgentReferences = nil, nil
	}
	st.Repo = repo
	moving, _ := s.levelsMoving(ctx, repo)
	given := !moving && s.levelsGivenUp(ctx, repo)
	k.st = st
	form := &settingsForm{Settings: st, CanEdit: s.canEdit(ctx, k.r, repo), Loading: k.note != "", Moving: moving || given, GivenUp: given}
	k.view = s.agentRulesViewFor(k.r, repo, form)
	k.above = s.principlesAbove(k.r, repo, form.CanEdit)
	return k
}

// rules are the house rules in the order agents get them; the server's own
// told ones are the basics (knowledge.Facts.Basics).
func (k *knowledgeRead) rules() []knowledge.Rule {
	if k.view == nil {
		return nil
	}
	var out []knowledge.Rule
	for _, from := range k.view.HiddenAbove {
		out = append(out, knowledge.Rule{ID: knowledge.Of(knowledge.ToldID, "hidden-"+knowledge.Print(from)), From: from, Hidden: true,
			Block: agentrules.Block{Title: "Rules from " + from, Text: "Only people who can push to this repository see them."}})
	}
	told := slices.DeleteFunc(slices.Clone(k.view.AboveRules), func(r agentrules.Rule) bool { return r.From.Level == agentrules.LevelServer })
	out = append(out, knowledge.Above(told, nil, ruleLevelWords)...)
	out = append(out, knowledge.Above(k.above, k.st.PrincipleOverrides, ruleLevelWords)...)
	return append(out, knowledge.Own(k.st.AgentRules, agentrules.From{AddedBeforeLock: k.view.LockedBy}.BeforeLockText())...)
}

// basics are the server's told rules, and whether they are the ones Mergepace
// comes with.
func (k *knowledgeRead) basics() (out []agentrules.Block, starter bool) {
	starter = true
	for _, r := range agentrules.Stack(agentrules.Server(k.s.serverAgentRules())) {
		if !r.IsPrinciple() {
			out = append(out, agentrules.Block{Title: r.Title, Text: r.Text, Roles: r.Roles})
		}
		starter = starter && r.From.Label == agentrules.StarterLabel
	}
	return out, starter
}

// checklist is the pull request checklist in force; ok is false while it
// can't be read.
func (k *knowledgeRead) checklist(ctx context.Context) (c knowledge.Checklist, version string, ok bool) {
	if k.s.Settings == nil {
		return c, "", false
	}
	cfg, err := k.s.repoConfigSaved(ctx, k.repo)
	if settingsStop(err) {
		return c, "", false
	}
	o := cfg.PRChecklistInForce()
	return knowledge.Checklist{Tests: o.Tests, Docs: o.Docs, Note: o.ChangeNote, Code: checklistLines(o.CodeFiles), TestFiles: checklistLines(o.TestFiles),
		DocsFiles: checklistLines(o.DocsFiles), NoteFiles: checklistLines(o.NoteFiles), Own: k.st.PRChecklist != nil && !k.st.PRChecklist.IsZero(),
		Held: k.s.heldShown(ctx, k.repo)}, checklistVersion(k.st.PRChecklist), true
}

func (k *knowledgeRead) facts(ctx context.Context) knowledge.Facts {
	f := knowledge.Facts{Rules: k.rules(), Note: k.note, AddAbove: k.view != nil && k.view.CanEdit}
	f.Basics, f.Starter = k.basics()
	if c, _, ok := k.checklist(ctx); ok {
		f.Lines = knowledge.Lines(c.Tests, c.Docs, c.Note, c.NoteFiles != "")
	}
	if v := k.view; v != nil {
		f.Suggested = len(v.Suggested)
		if f.Note == "" {
			f.Note = strings.TrimSpace(v.Note + " " + v.LockNote)
		}
		if !v.RefsShown {
			f.Docs.Hidden = 1
		}
		docs, _ := k.docs(ctx)
		for _, d := range docs {
			f.Docs.Total++
			if d.Waiting {
				f.Docs.Waiting++
			}
			if d.Problem != "" {
				f.Docs.Unread++
			}
		}
	}
	list, err := k.s.RepoDecisions(ctx, k.repo, decisionsShown)
	if err != nil {
		f.Dec.Problem = decisionProblem(err)
	}
	f.Dec.More = len(list) >= decisionsShown
	for _, d := range list {
		if d.Struck == nil {
			f.Dec.Standing++
		}
	}
	if ds, ok := k.s.Launch.Store.(DecisionSuggestStore); ok {
		if waiting, err := ds.DecisionSuggestions(ctx, k.repo, store.MaxOpenSuggestions); err == nil {
			f.Dec.Waiting = len(waiting)
		}
	}
	f.Code.On, f.Code.Text, _ = aboutCodeNow(ctx, k.s, k.repo)
	f.Files = filesNow(ctx, k.s, k.repo).facts()
	return f
}

// docs are the documents and skills the person may see: the levels' above,
// then the repository's own. unused counts those from above that agents don't
// get here, as servedAt leaves them out: a skill whose name a higher level has,
// a private one on a repository that isn't, and a page whose connection doesn't
// serve this repository.
func (k *knowledgeRead) docs(ctx context.Context) (out []knowledge.Doc, unused int) {
	v := k.view
	if v == nil || !v.RefsShown {
		return nil, 0
	}
	must := map[string]string{} // who above says a document must be read
	owner := k.s.repoOwnerOnce(ctx, k.repo)
	server := refLevel{level: store.RefLevelServer, from: agentrules.Server(nil).From, listed: v.ServerRefs}
	above := append([]refLevel{server}, k.s.aboveReferences(ctx, k.repo, owner)...)
	notSent, through := skillsNotSent(above), newThroughServes(k.s, k.repo, owner)
	private, known := false, false
	used := func(i int, l refLevel, ref agentrules.Reference) bool {
		if ref.IsSkill() && notSent[skillSpot{i, ref.Key()}] {
			return false
		}
		if l.level != store.RefLevelServer && !referencePublic(ref) { // the server's are checked already (serverRefsShown)
			if !known {
				private, known = k.s.repoPrivate(ctx, k.repo)
			}
			if !private {
				return false
			}
		}
		return through.serves(ctx, l, ref)
	}
	for i, l := range above {
		from := ruleLevelWords(l.from)
		for _, ref := range agentrules.CleanReferences(l.listed) {
			if !used(i, l, ref) {
				unused++
				continue
			}
			if ref.MustRead && must[ref.Key()] == "" {
				must[ref.Key()] = from
			}
			out = append(out, knowledge.Doc{Ref: ref, From: from, Place: docPlace(ref)})
		}
	}
	use := k.receiptUse(ctx)
	now := k.s.Now()
	for i, ref := range k.st.AgentReferences {
		d := knowledge.Doc{ID: knowledge.DocKey(ref), At: i, Ref: ref, Place: docPlace(ref), MustFrom: must[agentrules.CleanReferences([]agentrules.Reference{ref})[0].Key()]}
		if i < len(v.Refs) {
			row := v.Refs[i]
			d.Waiting, d.Problem = row.Held && v.CanEdit, ref.Why(row.Problem)
			d.Moved, row.Problem = sources.MovedTo(row.Problem), d.Problem
			d.Rows, d.Texts = docVersions(k.repo, d.ID, row, v.CanEdit, ref.Stays() && ref.MustRead)
			d.Pin, d.Often = row.PinShown, knowledge.Often(row.Size, use, row.ID, row.Added, now)
			d.SavedID, d.Added, d.Sent = row.ID, row.Added, knowledge.Sent(use, row.ID, row.Added, now)
		}
		out = append(out, d)
	}
	knowledge.NotUsed(out, use, now)
	return out, unused
}

func docPlace(ref agentrules.Reference) string {
	title := ref.Source
	if src, ok := sources.Default.Lookup(ref.Source); ok {
		title = src.Spec().Title
	}
	return title + ": " + ref.Address
}

// docVersions are the version agents get of a document, a newer one that
// waits with Accept, and what it changes when that was asked for.
func docVersions(repo, id string, row refRow, mayEdit, stays bool) (rows []ui.Row, texts []ui.PanelText) {
	now := ui.Row{Title: "The version agents get", Line: "Not read yet. Mergepace reads it soon."}
	if !row.NotRead {
		now.Line = "Pinned version " + row.PinShown + "."
		if !row.LastRead.IsZero() {
			now.Line, now.LineHTML = "", cells(cellText("Pinned version "+row.PinShown+", last read "), when(row.LastRead))
		}
	}
	if len(row.Scripts) > 0 {
		now.Details = []string{"Has scripts: " + strings.Join(row.Scripts, ", ")}
	}
	if row.Problem != "" {
		now.Note = &uiNotice{Tone: toneWarn, Text: row.Problem}
	}
	rows = append(rows, now)
	if !row.Held || !mayEdit {
		return rows, nil
	}
	changes := "changes=" + strconv.FormatInt(row.ID, 10)
	showWords, takeWords := "Show changes", "Accept"
	if stays { // a must-read that stays: nothing moves before Take it
		showWords, takeWords = "See what changed", "Take it"
	}
	keeps := "Agents keep the pinned one until you accept it. Read "
	if stays {
		keeps = "A newer version is there. Read "
	}
	held := ui.Row{Title: "New version of " + row.Title + " waiting", LineHTML: cells(cellText(keeps), when(row.HeldRead)),
		Also: []*uiAction{{Label: showWords, Href: knowledgeAt(repo, id) + "&" + changes, Get: repoPath(repo) + "/panel/" + id + "?" + changes, Target: "#panel"}},
		Action: &uiAction{Label: takeWords, Aria: takeWords + " the new version of " + row.Title, Post: repoPath(repo) + "/rules/agent-rules", Target: "#panel",
			Fields: []uiField{{Name: "accept", Value: strconv.FormatInt(row.ID, 10) + ":" + row.HeldPin}, {Name: "doc_at", Value: strconv.Itoa(row.At)}}}}
	if len(row.HeldScripts) > 0 {
		held.Details = []string{"Has scripts: " + strings.Join(row.HeldScripts, ", ")}
	}
	if row.ShowChanges {
		var b strings.Builder
		for _, l := range row.Changes {
			b.WriteString(l.Mark + " " + l.Text + "\n")
		}
		if row.ChangesNote != "" || len(row.Changes) == 0 {
			note := row.ChangesNote
			if note == "" {
				note = "No lines changed."
			}
			b.WriteString(note)
		}
		texts = append(texts, ui.PanelText{Title: "What it changes, shown as it is", Text: b.String()})
	}
	return append(rows, held), texts
}

// filesRead is what the last check of the files found, over the setting in
// force.
type filesRead struct {
	row  *setupcheck.Row
	view repoFilesView
}

func filesNow(ctx context.Context, s *Server, repo string) (f filesRead) {
	if s.Setup == nil || s.Settings == nil {
		return f
	}
	rows, _, _ := s.Setup.Latest(repo)
	i := slices.IndexFunc(rows, func(r setupcheck.Row) bool { return r.Key == setupcheck.KeyRepoFiles && r.Files != nil })
	if i < 0 {
		return f
	}
	f.row, f.view = &rows[i], s.repoFilesInForce(ctx, repo)
	return f
}

func (f filesRead) facts() knowledge.FileFacts {
	if f.row == nil {
		return knowledge.FileFacts{}
	}
	out := knowledge.FileFacts{Known: true, Unread: f.view.Unread != ""}
	for _, x := range f.row.Files.Kinds {
		level := f.view.level(x.Kind)
		if level == config.RepoFileOff {
			continue
		}
		out.Looked++
		if x.Status == setupcheck.FileMissing {
			out.Missing++
		}
	}
	return out
}

// knowledgePanel makes f's panel the one Knowledge shows: what it lists, and
// the form of the handler that saves it. at is where its forms ask again.
func knowledgePanel(ctx context.Context, s *Server, r *http.Request, sp panelSpot, f featurelist.Feature, v *panelValues, at panels.Page, res panels.Result, p *ui.Panel) {
	r = r.WithContext(ctx)
	k := readKnowledge(ctx, s, r, sp.repo)
	base, _, _ := strings.Cut(f.ID, ".")
	if len(f.Asks) == 0 && base != "dec" && base != "r3" && p.Locked == "" {
		p.Locked = v.locked(ctx, r)
	}
	if res.Posted == nil {
		res.Posted = knowledgeTyped(r.URL.Query(), base)
	}
	d := knowledge.Desk{At: at, Base: sp.base, Posted: res.Posted, May: p.Locked == "" && k.view != nil && k.view.CanEdit,
		Told: agentRulesVersion(k.st), Checked: principlesVersion(k.st), Tests: testsKnown(ctx, s, sp.repo),
		Recent: lastMergedFiles(ctx, s, sp.repo), Touches: ruleTouches}
	if d.Posted.Get(undoingField) != "" { // an Undo typed nothing: the rule shows as it is saved
		d.Posted = nil
	}
	if scoped(base) && sp.repo != "" && d.May {
		scopeDesk(ctx, s, r, sp.repo, &d) // "Who gets it?" (#1552)
	}
	if p.Locked == "" && k.view != nil {
		p.Locked = k.view.Note
	}
	switch base {
	case "addrule":
		if k.view != nil && k.view.LockNote != "" {
			d.May, p.Locked = false, k.view.LockNote
		} else if d.May && !k.view.RoomRule {
			d.May, p.Cost = false, strconv.Itoa(agentrules.MaxBlocks)+" rules is the most. Remove one to add another."
		}
		if sp.repo != "" { // "Make this a rule?" (#1550): the reviews' files and pull requests
			from, ok := knowledge.ReviewsOf(d.Posted)
			if !ok {
				from, ok = knowledge.ReviewsOf(r.URL.Query())
			}
			if ok {
				d.Reviews, d.Pull = &from, func(n int) string { return pullURL(linksOf(s), sp.repo, n) }
			}
		}
		if text := r.URL.Query().Get(knowledge.TextField); text != "" && d.May && d.Posted == nil {
			p.Title, p.About, p.Rare = "Which is it?", "", nil
			p.Body = drawn(s, p, tabKnowledge, "knowledge-which", knowledge.Box{To: knowledgePath(sp.repo) + "/add", Text: text})
			break
		}
		d.Add(p)
	case knowledge.ToldID, knowledge.CheckedID, knowledge.CheckID:
		id := f.ID
		if base == knowledge.CheckID {
			id = knowledge.CheckedID + strings.TrimPrefix(f.ID, base)
		}
		rule, ok := knowledge.Find(k.rules(), id)
		if !ok {
			p.Locked, p.About, p.Note = "", "", "This rule isn't here any more. Close this to see the list as it is now."
			break
		}
		if base == knowledge.CheckID {
			var folders []knowledge.Folder
			for _, x := range keptFolders(s, sp.repo) {
				folders = append(folders, knowledge.Folder{Name: x.Name + "/", Value: x.Value})
			}
			d.Check(p, rule, folders)
			break
		}
		d.Show(p, rule)
	case "r3":
		blocks, starter := k.basics()
		knowledge.Basics(p, blocks, starter)
	case knowledge.PacksID:
		if k.view != nil && k.view.LockNote != "" {
			d.May, p.Locked = false, k.view.LockNote
		}
		d.Packs(p, k.st.AgentRules)
	case knowledge.SuggestedID:
		if k.view != nil {
			p.Rows = k.view.Suggested
		}
		if len(p.Rows) == 0 {
			p.Cost = "None wait now."
		} else if k.view.SuggestedBy != "" {
			p.Cost = "Suggested by " + k.view.SuggestedBy + ", once a week."
		}
	case "r2", "z_listfiles":
		c, version, ok := k.checklist(ctx)
		if !ok {
			break // the feature's own questions, closed
		}
		if d.Version = version; base == "r2" {
			d.Lines(p, c)
		} else {
			d.Files(p, c)
		}
	case "docs2", knowledge.AddressID:
		docsPanel(ctx, k, d, base == knowledge.AddressID, p)
	case knowledge.DocID:
		docs, _ := k.docs(ctx)
		i := slices.IndexFunc(docs, func(x knowledge.Doc) bool { return x.ID == f.ID })
		if i < 0 {
			p.Locked, p.About, p.Note = "", "", "This document isn't here any more, or you can't see it. Close this to see the page as it is now."
			break
		}
		d.Doc(p, docs[i])
	case "dec":
		decisionsPanel(ctx, s, r, sp.repo, d, p)
	case "code":
		_, text, why := aboutCodeNow(ctx, s, sp.repo)
		knowledge.Code(p, text, why)
	case "files", "z_addfiles":
		filesPanel(ctx, s, r, sp, at, base == "files", p)
	}
	if res.Saved != "" {
		p.Row = nil
		for _, c := range knowledge.Sections(readKnowledge(ctx, s, r, sp.repo).facts(ctx), v.Names(), at) {
			if c.Title == f.Section {
				c.Swap = true
				p.Sections = append(p.Sections, c)
			}
		}
		first, found := firstNow(k), foundNow(ctx, k)
		first.Swap, found.Swap = true, true
		p.Body += drawn(s, p, tabKnowledge, "knowledge-behind", knowledgeView{First: first, Found: found})
	}
}

// scoped reports whether the panel base asks "Who gets it?" or offers to
// move one of the repository's own to everyone: the add panels, and those
// of a told rule and of a document or skill.
func scoped(base string) bool {
	switch base {
	case "addrule", "docs2", "dec", knowledge.AddressID, knowledge.ToldID, knowledge.DocID:
		return true
	}
	return false
}

// docsPanel lists the documents and skills, over the picker that adds some
// from a repository's files; address is the panel that takes an address. A
// server that can't list files has only that one, in the picker's place.
func docsPanel(ctx context.Context, k *knowledgeRead, d knowledge.Desk, address bool, p *ui.Panel) {
	v := k.view
	if v == nil {
		return
	}
	if !v.RefsShown {
		p.Locked = "Only people who can push to this repository see its documents."
		return
	}
	if d.May && v.NoSignIn {
		d.May, p.Cost = false, "Adding a document needs people to sign in. Until then, whoever runs Mergepace lists it in the server's settings file."
	}
	var from []knowledge.Source
	for _, c := range v.Sources {
		from = append(from, knowledge.Source{Name: c.Name, Title: c.Title})
	}
	if d.May && !v.RoomRef {
		d.May, p.Cost = false, strconv.Itoa(agentrules.MaxReferences)+" documents and skills is the most. Remove one to add another."
	}
	if address {
		if d.May {
			d.Address(p, from)
		}
		return
	}
	docs, unused := k.docs(ctx)
	d.Docs(p, docs, unused)
	switch {
	case !d.May:
	case k.s.pickerSource(k.repo) == nil:
		d.Address(p, from)
	default:
		if pick, err := k.s.partial(tabKnowledge, "docpick", d.Scope.AskPick(docPick(k, d, docs, p), d.Posted.Get(knowledge.ScopeField))); err == nil {
			p.Body = pick
		}
	}
	p.Rare = slices.DeleteFunc(p.Rare, func(row ui.Row) bool { return row.ID == "feature-"+knowledge.AddressID })
	for _, n := range v.NotConnected {
		row := ui.Row{Title: n.Text}
		if n.Href != "" {
			row.Action = &uiAction{Label: "Connect it", Href: n.Href}
		} else {
			row.Line = n.Ask
		}
		p.Rows = append(p.Rows, row)
	}
}

// knowledgeTyped is what the box on Knowledge carries into panel id, as the
// form there would have sent it; nil when it carries nothing.
func knowledgeTyped(q url.Values, id string) url.Values {
	text, as := q.Get(knowledge.TextField), q.Get(knowledge.AsField)
	switch {
	case text == "":
	case id == "addrule" && as == knowledge.AsRule:
		return url.Values{knowledge.WordsField: {text}}
	case id == "dec":
		return url.Values{"text": {text}}
	case id == knowledge.AddressID:
		return url.Values{knowledge.AddressField: {text}, knowledge.WhereField: {as}}
	}
	return nil
}

// knowledgeAdd is GET /r/<owner>/<name>/knowledge/add: where the text of "What
// should agents know?" goes on, as knowledge.Guess reads it, or as the person
// said. It saves nothing.
func knowledgeAdd(s *Server) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		repo, ok := s.pathRepo(w, r)
		if !ok {
			return
		}
		id, fields := knowledge.Open(r.URL.Query().Get(knowledge.TextField), r.URL.Query().Get(knowledge.AsField), repo, true)
		q := url.Values{"open": {id}}
		maps.Copy(q, fields)
		to := knowledgePath(repo) + "?" + q.Encode()
		if !isHX(r) {
			http.Redirect(w, r, to, http.StatusSeeOther)
			return
		}
		sp := knowledgeSpot(repo)
		f, ok := sp.feature(r.Context(), s, id)
		if !ok {
			s.notFound(w, r)
			return
		}
		page := r.Clone(r.Context())
		page.URL, _ = url.Parse(to)
		renderPanel(s, w, page, sp, f, panels.Result{})
	}
}

// firstNow are the ready-made sets, offered while no rule is listed.
func firstNow(k *knowledgeRead) knowledge.First {
	d := knowledge.Desk{Base: repoPath(k.repo), Checked: principlesVersion(k.st)}
	d.May = k.view != nil && k.view.CanEdit && k.view.LockNote == "" && k.note == ""
	return d.First(k.rules())
}

// foundNow is "Already in <repository>", from the file list as it is kept: it
// reads no code host. Empty for someone who may not add, once enough is listed
// and after Not now.
func foundNow(ctx context.Context, k *knowledgeRead) knowledge.Found {
	none := knowledge.Found{Repo: k.repo}
	v := k.view
	if v == nil || !v.CanEdit || !v.RefsShown || v.NoSignIn || !v.RoomRef || slices.Contains(k.st.PutOff, knowledge.FoundKey) {
		return none
	}
	tree, ok := k.s.trees().Cached(k.repo)
	if !ok {
		return none
	}
	docs, _ := k.docs(ctx)
	return knowledge.Found{Repo: k.repo, Rows: knowledge.FoundIn(k.repo, tree, docs), Save: addDocs(k),
		Hide: &ui.Action{Label: "Not now", Aria: "Not now: don't show this again", Post: knowledgePath(k.repo) + "/not-now", Target: "#knowledge-found"}}
}

// addDocs is what adds the documents ticked in a form.
func addDocs(k *knowledgeRead) ui.Action {
	return ui.Action{Label: "Add what is ticked", Post: repoPath(k.repo) + "/rules/agent-rules", Fields: []ui.Field{{Name: "action", Value: agentRulesAddDocs}, {Name: "v", Value: agentRulesVersion(k.st)}}}
}

// knowledgeNotNow is POST /r/<owner>/<name>/knowledge/not-now: "Already in
// <repository>" goes, for good and for everyone.
func knowledgeNotNow(s *Server) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		repo, ok := s.pathRepo(w, r)
		if !ok {
			return
		}
		may, problem := s.mayEdit(r.Context(), r, repo)
		if !may {
			http.Error(w, cmp.Or(problem, "Only the repository's admins can change this."), http.StatusForbidden)
			return
		}
		if code, why := s.setupPutOffSave(repo, s.user(r), knowledge.FoundKey, true); code != 0 {
			http.Error(w, why, code)
			return
		}
		if !s.renderHX(w, r, tabKnowledge, "knowledge-found", knowledge.Found{Repo: repo}) {
			http.Redirect(w, r, knowledgePath(repo), http.StatusSeeOther)
		}
	}
}

// docPick is the picker over docs, what agents already get here. Nothing in it
// waits for the code host: a list that isn't kept is asked for by the page
// itself, once.
func docPick(k *knowledgeRead, d knowledge.Desk, docs []knowledge.Doc, p *ui.Panel) knowledge.Pick {
	q := k.r.URL.Query()
	if d.Posted != nil {
		q = d.Posted
	}
	v := knowledge.Pick{Page: knowledgePath(k.repo), Part: knowledgePath(k.repo) + "/files", In: knowledge.PickFrom(q, k.repo), Find: q.Get(knowledge.PickFind),
		Save: addDocs(k), Fit: knowledge.Fits(len(k.st.AgentReferences)), Paste: &ui.Action{Label: "Paste an address", Href: d.At.Open(knowledge.AddressID), Get: d.At.Panel(knowledge.AddressID), Target: "#panel"}}
	repos := []string{k.repo}
	for _, repo := range k.s.myRepos(k.r) {
		if _, same := sameOrg(repo, ownerOf(k.repo)); same && !slices.ContainsFunc(repos, func(x string) bool { return strings.EqualFold(x, repo) }) {
			repos = append(repos, repo)
		}
	}
	slices.Sort(repos[1:])
	v.Apps = knowledge.AppOptions(knowledge.Apps(repoOffered(k.r.Context(), k.s, k.repo)), v.In)
	if len(repos) > 1 || len(v.Apps) > 0 {
		for _, repo := range repos {
			v.Repos = append(v.Repos, ui.PanelOption{Value: repo, Text: repo, On: strings.EqualFold(repo, v.In)})
		}
	}
	v.List = docList(k, q, docs, false)
	return v
}

// docList is the list q asks for. A file list that isn't kept, or one of
// another repository, which the person must be able to read, is asked for
// only with read.
func docList(k *knowledgeRead, q url.Values, docs []knowledge.Doc, read bool) (l knowledge.PickList) {
	in, find, had := knowledge.PickFrom(q, k.repo), q.Get(knowledge.PickFind), knowledge.Had(docs)
	if app, ok := knowledge.AppOf(in); ok {
		return pageList(k, q, had, app, read)
	}
	here := strings.EqualFold(in, k.repo)
	tree, kept := k.s.trees().Cached(in)
	if read = read || q.Get(knowledge.PickRead) != ""; !read && (!here || !kept) {
		l.Say, l.Wait, l.Plain = knowledge.Reading(in, ""), pickAsk(k.repo, in, find, false), pickAsk(k.repo, in, find, true)
		l.Rows = knowledge.Rows(in, nil, q, had)
		return l
	}
	_, same := sameOrg(in, ownerOf(k.repo))
	switch {
	case !validRepo(in) || !same || !here && !k.s.canSee(k.r, in):
		l.Rows, l.Say = knowledge.Rows(in, nil, q, had), "There's no repository "+in+" that you can read."
		return l
	case !kept:
		got, ok := k.s.pickerTree(k.r.Context(), in)
		if !ok {
			l.Rows, l.Say = knowledge.Rows(in, nil, q, had), "Mergepace can't read the files of "+in+" just now. Paste an address instead."
			return l
		}
		tree = got.Tree
	}
	found, total := docpick.Find(tree, find, knowledge.PickMost)
	l.Rows, l.Say = knowledge.Rows(in, found, q, had), knowledge.Counted(len(found), total, find)
	if !docpick.Whole(tree) {
		l.Cut = "Not every file is listed. Paste its address."
	}
	return l
}

// pickAsk is where the picker asks for the list of in (a repository or
// an app) with the words find: its own part, or with plain the whole page
// for a browser without script.
func pickAsk(repo, in, find string, plain bool) string {
	ask := url.Values{knowledge.PickIn: {in}, knowledge.PickFind: {find}, knowledge.PickRead: {"1"}}
	if !plain {
		return knowledgePath(repo) + "/files?" + ask.Encode()
	}
	ask.Set("open", "docs2")
	ask.Set("refreshed", "1")
	return knowledgePath(repo) + "?" + ask.Encode()
}

// pageList is the picker's list of the pages of the app name that its
// workspace's connection may read for this repository. Only with read
// does it ask the app (the page itself never waits for it); an app that
// isn't connected, or picks in its own chooser, says so from what is kept.
// What is ticked stays, whatever the app answers.
func pageList(k *knowledgeRead, q url.Values, had map[string]string, name string, read bool) (l knowledge.PickList) {
	ctx, in, find := k.r.Context(), knowledge.AppIn(name), q.Get(knowledge.PickFind)
	l.Rows = knowledge.Rows(k.repo, nil, q, had)
	var app knowledge.App
	for _, a := range knowledge.Apps(repoOffered(ctx, k.s, k.repo)) {
		if a.Name == name {
			app = a
		}
	}
	src, found := sources.Default.Lookup(name)
	lister, lists := sources.ListerOf(src)
	switch {
	case !found || app.Name == "":
		l.Say = "Mergepace can't list the pages of that app. Paste its link instead."
		return l
	case app.Chooser != "":
		l.Say = app.Title + " picks documents in its own file chooser, on the workspace's Knowledge page. Come back here once they are picked."
		l.Connect = pageConnect(ctx, k, app.Chooser, app.Name)
		return l
	case !app.Connected:
		return notConnected(ctx, k, l, app, "")
	case !lists:
		l.Say = "Mergepace can't list the pages of " + app.Title + ". Paste its link instead."
		return l
	case !read && q.Get(knowledge.PickRead) == "":
		l.Say, l.Wait, l.Plain = knowledge.Reading(in, app.Title), pickAsk(k.repo, in, find, false), pickAsk(k.repo, in, find, true)
		return l
	}
	workspace, _ := repoWorkspace(ctx, k.s, k.repo)
	place := docconnect.Place{Workspace: workspace, Repo: k.repo, Private: isPrivate(integration.WithCaller(ctx, "page picker"), k.s, k.repo)}
	got := pagesFor(k.s, src, k.s.user(k.r)).List(ctx, lister, place, find, knowledge.PickMost)
	switch {
	case got.NotConnected:
		return notConnected(ctx, k, l, app, " any more")
	case got.Err != nil:
		l.Say = got.Err.Error()
		return l
	}
	l.Rows = append(l.Rows, knowledge.PageRows(name, got.Pages, q, had)...)
	l.Say = knowledge.PagesCounted(len(got.Pages), knowledge.PickMost, find)
	return l
}

// notConnected is the picker's list for app with no connection serving
// this repository (still says " any more" when it went meanwhile): Connect
// in a new tab for an admin, and the list asked for again on coming back.
func notConnected(ctx context.Context, k *knowledgeRead, l knowledge.PickList, app knowledge.App, still string) knowledge.PickList {
	l.Say = app.Title + " isn't connected for " + k.repo + still + "."
	if l.Connect = pageConnect(ctx, k, "Connect "+app.Title, app.Name); l.Connect != nil {
		l.Say += " Connect it (it opens in a new tab), then come back here: the list reads again."
	} else {
		l.Say += " Ask an admin of the workspace to connect it."
	}
	l.Again = pickAsk(k.repo, knowledge.AppIn(app.Name), k.r.URL.Query().Get(knowledge.PickFind), false)
	return l
}

// pageConnect is the way to connecting the app name on the workspace's
// Documents, for someone who may change this repository's rules; nil for
// anyone else, or when the workspace isn't known.
func pageConnect(ctx context.Context, k *knowledgeRead, label, name string) *ui.Action {
	ws, in := workspaceKeptIn(ctx, k.s, k.repo)
	if !in || k.view == nil || !k.view.CanEdit {
		return nil
	}
	return &ui.Action{Label: label, Href: docsSettingsLink(ws.Link) + "&connect=" + url.QueryEscape(name)}
}

// pagesFor lists src's pages through the workspace connections the
// server keeps, their secrets opened with its sealer, each call checked
// against the connection's scope and logged for by.
func pagesFor(s *Server, src sources.DocSource, by string) *docconnect.Pages {
	p := &docconnect.Pages{Client: s.pageClient}
	if st := s.connectionStore(); st != nil {
		p.Store = st
	}
	if sealer := s.Launch.Sealer; sealer != nil {
		p.Open = func(ctx context.Context, c store.Connection) (map[string]string, error) {
			return openSecrets(ctx, sealer, c)
		}
	}
	spec := src.Spec()
	p.Guard = func(c store.Connection, forRepo string) *integration.Guard {
		return levelGuard(s, spec, c, spec.Title+" for this workspace", "A workspace admin can widen it.", ownerOf(forRepo), forRepo, forRepo, by)
	}
	return p
}

// docFiles is GET /r/<owner>/<name>/knowledge/files: the picker's list for a
// search, for the people who may add a document here. It may wait for the
// code host, as nothing else on the page does.
func docFiles(s *Server) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		repo, ok := s.pathRepo(w, r)
		if !ok {
			return
		}
		if !isHX(r) { // the page has it open
			http.Redirect(w, r, knowledgeAt(repo, "docs2"), http.StatusSeeOther)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), codehost.ReadTimeout)
		defer cancel()
		k := readKnowledge(ctx, s, r.WithContext(ctx), repo)
		if k.view == nil || !k.view.CanEdit || !k.view.RefsShown || k.view.NoSignIn {
			http.Error(w, "Only the repository's admins can add documents.", http.StatusForbidden)
			return
		}
		docs, _ := k.docs(ctx)
		w.Header().Set("Cache-Control", "no-store")
		s.renderHX(w, r, tabKnowledge, "docpick-list", docList(k, r.URL.Query(), docs, true))
	}
}

// filesPanel lists what the last check found; the panel under it asks what
// Mergepace can't find out itself and has an agent add them.
func filesPanel(ctx context.Context, s *Server, r *http.Request, sp panelSpot, at panels.Page, list bool, p *ui.Panel) {
	f := filesNow(ctx, s, sp.repo)
	if f.row == nil {
		p.Cost = "Mergepace hasn't checked the files yet. It does so by itself within a few minutes."
		return
	}
	if f.view.Unread != "" {
		p.Note = "Mergepace can't say what is missing: " + f.view.Unread + "."
		return
	}
	if list {
		for _, x := range f.row.Files.Kinds {
			row := ui.Row{Title: knowledge.Upper(repoFileLabelOf(x.Kind)), Value: "There"}
			switch x.Status {
			case setupcheck.FileMissing:
				row.Value = "Missing"
			case setupcheck.FilePresent:
			default:
				row.Value, row.Line = "Can't check", x.Why
			}
			if by := f.view.By[x.Kind]; by != "" {
				row.Line = strings.TrimSpace("Required by " + by + ". " + row.Line)
			}
			if f.view.level(x.Kind) == config.RepoFileOff {
				row.Value = "Not looked for"
			}
			p.Rows = append(p.Rows, row)
		}
		for _, x := range f.view.Refused {
			p.Rows = append(p.Rows, ui.Row{Title: x})
		}
		if f.toAdd(ctx, s, sp.repo) > 0 && s.canEdit(ctx, r, sp.repo) {
			why, act := addFilesAction(ctx, s, r, sp.repo)
			p.Main, p.Cost = act, strings.TrimSpace(p.Cost+" "+why)
			p.Rare = slices.DeleteFunc(p.Rare, func(row ui.Row) bool { return row.ID == "feature-z_addfiles" })
		}
		return
	}
	tctx, cancel := context.WithTimeout(ctx, pageWait(knowledgeAskWait)) // who can own the code; typed without it
	defer cancel()
	task := s.repoFilesTaskFor(tctx, sp.repo, *f.row, &f.view)
	detail, _ := f.view.text(*f.row)
	p.Cost = repoFilesWords(detail, task)
	if task == nil || task.Nothing || p.Locked != "" {
		return
	}
	if task.State == repoTaskOpen {
		p.Save = &uiAction{Label: "See the task", Href: task.Href}
		if task.PR != "" {
			p.Second = &uiAction{Label: "See the pull request ↗", Href: task.PR}
		}
		return
	}
	if why, act := addFilesAction(ctx, s, r, sp.repo); why != "" {
		p.Main, p.Cost = act, why
		return
	}
	for _, q := range task.Fields {
		x := ui.PanelField{Name: q.Name, Label: q.Label, Hint: q.Hint, Placeholder: q.Placeholder, Multi: q.Multi}
		for _, o := range q.Options {
			x.Options = append(x.Options, ui.PanelOption{Value: o.Value, Text: o.Text})
		}
		p.Fields = append(p.Fields, x)
	}
	label := "Add them"
	if task.State == repoTaskClosed {
		label = "Make again"
	}
	p.Save = &uiAction{Label: label, Post: sp.base + "/setup/" + setupRepoFilesTask}
}

// toAdd is how many missing files an agent can add: none while its task is
// open, or while they can't be told.
func (f filesRead) toAdd(ctx context.Context, s *Server, repo string) int {
	b := s.ownList()
	if b == nil || f.row == nil || f.view.Unread != "" {
		return 0
	}
	if st, err := b.RepoFilesState(ctx, repo); err != nil || st.Open {
		return 0
	}
	return f.facts().Missing
}

// addFilesAction is the press that has an agent add the missing files. While
// no agent can start, why says so and act is what helps first.
func addFilesAction(ctx context.Context, s *Server, r *http.Request, repo string) (why string, act *ui.Action) {
	base := repoPath(repo)
	if ready := s.readyFor(ctx, repo); ready.Nobody() {
		return "An agent can add the missing files. " + ready.Title() + ".", ready.Action(base, s.canEdit(ctx, r, repo))
	}
	return "", &ui.Action{Label: "Have an agent add them", Href: knowledgeAt(repo, "z_addfiles"), Get: base + "/panel/z_addfiles", Target: "#panel", Primary: true}
}

// filesOffer is that offer on Today, for someone who may take it, until the
// first task for the files is made; nil for none.
func filesOffer(ctx context.Context, s *Server, r *http.Request, repo string) *uiRow {
	f := filesNow(ctx, s, repo)
	n := f.toAdd(ctx, s, repo)
	if n == 0 || s.readyFor(ctx, repo).Nobody() {
		return nil
	}
	if st, err := s.ownList().RepoFilesState(ctx, repo); err != nil || st.Ref != "" {
		return nil
	}
	if ok, err := s.editAccess(ctx, r, repo, false); err != nil || !ok {
		return nil
	}
	return &uiRow{Title: plural(n, "file is", "files are") + " missing that every repository should have", Line: "An agent can add them in one pull request, which you merge.",
		Pill: &uiPill{Text: "Setup"}, Action: needLink("Have an agent add them", knowledgeAt(repo, "z_addfiles")), NoRush: true}
}

// keptFolders are repo's top folders in the file list Mergepace keeps; none
// while it keeps none.
func keptFolders(s *Server, repo string) []pickerFolder {
	t, ok := s.trees().Cached(repo)
	if !ok {
		return nil
	}
	out := (&pickerTree{t.CutFolders(maxPickerFolders)}).under("", 1)
	return out[:min(len(out), maxFolderChoices)]
}

// featureAt is the feature of a panel's ID, where one of many things has the
// feature's ID, a dot and which one ("r1.p3"): f.ID is then the whole ID.
func featureAt(id string) (featurelist.Feature, bool) {
	if f, ok := featurelist.ByID(id); ok {
		return f, true
	}
	of, which, ok := strings.Cut(id, ".")
	f, known := featurelist.ByID(of)
	if !ok || !known || !f.Each || f.Page != featurelist.Knowledge && f.ID != reviewkindsui.KindID || which == "" || len(which) > 100 {
		return featurelist.Feature{}, false
	}
	f.ID = id
	return f, true
}

// ---- The pull request checklist -------------------------------------------

// The actions of the checklist's two panels ("What comes with a change",
// "Which files count as what"), at settings/merge as always.
const (
	checklistSave  = "checklist_save"
	checklistReset = "checklist_reset"
	// checklistFiles says the form is the second panel's.
	checklistFiles = "from_files"
)

// checklistView is what the form says: the lines, and the four pattern lists,
// one pattern a line.
type checklistView struct {
	Tests, Docs, ChangeNote           bool
	Code, TestFiles, DocsFiles, Notes string
}

// checklistVersion is the version of a repository's own checklist settings.
func checklistVersion(c *prchecks.Settings) string {
	b, _ := json.Marshal(c)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:12])
}

// checklistLines is a pattern list as the field shows it: one per line.
func checklistLines(list []string) string { return strings.Join(list, "\n") }

// checklistParse reads a field: one pattern per line, blanks skipped, each
// once.
func checklistParse(text string) []string {
	out := []string{}
	for _, line := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		if line = strings.TrimSpace(line); line != "" && !slices.Contains(out, line) {
			out = append(out, line)
		}
	}
	return out
}

// checklistLooser is the "Looser:" lines of going from the lines in force
// before to those after: each line turned off.
func checklistLooser(before, after prchecks.Options) []string {
	var out []string
	for _, l := range []struct {
		name, what string
		was, now   bool
	}{
		{"tests", "a pull request that changes code but no test file", before.Tests, after.Tests},
		{"docs", "a pull request that changes code but no docs file", before.Docs, after.Docs},
		{"change note", "a pull request that adds no change note", before.ChangeNote, after.ChangeNote},
	} {
		if l.was && !l.now {
			out = append(out, "Looser: the pull request checklist no longer reminds about "+l.what+" ("+l.name+" line off). It never held a merge, so merges are decided as before.")
		}
	}
	return out
}

// saveChecklist saves the checklist (action checklist_save, with tests, docs,
// change_note and the four lists; or checklist_reset, which goes back to what
// the levels above give), for an admin asked fresh. Each field is inherited
// from the level above until this repository sets it, and fields equal to what
// is in force keep what is saved. The checklist only reports, so the only
// looser change is turning a line off: it lists "Looser:" first and saves only
// once those exact lines come back confirmed.
func saveChecklist(s *Server, w http.ResponseWriter, r *http.Request, repo, action string) {
	id := "r2"
	if r.PostFormValue(checklistFiles) != "" {
		id = "z_listfiles"
	}
	post := repoPath(repo) + "/settings/merge"
	answer := func(code int, res panels.Result) {
		res.Post = post
		answerKnowledge(s, w, r, repo, id, code, res)
	}
	if ok, problem := s.mayEdit(r.Context(), r, repo); !ok {
		code := http.StatusServiceUnavailable
		if problem == "" {
			code, problem = http.StatusForbidden, "Nothing was saved: only the repository's admins can change this."
		}
		answer(code, panels.Result{Problem: problem})
		return
	}
	reset := action == checklistReset
	// The form as sent, kept in the answer whatever happens.
	sent := checklistView{Tests: r.PostFormValue("tests") == "1", Docs: r.PostFormValue("docs") == "1", ChangeNote: r.PostFormValue("change_note") == "1",
		Code: r.PostFormValue("code_files"), TestFiles: r.PostFormValue("test_files"), DocsFiles: r.PostFormValue("docs_files"), Notes: r.PostFormValue("change_note_files")}
	if !s.settingsReady() {
		answer(http.StatusServiceUnavailable, panels.Result{Problem: "Nothing was saved: saved settings are still loading. Try again in a minute."})
		return
	}
	version, confirm, by, at := r.PostFormValue("v"), postedConfirm(r), s.user(r), s.Now().UTC()
	var (
		stale, unchanged bool
		less             []string
		problem          error
		undo             []uiField
	)
	inForce, err := checklistWith(r.Context(), s, repo)
	if err != nil {
		answer(http.StatusServiceUnavailable, panels.Result{Problem: "Nothing was saved: " + err.Error(), Posted: r.PostForm})
		return
	}
	_, after, err := s.updateHeld(r.Context(), s.heldByOf(r), repo, func(st *settings.Settings) {
		stale, unchanged, less, problem = false, false, nil, nil
		if version != checklistVersion(st.PRChecklist) {
			stale = true
			return
		}
		was, err := inForce(st.PRChecklist)
		if err != nil {
			problem = err
			return
		}
		next := ownChecklist(st.PRChecklist)
		if reset {
			if st.PRChecklist == nil {
				unchanged = true
				return
			}
			next = nil
		} else {
			next = applyChecklistForm(next, was, sent)
			if next != nil {
				if problem = next.Problem(); problem != nil {
					return
				}
			}
		}
		now, err := inForce(next)
		if err != nil {
			problem = err
			return
		}
		if checklistVersion(next) == checklistVersion(st.PRChecklist) {
			unchanged = true
			return
		}
		if less = checklistLooser(was, now); len(less) > 0 && confirm != looserKey(less) {
			return // never looser without "Looser:" first
		}
		less = nil
		undo = checklistUndo(st.PRChecklist, was)
		st.PRChecklist, st.UpdatedBy, st.UpdatedAt = next, by, at
	})
	if err == nil && problem != nil {
		err = problem
	}
	switch {
	case err != nil:
		code, msg, held := heldRefused(err, http.StatusUnprocessableEntity)
		if !held {
			msg = "Nothing was saved. " + msg
		}
		answer(code, panels.Result{Problem: msg, Posted: r.PostForm})
		return
	case stale:
		answer(http.StatusConflict, panels.Result{Problem: panelStale})
		return
	case len(less) > 0:
		answer(http.StatusConflict, panels.Result{Ask: less, Say: looser.Of("pr_checklist"), Confirm: looserKey(less), Posted: r.PostForm})
		return
	case unchanged:
		answer(http.StatusOK, panels.Result{Note: levelUnchanged})
		return
	}
	s.Log.Info("settings saved", "repo", repo, "by", by, "setting", "pr_checklist")
	s.afterSettings(repo)
	s.forgetMerge(repo)
	s.queueRepoChecks(repo)
	undo = append(undo, uiField{Name: "v", Value: checklistVersion(after.PRChecklist)})
	if id != "r2" {
		undo = append(undo, uiField{Name: checklistFiles, Value: "1"})
	}
	answer(http.StatusOK, panels.Result{Saved: "what comes with a change", UndoBy: &uiAction{Post: post, Fields: undo}})
}

// checklistWith reads the levels above repo and returns what the checklist
// would be in force when the repository's own settings are own (nil: it sets
// none), so a reset is compared with what the workspace gives, not the server.
func checklistWith(ctx context.Context, s *Server, repo string) (func(own *prchecks.Settings) (prchecks.Options, error), error) {
	if !s.levelsOn(ctx) {
		return func(own *prchecks.Settings) (prchecks.Options, error) {
			st := settings.Settings{PRChecklist: own}
			return st.Apply(s.Settings.Base).PRChecklistInForce(), nil
		}, nil
	}
	chain, err := formChain(ctx, s, repo)
	if err != nil {
		return nil, err
	}
	c := &levelCall{ref: levels.Ref{Kind: levels.Repo, Name: repo}, chain: chain}
	return func(own *prchecks.Settings) (prchecks.Options, error) {
		var value any
		if own != nil && !own.IsZero() {
			value = own.Clean()
		}
		v, err := s.valueWith(c, mustSetting(levels.PRChecklist), value)
		if err != nil {
			return prchecks.Options{}, err
		}
		given, _ := v.(prchecks.Settings)
		return given.InForce(), nil
	}, nil
}

// checklistUndo is the form that puts the checklist back: what the levels
// above give when the repository had set nothing, else the fields as they
// were in force.
func checklistUndo(own *prchecks.Settings, was prchecks.Options) []uiField {
	if own == nil {
		return []uiField{{Name: "action", Value: checklistReset}}
	}
	on := func(b bool) string {
		if b {
			return "1"
		}
		return "0"
	}
	return []uiField{{Name: "action", Value: checklistSave}, {Name: "tests", Value: on(was.Tests)}, {Name: "docs", Value: on(was.Docs)}, {Name: "change_note", Value: on(was.ChangeNote)},
		{Name: "code_files", Value: checklistLines(was.CodeFiles)}, {Name: "test_files", Value: checklistLines(was.TestFiles)},
		{Name: "docs_files", Value: checklistLines(was.DocsFiles)}, {Name: "change_note_files", Value: checklistLines(was.NoteFiles)}}
}

// ownChecklist is a copy of the repository's own checklist settings to
// change (empty when it has none).
func ownChecklist(c *prchecks.Settings) *prchecks.Settings {
	if c == nil {
		return &prchecks.Settings{}
	}
	out := c.Clone()
	return &out
}

// applyChecklistForm puts the form's fields on own (the repository's own
// checklist settings, never nil here), where they differ from was, the
// checklist in force. nil when nothing is left set.
func applyChecklistForm(own *prchecks.Settings, was prchecks.Options, form checklistView) *prchecks.Settings {
	if form.Tests != was.Tests || form.Docs != was.Docs || form.ChangeNote != was.ChangeNote {
		// Each line explicitly, so one inherited "off" can't hide a line
		// turned on here.
		on := form.Tests || form.Docs || form.ChangeNote
		own.Enabled, own.Tests, own.Docs, own.ChangeNote = &on, &form.Tests, &form.Docs, &form.ChangeNote
	}
	for _, l := range []struct {
		text string
		was  []string
		to   *[]string
	}{{form.Code, was.CodeFiles, &own.CodeFiles}, {form.TestFiles, was.TestFiles, &own.TestFiles}, {form.DocsFiles, was.DocsFiles, &own.DocsFiles}, {form.Notes, was.NoteFiles, &own.ChangeNoteFiles}} {
		if list := checklistParse(l.text); !slices.Equal(list, l.was) {
			*l.to = list
		}
	}
	if own.IsZero() {
		return nil
	}
	return own
}

// receiptCounter is the saved receipts' use of the repositories (store.DB's
// ReferenceUses), found on the launcher store.
type receiptCounter interface {
	ReferenceUses(ctx context.Context, repos []string, since time.Time) (map[string]store.ReferenceUse, error)
}

// receiptUse is what the saved receipts of the repository say of the last 30
// days (one read of the database, never of another service). The zero Use
// when they can't be read: no number is then shown.
func (k *knowledgeRead) receiptUse(ctx context.Context) knowledge.Use {
	return receiptUses(ctx, k.s, []string{k.repo})[strings.ToLower(k.repo)]
}

// receiptUses is the use of each of repos in one query.
func receiptUses(ctx context.Context, s *Server, repos []string) map[string]knowledge.Use {
	c, ok := s.Launch.Store.(receiptCounter)
	if !ok || s.Now == nil {
		return nil
	}
	got, err := c.ReferenceUses(ctx, repos, s.Now().Add(-knowledge.UsedWindow))
	if err != nil {
		return nil
	}
	out := make(map[string]knowledge.Use, len(got))
	for repo, u := range got {
		out[repo] = knowledge.Use{Runs: u.Runs, Sent: u.Sent}
	}
	return out
}

// "Who gets it?" on a repository's Knowledge page (docs/design/knowledge/
// README.md, "Who gets it?"; #1552): each add panel asks whether only this
// repository gets what is added or everyone in its workspace, and a rule,
// document or skill of the repository's own moves to everyone in one save
// (store.DB.MoveRules), with one Undo. What may be offered is worked out
// from saved facts (repoScope); every save asks again, fresh, whether the
// person may change what everyone gets (houseRulesRefusal).

// repoScope is "Who gets it?" for the person on r on repo's page, with the
// workspace's level it saves at (nil, and the zero Scope, when repo is in
// none or it can't be read: then only this repository is offered).
func repoScope(ctx context.Context, s *Server, r *http.Request, repo string) (knowledge.Scope, *levelCall) {
	owner, _, _ := strings.Cut(repo, "/")
	if s.Settings == nil || !s.levelsOn(ctx) {
		return knowledge.Scope{}, nil
	}
	c, state, missing := s.readOrgCall(ctx, r, owner)
	if c == nil || state != nil || missing || c.ref.Kind != levels.Org {
		return knowledge.Scope{}, nil
	}
	sc := knowledge.Scope{Repo: repo, Workspace: c.target.Owner, Who: codeHostRoleWho(c)}
	if mo := s.levelWorkspaceOf(ctx, c); mo != nil && mo.org.Name != "" {
		sc.Workspace = mo.org.Name
	}
	repos := s.orgPageRepos(ctx, r, c)
	sc.Reach = len(repos)
	for _, x := range repos {
		// The visibility kept already, no read of the code host; one not
		// known counts as public (fail closed).
		if private, ok := s.knownPrivate(x); !ok || !private {
			sc.Public++
		}
	}
	sc.All = s.canEditLevel(ctx, r, c.target, false).OK
	return sc, c
}

// moveLevelVersion is the versions of the workspace's own rules and
// references a move was read at, as MoveFields carries them.
func moveLevelVersion(c *levelCall) string {
	return strconv.FormatInt(c.own.Version(levels.AgentRules), 10) + "-" + strconv.FormatInt(c.own.Version(levels.References), 10)
}

// scopeDesk puts "Who gets it?" on d for repo's panels, with what a move
// of one of the repository's own compares with.
func scopeDesk(ctx context.Context, s *Server, r *http.Request, repo string, d *knowledge.Desk) {
	sc, c := repoScope(ctx, s, r, repo)
	d.Scope = sc
	if c == nil {
		return
	}
	d.MoveLevel = moveLevelVersion(c)
	if st, ok := s.Settings.Get(repo); ok {
		d.MovePrint = store.RulesFingerprint(st.AgentRules, st.AgentReferences)
	}
}

// forAllPanel is the panel an add for everyone answers in, by the action
// the form sent.
func forAllPanel(action string) string {
	switch action {
	case agentRulesAddDoc:
		return knowledge.AddressID
	case agentRulesAddDocs:
		return "docs2"
	}
	return "addrule"
}

// forAllTarget is the workspace's level for an add or a move for everyone
// from repo's page, when the person on r may change what everyone gets,
// asked fresh; else the code and the problem to show after doing.
func forAllTarget(ctx context.Context, s *Server, r *http.Request, repo, doing string) (*levelCall, knowledge.Scope, int, string) {
	sc, c := repoScope(ctx, s, r, repo)
	if c == nil {
		return nil, sc, http.StatusServiceUnavailable, doing + ": Mergepace can't read what everyone in this repository's workspace gets just now. Try again in a minute, or add it for " + repo + " only."
	}
	if !sc.Asks() || !sc.All {
		why := sc.Only()
		if why == "" {
			why = repo + " is the only repository Mergepace keeps in its workspace, so only it gets it."
		}
		return nil, sc, http.StatusForbidden, doing + ". " + why
	}
	if code, why := houseRulesRefusal(ctx, s, r, c, "changing what everyone gets in"); code != 0 {
		return nil, sc, code, doing + why
	}
	return c, sc, 0, ""
}

// knowledgeForAll is an add panel of repo's page saving for everyone in
// its workspace (knowledge.ScopeAll): a rule agents are told, a document
// or skill, or those ticked in the picker, added to the workspace's own.
// The repository's admin check is made already (saveAgentRules).
func knowledgeForAll(s *Server, w http.ResponseWriter, r *http.Request, repo, action string) {
	id := forAllPanel(action)
	answer := func(code int, res panels.Result) { answerKnowledge(s, w, r, repo, id, code, res) }
	problem := func(code int, msg string) {
		if code == http.StatusServiceUnavailable {
			w.Header().Set("Retry-After", "60")
		}
		answer(code, panels.Result{Problem: msg, Posted: r.PostForm})
	}
	if action == agentRulesAdd && r.PostFormValue(knowledge.CheckField) == "yes" && strings.TrimSpace(r.PostFormValue(knowledge.WordsField)) != "" {
		answer(http.StatusOK, panels.Result{Posted: r.PostForm}) // its second step says the workspace's rules are told
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), pageWait(heldSaveWait))
	defer cancel()
	c, sc, code, why := forAllTarget(ctx, s, r, repo, "Nothing was saved")
	if c == nil {
		problem(code, why)
		return
	}
	setting, next, n, empty, why := forAllNext(ctx, s, r, c, repo, action)
	if why != "" {
		problem(http.StatusUnprocessableEntity, "Nothing was saved. "+why)
		return
	}
	ck, p := s.levelRulesChange(ctx, r, c, setting, next, n, empty, c.own.Version(setting))
	if p != nil {
		problem(p.code, "Nothing was saved. "+p.detail)
		return
	}
	if lines := ck.allLooser(); len(lines) > 0 && postedConfirm(r) != looserKey(lines) {
		answer(http.StatusOK, panels.Result{Ask: lines, Confirm: looserKey(lines), Post: repoPath(repo) + "/rules/agent-rules", Posted: r.PostForm})
		return
	}
	login, uid := s.userID(r)
	if p, _ := s.saveLevelChangesAs(ctx, heldBy{login: login, id: uid}, c, ck); p != nil {
		problem(p.code, "Nothing was saved. "+p.detail)
		return
	}
	s.Log.Info("settings saved", "owner", c.target.Owner, "by", s.user(r), "setting", string(setting), "from", repo)
	answer(http.StatusOK, panels.Result{Saved: "for everyone", Did: "Added for everyone in " + sc.Workspace + ". Agents get it from their next request."})
}

// forAllNext is the workspace's own list of setting after the add the form
// sent, with its length and its empty value; why says what is wrong with
// the form. Only the new rule or documents are read from the form: nothing
// it sends can change or remove what the workspace has.
func forAllNext(ctx context.Context, s *Server, r *http.Request, c *levelCall, repo, action string) (setting levels.Setting, next any, n int, empty any, why string) {
	switch action {
	case agentRulesAdd:
		words := strings.TrimSpace(r.PostFormValue(knowledge.WordsField))
		if words == "" {
			return "", nil, 0, nil, "Write the rule first."
		}
		own, _ := c.own.Level.Settings[levels.AgentRules].Value.([]agentrules.Block)
		blocks := nextBlocks(agentrules.Clean(own), agentRulesForm{newTitle: knowledge.Title(words), newText: words, newRoles: splitRoles(r.PostForm[knowledge.RoleField])})
		return levels.AgentRules, blocks, len(blocks), []agentrules.Block{}, ""
	case agentRulesAddDoc, agentRulesAddDocs:
		var f agentRulesForm
		if action == agentRulesAddDoc {
			ref := knowledge.PostedDoc(r.PostForm, repo, false) // a file named alone is this repository's
			if ref.Address == "" {
				return "", nil, 0, nil, "Give the address of the document first."
			}
			f.newRef = &ref
		} else if f.newRefs = knowledge.PickedDocs(r.PostForm); len(f.newRefs) == 0 {
			return "", nil, 0, nil, "Tick a document first."
		}
		if i := slices.IndexFunc(f.newRefs, func(ref agentrules.Reference) bool { return ref.IsSkill() && ref.When == "" }); i >= 0 {
			return "", nil, 0, nil, "Say when agents use " + f.newRefs[i].Name + "."
		}
		if widen, why := levelWidenStep(ctx, s, r, c, levelSpot{owner: c.target.Owner}, f); why != "" || widen != nil {
			// A page of another app reads through the workspace's own
			// connection, which is chosen on the workspace's page.
			return "", nil, 0, nil, "A page from another app is given to everyone on the workspace's Knowledge page, where its connection is chosen. Or add it for this repository only."
		}
		own, _ := c.own.Level.Settings[levels.References].Value.([]agentrules.Reference)
		refs, why := formReferences(agentrules.CleanReferences(own), f, c.target.Owner, "", s.Auth != nil)
		if why != "" {
			return "", nil, 0, nil, why
		}
		return levels.References, refs, len(refs), []agentrules.Reference{}, ""
	}
	return "", nil, 0, nil, "Reload the page and try again."
}

// knowledgeMoveRoute is where a move of repo's own posts.
func knowledgeMoveRoute(repo string) string { return repoPath(repo) + knowledge.MovePath }

// moveSame is when two rules or documents are the same for a move: as
// "Move it" finds them (levelrepeated.go).
func moveSame() knowledge.Same {
	return knowledge.Same{
		Rule: func(a, b agentrules.Block) bool { return ruleKey(a) == ruleKey(b) },
		Ref:  func(a, b agentrules.Reference) bool { return refKey(a) == refKey(b) },
	}
}

// moveLists are repo's own lists, st, and the workspace's own of c.
func moveLists(c *levelCall, rules []agentrules.Block, refs []agentrules.Reference) knowledge.Lists {
	allRules, _ := c.own.Level.Settings[levels.AgentRules].Value.([]agentrules.Block)
	allRefs, _ := c.own.Level.Settings[levels.References].Value.([]agentrules.Reference)
	return knowledge.Lists{HereRules: agentrules.Clean(rules), AllRules: agentrules.Clean(allRules),
		HereRefs: agentrules.CleanReferences(refs), AllRefs: agentrules.CleanReferences(allRefs)}
}

// knowledgeMove is POST /r/{owner}/{name}/knowledge/move: "Give it to
// everyone in <workspace>" on one of the repository's own told rules,
// documents or skills, and, with back, its Undo. It moves in one save
// (store.DB.MoveRules): added to the workspace's own and removed from the
// repository's, or the other way. The repository's admin check and whether
// the person may change what everyone gets are asked again here, fresh; a
// move of something that changed since it was read is refused, and one
// that makes the workspace's rules looser asks first.
func knowledgeMove(s *Server) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		repo, ok := s.pathRepo(w, r)
		if !ok {
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
		if err := r.ParseForm(); err != nil {
			http.Error(w, formTooLarge, http.StatusRequestEntityTooLarge)
			return
		}
		kind, key, back := r.PostFormValue(knowledge.MoveKind), r.PostFormValue(knowledge.MoveKey), r.PostFormValue(knowledge.MoveBack) != ""
		id := knowledge.Of(knowledge.ToldID, key)
		if kind == knowledge.ScopeDoc {
			id = "docs2"
		}
		problem := func(code int, msg string) {
			if code == http.StatusServiceUnavailable {
				w.Header().Set("Retry-After", "60")
			}
			// A rule's panel that moved says it isn't here any more,
			// under msg.
			answerKnowledge(s, w, r, repo, id, code, panels.Result{Problem: msg})
		}
		if s.Settings == nil {
			problem(http.StatusServiceUnavailable, "Nothing was moved: this server keeps no settings.")
			return
		}
		if ok, p := s.mayEdit(r.Context(), r, repo); !ok {
			if p != "" {
				problem(http.StatusServiceUnavailable, p)
				return
			}
			problem(http.StatusForbidden, "Nothing was moved: only the repository's admins can change its house rules.")
			return
		}
		if !s.settingsReady() {
			problem(http.StatusServiceUnavailable, "Nothing was moved: saved settings are still loading. Try again in a minute.")
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), pageWait(heldSaveWait))
		defer cancel()
		moveSave(s, ctx, w, r, repo, kind, key, back, problem)
	}
}

// moveSave is knowledgeMove once the repository's admin check passed.
func moveSave(s *Server, ctx context.Context, w http.ResponseWriter, r *http.Request, repo, kind, key string, back bool, problem func(int, string)) {
	c, sc, code, why := forAllTarget(ctx, s, r, repo, "Nothing was moved")
	if c == nil {
		problem(code, why)
		return
	}
	s.Settings.ReadFresh(repo) // another server copy's change is seen
	st, _ := s.Settings.Get(repo)
	fp := store.RulesFingerprint(st.AgentRules, st.AgentReferences)
	if r.PostFormValue(knowledge.MovePrint) != fp || r.PostFormValue(knowledge.MoveLevel) != moveLevelVersion(c) {
		problem(http.StatusConflict, "Nothing was moved: the rules of "+repo+" or of everyone in "+sc.Workspace+" changed since you opened this. Close this to see them as they are now.")
		return
	}
	addedBy := ""
	if _, uid := s.userID(r); uid != 0 {
		addedBy = strconv.FormatInt(uid, 10)
	}
	m, ok := knowledge.PlanMove(moveLists(c, st.AgentRules, st.AgentReferences), kind, key, back, addedBy, moveSame())
	if !ok {
		problem(http.StatusConflict, "Nothing was moved: it isn't there any more. Close this to see the page as it is now.")
		return
	}
	setting, next, n, empty := movedLevel(m)
	ck, p := s.levelRulesChange(ctx, r, c, setting, next, n, empty, c.own.Version(setting))
	if p != nil {
		problem(p.code, "Nothing was moved. "+p.detail)
		return
	}
	if lines := ck.allLooser(); len(lines) > 0 && postedConfirm(r) != looserKey(lines) {
		answerKnowledge(s, w, r, repo, movedPanel(s, r, repo, m, !back), http.StatusOK,
			panels.Result{Ask: lines, Confirm: looserKey(lines), Post: knowledgeMoveRoute(repo), Posted: r.PostForm})
		return
	}
	mover := s.rulesMover(c)
	if mover == nil {
		problem(http.StatusServiceUnavailable, repeatedNoDBText)
		return
	}
	where := "everyone in " + sc.Workspace
	summary := "Moved " + m.Noun() + " to " + where + "."
	if back {
		summary = "Moved " + m.Noun() + " back here from " + where + "."
	}
	mv := store.RulesMove{Level: c.ref, Who: s.heldByOf(r).who(), Change: ck.change, At: s.Now(), Summary: summary,
		Repos: []store.RulesMoveRepo{{Name: repo, Fingerprint: fp, Rules: m.HereRules, References: m.HereRefs}}}
	if err := mover.MoveRules(ctx, mv); err != nil {
		problem(moveFailed(s, repo, err))
		return
	}
	find := repeatedFind{kind: repeatedRule}
	if m.Kind == knowledge.ScopeDoc {
		find.kind = repeatedRef
	}
	s.repeatedMoved(ctx, r, c, repeatedMove{find: find, ck: ck, repos: mv.Repos})
	moveAnswer(s, ctx, w, r, repo, m, back, summary)
}

// movedLevel is the workspace's setting a move changes, its list after
// the move, the list's length and its empty value.
func movedLevel(m knowledge.Moved) (levels.Setting, any, int, any) {
	if m.Kind == knowledge.ScopeDoc {
		return levels.References, m.AllRefs, len(m.AllRefs), []agentrules.Reference{}
	}
	return levels.AgentRules, m.AllRules, len(m.AllRules), []agentrules.Block{}
}

// moveFailed is what a failed MoveRules says.
func moveFailed(s *Server, repo string, err error) (int, string) {
	var changed *store.RepoRulesChangedError
	var conflict *store.ConflictError
	var refused *store.RefusedError
	switch {
	case errors.As(err, &changed), errors.As(err, &conflict):
		return http.StatusConflict, "Nothing was moved: the rules changed since you opened this. Close this to see them as they are now."
	case errors.As(err, &refused):
		return http.StatusConflict, "Nothing was moved. " + refused.Error()
	}
	s.Log.Warn("knowledge: couldn't move", "repo", repo, "err", err)
	return http.StatusServiceUnavailable, repeatedFailedText
}

// moveAnswer is the panel after a move, saying what moved, with the Undo
// that moves it back (or, after an Undo, over again).
func moveAnswer(s *Server, ctx context.Context, w http.ResponseWriter, r *http.Request, repo string, m knowledge.Moved, back bool, summary string) {
	res := panels.Result{Saved: "moved", Did: summary + " Agents get it from their next request."}
	if _, c := repoScope(ctx, s, r, repo); c != nil {
		st, _ := s.Settings.Get(repo)
		fields := knowledge.MoveFields(m.Kind, m.Key(), store.RulesFingerprint(st.AgentRules, st.AgentReferences), moveLevelVersion(c))
		if !back {
			fields = append(fields, ui.Field{Name: knowledge.MoveBack, Value: "1"})
		}
		res.UndoBy = &ui.Action{Post: knowledgeMoveRoute(repo), Fields: fields}
	}
	answerKnowledge(s, w, r, repo, movedPanel(s, r, repo, m, back), http.StatusOK, res)
}

// movedPanel is the panel of what moved, where it is once here is true (the
// repository's own) or false (the workspace's): a rule's own panel, the
// list of documents for a document (one from the workspace has no panel of
// its own here).
func movedPanel(s *Server, r *http.Request, repo string, m knowledge.Moved, here bool) string {
	if m.Kind != knowledge.ScopeRule {
		return "docs2"
	}
	for _, x := range readKnowledge(r.Context(), s, r, repo).rules() {
		if !x.IsPrinciple() && (x.From == "") == here && x.Title == m.Block.Title && x.Text == m.Block.Text {
			return x.ID
		}
	}
	return knowledge.Of(knowledge.ToldID, m.Key())
}
