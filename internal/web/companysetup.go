package web

// "Members sign in with …" (#5330, part 5 of #982;
// docs/design/access/README.md, "Where they're set up", "An organization
// can require its sign-in", "Screens" and "Words on screen"): an
// organization's own sign-in, set up on its People tab.
//
//   - GET /api/v1/levels/company-sign-in?org={owner}: the sign-in that is
//     set (its settings, never its secret: only whether one is saved),
//     whether members must use it, Mergepace's return address for it, and
//     whether the caller may change it (who_can says who may when not);
//   - PUT …: set or change it ({"options": {…}, "client_secret": "…",
//     "required": false}); a client secret left out keeps the saved one;
//   - DELETE …: remove it;
//   - POST …/test: read the provider's settings document through the
//     adapter ({"options": {…}}), saving nothing.
//
// Only an owner of the organization on the code host, with a code host
// sign-in in this session, may test, set, change or remove it: never a
// grant (not even Owner by grant), never a session signed in only with a
// company. Every save tests the provider first. Changing the sign-in
// address or the allowed tenants ends every group grant that came through
// the old one, and turning "Require this sign-in" off (or removing a
// sign-in that required it) makes access looser: each is listed first
// and needs "confirm": true. Each change is in the organization's audit
// log, written with it (internal/store). On a server that sells plans,
// setting one up for the first time (test and save) needs a plan that
// includes company sign-in (#719, planIncludes); one already set keeps
// working, and its Owner can still change and remove it whatever the
// plan, with "Require this sign-in" as it was. The secret is sealed
// (secret.Sealer) under the provider config's ID and never returned,
// logged or shown again.

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"encoding/json"

	"github.com/mergepace/mergepace/internal/access"
	"github.com/mergepace/mergepace/internal/agentrules/sources"
	"github.com/mergepace/mergepace/internal/docconnect"
	"github.com/mergepace/mergepace/internal/identity/oidc"
	"github.com/mergepace/mergepace/internal/integration/plans"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/orglimits"
	"github.com/mergepace/mergepace/internal/scim"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/workspaces"
)

// CompanySetupStore keeps organizations' own sign-ins for their People
// tab (store.DB).
type CompanySetupStore interface {
	WorkspaceOfAccount(ctx context.Context, host, ownerID string) (workspaces.Workspace, bool, error)
	CompanySignInOf(ctx context.Context, orgID string) (store.CompanySignIn, bool, error)
	SaveCompanySignIn(ctx context.Context, c store.CompanySignIn) (bool, error)
	RemoveCompanySignIn(ctx context.Context, orgID string, by store.Who, at time.Time) (bool, error)
	CompanyGroupGrants(ctx context.Context, provider string) ([]store.Grant, int, error)
	CompanyGroups(ctx context.Context, provider string) ([]store.CompanyGroup, error)
	GrantGroup(ctx context.Context, workspace, group, role string, by store.Who, at time.Time) (store.GrantChange, error)
	RemoveGroupGrant(ctx context.Context, workspace, group string, by store.Who, at time.Time) (bool, error)
	CompanySyncOf(ctx context.Context, workspace string) (store.CompanySync, bool, error)
	StartCompanySync(ctx context.Context, workspace string, by store.Who, at time.Time) (string, error)
	StopCompanySync(ctx context.Context, workspace string, by store.Who) (bool, error)
}

// companySetupPath is the company sign-in's API.
const companySetupPath = "/api/v1/levels/company-sign-in"

// companyEndsShown is the most ended group grants a confirmation names;
// the rest are counted.
const companyEndsShown = 10

// Sentences of the company sign-in's setup.
const (
	companyOrgOnlyText   = "A company sign-in is set on a workspace. Use ?org={owner}."
	companyOffText       = "Company sign-in isn't available on this server: whoever runs it turns on sign-in with GitHub with a database and sets MERGEPACE_TOKEN_KEY (docs/company-sign-in.md)."
	companyNoOrgText     = "A company sign-in belongs to a workspace in Mergepace, and %s isn't part of one yet. Whoever runs this server lists it under orgs: in the server's settings file (docs/guide/reference/settings-file.md#organizations)."
	companyOwnerText     = "Only an owner of %s on %s, signed in with %s, can set up or change its company sign-in. Ask the owners of %s on %s."
	companyGitHubText    = "Sign in with %s to change the company sign-in: only an owner of %s on %s can."
	companySecretText    = "Paste the client secret of the app you made for Mergepace, then save again."
	companyNothingText   = "%s has no company sign-in, so there is nothing to remove."
	companyGroupRoleText = "Pick a role for the group: viewer, member or admin. Owner is given to a person by name."
	companyConfirmText   = "Nothing was changed yet. Check what this does, then confirm."
	companyUnsealText    = "Mergepace can't open the saved client secret: paste it again, then save."
	companySealText      = "Mergepace couldn't seal the client secret just now, so nothing was changed. Try again in a minute."
	companyCantTestText  = "Mergepace couldn't read your company's sign-in: %s"
)

// companySetupRoutes adds the company sign-in's API.
func (s *Server) companySetupRoutes(mux *http.ServeMux) {
	linkHostRoutes(s, mux) // the other sign-ins a person links (accountlink.go)
	mux.Handle("GET "+companySetupPath, s.peopleAPI(s.apiCompanyRead))
	mux.Handle("PUT "+companySetupPath, s.peopleAPI(s.apiCompanySave))
	mux.Handle("DELETE "+companySetupPath, s.peopleAPI(s.apiCompanyRemove))
	mux.Handle("POST "+companySetupPath+"/test", s.peopleAPI(s.apiCompanyTest))
	mux.Handle("POST "+companySetupPath+"/sync", s.peopleAPI(apiCompanySyncStart(s)))
	mux.Handle("DELETE "+companySetupPath+"/sync", s.peopleAPI(apiCompanySyncStop(s)))
	mux.Handle("PUT "+companySetupPath+"/groups", s.peopleAPI(apiCompanyGroup(s)))
	mux.Handle("DELETE "+companySetupPath+"/groups", s.peopleAPI(apiCompanyGroupRemove(s)))
}

// companySetupAvailable is whether organizations' sign-ins can be set up
// here: sign-in with GitHub keeping sessions in the database, the
// adapter, the store and the sealer.
func (s *Server) companySetupAvailable() bool {
	return s.companyAvailable() && s.CompanySetup != nil && s.Launch.Sealer != nil
}

