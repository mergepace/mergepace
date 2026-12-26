package web

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"html/template"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/access"
	"github.com/mergepace/mergepace/internal/invitemail"
	"github.com/mergepace/mergepace/internal/web/agentspage"
)

// The People tab (#4365, part 4e of #981; docs/design/access/README.md,
// "Screens"): who has which role at an organization or a project and why,
// Invite someone (a link, or emails), Grant (a login), Remove, and the open invite links
// with Withdraw. Every read and every change goes through the People API
// (people.go), so the page and the API check the caller the same way and
// write the same audit log; this file only asks it and shows the answer.
//
// The forms post without script, to /w/{owner}/people (or the project's
// address), and the answer is the tab again with what happened at the top.
// The invite page (/invite) is the one place that needs script: the link's
// token is after "#", which no server sees.

// orgTabPeople is the People tab.
const orgTabPeople = "people"

// peopleRoleChoices are the four roles in the words of the People tab.
var peopleRoleChoices = []peopleRole{
	{Key: "viewer", Name: "Viewer", Line: "Sees every repository's name, numbers, settings and task titles, never code"},
	{Key: "member", Name: "Member", Line: "Also pauses agents and groups repositories into projects"},
	{Key: "admin", Name: "Admin", Line: "Also makes rules stricter and gives Member and Viewer"},
	{Key: "owner", Name: "Owner", Line: "Also gives every role"},
}

// peopleRole is one role to pick.
type peopleRole struct {
	Key, Name, Line string
	// On is the one picked at first.
	On bool
}

// peopleView is the People tab.
type peopleView struct {
	// Post is where the tab's forms post.
	Post string
	// Problem is why the tab can't be shown (the People API's own
	// sentence, with who to ask).
	Problem string
	// CodeHost is the roles the code host gives, with "Change on GitHub".
	CodeHost *uiRow
	// Hosts is each person whose access comes from a code host, HostsNote
	// how much of it was read and when.
	Hosts []uiRow
	// Left says that people who left the company still have access there.
	Left      *uiNotice
	HostsNote string
	// People is each role given here; Invites the open invite links.
	People  []uiRow
	Invites []uiRow
	// Give and Invite are the roles the person may give, for the forms;
	// both empty makes the tab read-only (ReadOnly says why).
	Give, Invite []peopleRole
	// Email: this server can email the invites. Emails is what was typed,
	// kept when nothing was sent. GiveOpen opens the login form.
	Email    bool
	Emails   string
	GiveOpen bool
	ReadOnly string
	// Link is a new invite link, shown once.
	Link *peopleLink
	// Workspace is a project's tab: roles are given on the workspace only
	// (#808), so it leads there.
	Workspace *uiNotice
	// Moved tells an Owner once who now sees more and whose role was
	// capped when roles given on projects moved to the workspace (#808).
	Moved *uiNotice
	// Done is what the last change did.
	Done string
	// Failed is why the last change wasn't made.
	Failed string
	// Company is "Members sign in with …", on an organization's tab when
	// this server can set up company sign-ins (companysetup.go).
	Company *companyView
}

// peopleLink is an invite link just made.
type peopleLink struct {
	URL, Note string
}

// peopleAnswer is the People API's list, as the tab reads it.
type peopleAnswer struct {
	You      youOut      `json:"you"`
	CodeHost codeHostOut `json:"code_host"`
	People   []personOut `json:"people"`
	Invites  []inviteOut `json:"invites"`
	Detail   string      `json:"detail"`
	// FromCodeHosts is there for those who may give roles.
	FromCodeHosts *hostPeopleOut `json:"from_code_hosts"`
	CanEmail      bool           `json:"can_email"`
	// RolesMoved is there once for each Owner (rolesMovedOut).
	RolesMoved *rolesMovedOut `json:"roles_moved"`
}

// peopleSpot is the People API's level query for sp.
func peopleSpot(sp levelSpot) string {
	if sp.project != "" {
		return "project=" + url.QueryEscape(sp.project)
	}
	return "org=" + url.QueryEscape(sp.owner)
}

// mayInvite says whether the person on r sees Invite people at c's level:
// an owner on the code host (owner), or an Admin or Owner given in
// Mergepace. It only shows the button: the People API checks again.
func mayInvite(ctx context.Context, s *Server, r *http.Request, c *levelCall, owner bool) bool {
	level, known := grantLevel(c)
	if s.Auth == nil || !known {
		return false
	}
	if owner {
		return true
	}
	yes, err := s.grantCan(ctx, r, level, access.GrantMembers, c.target.Repo)
	return err == nil && yes
}

