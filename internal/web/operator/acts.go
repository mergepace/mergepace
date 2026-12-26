package operator

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/web/admin"
	"github.com/mergepace/mergepace/internal/web/ui"
)

// What an operator may do on a person's page (docs/design/operator/README.md,
// "What an operator may do"): Sign out everywhere and Delete account, each
// asked first, with a reason picked, and a line in the operator's log.
// Only a person signed in on the page can press either, and never for the
// account they are signed in with here: that one is theirs to change in
// Settings › Account, with its own rules. Delete account needs a sign-in
// from the last admin.FreshFor; without one the press goes to a new
// sign-in that comes back to the person's page, with nothing done. The log
// names the account by its number, never by its name or login, so after a
// deletion nothing in it names the person.

// ErrNoSignOut is SignOut's answer when this server can't sign anyone out
// everywhere: it keeps no sign-ins in a database, or the account signs in
// only through a company.
var ErrNoSignOut = errors.New("operator: this server can't sign that account out everywhere")

// PersonActs is the actions on a person's page.
type PersonActs struct {
	ID int64
	// SignedOut: the operator isn't signed in on the page, so neither
	// action is offered.
	SignedOut bool
	// Self: it is the account the operator is signed in with here.
	Self bool
	// SignOut: Sign out everywhere is offered (a code host sign-in to end).
	SignOut bool
	// Delete: Delete account is offered.
	Delete bool
	// OnlyOwner are the workspaces where they are the only Owner given in
	// Mergepace, said before deleting.
	OnlyOwner []string
	// Fresh: the operator signed in within admin.FreshFor, so Delete
	// account works at once; otherwise its press asks to sign in again.
	Fresh bool
}

// deleteWait bounds deleting an account, as the person's own does.
const deleteWait = time.Minute

// Lines of the actions.
const (
	msgActSignIn    = "This needs you signed in on this page. Sign in, then press it again."
	msgSelfSettings = "That's the account you're signed in with. Change it in Settings › How you sign in."
	msgReadAgain    = "Mergepace couldn't read this account just now. Nothing changed: press it again in a minute."
	msgNoSignOut    = "Mergepace can't sign this account out everywhere: this server keeps no sign-ins in its database, or the account signs in only through a company."
	msgSignedOut    = "Signed them out everywhere: every browser and agent app. They can sign in again."
	msgDeleted      = "Deleted the account. The log keeps what was done, without their name or login."
)

// self says p is the account the operator behind r is signed in with.
func (h *handler) self(r *http.Request, p store.OperatorPersonDetail) bool {
	me := h.Person(r)
	for _, g := range p.CodeHost {
		if me > 0 && g.UserID == me {
			return true
		}
	}
	return false
}

// personActs is what the operator behind r may do on p's page.
func (h *handler) personActs(r *http.Request, p store.OperatorPersonDetail) *PersonActs {
	a := &PersonActs{ID: p.ID}
	switch {
	case h.Login(r) == "":
		a.SignedOut = true
		return a
	case h.self(r, p):
		a.Self = true
		return a
	}
	a.SignOut = h.SignOut != nil && len(p.CodeHost) > 0
	a.Delete = h.DeleteAccount != nil
	a.Fresh = h.SignedInAt != nil && admin.Fresh(h.SignedInAt(r), h.Now())
	for _, w := range p.Workspaces {
		if w.OnlyOwner {
			a.OnlyOwner = append(a.OnlyOwner, w.Owner)
		}
	}
	return a
}

// personPage is p's page with what the operator behind r may do.
func (h *handler) personPage(r *http.Request, p store.OperatorPersonDetail) *View {
	v := personView(p, h.Now())
	v.Person.Acts = h.personActs(r, p)
	return v
}