// companyOrg is the organization in Mergepace that lv (an organization
// level) belongs to. It answers the call itself (ok false) when there is
// none or it can't be read; none is answered only for a change (read
// says it in the answer instead: org nil, ok true).
func (s *Server) companyOrg(w http.ResponseWriter, r *http.Request, lv *peopleLevel, read bool) (*workspaces.Workspace, bool) {
	if !s.companySetupAvailable() {
		writeProblem(w, http.StatusServiceUnavailable, companyOffText, nil)
		return nil, false
	}
	if lv.ref.Kind != levels.Org {
		writeProblem(w, http.StatusBadRequest, companyOrgOnlyText, nil)
		return nil, false
	}
	o, ok, err := s.CompanySetup.WorkspaceOfAccount(r.Context(), lv.call.orgHost, lv.call.orgOwnerID)
	switch {
	case err != nil:
		s.peopleFailed(w, "company sign-in: read the organization", err, peopleReadText)
		return nil, false
	case !ok && read:
		return nil, true
	case !ok:
		writeProblem(w, http.StatusConflict, fmt.Sprintf(companyNoOrgText, lv.org), nil)
		return nil, false
	}
	return &o, true
}

// planIncludes is whether org's workspace's plan includes f
// (orglimits.Limits.Includes): with no plan provider on this server, yes.
func planIncludes(ctx context.Context, caps orglimits.Limits, p Plans, org string, f plans.Feature) orglimits.Inclusion {
	var src orglimits.PlanSource
	if p.Provider != nil && p.Store != nil {
		src = p.Store.PlanOf
	}
	return caps.Includes(ctx, org, f, src)
}

// planRefused answers a call its plan doesn't allow (in: NotIncluded or
// Unread), in plain words: what is missing and who can change the plan,
// or to try again in a minute. False (nothing written) when in is
// Included.
func planRefused(w http.ResponseWriter, org string, f plans.Feature, in orglimits.Inclusion) bool {
	switch in {
	case orglimits.Included:
		return false
	case orglimits.NotIncluded:
		writeProblem(w, http.StatusForbidden, orglimits.MissingText(org, f, in), map[string]any{"plan_link": orglimits.PlanLink})
	default:
		w.Header().Set("Retry-After", "60")
		writeProblem(w, http.StatusServiceUnavailable, orglimits.MissingText(org, f, in), nil)
	}
	return true
}

// planNotice is the notice a page shows in place of what org's plan
// doesn't include (nil when it does): a link to Settings › Plan, or for a
// plan that can't be read, to try again.
func planNotice(org string, f plans.Feature, in orglimits.Inclusion) *uiNotice {
	if in == orglimits.Included {
		return nil
	}
	return uiToneNotice(planNoticeTone(in), orglimits.MissingText(org, f, in), planNoticeAction(in))
}

// planNoticeTone is the notice's tone: neutral for a plan without it, a
// warning for one that can't be read.
func planNoticeTone(in orglimits.Inclusion) string {
	if in == orglimits.Unread {
		return "warn"
	}
	return ""
}

// planNoticeAction is the notice's one next step: Settings › Plan for a
// plan without it; none for one that can't be read (try again later).
func planNoticeAction(in orglimits.Inclusion) *uiAction {
	if in == orglimits.NotIncluded {
		return &uiAction{Label: "Open Settings › Plan", Href: orglimits.PlanLink}
	}
	return nil
}

// companySetupOwner is whether the caller may change lv's company sign-in: an
// owner of the organization on the code host, by the code host role alone
// (grants never count), with a code host sign-in in this session; fresh
// for a change. When not, why says who may, in plain words. err is set
// when the code host couldn't answer.
func (s *Server) companySetupOwner(r *http.Request, p peopleCaller, lv *peopleLevel, fresh bool) (ok bool, why string, err error) {
	if p.company || p.u.Session == nil || !p.u.Session.CodeHost || p.u.ID <= 0 {
		return false, fmt.Sprintf(companyGitHubText, hostName, lv.org, hostName), nil
	}
	role, err := s.peopleCheck(p, lv).Role(r.Context(), p.who(), lv.level, fresh)
	if err != nil {
		return false, "", err
	}
	if role < access.Owner {
		return false, fmt.Sprintf(companyOwnerText, lv.org, hostName, hostName, lv.org, hostName), nil
	}
	return true, "", nil
}

// mayChangeCompany answers the call itself (false) unless the caller may
// change lv's company sign-in, read fresh.
func (s *Server) mayChangeCompany(w http.ResponseWriter, r *http.Request, p peopleCaller, lv *peopleLevel) bool {
	ok, why, err := s.companySetupOwner(r, p, lv, true)
	switch {
	case errors.Is(err, errNoMembersRead):
		writeProblem(w, http.StatusForbidden, noMembersReadText(lv.org), nil)
	case err != nil:
		s.Log.Warn("company sign-in: access check", "level", lv.ref.ID, "err", err)
		w.Header().Set("Retry-After", "60")
		writeProblem(w, http.StatusServiceUnavailable, accessCheckFailed, nil)
	case !ok:
		writeProblem(w, http.StatusForbidden, why, nil)
	}
	return err == nil && ok
}

// companyOut is the company sign-in as the API answers it: never its
// secret.
type companyOut struct {
	// Org is the organization's name in Mergepace, the one people type on
	// the Sign in page; "" when lv belongs to none (NoOrg says so).
	Org   string `json:"org"`
	NoOrg string `json:"no_org,omitempty"`
	// Method is the sign-in method's name people see.
	Method string `json:"method"`
	// Set is whether one is set; Options its settings then.
	Set     bool              `json:"set"`
	Options map[string]string `json:"options"`
	// SecretSet is whether a client secret is saved (it is never shown).
	SecretSet bool `json:"secret_set"`
	// Required is whether members must sign in with it.
	Required bool       `json:"required"`
	SetBy    string     `json:"set_by,omitempty"`
	SetAt    *time.Time `json:"set_at,omitempty"`
	// ReturnAddress is Mergepace's own return address, to give the app.
	ReturnAddress string `json:"return_address"`
	// GroupGrants is how many group grants came through it.
	GroupGrants int `json:"group_grants"`
	// Groups are the groups with a role; Seen the others the sign-in told
	// of, for an Owner to pick (CanGroup).
	Groups   []companyGroupOut `json:"groups,omitempty"`
	Seen     []companyGroupOut `json:"groups_seen,omitempty"`
	CanGroup bool              `json:"can_group,omitempty"`
	// Sync is "Keep people in sync", for whoever may change the company
	// sign-in; nil when this server doesn't offer it.
	Sync *companySyncOut `json:"sync,omitempty"`
	// CanChange is whether the caller may change it; WhoCan says who may
	// when not.
	CanChange bool   `json:"can_change"`
	WhoCan    string `json:"who_can,omitempty"`
	// NotInPlan says, when none is set, why one can't be set up: the plan
	// doesn't include it, or can't be read just now (#719).
	NotInPlan string `json:"not_in_plan,omitempty"`
	// PlanUnread is true when NotInPlan is because the plan can't be read.
	PlanUnread bool `json:"plan_unread,omitempty"`
}