// peopleViaAPI sends the People API one request on behalf of r's person
// (their own sign-in, the same origin) and returns its status and JSON
// body. The page never reads or writes grants any other way.
func (s *Server) peopleViaAPI(r *http.Request, h http.Handler, method, path, query string, body any, id string) (int, []byte) {
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req := r.Clone(r.Context())
	req.Method = method
	req.URL = &url.URL{Path: path, RawQuery: query}
	req.RequestURI = path + "?" + query
	req.Body = http.NoBody
	if rd != nil {
		b, _ := io.ReadAll(rd)
		req.Body = io.NopCloser(bytes.NewReader(b))
		req.ContentLength = int64(len(b))
		req.Header.Set("Content-Type", "application/json")
	} else {
		req.ContentLength = 0
		req.Header.Del("Content-Type")
	}
	req.Header.Del("HX-Request")
	req.PostForm, req.Form = nil, nil
	if id != "" {
		req.SetPathValue("id", id)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec.Code, rec.Body.Bytes()
}

// fillLevelPeople builds the People tab for sp from the People API. res is
// what the last change did, when this page answers one.
func (s *Server) fillLevelPeople(r *http.Request, v *levelPage, sp levelSpot, res *peopleResult) {
	pv := &peopleView{Post: sp.base() + "/people"}
	v.People = pv
	if sp.project != "" {
		pv.Workspace = &uiNotice{Text: "Roles are given on the workspace: everyone with a role there sees this project too.",
			Action: &uiAction{Label: "Open People", Href: levelSpot{owner: sp.owner}.base() + "/people", Aria: "Open the workspace's People"}}
		return
	}
	if res != nil {
		pv.Done, pv.Failed, pv.Link, pv.Emails, pv.GiveOpen = res.done, res.failed, res.link, res.emails, res.giveOpen
	}
	code, raw := s.peopleViaAPI(r, s.peopleAPI(s.apiPeople), http.MethodGet, "/api/v1/levels/people", peopleSpot(sp), nil, "")
	var a peopleAnswer
	if err := json.Unmarshal(raw, &a); err != nil || code != http.StatusOK {
		pv.Problem = a.Detail
		if pv.Problem == "" {
			pv.Problem = peopleReadText
		}
		return
	}
	if m := a.RolesMoved; m != nil && m.Text != "" {
		pv.Moved = &uiNotice{Text: m.Text, Action: &uiAction{Label: "Check People", Href: "#given-title", Aria: "Check who has a role given in Mergepace"}}
	}
	if a.CodeHost.Who != "" {
		row := uiRow{Title: a.CodeHost.Who, Line: "Owner, from " + hostName}
		if org := v.Owner; org != "" {
			row.Line = "Owner of " + org + ", from " + hostName
		}
		if org := v.Owner; org != "" {
			row.Action = &uiAction{Label: a.CodeHost.Change + " ↗", Href: s.webBase() + "/orgs/" + url.PathEscape(org) + "/people", Aria: a.CodeHost.Change + ": who owns " + org}
		}
		pv.CodeHost = &row
	}
	fillHostPeople(pv, a.FromCodeHosts, s.Now())
	for _, p := range a.People {
		who := p.Name
		if p.Group != "" && who != "" {
			who = "Group " + who
		}
		if who == "" {
			who = "Group " + p.Group
		}
		row := uiRow{Title: who, Line: p.Why, Pill: &uiPill{Text: roleName(cmp.Or(p.HostRole, p.Role))}}
		if p.Account != "" && len(a.You.CanGive) > 0 {
			row.Action = &uiAction{Label: "Remove", Aria: "Remove " + who, Post: pv.Post, Target: "#people", Swap: "outerHTML",
				Fields: []uiField{{Name: "act", Value: "remove"}, {Name: "account", Value: p.Account}}}
		}
		row.Extra = ownsHTML(p, sp)
		pv.People = append(pv.People, row)
	}
	for _, inv := range a.Invites {
		title, line, what := "Invite link for "+roleName(inv.Role), "made by ", "the invite link for "+roleName(inv.Role)
		if inv.Email != "" {
			title, line, what = inv.Email, roleName(inv.Role)+", emailed by ", "the invite for "+inv.Email
		}
		row := uiRow{Title: title, Line: line + inv.By + ", works once, until " + whenText(inv.Expires),
			Action: &uiAction{Label: "Withdraw", Aria: "Withdraw " + what, Post: pv.Post, Target: "#people", Swap: "outerHTML",
				Fields: []uiField{{Name: "act", Value: "withdraw"}, {Name: "invite", Value: strconv.FormatInt(inv.ID, 10)}}}}
		pv.Invites = append(pv.Invites, row)
	}
	picked := "member"
	if res != nil && res.role != "" {
		picked = res.role
	}
	pv.Email = a.CanEmail
	pv.Give = pickRoles(a.You.CanGive, picked)
	pv.Invite = pickRoles(a.You.CanInvite, picked)
	if len(pv.Give) == 0 {
		pv.ReadOnly = "Only an Admin or Owner of " + v.Place + " can give or remove roles."
	}
	if sp.project == "" && s.companySetupAvailable() {
		var ask *companyAsk
		if res != nil {
			ask = res.company
		}
		pv.Company = s.companyViewOf(r, sp, pv.Post, ask)
	}
}

// fillHostPeople shows who has access from the code hosts: once they are
// listed, "The owners of acme" says nothing more.
func fillHostPeople(pv *peopleView, l *hostPeopleOut, now time.Time) {
	if l == nil {
		return
	}
	left := 0
	for _, p := range l.People {
		pv.Hosts = append(pv.Hosts, uiRow{Title: p.Name, Line: p.Why, Pill: &uiPill{Text: roleName(p.Role)}})
		if p.Left {
			left++
		}
	}
	if left > 0 {
		has := " have"
		if left == 1 {
			has = " has"
		}
		pv.Left = &uiNotice{Tone: toneWarn, Text: countText(left, "person who left the company still", "people who left the company still") + has + " access on the code host. Take it away there: Mergepace never does."}
	}
	switch {
	case l.Read == nil:
		pv.HostsNote = "Mergepace is reading who has access. Reload the page in a minute."
		return
	case l.Of == 0:
		pv.HostsNote = "Mergepace found no repository of this workspace to read who has access from. Install Mergepace on one, or reload the page in a minute."
		return
	case l.Repos < l.Of:
		pv.HostsNote = fmt.Sprintf("From %d of %d repositories, read %s.", l.Repos, l.Of, agoText(now.Sub(*l.Read)))
	default:
		pv.HostsNote = "Read " + agoText(now.Sub(*l.Read)) + "."
	}
	pv.HostsNote += " Change it on the code host: Mergepace follows."
}

// roleName is the role as people read it ("member" → "Member").
func roleName(role string) string {
	for _, c := range peopleRoleChoices {
		if c.Key == role {
			return c.Name
		}
	}
	return role
}

// pickRoles are the roles to choose from: keys in the order of the four
// roles, with picked on at first, or else Member (the role most people are
// given), or the first one.
func pickRoles(keys []string, picked string) []peopleRole {
	var out []peopleRole
	for _, c := range peopleRoleChoices {
		for _, k := range keys {
			if k == c.Key {
				out = append(out, c)
			}
		}
	}
	for _, want := range []string{picked, "member"} {
		if i := slices.IndexFunc(out, func(c peopleRole) bool { return c.Key == want }); i >= 0 {
			out[i].On = true
			return out
		}
	}
	if len(out) > 0 {
		out[0].On = true
	}
	return out
}

// peopleResult is what a change on the People tab did.
type peopleResult struct {
	done, failed string
	link         *peopleLink
	// emails and role are what was typed and picked, when nothing was
	// changed; giveOpen opens the login form, when it was that one.
	emails, role string
	giveOpen     bool
	// company is what a change of the company sign-in did, when it was one.
	company *companyAsk
}

// peoplePost handles the tab's forms: give a role (act=grant, login and
// role), remove one (act=remove, account), make an invite link
// (act=invite, role), email some (act=invite-email, role and emails) and
// withdraw one (act=withdraw, invite). Each is one
// People API call; the answer is the tab again.
func (s *Server) peoplePost(project bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sp := levelSpot{owner: r.PathValue("owner")}
		if project {
			sp.project = r.PathValue("project")
			if !projectIDShape(sp.project) {
				s.notFound(w, r)
				return
			}
		}
		if err := r.ParseForm(); err != nil {
			http.Error(w, "Mergepace couldn't read this form. Reload the page and try again.", http.StatusBadRequest)
			return
		}
		q := peopleSpot(sp)
		const api = "/api/v1/levels/people"
		var (
			code int
			raw  []byte
			done string
			link *peopleLink
		)
		role := strings.TrimSpace(r.PostForm.Get("role"))
		if act := r.PostForm.Get("act"); strings.HasPrefix(act, "company-") && !project {
			code, res := s.companyPost(r, sp, act)
			w.Header().Set("Cache-Control", "no-store")
			s.renderLevelPeople(w, r, sp, code, res)
			return
		}
		switch r.PostForm.Get("act") {
		case "grant":
			login := strings.TrimSpace(r.PostForm.Get("login"))
			code, raw = s.peopleViaAPI(r, s.peopleAPI(s.apiPeopleGrant), http.MethodPost, api, q, map[string]string{"login": login, "role": role}, "")
			done = fmt.Sprintf("%s now has the %s role here.", strings.TrimPrefix(login, "@"), roleName(role))
		case "remove":
			code, raw = s.peopleViaAPI(r, s.peopleAPI(s.apiPeopleRemove), http.MethodDelete, api, q+"&account="+url.QueryEscape(r.PostForm.Get("account")), nil, "")
			done = "Removed. They keep any role the code host gives them."
		case "invite":
			code, raw = s.peopleViaAPI(r, s.peopleAPI(s.apiPeopleInvite), http.MethodPost, api+"/invites", q, map[string]string{"role": role}, "")
			var out struct{ Link, Note string }
			if json.Unmarshal(raw, &out) == nil && out.Link != "" {
				link = &peopleLink{URL: out.Link, Note: out.Note}
			}
			done = "Invite link made. Copy it now: it is shown only this once."
		case "invite-email":
			emails := invitemail.Split(r.PostForm.Get("emails"))
			if len(emails) > invitemail.AtOnce {
				// Within the call's size; the API refuses it in its words.
				emails = emails[:min(len(emails), 2*invitemail.AtOnce)]
			}
			code, raw = s.peopleViaAPI(r, s.peopleAPI(s.apiPeopleInvite), http.MethodPost, api+"/invites", q, map[string]any{"role": role, "emails": append([]string{}, emails...)}, "")
			done = emailedText(raw)
		case "withdraw":
			id := r.PostForm.Get("invite")
			code, raw = s.peopleViaAPI(r, s.peopleAPI(s.apiPeopleWithdraw), http.MethodDelete, api+"/invites/"+url.PathEscape(id), q, nil, id)
			done = "The invite link no longer works."
		default:
			http.Error(w, "Mergepace didn't know what to do with this form. Reload the page and try again.", http.StatusBadRequest)
			return
		}
		res := &peopleResult{done: done, link: link}
		status := http.StatusOK
		if code >= 300 {
			var p struct{ Detail string }
			_ = json.Unmarshal(raw, &p)
			res.done, res.link = "", nil
			res.role, res.emails, res.giveOpen = role, r.PostForm.Get("emails"), r.PostForm.Get("act") == "grant"
			res.failed = p.Detail
			if res.failed == "" {
				res.failed = peopleSaveText
			}
			status = code
		}
		w.Header().Set("Cache-Control", "no-store")
		s.renderLevelPeople(w, r, sp, status, res)
	}
}

