package web

// `mergepace login` in the browser (#466, docs/design/launch "Fewer steps
// to start agents", "Signing in"): the CLI listens on 127.0.0.1, opens
// /cli/login with a one-time state and a PKCE challenge (RFC 7636, S256);
// the person signs in, picks repositories and a role, and approves; the
// browser is sent back to the CLI with a one-time code and the state; the
// CLI trades the code and its verifier for the worker key at
// /api/v1/cli/exchange. The key never appears in a URL or a page.
//
// Fewer steps (docs/design/ui, "Setup in the fewest steps", section 4,
// #999): the page preselects the role the CLI's line names (role=), and a
// CLI that can keep several keys (both=1) is offered "Builder and
// reviewer": one approval makes one key per role, in one setup group
// (docs/design/launch part 2), so the self-review rule counts them as one.

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/orglimits"
	"github.com/mergepace/mergepace/internal/store"
)

const (
	// cliCodeFor is how long a one-time code waits for the CLI.
	cliCodeFor = 2 * time.Minute
	// cliCodesMax bounds the codes waiting at once (all people).
	cliCodesMax = 1000
	// maxWorkerKeysPerMaker bounds one person's working worker keys, so
	// worker keys × repositories × start keys stays far below MaxHeld.
	maxWorkerKeysPerMaker = 20
)