// companyRead is lv's company sign-in for p (o nil when lv belongs to no
// organization in Mergepace).
func (s *Server) companyRead(r *http.Request, p peopleCaller, lv *peopleLevel, o *workspaces.Workspace) (companyOut, error) {
	out := companyOut{Method: s.MoreSignIns.Company.Spec().Title, Options: map[string]string{},
		ReturnAddress: s.Auth.PublicURL() + companyCallbackPath}
	can, why, err := s.companySetupOwner(r, p, lv, false)
	if err != nil {
		// Shown read-only; a change asks again.
		can, why = false, fmt.Sprintf(companyOwnerText, lv.org, hostName, hostName, lv.org, hostName)
	}
	out.CanChange, out.WhoCan = can, why
	if o == nil {
		out.NoOrg = fmt.Sprintf(companyNoOrgText, lv.org)
		return out, nil
	}
	out.Org = o.Name
	c, ok, err := s.CompanySetup.CompanySignInOf(r.Context(), o.ID)
	if err != nil {
		return out, err
	}
	if !ok {
		in := planIncludes(r.Context(), s.orgCaps(), s.Plans, lv.org, plans.CompanySignIn)
		out.NotInPlan, out.PlanUnread = orglimits.MissingText(lv.org, plans.CompanySignIn, in), in == orglimits.Unread
		return out, nil
	}
	out.Set, out.Required, out.SecretSet = true, c.Required, len(c.SealedSecret) > 0
	for k, v := range c.Options {
		out.Options[k] = v
	}
	out.SetBy = c.SetBy.Login
	if !c.SetAt.IsZero() {
		at := c.SetAt
		out.SetAt = &at
	}
	grants, n, err := s.CompanySetup.CompanyGroupGrants(r.Context(), c.Provider)
	out.GroupGrants = n
	if err != nil {
		return out, err
	}
	if err := companyGroupsOf(s, r, p, lv, c, grants, &out); err != nil || !can {
		return out, err
	}
	out.Sync, err = companySyncState(r.Context(), s, o.ID)
	return out, err
}

// ---- Keep people in sync (internal/scim) ----

// companySyncRoutes adds what a company's sign-in calls: answered only while
// this server offers it, asked on each call since the database that it needs
// may be connected after the routes are made.
func companySyncRoutes(s *Server, mux *http.ServeMux) {
	routes := sync.OnceValue(func() *http.ServeMux {
		own := http.NewServeMux()
		(&scim.Handler{Store: s.CompanySetup.(scim.Store), Now: s.Now, Log: s.Log, Base: s.Auth.PublicURL(), Left: companySyncLeft(s)}).Routes(own)
		return own
	})
	mux.HandleFunc(scim.Path+"/", func(w http.ResponseWriter, r *http.Request) {
		if _, ok := s.CompanySetup.(scim.Store); !ok || !s.MoreSignIns.CompanySync || !s.companySetupAvailable() {
			writeProblem(w, http.StatusNotFound, companySyncOffText, nil)
			return
		}
		routes().ServeHTTP(w, r)
	})
}

// companySyncLeft starts, for people company sync turned off, removed or
// took out of a group, the check of the document connections they signed
// in for (docconnect.Synced, #1681): nil without a store that keeps both.
func companySyncLeft(s *Server) func(workspace string, people []string) {
	l := DocLeaver(s)
	leaving, ok := s.CompanySetup.(docconnect.SyncedStore)
	conns, ok2 := s.connectionStore().(docconnect.Lister)
	if l == nil || !ok || !ok2 {
		return nil
	}
	return (&docconnect.Synced{Leaver: l, Store: leaving, Conns: conns, Sources: sources.Default.All, Go: s.goBackground, Log: s.Log}).Left
}

// companySyncOffText answers what needs a server that offers company sync.
const companySyncOffText = "This server doesn't keep people in sync with a company: whoever runs it turns that on (docs/company-sign-in.md)."

// companySyncOut is a workspace's sync, never its key.
type companySyncOut struct {
	On bool `json:"on"`
	// Address is what the company's sign-in calls.
	Address string     `json:"address"`
	People  int        `json:"people"`
	Off     int        `json:"turned_off"`
	Groups  int        `json:"groups"`
	Used    *time.Time `json:"used,omitempty"`
}

// companySyncState is the workspace's sync; nil when it is off and this server
// doesn't offer it. One left on can always be turned off.
func companySyncState(ctx context.Context, s *Server, workspace string) (*companySyncOut, error) {
	c, on, err := s.CompanySetup.CompanySyncOf(ctx, workspace)
	if err != nil || !on && !s.MoreSignIns.CompanySync {
		return nil, err
	}
	out := &companySyncOut{On: on, Address: s.Auth.PublicURL() + scim.Path, People: c.People, Off: c.Off, Groups: c.Groups}
	if !c.UsedAt.IsZero() {
		out.Used = &c.UsedAt
	}
	return out, nil
}

// apiCompanySyncStart is POST …/company-sign-in/sync?org=: turn it on, or
// replace its key. The key is in this answer only.
func apiCompanySyncStart(s *Server) func(http.ResponseWriter, *http.Request, peopleCaller, *peopleLevel) {
	return func(w http.ResponseWriter, r *http.Request, p peopleCaller, lv *peopleLevel) {
		if !s.MoreSignIns.CompanySync {
			writeProblem(w, http.StatusNotFound, companySyncOffText, nil)
			return
		}
		o, ok := s.companyOrg(w, r, lv, false)
		if !ok || !s.mayChangeCompany(w, r, p, lv) {
			return
		}
		_, on, err := s.CompanySetup.CompanySyncOf(r.Context(), o.ID)
		if err == nil && !on && planRefused(w, lv.org, plans.CompanySignIn, planIncludes(r.Context(), s.orgCaps(), s.Plans, lv.org, plans.CompanySignIn)) {
			return
		}
		var key string
		if err == nil {
			key, err = s.CompanySetup.StartCompanySync(r.Context(), o.ID, p.by(), s.Now())
		}
		switch {
		case errors.Is(err, store.ErrSyncNeedsSignIn), errors.Is(err, store.ErrSyncTenants):
			writeProblem(w, http.StatusConflict, err.Error(), nil)
		case err != nil:
			s.peopleFailed(w, "company sync: turn on", err, peopleSaveText)
		default:
			w.Header().Set("Cache-Control", "no-store")
			writeJSON(w, http.StatusOK, map[string]any{"address": s.Auth.PublicURL() + scim.Path, "key": key,
				"detail": "Copy the key now: it is shown only this once. Paste it with the address at your company's sign-in."})
		}
	}
}