// emailedText says what emailing invites did, from the API's answer.
func emailedText(raw []byte) string {
	var out struct {
		Sent, Failed, Sending []string
		Note                  string
	}
	_ = json.Unmarshal(raw, &out)
	if len(out.Sending) > 0 {
		return out.Note
	}
	text := "Invited " + strings.Join(out.Sent, ", ") + ". Each link works once, for 7 days."
	if len(out.Failed) > 0 {
		text += " The email to " + strings.Join(out.Failed, ", ") + " couldn't be sent, so check the address and send it again."
	}
	return text
}

// renderLevelPeople shows the People tab with what a change did.
func (s *Server) renderLevelPeople(w http.ResponseWriter, r *http.Request, sp levelSpot, code int, res *peopleResult) {
	s.renderLevelTab(w, r, sp, orgTabPeople, code, nil, "", nil, res, nil)
}

// peoplePageRoutes adds the People tab and its forms (the invite page is
// added with the organization's pages: levelPagesRoutes).
func (s *Server) peoplePageRoutes(mux *http.ServeMux) {
	mux.Handle("GET /w/{owner}/people", s.orgUI(s.ownerPage(orgTabPeople)))
	mux.Handle("GET /w/{owner}/p/{project}/people", s.orgUI(s.projectPage(orgTabPeople)))
	mux.Handle("POST /w/{owner}/people", s.settingsUI(s.peoplePost(false)))
	mux.Handle("POST /w/{owner}/p/{project}/people", s.settingsUI(s.peoplePost(true)))
}