// pressed reads the person an action is pressed for. ok is false once it
// answered (not found, or couldn't read).
func (h *handler) pressed(w http.ResponseWriter, r *http.Request) (p store.OperatorPersonDetail, ok bool) {
	ps, ok := h.peopleStore(w, r)
	if !ok {
		return p, false
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		http.NotFound(w, r)
		return p, false
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	ctx, cancel := h.ctx(r)
	defer cancel()
	p, found, err := ps.OperatorPersonOf(ctx, id)
	switch {
	case err != nil:
		h.Log.Warn("operator page: couldn't read a person to act on", "err", err)
		h.actFail(w, r, nil, id, http.StatusServiceUnavailable, msgReadAgain)
		return p, false
	case !found:
		http.NotFound(w, r)
		return p, false
	}
	return p, true
}

// actFail draws the person's page again with msg over it; nothing was
// done. p is nil when it couldn't be read.
func (h *handler) actFail(w http.ResponseWriter, r *http.Request, p *store.OperatorPersonDetail, id int64, status int, msg string) {
	v := &View{Page: PagePerson, Head: ui.PageHead{Title: "Account " + strconv.FormatInt(id, 10)}}
	if p != nil {
		v = h.personPage(r, *p)
	}
	v.Problem = msg
	if h.IsHX(r) {
		status = http.StatusOK // htmx swaps in only a 2xx answer: the message is in the block
	}
	h.show(w, r, status, v)
}

// mayAct checks what an action needs before anything is done: a
// signed-in operator, not on their own account, a sign-in from the last
// admin.FreshFor when fresh (else a new sign-in that comes back to the
// person's page), and a reason (pick says to pick one). It answers and
// returns "" when one is missing.
func (h *handler) mayAct(w http.ResponseWriter, r *http.Request, p store.OperatorPersonDetail, fresh bool, pick string) (why string) {
	switch {
	case h.Login(r) == "":
		h.actFail(w, r, &p, p.ID, http.StatusForbidden, msgActSignIn)
		return ""
	case h.self(r, p):
		h.actFail(w, r, &p, p.ID, http.StatusConflict, msgSelfSettings)
		return ""
	case fresh && (h.SignedInAt == nil || !admin.Fresh(h.SignedInAt(r), h.Now())):
		admin.GoTo(w, r, h.IsHX(r), h.SignInAgain(personLink(p.ID)))
		return ""
	}
	why = admin.ReasonText(admin.ActReasons, r.PostFormValue("why"))
	if why == "" {
		h.actFail(w, r, &p, p.ID, http.StatusBadRequest, pick)
	}
	return why
}

// logAct writes the action's line; the action is done either way.
func (h *handler) logAct(ctx context.Context, r *http.Request, what, why string) {
	db := h.Store()
	if db == nil {
		return
	}
	if _, err := db.LogOperatorAct(ctx, store.OperatorAct{At: h.Now(), By: h.Login(r), What: what, Why: why}); err != nil {
		h.Log.Warn("operator page: the action was done but its log line wasn't saved", "what", what, "err", err)
	}
}

// accountWords is how the log names an account: by its number, never its
// name or login, so the line stays the same after it is deleted.
func accountWords(id int64) string { return "account " + strconv.FormatInt(id, 10) }

// signOut is POST /admin/person/{id}/sign-out: Sign out everywhere.
func (h *handler) signOut(w http.ResponseWriter, r *http.Request) {
	p, ok := h.pressed(w, r)
	if !ok {
		return
	}
	if h.SignOut == nil || len(p.CodeHost) == 0 {
		h.actFail(w, r, &p, p.ID, http.StatusConflict, msgNoSignOut)
		return
	}
	why := h.mayAct(w, r, p, false, "Pick why you sign them out, then press Sign out everywhere again. Nothing was ended.")
	if why == "" {
		return
	}
	ctx, cancel := h.ctx(r)
	defer cancel()
	if err := h.SignOut(ctx, p); err != nil {
		if errors.Is(err, ErrNoSignOut) {
			h.actFail(w, r, &p, p.ID, http.StatusConflict, msgNoSignOut)
			return
		}
		h.Log.Warn("operator page: signing someone out everywhere", "err", err)
		h.actFail(w, r, &p, p.ID, http.StatusServiceUnavailable, "Mergepace couldn't sign them out just now: it can't reach its database. Press Sign out everywhere again in a minute.")
		return
	}
	h.logAct(ctx, r, "Signed "+accountWords(p.ID)+" out everywhere", why)
	admin.GoTo(w, r, h.IsHX(r), personLink(p.ID)+"?done=signed-out")
}

// deletePerson is POST /admin/person/{id}/delete: Delete account.
func (h *handler) deletePerson(w http.ResponseWriter, r *http.Request) {
	p, ok := h.pressed(w, r)
	if !ok {
		return
	}
	why := h.mayAct(w, r, p, true, "Pick why you delete the account, then press Delete account again. Nothing was deleted.")
	if why == "" {
		return
	}
	if h.DeleteAccount == nil {
		h.actFail(w, r, &p, p.ID, http.StatusServiceUnavailable, "Deleting an account needs Mergepace's database, and this server has none.")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), deleteWait)
	defer cancel()
	if problem := h.DeleteAccount(ctx, p); problem != "" {
		h.actFail(w, r, &p, p.ID, http.StatusServiceUnavailable, problem)
		return
	}
	h.logAct(ctx, r, "Deleted "+accountWords(p.ID), why)
	admin.GoTo(w, r, h.IsHX(r), "/admin/people?done=deleted")
}