// apiCompanySyncStop is DELETE …/company-sign-in/sync?org=.
func apiCompanySyncStop(s *Server) func(http.ResponseWriter, *http.Request, peopleCaller, *peopleLevel) {
	return func(w http.ResponseWriter, r *http.Request, p peopleCaller, lv *peopleLevel) {
		o, ok := s.companyOrg(w, r, lv, false)
		if !ok || !s.mayChangeCompany(w, r, p, lv) {
			return
		}
		stopped, err := s.CompanySetup.StopCompanySync(r.Context(), o.ID, p.by())
		switch {
		case err != nil:
			s.peopleFailed(w, "company sync: turn off", err, peopleSaveText)
		case !stopped:
			writeProblem(w, http.StatusNotFound, "People aren't kept in sync here, so there is nothing to turn off.", nil)
		default:
			writeJSON(w, http.StatusOK, map[string]any{"detail": "Turned off. Groups come from each sign-in again, and the company no longer signs anyone out here."})
		}
	}
}

// companyGroupOut is one group of the company: its ID as the sign-in sends
// it, its name when the company gave one, and its role here.
type companyGroupOut struct {
	ID   string `json:"id"`
	Name string `json:"name,omitempty"`
	Role string `json:"role,omitempty"`
}

// shown is the group as people read it.
func (g companyGroupOut) shown() string { return cmp.Or(g.Name, g.ID) }

// companyGroupsOf fills out's groups. Which other groups the company has is
// shown to an Owner only.
func companyGroupsOf(s *Server, r *http.Request, p peopleCaller, lv *peopleLevel, c store.CompanySignIn, grants []store.Grant, out *companyOut) error {
	seen, err := s.CompanySetup.CompanyGroups(r.Context(), c.Provider)
	if err != nil {
		return err
	}
	names := map[string]string{}
	for _, g := range seen {
		names[g.ID] = cmp.Or(names[g.ID], g.Name)
	}
	given := map[string]bool{}
	for _, g := range grants {
		given[g.Grantee] = true
		out.Groups = append(out.Groups, companyGroupOut{ID: g.Grantee, Name: names[g.Grantee], Role: g.Role})
	}
	why := s.peopleWhy(r, p, lv, access.GrantAdmins, false)
	out.CanGroup = why.Reason == access.Allowed
	for _, g := range seen {
		if out.CanGroup && !given[g.ID] {
			given[g.ID] = true
			out.Seen = append(out.Seen, companyGroupOut{ID: g.ID, Name: names[g.ID]})
		}
	}
	return nil
}

// mayGiveGroups is the workspace whose groups the caller may give roles, read
// fresh: an Owner's only. It answers the call itself (false) otherwise.
func mayGiveGroups(s *Server, w http.ResponseWriter, r *http.Request, p peopleCaller, lv *peopleLevel) (*workspaces.Workspace, bool) {
	o, ok := s.companyOrg(w, r, lv, false)
	if !ok {
		return nil, false
	}
	mine, _, ok := s.peopleRole(w, r, p, lv, access.GrantAdmins, true)
	if ok && !access.Allows(mine, access.GrantAdmins) {
		writeProblem(w, http.StatusForbidden, s.askWho(r.Context(), p, lv, access.Owner), nil)
		return nil, false
	}
	return o, ok
}

// apiCompanyGroup is PUT …/company-sign-in/groups?org=: give a group of the
// company a role, or change it. {"group": "…", "role": "member"}.
func apiCompanyGroup(s *Server) func(http.ResponseWriter, *http.Request, peopleCaller, *peopleLevel) {
	return func(w http.ResponseWriter, r *http.Request, p peopleCaller, lv *peopleLevel) {
		var body struct{ Group, Role string }
		if !readPeopleBody(w, r, &body, `{"group": "engineering", "role": "member"}`) {
			return
		}
		role, ok := roleNamed(body.Role)
		if !ok || role == access.Owner {
			writeProblem(w, http.StatusUnprocessableEntity, companyGroupRoleText, nil)
			return
		}
		if strings.TrimSpace(body.Group) == "" {
			writeProblem(w, http.StatusUnprocessableEntity, "Pick a group.", nil)
			return
		}
		o, ok := mayGiveGroups(s, w, r, p, lv)
		if !ok {
			return
		}
		change, err := s.CompanySetup.GrantGroup(r.Context(), o.ID, body.Group, grantRoleOf(role), p.by(), s.Now())
		switch {
		case errors.Is(err, store.ErrUnknownGroup):
			writeProblem(w, http.StatusUnprocessableEntity, err.Error(), nil)
		case errors.Is(err, store.ErrGrantsFull):
			writeProblem(w, http.StatusConflict, err.Error(), nil)
		case err != nil:
			s.peopleFailed(w, "company sign-in: give a group a role", err, peopleSaveText)
		default:
			writeJSON(w, http.StatusOK, map[string]any{"group": change.Grantee, "role": change.NewRole, "was": change.OldRole,
				"detail": "Saved. People in the group have the " + roleName(change.NewRole) + " role when they sign in with the company."})
		}
	}
}

// apiCompanyGroupRemove is DELETE …/company-sign-in/groups?org=&group=.
func apiCompanyGroupRemove(s *Server) func(http.ResponseWriter, *http.Request, peopleCaller, *peopleLevel) {
	return func(w http.ResponseWriter, r *http.Request, p peopleCaller, lv *peopleLevel) {
		group := r.URL.Query().Get("group")
		if group == "" {
			writeProblem(w, http.StatusBadRequest, "Name the group: ?group={id}, as the list of groups gives it.", nil)
			return
		}
		o, ok := mayGiveGroups(s, w, r, p, lv)
		if !ok {
			return
		}
		found, err := s.CompanySetup.RemoveGroupGrant(r.Context(), o.ID, group, p.by(), s.Now())
		switch {
		case err != nil:
			s.peopleFailed(w, "company sign-in: remove a group's role", err, peopleSaveText)
		case !found:
			writeProblem(w, http.StatusNotFound, "This group has no role here, so there is nothing to remove.", nil)
		default:
			writeJSON(w, http.StatusOK, map[string]any{"group": group, "detail": "Removed. People in the group keep any other role they have."})
		}
	}
}