var (
	cliStateRe     = regexp.MustCompile(`^[A-Za-z0-9_-]{16,128}$`)
	cliChallengeRe = regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`)
)

// cliCodeSealID is what a code's sealed keys are bound to in the database.
func cliCodeSealID(hash string) string { return "cli-code:" + hash }

// cliCode is the worker keys (one per role) waiting for their CLI. With
// SignIns they wait in the database instead, so the CLI may collect them
// from any server copy (#918).
type cliCode struct {
	tokens    []string
	challenge string
	expires   time.Time
}

type cliCodes struct {
	mu    sync.Mutex
	codes map[string]cliCode
}

// cliLoginReq is the CLI's part of the address: where to send the browser
// back and the values that tie the answer to that CLI.
type cliLoginReq struct {
	Port      int
	State     string
	Challenge string
	// Both: the CLI keeps one key per role from one sign-in, so the page
	// may offer "Builder and reviewer".
	Both bool
	// Role is the role to preselect: the one the CLI's line names (or the
	// one picked, when the page is shown again), if it's one the page
	// offers; otherwise "".
	Role string
	// Planner: the CLI's line names the planner (mergepace login --role
	// planner), so the page offers it too, also when shown again. Its key
	// is made only while each repository's planner setting is on
	// (mintWorkerKeys).
	Planner bool
}

// roleBoth is the "Builder and reviewer" choice: one key per role.
const roleBoth = "both"

func readCLILogin(get func(string) string) (cliLoginReq, bool) {
	port, err := strconv.Atoi(get("port"))
	q := cliLoginReq{Port: port, State: get("state"), Challenge: get("challenge"), Both: get("both") == "1"}
	switch role := get("role"); role {
	case agenttoken.RoleBuilder, agenttoken.RoleReviewer:
		q.Role = role
	case agenttoken.RolePlanner:
		q.Role, q.Planner = role, true
	case roleBoth:
		if q.Both {
			q.Role = role
		}
	}
	if get("planner") == "1" {
		q.Planner = true
	}
	return q, err == nil && port >= 1024 && port <= 65535 && cliStateRe.MatchString(q.State) && cliChallengeRe.MatchString(q.Challenge)
}

// cliPickRole is the sign-in page's problem when no role it offers was
// picked: the roles it offers, by name.
func cliPickRole(q cliLoginReq) string {
	switch {
	case q.Both && q.Planner:
		return "Pick a role: builder, reviewer, builder and reviewer, or planner."
	case q.Both:
		return "Pick a role: builder, reviewer, or builder and reviewer."
	case q.Planner:
		return "Pick one role: builder, reviewer or planner."
	}
	return "Pick one role: builder or reviewer."
}

// cliRoles is the roles a sign-in form asks keys for: one, or both when the
// CLI keeps several keys (q.Both) and "Builder and reviewer" was picked.
func cliRoles(q cliLoginReq, role string) []string {
	if role == roleBoth && q.Both {
		return []string{agenttoken.RoleBuilder, agenttoken.RoleReviewer}
	}
	return []string{role}
}

type cliLoginPage struct {
	cliLoginReq
	uiMsg
	Login   string
	Repos   []string
	Problem string
	// Off: this server makes no keys (no MERGEPACE_TOKEN_KEY).
	Off bool
	// Admin: the person runs this server (serverAdmin), so Off names
	// the setting.
	Admin bool
	// The device-code page (#467): Device, the code once checked (never
	// from the address), where the request came from; Done once approved.
	Device   bool
	UserCode string
	Machine  string
	From     string
	Asked    time.Time
	Done     bool
}

const cliBadLink = "This sign-in link isn't complete. Run mergepace login again and use the address it shows."

// cliLogin shows the approval page: which repositories, which role (the
// one the CLI's line names already picked).
func (s *Server) cliLogin(w http.ResponseWriter, r *http.Request) {
	q, ok := readCLILogin(r.URL.Query().Get)
	if !ok {
		http.Error(w, cliBadLink, http.StatusBadRequest)
		return
	}
	s.renderCLILogin(w, r, http.StatusOK, q, "")
}

func (s *Server) renderCLILogin(w http.ResponseWriter, r *http.Request, code int, q cliLoginReq, problem string) {
	d := cliLoginPage{cliLoginReq: q, Repos: s.myRepos(r), Problem: problem, Off: s.Tokens == nil, Admin: s.serverAdmin(r)}
	if s.Auth != nil {
		if u := s.Auth.Current(r); u != nil {
			d.Login = u.Login
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	s.render(w, "clilogin", "clilogin", d)
}

// cliApprove makes the worker key once the person pressed Approve, and
// sends the browser back to the CLI with a one-time code.
func (s *Server) cliApprove(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, cliBadLink, http.StatusBadRequest)
		return
	}
	q, ok := readCLILogin(r.PostForm.Get)
	if !ok || s.Tokens == nil {
		http.Error(w, cliBadLink, http.StatusBadRequest)
		return
	}
	roles := cliRoles(q, r.PostForm.Get("role"))
	if s.Tokens != nil && !agenttoken.ValidRole(roles[0]) {
		s.renderCLILogin(w, r, http.StatusUnprocessableEntity, q, cliPickRole(q))
		return
	}
	group := ""
	if len(roles) > 1 {
		// One setup group for the keys of this approval, as with a setup
		// code: the self-review rule counts them as one key.
		if group = make32(); group == "" {
			s.renderCLILogin(w, r, http.StatusServiceUnavailable, q, "Couldn't make the key. Try again.")
			return
		}
		group = "g-" + group[:22]
	}
	toks, cs, status, problem := s.mintWorkerKeys(r, formRepos(r.PostForm["repo"]), roles, group, "browser sign-in")
	if problem != "" {
		s.renderCLILogin(w, r, status, q, problem)
		return
	}
	now := s.Now()
	repos, login := cs[0].Repos, cs[0].By
	code, err := s.keepCLICode(toks, q.Challenge, now)
	if err != nil {
		for _, c := range cs {
			s.cancelSignIn(c.Nonce, now)
		}
		s.renderCLILogin(w, r, http.StatusServiceUnavailable, q, "Too many sign-ins are waiting. Try again in a minute.")
		return
	}
	for _, c := range cs {
		for _, repo := range repos {
			s.Events.Add(events.Event{Repo: repo, Kind: events.WorkerKeyMade, Agent: login, Detail: c.Role + " access key for " + strings.Join(repos, ", ")})
		}
	}
	// Only ever 127.0.0.1 and the CLI's port: never an address from the
	// request.
	back := fmt.Sprintf("http://127.0.0.1:%d/callback?code=%s&state=%s", q.Port, code, q.State)
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, back, http.StatusSeeOther)
}

// formRepos is the repositories a form names: valid owner/name ones, each
// once (case doesn't matter).
func formRepos(list []string) []string {
	var repos []string
	for _, repo := range list {
		if repo = strings.TrimSpace(repo); validRepo(repo) && !slices.ContainsFunc(repos, func(x string) bool { return strings.EqualFold(x, repo) }) {
			repos = append(repos, repo)
		}
	}
	return repos
}

// mintWorkerKeys makes one worker key per role (builder, reviewer,
// planner or improver; each once) for repos, all in setup group group ("":
// each key a group of its own), after checking fresh that the person on r
// can see and write to each repository, that they stay within
// maxWorkerKeysPerMaker, and, for a planner key, that each repository's
// planner setting is on (plannerOff). Either every key is made or none is.
func (s *Server) mintWorkerKeys(r *http.Request, repos, roles []string, group, how string) (toks []string, cs []agenttoken.Claims, status int, problem string) {
	if s.Tokens == nil {
		return nil, nil, http.StatusServiceUnavailable, s.keysOffText(r)
	}
	if len(roles) == 0 || slices.ContainsFunc(roles, func(x string) bool { return !agenttoken.ValidRole(x) }) || len(slices.Compact(slices.Sorted(slices.Values(roles)))) != len(roles) {
		return nil, nil, http.StatusUnprocessableEntity, "Pick the roles: builder, reviewer or planner (the planner while it is on)."
	}
	if len(repos) == 0 || len(repos) > agenttoken.MaxWorkerRepos {
		return nil, nil, http.StatusUnprocessableEntity, fmt.Sprintf("Pick 1 to %d repositories.", agenttoken.MaxWorkerRepos)
	}
	login, id := "", int64(0)
	for _, repo := range repos {
		if !s.canSee(r, repo) {
			return nil, nil, http.StatusForbidden, "You can't open " + repo + " on GitHub, or the Mergepace app isn't installed on it."
		}
		l, i, msg := s.tokenMaker(r, repo)
		if msg != "" {
			return nil, nil, http.StatusForbidden, msg
		}
		login, id = l, i
	}
	if slices.Contains(roles, agenttoken.RolePlanner) {
		// Checked fresh here, after access (so it says nothing of a
		// repository the person can't open), whatever the form showed:
		// the setting may have been turned off since.
		if msg := s.plannerOff(repos); msg != "" {
			return nil, nil, http.StatusUnprocessableEntity, msg
		}
	}
	now := s.Now()
	if login != "" {
		n := 0
		for _, t := range s.Issued.Live(now) {
			// By account ID when known (#796): a renamed login keeps
			// its keys, whoever takes the old one doesn't get them.
			if t.Kind == agenttoken.KindWorker && t.MadeBy(id, login) {
				n++
			}
		}
		if n+len(roles) > maxWorkerKeysPerMaker {
			return nil, nil, http.StatusUnprocessableEntity, fmt.Sprintf("You already have %d working access keys and one person can have at most %d. Run mergepace logout on a machine you no longer use.", n, maxWorkerKeysPerMaker)
		}
	}
	refs := make([]agenttoken.Repo, len(repos))
	for i, repo := range repos {
		ref, ok := s.repoRef(r.Context(), repo)
		if !ok {
			return nil, nil, http.StatusServiceUnavailable, errRepoIDNow + " (" + repo + ")"
		}
		refs[i] = ref
	}
	for _, role := range roles {
		tok, c, err := s.Tokens.MakeWorkerInGroup(refs, role, login, id, group, now)
		if err == nil {
			err = s.Issued.Add(c, now)
		}
		if err != nil {
			s.Log.Error("making an access key", "how", how, "err", err)
			for _, made := range cs {
				s.cancelSignIn(made.Nonce, now)
			}
			var orgFull *orglimits.FullError
			if errors.As(err, &orgFull) {
				// The organization's cap (#1539): nothing to try again.
				return nil, nil, http.StatusUnprocessableEntity, orgFull.Error()
			}
			return nil, nil, http.StatusServiceUnavailable, "Couldn't make the key. Try again."
		}
		toks, cs = append(toks, tok), append(cs, c)
	}
	return toks, cs, 0, ""
}

// plannerOff is why a planner key can't be made for repos ("" when it
// can): the planner setting in force must be on for each one. A setting
// Mergepace can't read counts as off (plannerOn fails closed).
func (s *Server) plannerOff(repos []string) string {
	for _, repo := range repos {
		if !s.plannerOn(repo) {
			return "The planner is off in " + repo + ". Turn it on in Rules, under \"How work is handed out\" (admins only), then try again."
		}
	}
	return ""
}

func (s *Server) keepCLICode(tokens []string, challenge string, now time.Time) (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	code := base64.RawURLEncoding.EncodeToString(b)
	if db := s.signIns(); db != nil {
		h := signInHash(code)
		ctx, cancel := context.WithTimeout(context.Background(), signInTimeout)
		err := db.KeepCLICode(ctx, store.CLICode{ID: h, Tokens: s.sealTokens(cliCodeSealID(h), tokens), Challenge: challenge, Expires: now.Add(cliCodeFor)}, cliCodesMax, now)
		cancel()
		if err == nil || errors.Is(err, store.ErrFull) {
			return code, err
		}
		s.Log.Warn("keeping a sign-in code in the database; it works on this server copy only", "err", err)
	}
	c := &s.cliCodes
	c.mu.Lock()
	defer c.mu.Unlock()
	for k, v := range c.codes {
		if !now.Before(v.expires) {
			delete(c.codes, k)
			s.cancelAllUnclaimed(v.tokens, now)
		}
	}
	if len(c.codes) >= cliCodesMax {
		return "", fmt.Errorf("too many codes waiting")
	}
	if c.codes == nil {
		c.codes = map[string]cliCode{}
	}
	c.codes[code] = cliCode{tokens: tokens, challenge: challenge, expires: now.Add(cliCodeFor)}
	return code, nil
}

// cliExchange trades a one-time code and the CLI's PKCE verifier for the
// worker keys: the first at the top of the answer (as before #999), and
// every one, the first included, in "keys". A code works once, within
// cliCodeFor; a wrong verifier uses it up too.
func (s *Server) cliExchange(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Code     string `json:"code"`
		Verifier string `json:"verifier"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Code == "" || len(req.Verifier) < 43 || len(req.Verifier) > 128 {
		writeErr(w, http.StatusBadRequest, `Send "code" and "verifier".`)
		return
	}
	c := &s.cliCodes
	c.mu.Lock()
	got, ok := c.codes[req.Code]
	delete(c.codes, req.Code)
	c.mu.Unlock()
	if db := s.signIns(); !ok && db != nil {
		// Made on any server copy: taken from the database, once.
		h := signInHash(req.Code)
		ctx, cancel := context.WithTimeout(r.Context(), signInTimeout)
		saved, found, err := db.TakeCLICode(ctx, h)
		cancel()
		if err != nil {
			s.Log.Warn("reading a sign-in code from the database", "err", err)
			writeErr(w, http.StatusServiceUnavailable, "Couldn't check the sign-in code. Nothing changed. Try again in 1 minute.")
			return
		}
		if found {
			toks, err := s.openTokens(cliCodeSealID(h), saved.Tokens)
			if err != nil {
				s.Log.Warn("a sign-in code's keys can't be opened (MERGEPACE_TOKEN_KEY changed?)")
			}
			got, ok = cliCode{tokens: toks, challenge: saved.Challenge, expires: saved.Expires}, true
		}
	}
	sum := sha256.Sum256([]byte(req.Verifier))
	want := base64.RawURLEncoding.EncodeToString(sum[:])
	if !ok || !s.Now().Before(got.expires) || subtle.ConstantTimeCompare([]byte(want), []byte(got.challenge)) != 1 {
		if ok {
			// Nobody got these keys: don't leave them working.
			s.cancelAllUnclaimed(got.tokens, s.Now())
		}
		writeErr(w, http.StatusBadRequest, "This sign-in code is wrong, used or too old. Run mergepace login again.")
		return
	}
	var keys []map[string]any
	for _, tok := range got.tokens {
		// The key list, not the signature alone: a key cancelled meanwhile,
		// or one the list can't vouch for, isn't handed out (fail closed).
		// Handing a key out isn't using it: its "last used" stays as it was.
		cl, err := s.Issued.CheckUnused(r.Context(), s.Tokens, tok, s.Now())
		if err != nil {
			// Cancelled meanwhile, or the list can't be read right now: none
			// of this sign-in is handed out.
			s.cancelAllUnclaimed(got.tokens, s.Now())
			if errors.Is(err, agenttoken.ErrNotRead) {
				writeErr(w, http.StatusServiceUnavailable, msgKeysNotChecked)
				return
			}
			writeErr(w, http.StatusBadRequest, signInRefused(err, "mergepace login"))
			return
		}
		keys = append(keys, map[string]any{"token": tok, "role": cl.Role, "repos": cl.Repos,
			"login": cl.By, "expires": time.Unix(cl.Expires, 0).UTC()})
	}
	if len(keys) == 0 {
		writeErr(w, http.StatusBadRequest, "This sign-in code is wrong, used or too old. Run mergepace login again.")
		return
	}
	out := map[string]any{"keys": keys}
	for k, v := range keys[0] {
		out[k] = v
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, out)
}