// invitePage is the page an invite link opens. It is the same for every
// link and holds nothing: the token is after "#", so the page's script
// reads it in the browser and posts it to the People API when the person
// presses Join. Without sign-in the page asks to sign in first and the
// script keeps the token for the way back.
func (s *Server) invitePage(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	var in *inviteView
	switch {
	case s.Auth == nil || s.People == nil:
		in = &inviteView{Problem: peopleNoSignInText}
		if s.Auth != nil {
			in.Problem = peopleNoDBText
		}
	case s.Auth.Current(r) == nil:
		in = &inviteView{SignIn: "/login?next=" + url.QueryEscape(invitePath)}
	default:
		in = &inviteView{Join: true}
	}
	s.render(w, "invite", "layout.html", s.page(r, pageData{Title: "Join with an invite link", Invite: in}))
}

// inviteView is the invite page.
type inviteView struct {
	// Problem says why no link can be used here.
	Problem string
	// SignIn is where to sign in first; Join is set when signed in.
	SignIn string
	Join   bool
}

// ownsHTML is a person's "what they own here": one line ("Added 2
// launchers, made 3 access keys, 1 connection") folded open to the list,
// each with a link to where it is managed. Empty when they own nothing
// here. When it couldn't be read, the line says so and what to do. Built
// from the People API's answer only; never a secret or a key.
func ownsHTML(p personOut, sp levelSpot) template.HTML {
	if p.OwnsUnread {
		return `<p class="hint">Mergepace couldn't read what this person owns just now. Reload the page in a minute.</p>`
	}
	o := p.Owns
	if o == nil {
		return ""
	}
	var parts []string
	if n := len(o.Launchers) + o.LaunchersMore; n > 0 {
		parts = append(parts, "added "+countText(n, "launcher", "launchers"))
	}
	if n := len(o.Keys) + o.KeysMore; n > 0 {
		parts = append(parts, "made "+countText(n, "access key", "access keys"))
	}
	if n := len(o.Connections) + o.ConnectionsMore; n > 0 {
		parts = append(parts, countText(n, "connection", "connections"))
	}
	if len(parts) == 0 {
		return ""
	}
	line := strings.Join(parts, ", ")
	line = strings.ToUpper(line[:1]) + line[1:]
	e := template.HTMLEscapeString
	link := func(href, text string) string { return `<a href="` + e(href) + `">` + e(text) + `</a>` }
	more := func(n int) string {
		if n == 0 {
			return ""
		}
		return "<li>and " + e(strconv.Itoa(n)) + " more</li>"
	}
	var b strings.Builder
	b.WriteString(`<details class="owns"><summary>` + e(line) + `</summary>`)
	if len(o.Launchers)+o.LaunchersMore > 0 {
		b.WriteString(`<p><strong>Launchers</strong></p><ul>`)
		for _, l := range o.Launchers {
			href := sp.base() + "/rules"
			if l.Repo != "" {
				href = agentsAt(l.Repo, agentspage.Connections)
			}
			b.WriteString("<li>" + e(l.Kind+" for "+strings.Join(l.Roles, ", ")+" in "+l.Where) + " · " + link(href, "How agents start") + "</li>")
		}
		b.WriteString(more(o.LaunchersMore) + "</ul>")
	}
	if len(o.Keys)+o.KeysMore > 0 {
		b.WriteString(`<p><strong>Access keys</strong></p><ul>`)
		for _, k := range o.Keys {
			name := k.Name
			if name == "" {
				name = k.ID
			}
			kind := "access key"
			if k.RepoOwned {
				kind = "repository-owned access key"
			}
			b.WriteString("<li>" + e(name+", "+kind+" in "+k.Repo) + " · " + link(agentsAt(k.Repo, agentspage.Keys), "Working access keys") + "</li>")
		}
		b.WriteString(more(o.KeysMore) + "</ul>")
	}
	if len(o.Connections)+o.ConnectionsMore > 0 {
		b.WriteString(`<p><strong>Connections</strong></p><ul>`)
		for _, c := range o.Connections {
			href := sp.base() + "/rules"
			if c.Repo != "" {
				href = repoPath(c.Repo) + "/rules"
			}
			b.WriteString("<li>" + e(c.Integration+" in "+c.Where) + " · " + link(href, "Rules") + "</li>")
		}
		b.WriteString(more(o.ConnectionsMore) + "</ul>")
	}
	b.WriteString("</details>")
	return template.HTML(b.String())
}

// countText is "1 launcher", "2 launchers".
func countText(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return strconv.Itoa(n) + " " + many
}