// apiCompanyRead is GET …/company-sign-in?org=: anyone who can open the
// organization's People tab sees which sign-in is set and who can change
// it.
func (s *Server) apiCompanyRead(w http.ResponseWriter, r *http.Request, p peopleCaller, lv *peopleLevel) {
	o, ok := s.companyOrg(w, r, lv, true)
	if !ok {
		return
	}
	out, err := s.companyRead(r, p, lv, o)
	if err != nil {
		s.peopleFailed(w, "company sign-in: read", err, peopleReadText)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// companyChange is a change's body.
type companyChange struct {
	Options      map[string]string `json:"options"`
	ClientSecret string            `json:"client_secret"`
	Required     bool              `json:"required"`
	Confirm      bool              `json:"confirm"`
}

// companyEnds is what a change ends or makes looser, listed before it is
// confirmed.
type companyEnds struct {
	// Grants names the group grants it ends (at most companyEndsShown),
	// Count how many there are.
	Grants []string `json:"ends"`
	Count  int      `json:"ends_count"`
	// Looser says what gets looser (each shown after "Looser:").
	Looser []string `json:"looser"`
}

// needed is whether the change needs a confirmation.
func (e companyEnds) needed() bool { return e.Count > 0 || len(e.Looser) > 0 }

// problem is the confirmation's answer: what it would do, nothing changed.
func (e companyEnds) problem(w http.ResponseWriter) {
	writeProblem(w, http.StatusConflict, companyConfirmText, map[string]any{
		"ends": e.Grants, "ends_count": e.Count, "looser": e.Looser, "confirm": true})
}

// companyLooser is the "Looser:" line (without the word) of members no longer needing the
// organization's sign-in.
func companyLooser(org, method string) string {
	return fmt.Sprintf("Members of %s no longer need to sign in with %s: a role given in Mergepace counts with a %s sign-in alone.", org, method, hostName)
}

// companyEndsOf is what ending the group grants through provider (and,
// with looser, members no longer needing the sign-in) does.
func (s *Server) companyEndsOf(ctx context.Context, provider string, looser bool, org string) (companyEnds, error) {
	var e companyEnds
	if looser {
		e.Looser = []string{companyLooser(org, s.MoreSignIns.Company.Spec().Title)}
	}
	if provider == "" {
		return e, nil
	}
	list, n, err := s.CompanySetup.CompanyGroupGrants(ctx, provider)
	if err != nil {
		return e, err
	}
	e.Count = n
	for i, g := range list {
		if i == companyEndsShown {
			break
		}
		e.Grants = append(e.Grants, fmt.Sprintf("Group %s: %s at the workspace", g.Grantee, roleName(g.Role)))
	}
	return e, nil
}

// issuerOrTenantsChanged is whether settings b name another issuer or
// other allowed tenants (in any order) than a: what ends the grants that
// came through a.
func issuerOrTenantsChanged(a, b oidc.Settings) bool {
	norm := func(t []string) []string {
		t = slices.Clone(t)
		slices.Sort(t)
		return slices.Compact(t)
	}
	return a.Issuer != b.Issuer || !slices.Equal(norm(a.Tenants), norm(b.Tenants))
}

// newCompanyProvider is a new provider config ID: one per sign-in, and a
// new one whenever its issuer or tenants change, so nothing that came
// through the old one can match the new one.
func newCompanyProvider() string {
	b := make([]byte, 12)
	_, _ = rand.Read(b)
	return "p-" + hex.EncodeToString(b)
}

// companyTestIdP is the provider of settings that aren't saved, for a
// test: s.companyIdPFor when set (tests), else the adapter's, kept by
// nobody.
func (s *Server) companyTestIdP(settings oidc.Settings, options map[string]string) (companyIdP, error) {
	if s.companyIdPFor != nil {
		return s.companyIdPFor(store.CompanySignIn{Kind: store.CompanySignInKind, Options: options})
	}
	return s.MoreSignIns.Company.Provider(settings, nil, s.Auth.PublicURL()+companyCallbackPath), nil
}

// companyTest reads the provider's settings document through the
// adapter (the sign-in link is made and thrown away). It answers the call
// itself (false) when it can't be read, in the adapter's plain words.
func (s *Server) companyTest(w http.ResponseWriter, r *http.Request, settings oidc.Settings, options map[string]string) bool {
	p, err := s.companyTestIdP(settings, options)
	if err == nil {
		ctx, cancel := context.WithTimeout(r.Context(), companyTimeout)
		defer cancel()
		_, err = p.SignInLink(ctx, oidc.NewPending())
	}
	if err != nil {
		// The adapter's errors are plain words with no secret and none of
		// the provider's own text.
		writeProblem(w, http.StatusUnprocessableEntity, fmt.Sprintf(companyCantTestText, err.Error()), nil)
		return false
	}
	return true
}

// companySettings reads a change's options, answering the call itself
// (false) when they can't be used.
func companySettings(w http.ResponseWriter, options map[string]string) (oidc.Settings, bool) {
	settings, err := oidc.SettingsFrom(options)
	if err != nil {
		writeProblem(w, http.StatusUnprocessableEntity, err.Error(), nil)
		return oidc.Settings{}, false
	}
	return settings, true
}

// apiCompanyTest is POST …/company-sign-in/test?org=: does the provider
// answer with these settings? Nothing is saved.
func (s *Server) apiCompanyTest(w http.ResponseWriter, r *http.Request, p peopleCaller, lv *peopleLevel) {
	o, ok := s.companyOrg(w, r, lv, false)
	if !ok || !s.mayChangeCompany(w, r, p, lv) {
		return
	}
	_, had, err := s.CompanySetup.CompanySignInOf(r.Context(), o.ID)
	if err != nil {
		s.peopleFailed(w, "company sign-in: read", err, peopleReadText)
		return
	}
	// Only the first setup needs the plan: one already set is never
	// refused, so nobody is locked out by a plan change.
	if !had && planRefused(w, lv.org, plans.CompanySignIn, planIncludes(r.Context(), s.orgCaps(), s.Plans, lv.org, plans.CompanySignIn)) {
		return
	}
	var req struct {
		Options map[string]string `json:"options"`
	}
	if !readPeopleBody(w, r, &req, `{"options": {"issuer": "https://…", "client_id": "…"}}`) {
		return
	}
	settings, ok := companySettings(w, req.Options)
	if !ok || !s.companyTest(w, r, settings, req.Options) {
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"detail": fmt.Sprintf("Mergepace read your company's sign-in at %s. Save to turn it on.", settings.Issuer)})
}

// apiCompanySave is PUT …/company-sign-in?org=: set or change the
// organization's sign-in, after testing it.
func (s *Server) apiCompanySave(w http.ResponseWriter, r *http.Request, p peopleCaller, lv *peopleLevel) {
	o, ok := s.companyOrg(w, r, lv, false)
	if !ok || !s.mayChangeCompany(w, r, p, lv) {
		return
	}
	var req companyChange
	if !readPeopleBody(w, r, &req, `{"options": {"issuer": "https://…", "client_id": "…"}, "client_secret": "…", "required": false}`) {
		return
	}
	settings, ok := companySettings(w, req.Options)
	if !ok {
		return
	}
	ctx := r.Context()
	old, had, err := s.CompanySetup.CompanySignInOf(ctx, o.ID)
	if err != nil {
		s.peopleFailed(w, "company sign-in: read", err, peopleReadText)
		return
	}
	// Only the first setup needs the plan: one already set is never
	// refused, so nobody is locked out by a plan change.
	if !had && planRefused(w, lv.org, plans.CompanySignIn, planIncludes(r.Context(), s.orgCaps(), s.Plans, lv.org, plans.CompanySignIn)) {
		return
	}
	provider, changed := newCompanyProvider(), false
	if had {
		oldSettings, err := oidc.SettingsFrom(old.Options)
		// Old settings that can't be read count as changed (fail closed).
		changed = err != nil || issuerOrTenantsChanged(oldSettings, settings)
		if !changed {
			provider = old.Provider
		}
	}
	if !had && req.ClientSecret == "" {
		writeProblem(w, http.StatusUnprocessableEntity, companySecretText, nil)
		return
	}
	ended := ""
	if changed {
		ended = old.Provider
	}
	ends, err := s.companyEndsOf(ctx, ended, had && old.Required && !req.Required, o.Name)
	if err != nil {
		s.peopleFailed(w, "company sign-in: list group grants", err, peopleReadText)
		return
	}
	if ends.needed() && !req.Confirm {
		ends.problem(w)
		return
	}
	if !s.companyTest(w, r, settings, req.Options) {
		return
	}
	sealed := old.SealedSecret
	if plain := req.ClientSecret; plain != "" || provider != old.Provider {
		if plain == "" {
			// Sealed under the old provider config's ID: sealed again
			// under the new one.
			if plain, err = s.Launch.Sealer.OpenContext(ctx, old.Provider, old.SealedSecret); err != nil {
				writeProblem(w, http.StatusUnprocessableEntity, companyUnsealText, nil)
				return
			}
		}
		if sealed, err = s.Launch.Sealer.SealOrg(ctx, lv.org, provider, plain); err != nil {
			s.peopleFailed(w, "company sign-in: seal the client secret", err, companySealText)
			return
		}
	}
	options := map[string]string{}
	for _, opt := range s.MoreSignIns.Company.Spec().Options {
		if v := strings.TrimSpace(req.Options[opt.Key]); v != "" {
			options[opt.Key] = v
		}
	}
	_, err = s.CompanySetup.SaveCompanySignIn(ctx, store.CompanySignIn{Org: o.ID, Provider: provider, Kind: store.CompanySignInKind,
		Options: options, SealedSecret: sealed, Required: req.Required, SetBy: p.by(), SetAt: s.Now()})
	if err != nil {
		s.peopleFailed(w, "company sign-in: save", err, peopleSaveText)
		return
	}
	out, err := s.companyRead(r, p, lv, o)
	if err != nil {
		s.peopleFailed(w, "company sign-in: read", err, peopleReadText)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"sign_in": out, "ended": ends.Count,
		"detail": fmt.Sprintf("Saved. Members of %s can sign in with %s.", o.Name, out.Method)})
}