// msgKeysNotChecked answers a sign-in whose keys couldn't be checked
// against the key list (agenttoken.ErrNotRead): the sign-in is cancelled
// all the same (fail closed), and trying again soon may work.
const msgKeysNotChecked = "Couldn't check the keys. Run mergepace login again in a moment."

// apiWorkLogout cancels the request's worker key (`mergepace logout`).
func (s *Server) apiWorkLogout(w http.ResponseWriter, r *http.Request) {
	c, ok := keyClaims(r)
	if !ok || c.Kind != agenttoken.KindWorker {
		writeErr(w, http.StatusForbidden, msgOnlyComputerKey)
		return
	}
	if _, err := s.Issued.Cancel(c.Nonce, cmpOr(c.By, "mergepace logout"), s.Now()); err != nil {
		writeErr(w, http.StatusServiceUnavailable, "Couldn't cancel the key. It still works. Try again in 1 minute.")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "cancelled"})
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// cancelSignIn cancels the access key nonce of a sign-in that didn't
// finish. A key that can't be cancelled is logged (its ID is not a
// secret, the key itself is never logged); it ends by itself and the
// next sign-in goes on.
func (s *Server) cancelSignIn(nonce string, now time.Time) {
	if _, err := s.Issued.Cancel(nonce, "sign-in not finished", now); err != nil {
		s.Log.Warn("cancelling an access key of a sign-in that didn't finish", "key", nonce, "err", err)
	}
}

// cancelUnclaimed cancels a worker key whose sign-in never finished.
func (s *Server) cancelUnclaimed(token string, now time.Time) {
	if c, err := s.Tokens.Check(token, now); err == nil {
		s.cancelSignIn(c.Nonce, now)
	}
}

// cancelAllUnclaimed cancels every worker key of a sign-in that never
// finished.
func (s *Server) cancelAllUnclaimed(tokens []string, now time.Time) {
	for _, token := range tokens {
		s.cancelUnclaimed(token, now)
	}
}