// apiCompanyRemove is DELETE …/company-sign-in?org=: remove the
// organization's sign-in and what came through it.
func (s *Server) apiCompanyRemove(w http.ResponseWriter, r *http.Request, p peopleCaller, lv *peopleLevel) {
	o, ok := s.companyOrg(w, r, lv, false)
	if !ok || !s.mayChangeCompany(w, r, p, lv) {
		return
	}
	ctx := r.Context()
	old, had, err := s.CompanySetup.CompanySignInOf(ctx, o.ID)
	if err != nil {
		s.peopleFailed(w, "company sign-in: read", err, peopleReadText)
		return
	}
	if !had {
		writeProblem(w, http.StatusNotFound, fmt.Sprintf(companyNothingText, o.Name), nil)
		return
	}
	ends, err := s.companyEndsOf(ctx, old.Provider, old.Required, o.Name)
	if err != nil {
		s.peopleFailed(w, "company sign-in: list group grants", err, peopleReadText)
		return
	}
	if confirm, _ := strconv.ParseBool(r.URL.Query().Get("confirm")); ends.needed() && !confirm {
		ends.problem(w)
		return
	}
	if _, err := s.CompanySetup.RemoveCompanySignIn(ctx, o.ID, p.by(), s.Now()); err != nil {
		s.peopleFailed(w, "company sign-in: remove", err, peopleSaveText)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ended": ends.Count,
		"detail": fmt.Sprintf("Removed. Members of %s sign in with %s.", o.Name, hostName)})
}

// ---- The People tab's "Members sign in with …" (people.html) ----

// companyView is "Members sign in with …" on an organization's People tab.
type companyView struct {
	// Post is where its forms post (the People tab's).
	Post string
	// Problem says why it can't be shown.
	Problem string
	// Line says which sign-in is set (or none); By who set it and when.
	Line, By string
	// NotInPlan shows in place of the form when none is set and the plan
	// doesn't include one (or can't be read).
	NotInPlan *uiNotice
	// CanChange shows the form; WhoCan says who may change it otherwise.
	CanChange bool
	WhoCan    string
	// Set is whether one is set; Remove removes it then.
	Set    bool
	Remove *uiAction
	// Fields are the adapter's settings and secret (from its Spec), More
	// the ones with a default, folded away.
	Fields integrationFieldsView
	More   []fieldView
	// SecretAgain asks for the client secret again: it is never filled in.
	SecretAgain bool
	// Return is Mergepace's return address, to give the app.
	Return string
	// Require is "Require this sign-in"'s line; Required whether it is on.
	Require  string
	Required bool
	// Groups are the groups with a role; Seen the ones to pick from and
	// GroupRoles their roles, for an Owner (CanGroup).
	Groups     []uiRow
	Seen       []companyGroupOut
	GroupRoles []peopleRole
	CanGroup   bool
	// Sync is "Keep people in sync"; nil shows nothing of it.
	Sync *companySyncView
	// Done and Failed are what the last change did; Ask what a change
	// would end or loosen, to confirm first.
	Done, Failed string
	Ask          *uiLooser
}

// companySyncView is "Keep people in sync". Key is a key just made, shown once.
type companySyncView struct {
	companySyncOut
	Key, Line string
	Start     *uiAction
	Stop      *uiAction
}

// companyAsk is what a change of the company sign-in did, for the tab.
type companyAsk struct {
	// key is a sync key just made.
	key          string
	done, failed string
	// options and required are what was typed, to fill the form again;
	// typed is whether a client secret was (never filled again).
	options  map[string]string
	required bool
	typed    bool
	ask      *uiLooser
}

// companyFormOptions are the adapter's options as the form posted them
// (option:<key>, one entry per line for a list).
func (s *Server) companyFormOptions(r *http.Request) map[string]string {
	out := map[string]string{}
	for _, o := range s.MoreSignIns.Company.Spec().Options {
		v := strings.ReplaceAll(r.PostForm.Get("option:"+o.Key), "\r\n", "\n")
		if v = strings.TrimSpace(v); v != "" {
			out[o.Key] = v
		}
	}
	return out
}

// companyPost handles the company sign-in's forms on the People tab
// (act company-test, company-save, company-confirm, company-remove, company-group,
// company-group-remove, company-sync, company-sync-stop), each
// one call of its API.
func (s *Server) companyPost(r *http.Request, sp levelSpot, act string) (int, *peopleResult) {
	h := s.peopleAPI
	q := peopleSpot(sp)
	post := sp.base() + "/people"
	ask := &companyAsk{options: s.companyFormOptions(r), required: r.PostForm.Get("required") == "on"}
	secretText := r.PostForm.Get("secret:" + oidc.SecretClient)
	ask.typed = secretText != ""
	var code int
	var raw []byte
	switch act {
	case "company-test":
		code, raw = s.peopleViaAPI(r, h(s.apiCompanyTest), http.MethodPost, companySetupPath+"/test", q, map[string]any{"options": ask.options}, "")
	case "company-save", "company-confirm":
		code, raw = s.peopleViaAPI(r, h(s.apiCompanySave), http.MethodPut, companySetupPath, q, companyChange{Options: ask.options,
			ClientSecret: secretText, Required: ask.required, Confirm: act == "company-confirm"}, "")
	case "company-remove":
		confirm := r.PostForm.Get("confirm") == "1"
		code, raw = s.peopleViaAPI(r, h(s.apiCompanyRemove), http.MethodDelete, companySetupPath, q+"&confirm="+strconv.FormatBool(confirm), nil, "")
		ask.options = nil // the form shows what is saved
	case "company-sync":
		code, raw = s.peopleViaAPI(r, h(apiCompanySyncStart(s)), http.MethodPost, companySetupPath+"/sync", q, nil, "")
		ask.options = nil
	case "company-sync-stop":
		code, raw = s.peopleViaAPI(r, h(apiCompanySyncStop(s)), http.MethodDelete, companySetupPath+"/sync", q, nil, "")
		ask.options = nil
	case "company-group":
		code, raw = s.peopleViaAPI(r, h(apiCompanyGroup(s)), http.MethodPut, companySetupPath+"/groups", q,
			map[string]string{"group": r.PostForm.Get("group"), "role": r.PostForm.Get("role")}, "")
		ask.options = nil
	case "company-group-remove":
		code, raw = s.peopleViaAPI(r, h(apiCompanyGroupRemove(s)), http.MethodDelete, companySetupPath+"/groups",
			q+"&group="+url.QueryEscape(r.PostForm.Get("group")), nil, "")
		ask.options = nil
	default:
		return http.StatusBadRequest, &peopleResult{failed: "Mergepace didn't know what to do with this form. Reload the page and try again."}
	}
	var a struct {
		Detail    string   `json:"detail"`
		Confirm   bool     `json:"confirm"`
		Ends      []string `json:"ends"`
		EndsCount int      `json:"ends_count"`
		Looser    []string `json:"looser"`
		Key       string   `json:"key"`
	}
	_ = json.Unmarshal(raw, &a)
	switch {
	case code == http.StatusConflict && a.Confirm:
		ask.ask = companyConfirmView(a.Ends, a.EndsCount, a.Looser, act == "company-remove", post)
		code = http.StatusOK
	case code >= 300:
		ask.failed = a.Detail
		if ask.failed == "" {
			ask.failed = peopleSaveText
		}
	default:
		ask.done, ask.key = a.Detail, a.Key
		if act != "company-test" {
			// Saved or removed: the form shows what is saved now.
			ask.options, ask.typed = nil, false
		}
	}
	return code, &peopleResult{company: ask}
}

// companyConfirmView is the confirmation of a change that ends group
// grants (listed, "and N more" past those shown) or makes access looser
// ("Looser:" lines); remove confirms a removal, else a save of the form.
func companyConfirmView(ends []string, count int, looser []string, remove bool, post string) *uiLooser {
	v := &uiLooser{ID: "company-ask"}
	if count > 0 {
		v.Title = "Ends " + countText(count, "group grant", "group grants") + ":"
		v.Lines = append(v.Lines, ends...)
		if more := count - len(ends); more > 0 {
			v.Lines = append(v.Lines, fmt.Sprintf("and %d more", more))
		}
		for _, l := range looser {
			v.Lines = append(v.Lines, "Looser: "+l)
		}
	} else {
		v.Lines = looser
	}
	v.Keep = &uiAction{Label: "Keep it as it is", Href: post}
	if remove {
		v.Use = &uiAction{Label: "Remove it", Danger: true, Post: post, Target: "#panel", Swap: "outerHTML",
			Fields: []uiField{{Name: "act", Value: "company-remove"}, {Name: "confirm", Value: "1"}}}
	} else {
		v.Use = &uiAction{Label: "Save anyway", Primary: true, Form: "company-form", Name: "act", Value: "company-confirm"}
	}
	return v
}

// fillCompanySync shows "Keep people in sync": how it stands, a new key once,
// and what turns it on or off.
func fillCompanySync(v *companyView, out *companySyncOut, ask *companyAsk) {
	if out == nil {
		return
	}
	act := func(name, label string, danger bool) *uiAction {
		return &uiAction{Label: label, Danger: danger, Post: v.Post, Target: "#panel", Swap: "outerHTML", Fields: []uiField{{Name: "act", Value: name}}}
	}
	sv := &companySyncView{companySyncOut: *out}
	v.Sync = sv
	if !out.On {
		sv.Line = "Your company can add people, change their groups and turn them off here by itself. Someone it turns off is signed out within a minute and loses the role given to them here. It never changes who has access on " + hostName + "."
		sv.Start = act("company-sync", "Turn on", false)
		return
	}
	sv.Line = "On. " + countText(out.People, "person", "people") + " and " + countText(out.Groups, "group", "groups") + " sent"
	if out.Off > 0 {
		sv.Line += ", " + strconv.Itoa(out.Off) + " turned off"
	}
	if out.Used == nil {
		sv.Line += ". The company hasn't called yet: until it sends them, no role comes from a group."
	} else {
		sv.Line += ". The company last called " + whenText(*out.Used) + "."
	}
	sv.Start, sv.Stop = act("company-sync", "Replace the key", false), act("company-sync-stop", "Turn off", true)
	if ask != nil {
		sv.Key = ask.key
	}
}

// fillCompanyGroups shows the company's groups: each with its role, and for an
// Owner the ones to add.
func fillCompanyGroups(v *companyView, out companyOut) {
	v.CanGroup, v.Seen = out.CanGroup, out.Seen
	for _, g := range out.Groups {
		row := uiRow{Title: g.shown(), Pill: &uiPill{Text: roleName(g.Role)}}
		if g.Name != "" && g.Name != g.ID {
			row.Line = g.ID
		}
		if out.CanGroup {
			row.Action = &uiAction{Label: "Remove", Aria: "Remove the role of group " + g.shown(), Post: v.Post, Target: "#panel", Swap: "outerHTML",
				Fields: []uiField{{Name: "act", Value: "company-group-remove"}, {Name: "group", Value: g.ID}}}
		}
		v.Groups = append(v.Groups, row)
	}
	if out.CanGroup {
		v.GroupRoles = pickRoles([]string{store.GrantViewer, store.GrantMember, store.GrantAdmin}, store.GrantMember)
	}
}

// companyViewOf builds "Members sign in with …" for the organization sp
// from the company sign-in's API, with what the last change did (ask).
func (s *Server) companyViewOf(r *http.Request, sp levelSpot, post string, ask *companyAsk) *companyView {
	v := &companyView{Post: post}
	code, raw := s.peopleViaAPI(r, s.peopleAPI(s.apiCompanyRead), http.MethodGet, companySetupPath, peopleSpot(sp), nil, "")
	var out companyOut
	var p struct{ Detail string }
	if json.Unmarshal(raw, &out) != nil || code != http.StatusOK {
		_ = json.Unmarshal(raw, &p)
		v.Problem = p.Detail
		if v.Problem == "" {
			v.Problem = peopleReadText
		}
		return v
	}
	if out.NoOrg != "" {
		v.Problem = out.NoOrg
		return v
	}
	v.CanChange, v.WhoCan, v.Set, v.Return, v.Required = out.CanChange, out.WhoCan, out.Set, out.ReturnAddress, out.Required
	if !out.Set && out.NotInPlan != "" {
		in := orglimits.NotIncluded
		if out.PlanUnread {
			in = orglimits.Unread
		}
		v.NotInPlan = uiToneNotice(planNoticeTone(in), out.NotInPlan, planNoticeAction(in))
	}
	switch {
	case !out.Set:
		v.Line = fmt.Sprintf("Members of %s sign in with %s. Add your company's own sign-in so they can sign in with it too.", out.Org, hostName)
	case out.Required:
		v.Line = fmt.Sprintf("Members of %s sign in with %s (%s): a role given in Mergepace counts only with it.", out.Org, out.Method, out.Options[oidc.OptionIssuer])
	default:
		v.Line = fmt.Sprintf("Members of %s can sign in with %s (%s): they choose Sign in with your company and type %s.", out.Org, out.Method, out.Options[oidc.OptionIssuer], out.Org)
	}
	if out.Set && out.SetBy != "" && out.SetAt != nil {
		v.By = "Set by " + out.SetBy + ", " + whenText(*out.SetAt) + "."
		if out.GroupGrants > 0 {
			v.By += " " + countText(out.GroupGrants, "group grant comes", "group grants come") + " through it."
		}
	}
	if out.Set {
		v.Remove = &uiAction{Label: "Remove the company sign-in", Danger: true, Post: post, Target: "#panel", Swap: "outerHTML",
			Fields: []uiField{{Name: "act", Value: "company-remove"}}}
	}
	fillCompanyGroups(v, out)
	fillCompanySync(v, out.Sync, ask)
	v.Require = fmt.Sprintf("Members of %s sign in with %s: a role given in Mergepace counts only with this sign-in. Roles from %s are unchanged.", out.Org, out.Method, hostName)
	options := out.Options
	if ask != nil {
		v.Done, v.Failed, v.Ask, v.SecretAgain = ask.done, ask.failed, ask.ask, ask.typed
		if ask.options != nil {
			options, v.Required = ask.options, ask.required
		}
	}
	conn := &store.Connection{Options: options}
	if out.SecretSet && out.SetAt != nil {
		conn.SealedSecret = []byte{1} // only marks it saved: never read
		conn.SecretsSet = map[string]store.SecretSet{oidc.SecretClient: {At: *out.SetAt, By: out.SetBy}}
	}
	spec := s.MoreSignIns.Company.Spec()
	all := s.integrationFields(spec, conn)
	v.Fields = all
	v.Fields.Options = nil
	for i, o := range spec.Options {
		f := all.Options[i]
		if f.Value == "" {
			f.Value = o.Default
		}
		if o.Default != "" {
			v.More = append(v.More, f)
		} else {
			v.Fields.Options = append(v.Fields.Options, f)
		}
	}
	return v
}
