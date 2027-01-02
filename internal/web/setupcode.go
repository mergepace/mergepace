package web

// Setup codes (#1070; docs/design/launch/README.md, "The agents you need,
// set up in one step", part 2 "One command (setup code)"): the signed-in
// person makes a code on /cli/setup with their choices (repositories,
// roles, tiers, slots; the machine picks its agent); `mergepace setup --code` on a machine trades
// it for a pending request with the machine's name; the screen that made
// the code asks "Approve?"; only then are the keys made, one per role, as
// one setup group, with write access checked fresh for each repository.
//
// It is the reverse of the device flow: the code comes from the screen, not
// the terminal, so there is no code for an attacker to send someone. A code
// works once, for 10 minutes, only for the person who made it, and is never
// put in a link. A second use cancels the request. Tries are limited per
// address, wrong codes included. Codes are kept in the database, like
// device codes (#4127), so a code made before a restart, or on another
// server copy, still works: the code and the keys made on Approve sealed,
// the code, the machine's request and whose code it is by their hashes.
// Without a database (or MERGEPACE_TOKEN_KEY to seal them) they live in
// this copy's memory, and a restart loses them.

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	agentpkg "github.com/mergepace/mergepace/internal/agent"
	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/web/agentspage"
)

const (
	// setupCodeFor is how long a code (and the request it turns into)
	// lasts, from when it was made.
	setupCodeFor = deviceFor
	// setupCodesMax bounds the codes kept at once (all people).
	setupCodesMax = 1000
	// setupPerPerson bounds one person's codes kept at once.
	setupPerPerson = 5
	// setupTriesPerAddr bounds the codes one address may send in each
	// setupCodeFor, right or wrong.
	setupTriesPerAddr = deviceTriesPerAddr
	// setupInterval is how often `mergepace setup` asks whether the
	// request was approved.
	setupInterval = 3 * time.Second
	// setupSlotsMax is the most slots a code may ask for (as mergepace
	// work's --slots).
	setupSlotsMax = 8
	// setupCookie ties codes to the browser that made them when nobody
	// signs in with GitHub.
	setupCookie = "mergepace_setup"
	// setupTry is how the database counts setup codes sent from an address
	// (AddDeviceCount's kind).
	setupTry = "setup"
)

// setupCodeSealID binds a saved setup code (its hash) to its sealed code;
// setupKeysSealID to its sealed keys.
func setupCodeSealID(hash string) string { return "setup-code:" + hash }
func setupKeysSealID(hash string) string { return "setup-keys:" + hash }

// The states of a setup code.
const (
	setupWaiting  = "waiting"  // made, not used yet
	setupUsed     = "used"     // a machine used it: Approve?
	setupApproved = "approved" // keys made, waiting for the machine
	setupDone     = "done"     // the machine got its keys
	setupTwice    = "twice"    // used twice: cancelled
	setupDenied   = "denied"   // the person said no
)

// setupChoice is what the screen chose; the machine gets it with its keys.
type setupChoice struct {
	Repos []string
	Roles []string
	// Agent is "" unless the form names one: the machine then picks the
	// agent installed there.
	Agent string
	Tiers []string
	Slots int
	// Service: the line adds --service, so the machine installs the
	// worker as a service. It only shapes the line; the machine's keys
	// don't depend on it.
	Service bool
}

type setupReq struct {
	code    string // normalUserCode form
	owner   string // setupOwner of whoever made it
	choice  setupChoice
	made    time.Time
	expires time.Time
	state   string
	// Filled when a machine used the code.
	request string // what the machine asks with
	machine string
	from    string
	used    time.Time
	// tokens are the keys made on Approve, until the machine takes them.
	tokens []string
	// problem is the last thing Approve couldn't do, for the screen.
	problem string
}

type setupCodes struct {
	mu        sync.Mutex
	byCode    map[string]*setupReq
	byRequest map[string]*setupReq
	tries     map[string][]time.Time
	swept     time.Time
}

// pruneLocked drops ended codes, cancelling keys made but never taken
// (nobody holds them), and, once a minute, addresses with no recent tries.
func (c *setupCodes) pruneLocked(now time.Time, cancel func(token string)) {
	if c.byCode == nil {
		c.byCode, c.byRequest, c.tries = map[string]*setupReq{}, map[string]*setupReq{}, map[string][]time.Time{}
	}
	for k, v := range c.byCode {
		if !now.Before(v.expires) {
			delete(c.byCode, k)
			if v.request != "" {
				delete(c.byRequest, v.request)
			}
			for _, t := range v.tokens {
				cancel(t)
			}
		}
	}
	if now.Sub(c.swept) < time.Minute {
		return
	}
	c.swept = now
	for k, list := range c.tries {
		if list = recent(list, now); len(list) == 0 {
			delete(c.tries, k)
		} else {
			c.tries[k] = list
		}
	}
}

// setupOwner is who the person on r is, for their codes: their account
// with sign-in, otherwise this browser (a cookie, made when create is set).
// "" when it can't be told.
func (s *Server) setupOwner(w http.ResponseWriter, r *http.Request, create bool) string {
	if s.Auth != nil {
		u := s.Auth.Current(r)
		if u == nil {
			return ""
		}
		return noticeKey(u.Login, u.ID)
	}
	if c, err := r.Cookie(setupCookie); err == nil && cliStateRe.MatchString(c.Value) {
		return "browser:" + c.Value
	}
	if !create || w == nil {
		return ""
	}
	b := make32()
	if b == "" {
		return ""
	}
	http.SetCookie(w, &http.Cookie{Name: setupCookie, Value: b, Path: "/cli/setup", HttpOnly: true,
		SameSite: http.SameSiteStrictMode, Secure: s.requestHTTPS(r), MaxAge: int(setupCodeFor.Seconds()) * 6})
	return "browser:" + b
}

// make32 is 32 random bytes, URL-safe; "" if the random source fails.
func make32() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return ""
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

// setupCodeRow is one of the person's codes on the screen.
// DoneText is the line shown when the machine has its keys.
func (r setupCodeRow) DoneText() string {
	machine := r.Machine
	if machine == "" {
		machine = "The machine"
	}
	return fmt.Sprintf("✓ %s has its keys (%s for %s).", machine, andList(r.Choice.Roles), strings.Join(r.Choice.Repos, ", "))
}

type setupCodeRow struct {
	uiMsg
	Code    string
	Choice  setupChoice
	State   string
	Machine string
	From    string
	Used    time.Time
	Expires time.Time
	Problem string
	// Line is the line to copy; LineProblem says why there is none.
	Line, LineProblem string
	// ContainerLine is the `docker run` line for the operator's worker
	// image ("" when MERGEPACE_WORKER_IMAGE isn't set), and ContainerDocs
	// the page that says how to limit its network.
	ContainerLine, ContainerDocs string
	// Steps is the line's three commands (download, check, run) one by one, for people who don't paste a chain of commands.
	Steps []string
	// Index tells the row's boxes apart on the page.
	Index int
	// Pulls is what Approve does for the pull requests of a computer that
	// builds, and Agent the agent it runs ("" for whichever is there).
	Pulls setupPulls
	Agent string
	// Next marks the row whose button is the page's one filled button:
	// the first that asks "Approve?", else the first line to copy.
	Next bool
	// Fresh marks the newest line to copy, which Make the line answers
	// with the focus on its heading.
	Fresh bool
}

type setupCodePage struct {
	uiMsg
	Login   string
	Off     bool
	Admin   bool // the person runs this server (serverAdmin)
	Problem string
	Repos   []string
	Picked  string // the repository the screen was opened for
	Rows    []setupCodeRow
	// ReadFailed: the saved codes couldn't be read, so Rows may miss some.
	ReadFailed bool
	// Busy: a row holds the next step, so "Make the line to copy" is
	// outlined (one filled button per page).
	Busy    bool
	Tiers   []string
	MaxSlot int
	// Planner: the planner is on for a repository the form lists or the
	// refused form named, so it offers Plan. PlannerTick: Plan was ticked
	// on the form that came back here.
	Planner, PlannerTick bool
	// Back is the Agents screen's address when the rows are shown there:
	// Approve and the refresh come back to it ("" on /cli/setup).
	Back string
	// Focus: the part is the answer to Make the line, so the keyboard
	// and a screen reader start at the new line's heading.
	Focus bool
}

// cliSetup is GET /cli/setup: the person's codes and the form for a new
// one. ?repo= only picks the repository to tick; a code is never read
// from the address.
func (s *Server) cliSetup(w http.ResponseWriter, r *http.Request) {
	s.renderSetup(w, r, http.StatusOK, "")
}

// setupPlannerLookups caps the repositories checked for the planner when
// the form is drawn.
const setupPlannerLookups = 50

func (s *Server) renderSetup(w http.ResponseWriter, r *http.Request, status int, problem string) {
	d := setupCodePage{Problem: problem, Off: s.Tokens == nil, Admin: s.serverAdmin(r), Repos: s.myRepos(r), Tiers: agentpkg.Tiers, MaxSlot: setupSlotsMax}
	if p := strings.TrimSpace(r.URL.Query().Get("repo")); validRepo(p) {
		d.Picked = p
		if !slices.ContainsFunc(d.Repos, func(x string) bool { return strings.EqualFold(x, p) }) {
			d.Repos = append([]string{p}, d.Repos...)
		}
	}
	if s.Auth != nil {
		if u := s.Auth.Current(r); u != nil {
			d.Login = u.Login
		}
	}
	d.PlannerTick = slices.Contains(r.PostForm["role"], agenttoken.RolePlanner)
	d.Planner = d.PlannerTick
	if !d.Planner {
		// Bounded: the planner setting is read once for each repository
		// listed, up to setupPlannerLookups.
		for i, repo := range d.Repos {
			if i == setupPlannerLookups {
				break
			}
			if d.Planner = s.plannerOn(repo); d.Planner {
				break
			}
		}
	}
	d.Rows, d.ReadFailed = s.setupRows(r, s.setupOwner(nil, r, false))
	d.Busy = slices.ContainsFunc(d.Rows, func(x setupCodeRow) bool { return x.Next })
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	s.render(w, "clilogin", "setupcode", d)
}

// cliSetupPart is GET /cli/setup/part: the person's codes only, which the
// screen asks for every few seconds to show "Approve?" when a machine used
// a code.
func (s *Server) cliSetupPart(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	rows, failed := s.setupRows(r, s.setupOwner(nil, r, false))
	s.render(w, "clilogin", "setuprows", setupCodePage{Rows: rows, ReadFailed: failed, Back: setupBack(r.URL.Query().Get("back"))})
}

// setupRows is owner's codes, newest first. failed is true when the
// database read failed, so the screen says so instead of looking empty.
func (s *Server) setupRows(r *http.Request, owner string) (rows []setupCodeRow, failed bool) {
	if owner == "" {
		return nil, false
	}
	now := s.Now()
	c := &s.setupCodes
	c.mu.Lock()
	c.pruneLocked(now, func(tok string) { s.cancelUnclaimed(tok, now) })
	row := func(v *setupReq) setupCodeRow {
		return setupCodeRow{Code: showUserCode(v.code), Choice: v.choice, State: v.state, Machine: v.machine,
			From: shownAddress(v.from, s.clientAddr(r)), Used: v.used, Expires: v.expires, Problem: v.problem}
	}
	for _, v := range c.byCode {
		if v.owner == owner {
			rows = append(rows, row(v))
		}
	}
	c.mu.Unlock()
	if db := s.signIns(); db != nil {
		ctx, cancel := context.WithTimeout(r.Context(), signInTimeout)
		saved, err := db.SetupCodes(ctx, signInHash(owner), now)
		cancel()
		if err != nil {
			s.Log.Warn("reading setup codes from the database", "err", err)
			failed = true
		}
		for _, sc := range saved {
			if v, err := s.openSetup(sc); err != nil {
				s.Log.Warn("a saved setup code can't be opened (MERGEPACE_TOKEN_KEY changed?)", "err", err)
			} else {
				rows = append(rows, row(v))
			}
		}
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].Expires.After(rows[j].Expires) })
	rows = onlyNewestLines(rows)
	image := s.workerImage()
	for i := range rows {
		rows[i].Index = i
		if rows[i].State == setupUsed {
			rows[i].Pulls = s.setupPullsOf(rows[i].Choice, func(repo string) bool { return s.canEdit(r.Context(), r, repo) })
			if a, ok := agentpkg.For(rows[i].Choice.Agent); ok {
				rows[i].Agent = a.Spec().Title
			}
		}
		if rows[i].State != setupWaiting {
			continue
		}
		if image != "" {
			// The image knows its server (it was built from it), so
			// the container line needs only the code.
			rows[i].ContainerLine = containerLine(image, rows[i].Code)
			if docs := s.docsOutside(); docs != "" {
				rows[i].ContainerDocs = docs + "/worker-container.md"
			}
		}
		var err error
		if rows[i].Line, err = s.installLine(r, rows[i].Code, rows[i].Choice.Service); err != nil {
			rows[i].LineProblem = err.Error()
			continue
		}
		rows[i].Steps = strings.Split(rows[i].Line, " && ")
	}
	markNext(rows)
	return rows, failed
}

// choiceKey is what makes two codes the same choice: the repositories, the
// roles and the agent (not the sizes, the slots or the service).
func choiceKey(c setupChoice) string {
	norm := func(v []string) string {
		v = slices.Clone(v)
		for i := range v {
			v[i] = strings.ToLower(v[i])
		}
		slices.Sort(v)
		return strings.Join(v, ",")
	}
	return norm(c.Repos) + "|" + norm(c.Roles) + "|" + c.Agent
}

// onlyNewestLines leaves out the lines to copy nobody needs, from rows
// newest first: of the unused codes for one choice only the newest stays
// (the older ones end by themselves), and none stays once a computer used
// a newer code for that choice. A code a computer used always stays, so its
// question is never hidden. A code made after the computer connected is a
// new line (another computer), so it stays.
func onlyNewestLines(rows []setupCodeRow) []setupCodeRow {
	connected := map[string]time.Time{} // choice: when its newest connected code ends
	for _, r := range rows {
		if r.State != setupWaiting {
			if k := choiceKey(r.Choice); r.Expires.After(connected[k]) {
				connected[k] = r.Expires
			}
		}
	}
	shown := map[string]bool{}
	out := rows[:0:0]
	for _, r := range rows {
		if r.State == setupWaiting {
			k := choiceKey(r.Choice)
			if shown[k] || connected[k].After(r.Expires) {
				continue
			}
			shown[k] = true
		}
		out = append(out, r)
	}
	return out
}

// workerImageEnv names the operator's worker container image (design:
// docs/design/launch/README.md, "The agents you need, set up in one step",
// part 3 "A ready container"; docs/worker-container.md). When it is set,
// "Add agents" gives the `docker run` line for it; when it isn't, the
// container choice is hidden.
const workerImageEnv = "MERGEPACE_WORKER_IMAGE"

// workerImageRe is an image reference Docker takes: an optional registry
// host (and port), lower-case path parts, an optional tag and an optional
// sha256 digest. Nothing a shell reads as syntax, so it goes into the line
// to copy as it is.
var workerImageRe = regexp.MustCompile(`^[a-z0-9]+(?:[._-][a-z0-9]+)*(?:\.[a-z0-9]+(?:[._-][a-z0-9]+)*)*(?::[0-9]{1,5})?(?:/[a-z0-9]+(?:(?:[._]|__|-+)[a-z0-9]+)*)*(?::[A-Za-z0-9_][A-Za-z0-9_.-]{0,127})?(?:@sha256:[0-9a-f]{64})?$`)

// CheckWorkerImage says what is wrong with image, the value of
// MERGEPACE_WORKER_IMAGE; nil when it is empty (no container choice) or an
// image name. The server checks it at start, so a typo stops it there
// instead of hiding the container choice.
func CheckWorkerImage(image string) error {
	image = strings.TrimSpace(image)
	if image == "" || len(image) <= 255 && workerImageRe.MatchString(image) {
		return nil
	}
	return fmt.Errorf("%s=%q isn't an image name: set it to where you pushed the worker image, e.g. ghcr.io/acme/mergepace-worker:latest (docs/worker-container.md), or leave it out to hide the container choice", workerImageEnv, image)
}

// workerImage is the operator's worker image, "" when it isn't set (or
// isn't an image name, which the server refused at start).
func (s *Server) workerImage() string {
	image := strings.TrimSpace(s.WorkerImage)
	if image == "" || CheckWorkerImage(image) != nil {
		return ""
	}
	return image
}

// containerLine is the line that runs the worker in a container (design,
// part 2): a named volume keeps the keys and the agent's sign-in across
// restarts and image updates, and on a restart the worker sees its keys
// and doesn't use the code again.
func containerLine(image, code string) string {
	return "docker run -d --name mergepace-worker --restart unless-stopped -v mergepace-worker:/home/worker " + image + " --code " + code
}

// markNext marks the one row whose button is filled: a machine waiting
// for "Approve?" comes before a line still to copy.
func markNext(rows []setupCodeRow) {
	for _, want := range []func(setupCodeRow) bool{
		func(x setupCodeRow) bool { return x.State == setupUsed },
		func(x setupCodeRow) bool { return x.State == setupWaiting && (x.Line != "" || x.ContainerLine != "") },
	} {
		for i := range rows {
			if want(rows[i]) {
				rows[i].Next = true
				return
			}
		}
	}
}

// readSetupChoice reads the form's choices; problem says what to fix.
func readSetupChoice(f map[string][]string) (setupChoice, string) {
	get := func(k string) string {
		if v := f[k]; len(v) > 0 {
			return strings.TrimSpace(v[0])
		}
		return ""
	}
	ch := setupChoice{Repos: formRepos(f["repo"]), Agent: get("agent"), Slots: 1}
	// The planner only while the repository's planner setting is on: the
	// screen offers it then, and mintWorkerKeys checks it (#2477).
	for _, role := range []string{agenttoken.RoleBuilder, agenttoken.RoleReviewer, agenttoken.RolePlanner} {
		if slices.Contains(f["role"], role) {
			ch.Roles = append(ch.Roles, role)
		}
	}
	ch.Service = get("service") == "1"
	for _, t := range agentpkg.Tiers {
		if slices.Contains(f["tier"], t) {
			ch.Tiers = append(ch.Tiers, t)
		}
	}
	if len(ch.Tiers) == 0 {
		ch.Tiers = []string{"standard"}
	}
	if v := get("slots"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > setupSlotsMax {
			return ch, fmt.Sprintf("Pick 1 to %d agents at once.", setupSlotsMax)
		}
		ch.Slots = n
	}
	switch {
	case len(ch.Roles) == 0:
		return ch, "Pick what the agents do: build, review, or both."
	case len(ch.Repos) == 0 || len(ch.Repos) > agenttoken.MaxWorkerRepos:
		return ch, fmt.Sprintf("Pick 1 to %d repositories.", agenttoken.MaxWorkerRepos)
	}
	// The screen doesn't ask which agent (docs/design/ui, "Setup in the
	// fewest steps", section 1 step 3): with none, `mergepace setup`
	// picks the one installed on the machine. One that is named (the
	// API, an older screen) must be an agent adapter.
	if ch.Agent == agentAnyCommand {
		// "Any command": the machine's own command isn't something a
		// screen sets (docs/worker.md); it starts as for no choice.
		ch.Agent = ""
	}
	if _, ok := agentpkg.For(ch.Agent); ch.Agent != "" && !ok {
		return ch, "Mergepace doesn't know that agent. Leave it out: the machine picks the agent installed there."
	}
	return ch, ""
}

// cliSetupMake is POST /cli/setup: make a code with the form's choices,
// then show it (303 to GET /cli/setup, so a reload makes no other code).
func (s *Server) cliSetupMake(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, msgFormUnread, http.StatusBadRequest)
		return
	}
	if s.Tokens == nil {
		s.renderSetup(w, r, http.StatusServiceUnavailable, "")
		return
	}
	ch, problem := readSetupChoice(r.PostForm)
	if why := agentStopped(r.Context(), s, ch.Agent); problem == "" && why != "" {
		problem = "Pick another agent: " + why + "."
	}
	if problem != "" {
		setupRefused(s, w, r, http.StatusUnprocessableEntity, problem)
		return
	}
	// Checked now, so a code that can't be approved isn't made; checked
	// again, fresh, on Approve.
	for _, repo := range ch.Repos {
		if !s.canSee(r, repo) {
			setupRefused(s, w, r, http.StatusForbidden, "You can't open "+repo+" on GitHub, or the Mergepace app isn't installed on it.")
			return
		}
		if _, _, msg := s.tokenMaker(r, repo); msg != "" {
			setupRefused(s, w, r, http.StatusForbidden, msg)
			return
		}
	}
	if slices.Contains(ch.Roles, agenttoken.RolePlanner) {
		if msg := s.plannerOff(ch.Repos); msg != "" {
			setupRefused(s, w, r, http.StatusUnprocessableEntity, msg)
			return
		}
	}
	owner := s.setupOwner(w, r, true)
	if owner == "" {
		setupRefused(s, w, r, http.StatusServiceUnavailable, "Couldn't make a code. Try again.")
		return
	}
	now := s.Now()
	if db := s.signIns(); db != nil {
		s.setupMakeSaved(w, r, db, owner, ch, now)
		return
	}
	c := &s.setupCodes
	c.mu.Lock()
	c.pruneLocked(now, func(tok string) { s.cancelUnclaimed(tok, now) })
	mine := 0
	for _, v := range c.byCode {
		if v.owner == owner {
			mine++
		}
	}
	if mine >= setupPerPerson || len(c.byCode) >= setupCodesMax {
		c.mu.Unlock()
		setupRefused(s, w, r, http.StatusTooManyRequests, msgSetupEnough)
		return
	}
	var code string
	for range 5 {
		u, err := newUserCode()
		if err != nil {
			break
		}
		if _, taken := c.byCode[u]; !taken {
			code = u
			break
		}
	}
	if code == "" {
		c.mu.Unlock()
		setupRefused(s, w, r, http.StatusServiceUnavailable, "Couldn't make a code. Try again.")
		return
	}
	c.byCode[code] = &setupReq{code: code, owner: owner, choice: ch, made: now, expires: now.Add(setupCodeFor), state: setupWaiting}
	c.mu.Unlock()
	setupMade(s, w, r, owner)
}

// setupMade answers a press of Make the line that made a code: for htmx
// only the part with the lines, the new one at its heading; else the page
// again (303), at the lines.
func setupMade(s *Server, w http.ResponseWriter, r *http.Request, owner string) {
	w.Header().Set("Cache-Control", "no-store")
	if !setupPressed(r) {
		http.Redirect(w, r, setupBackOr(r.PostForm.Get("back"))+"#"+setupLinesID, http.StatusSeeOther)
		return
	}
	rows, failed := s.setupRows(r, owner)
	if i := slices.IndexFunc(rows, func(x setupCodeRow) bool { return x.State == setupWaiting }); i >= 0 {
		rows[i].Fresh = true
	}
	s.render(w, "clilogin", "setuprows", setupCodePage{Rows: rows, ReadFailed: failed, Back: setupBack(r.PostForm.Get("back")), Focus: true})
}

// setupPressed is true for Make the line sent by htmx from the lines' part.
func setupPressed(r *http.Request) bool {
	return isHX(r) && r.Header.Get("HX-Target") == setupLinesID
}

// setupLinesID is the part of the page that holds the lines to copy.
const setupLinesID = "setup-lines"

// setupRefused says why Make the line was refused. For htmx it is said next
// to the button and the lines stay; else it is the whole page, as before.
func setupRefused(s *Server, w http.ResponseWriter, r *http.Request, status int, problem string) {
	if !setupPressed(r) || problem == "" {
		s.renderSetup(w, r, status, problem)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("HX-Retarget", "#setup-problem")
	w.Header().Set("HX-Reswap", "innerHTML")
	s.render(w, "clilogin", "setupproblem", setupCodePage{Problem: problem})
}

// msgSetupEnough is why no more codes are made for now.
const msgSetupEnough = "You have enough codes waiting. Use one of them, or wait 10 minutes for them to end."

// setupMakeSaved is cliSetupMake with the codes in the database: the
// person's codes and everyone's are counted over every copy.
func (s *Server) setupMakeSaved(w http.ResponseWriter, r *http.Request, db SignInStore, owner string, ch setupChoice, now time.Time) {
	ctx, cancel := context.WithTimeout(r.Context(), signInTimeout)
	defer cancel()
	choice, err := json.Marshal(ch)
	if err != nil {
		setupRefused(s, w, r, http.StatusServiceUnavailable, "Couldn't make a code. Try again.")
		return
	}
	for range 5 {
		code, err := newUserCode()
		if err != nil {
			break
		}
		id := signInHash(code)
		taken, err := db.KeepSetupCode(ctx, store.SetupCode{ID: id, Code: s.Launch.Sealer.Seal(setupCodeSealID(id), code), Owner: signInHash(owner),
			Choice: choice, Made: now, Expires: now.Add(setupCodeFor), State: setupWaiting}, setupPerPerson, setupCodesMax, now)
		switch {
		case errors.Is(err, store.ErrFull):
			setupRefused(s, w, r, http.StatusTooManyRequests, msgSetupEnough)
			return
		case err != nil:
			s.Log.Warn("keeping a setup code in the database", "err", err)
			setupRefused(s, w, r, http.StatusServiceUnavailable, "Couldn't make a code. Try again in a moment.")
			return
		case !taken:
			w.Header().Set("Cache-Control", "no-store")
			setupMade(s, w, r, owner)
			return
		}
	}
	setupRefused(s, w, r, http.StatusServiceUnavailable, "Couldn't make a code. Try again.")
}

// openSetup is a saved setup code as kept in memory, its code and keys
// opened. Its owner stays the hash, and its request is left out: the
// saved one is a hash too.
func (s *Server) openSetup(sc store.SetupCode) (*setupReq, error) {
	code, err := s.Launch.Sealer.Open(setupCodeSealID(sc.ID), sc.Code)
	if err != nil {
		return nil, err
	}
	v := &setupReq{code: code, owner: sc.Owner, made: sc.Made, expires: sc.Expires, state: sc.State,
		machine: sc.Machine, from: sc.From, used: sc.Used, problem: sc.Problem}
	if err := json.Unmarshal(sc.Choice, &v.choice); err != nil {
		return nil, err
	}
	if sc.Tokens != nil {
		if v.tokens, err = s.openTokens(setupKeysSealID(sc.ID), sc.Tokens); err != nil {
			return nil, err
		}
	}
	return v, nil
}

// keepSetup writes what can change of v back to sc, its keys sealed.
func (s *Server) keepSetup(sc *store.SetupCode, v *setupReq) {
	sc.State, sc.Machine, sc.From, sc.Used, sc.Problem, sc.Tokens = v.state, v.machine, v.from, v.used, v.problem, nil
	if len(v.tokens) > 0 {
		sc.Tokens = s.sealTokens(setupKeysSealID(sc.ID), v.tokens)
	}
}

// updateSetup hands fn the saved setup code id (or, with byRequest, the
// one the machine's request hash belongs to), opened, under its row lock,
// and saves it back when fn returns true. found is false for an unknown
// or ended code, or one that can't be opened (logged).
func (s *Server) updateSetup(ctx context.Context, db SignInStore, id string, byRequest bool, now time.Time, fn func(sc *store.SetupCode, v *setupReq) bool) (found bool, err error) {
	update := db.UpdateSetupCode
	if byRequest {
		update = db.UpdateSetupRequest
	}
	opened := false
	found, err = update(ctx, id, now, func(sc *store.SetupCode) bool {
		v, oerr := s.openSetup(*sc)
		if oerr != nil {
			s.Log.Warn("a saved setup code can't be opened (MERGEPACE_TOKEN_KEY changed?)", "err", oerr)
			return false
		}
		opened = true
		if !fn(sc, v) {
			return false
		}
		s.keepSetup(sc, v)
		return true
	})
	return found && opened, err
}

// cliSetupDecide is POST /cli/setup/approve: the person's Approve (or "No,
// that wasn't me") for a code a machine used. Only the person who made the
// code can decide; the keys are made here, after write access is checked
// fresh for each repository.
func (s *Server) cliSetupDecide(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, msgFormUnread, http.StatusBadRequest)
		return
	}
	owner := s.setupOwner(nil, r, false)
	code := normalUserCode(r.PostForm.Get("code"))
	approve := r.PostForm.Get("do") == "approve"
	now := s.Now()
	c := &s.setupCodes
	c.mu.Lock()
	c.pruneLocked(now, func(tok string) { s.cancelUnclaimed(tok, now) })
	v := c.byCode[code]
	if db := s.signIns(); v == nil && db != nil {
		// Not made on this copy while the database was away: saved.
		c.mu.Unlock()
		s.setupDecideSaved(w, r, db, code, owner, approve, now)
		return
	}
	if !setupDecidable(v, owner, owner) {
		c.mu.Unlock()
		s.renderSetup(w, r, http.StatusUnprocessableEntity, msgSetupNothing)
		return
	}
	if !approve {
		v.state = setupDenied
		c.mu.Unlock()
		http.Redirect(w, r, setupBackOr(r.PostForm.Get("back")), http.StatusSeeOther)
		return
	}
	ch, machine, from := v.choice, v.machine, v.from
	c.mu.Unlock()

	toks, cs, problem := s.mintSetupKeys(r, ch)
	c.mu.Lock()
	problem = setupApprove(c.byCode[code], toks, problem, now)
	c.mu.Unlock()
	s.setupApproved(w, r, ch, cs, problem, machine, from, now)
}

// setupPulls says, for a computer that builds, in which of its repositories
// nothing opens its pull requests: a worker's run can push and not open one
// (api_gitaccess.go), and Mergepace opens it only with
// handoff.open_pull_request on. Approve turns that on in On, as the page
// says above the button, and in those of Ask, where somebody turned it off,
// only when the person ticks it. Admin lists those where the person may not
// change it.
type setupPulls struct{ On, Ask, Admin []string }

// setupPullsField is the form's field for the repositories the page said it
// turns on or that the person ticked.
const setupPullsField = "open_pulls"

// setupPullsOf is ch's setupPulls. Repositories where the run uses the
// computer's own git sign-in open theirs themselves, and a setting that
// can't be read is left alone.
func (s *Server) setupPullsOf(ch setupChoice, mayEdit func(repo string) bool) (out setupPulls) {
	if !slices.Contains(ch.Roles, agenttoken.RoleBuilder) || s.Settings == nil || s.App == nil && s.agentTokenMint == nil {
		return out
	}
	for _, repo := range ch.Repos {
		on, err := s.handoffOpenSetting(repo)
		switch {
		case err != nil || on || sourceElsewhere(s.Router, repo) != nil:
		case !mayEdit(repo):
			out.Admin = append(out.Admin, repo)
		case bool(s.Settings.For(repo).OpenPullsOff):
			out.Ask = append(out.Ask, repo)
		default:
			out.On = append(out.On, repo)
		}
	}
	return out
}

// setupOpensPulls turns on, after an Approve, what the page said it would
// and the person ticked: nothing the form doesn't name. It returns the
// repositories where that failed.
func (s *Server) setupOpensPulls(r *http.Request, ch setupChoice) (failed []string) {
	named := r.PostForm[setupPullsField]
	if len(named) == 0 {
		return nil
	}
	plan := s.setupPullsOf(ch, func(repo string) bool {
		return s.mayEditLevel(r.Context(), r, levelTarget{Kind: levels.Repo, Repo: repo}).OK
	})
	for _, repo := range slices.Concat(plan.On, plan.Ask) {
		if !containsFold(named, repo) {
			continue
		}
		if _, _, err := s.updateHeld(r.Context(), s.heldByOf(r), repo, func(st *settings.Settings) {
			st.OpenPulls, st.OpenPullsOff = true, false
			st.UpdatedBy, st.UpdatedAt = s.user(r), s.now().UTC()
		}); err != nil {
			s.Log.Warn("setup code: turning on Mergepace's pull requests", "repo", repo, "err", err)
			failed = append(failed, repo)
			continue
		}
		s.afterSettings(repo)
	}
	return failed
}

// mintSetupKeys makes the keys ch asks for, after checking write access
// fresh for each repository; problem says why none were made.
func (s *Server) mintSetupKeys(r *http.Request, ch setupChoice) ([]string, []agenttoken.Claims, string) {
	group := make32()
	if group == "" {
		return nil, nil, "Couldn't make the keys. Try again."
	}
	// One setup group for every key of this approval: the self-review
	// rule counts them as one key.
	toks, cs, _, problem := s.mintWorkerKeys(r, ch.Repos, ch.Roles, "g-"+group[:22], "setup code")
	return toks, cs, problem
}

// msgSetupNothing is why a code can't be approved or turned down.
const msgSetupNothing = "There's nothing to approve for that code: it ended, was used twice, or was already decided. Make a new one if you need it."

// setupDecidable says whether v waits for its maker's Approve, and owner
// (as v keeps it: want) is its maker.
func setupDecidable(v *setupReq, owner, want string) bool {
	return v != nil && owner != "" && subtle.ConstantTimeCompare([]byte(v.owner), []byte(want)) == 1 && v.state == setupUsed
}

// setupApprove gives v (nil: it ended) the keys made for it, toks, unless
// minting them failed (problem, kept for the screen) or v was used again
// or ended meanwhile. It returns the problem to show ("" when approved).
func setupApprove(v *setupReq, toks []string, problem string, now time.Time) string {
	switch {
	case problem != "":
		if v != nil {
			v.problem = problem
		}
		return problem
	case v == nil || v.state != setupUsed || !now.Before(v.expires):
		// Used twice or ended while the keys were made: nobody gets them.
		return "The code was used again or ended meanwhile, so nothing was approved. Make a new one."
	}
	v.state, v.tokens, v.problem = setupApproved, toks, ""
	return ""
}

// setupApproved answers an Approve after setupApprove: the keys made are
// cancelled when it says a problem (nobody gets them), and logged
// otherwise.
func (s *Server) setupApproved(w http.ResponseWriter, r *http.Request, ch setupChoice, cs []agenttoken.Claims, problem, machine, from string, now time.Time) {
	if problem != "" {
		for _, cl := range cs {
			s.cancelSignIn(cl.Nonce, now)
		}
		s.renderSetup(w, r, http.StatusUnprocessableEntity, problem)
		return
	}
	for _, cl := range cs {
		for _, repo := range cl.Repos {
			s.Events.Add(events.Event{Repo: repo, Kind: events.WorkerKeyMade, Agent: cl.By,
				Detail: fmt.Sprintf("%s access key for %s, by setup code (machine %q%s)", cl.Role, strings.Join(cl.Repos, ", "), machine, fromDetail(shownAddress(from, s.clientAddr(r))))})
		}
	}
	if failed := s.setupOpensPulls(r, ch); len(failed) > 0 {
		s.renderSetup(w, r, http.StatusServiceUnavailable, "The computer is approved, but Mergepace couldn't save that it opens the pull requests in "+strings.Join(failed, ", ")+". Turn it on there: Merging, An agent can't open its pull request.")
		return
	}
	http.Redirect(w, r, setupBackOr(r.PostForm.Get("back")), http.StatusSeeOther)
}

// setupDecideSaved is cliSetupDecide for a code in the database: it may
// have been made, and used, on any copy.
func (s *Server) setupDecideSaved(w http.ResponseWriter, r *http.Request, db SignInStore, code, owner string, approve bool, now time.Time) {
	ctx, cancel := context.WithTimeout(r.Context(), signInTimeout)
	defer cancel()
	id := signInHash(code)
	var ch setupChoice
	var machine, from string
	ok := false
	_, err := s.updateSetup(ctx, db, id, false, now, func(_ *store.SetupCode, v *setupReq) bool {
		if !setupDecidable(v, owner, signInHash(owner)) {
			return false
		}
		ok, ch, machine, from = true, v.choice, v.machine, v.from
		if !approve {
			v.state = setupDenied
			return true
		}
		return false
	})
	if err != nil {
		s.Log.Warn("reading a setup code from the database", "err", err)
		s.renderSetup(w, r, http.StatusServiceUnavailable, "Couldn't check the code. Try again in a moment.")
		return
	}
	if !ok {
		s.renderSetup(w, r, http.StatusUnprocessableEntity, msgSetupNothing)
		return
	}
	if !approve {
		http.Redirect(w, r, setupBackOr(r.PostForm.Get("back")), http.StatusSeeOther)
		return
	}
	toks, cs, problem := s.mintSetupKeys(r, ch)
	// The access checks may use most of ctx's time, so the save has its
	// own: slow GitHub must not cancel keys that were made (#4209).
	sctx, scancel := context.WithTimeout(context.WithoutCancel(r.Context()), signInTimeout)
	defer scancel()
	found, err := s.updateSetup(sctx, db, id, false, now, func(_ *store.SetupCode, v *setupReq) bool {
		problem = setupApprove(v, toks, problem, now)
		return true
	})
	switch {
	case err != nil:
		s.Log.Warn("saving an approved setup code in the database", "err", err)
		problem = "Couldn't save the approval, so nothing was approved. Try again in a moment."
	case !found && problem == "":
		problem = setupApprove(nil, nil, "", now)
	}
	s.setupApproved(w, r, ch, cs, problem, machine, from, now)
}

// setupBack is back when it is a repository's Agents screen
// (/r/owner/name/agents), else "": the only place the Agents screen's
// forms send people back to, so a form can't send them anywhere else.
func setupBack(back string) string {
	repo, ok := strings.CutPrefix(back, "/r/")
	if !ok {
		return ""
	}
	if repo, ok = strings.CutSuffix(repo, "/agents"); !ok || !validRepo(repo) {
		return ""
	}
	return back
}

// setupBackOr is where a setup form goes next: the Agents screen it came
// from, else /cli/setup.
func setupBackOr(back string) string {
	if b := setupBack(back); b != "" {
		return b + "?open=" + agentspage.Add + "&where=" + whereComputer
	}
	return "/cli/setup"
}

// setupBadCode is how the API says a code can't be used.
const setupBadCode = "This setup code is wrong, used or older than 10 minutes. Make a new one on Agents in Mergepace and copy the whole line again."

// apiSetupStart is POST /api/v1/cli/setup, from `mergepace setup --code`:
// {"code": "BCDF-GHJK", "machine": "<host name>"}. It turns the code into
// a pending request the screen asks to approve, and answers what the
// machine asks with next ("request").
func (s *Server) apiSetupStart(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Code    string `json:"code"`
		Machine string `json:"machine"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || strings.TrimSpace(req.Code) == "" {
		writeErr(w, http.StatusBadRequest, `Send "code" and "machine".`)
		return
	}
	if s.Tokens == nil {
		writeErr(w, http.StatusServiceUnavailable, "This server doesn't make access keys: whoever runs it hasn't set MERGEPACE_TOKEN_KEY.")
		return
	}
	machine := cleanMachine(req.Machine)
	now, addr := s.Now(), s.clientAddr(r)
	code := normalUserCode(req.Code)
	request := make32()
	if request == "" {
		writeErr(w, http.StatusInternalServerError, "Couldn't start the setup. Try again.")
		return
	}
	db := s.signIns()
	if db != nil && !s.setupTryCounted(w, r, db, addr, now) {
		return
	}
	c := &s.setupCodes
	c.mu.Lock()
	c.pruneLocked(now, func(tok string) { s.cancelUnclaimed(tok, now) })
	// Every try counts, right or wrong: here, or in the database.
	if db == nil && !count(c.tries, addr, setupTriesPerAddr, now) {
		c.mu.Unlock()
		w.Header().Set("Retry-After", "60")
		writeErr(w, http.StatusTooManyRequests, msgSetupTooMany)
		return
	}
	v := c.byCode[code]
	if v == nil && db != nil {
		// Not made on this copy while the database was away: saved.
		c.mu.Unlock()
		s.setupStartSaved(w, r, db, code, request, machine, addr, now)
		return
	}
	status, cancel := useSetup(v, request, machine, addr, now)
	var left time.Duration
	if status == http.StatusOK {
		c.byRequest[request] = v
		left = v.expires.Sub(now)
	}
	c.mu.Unlock()
	s.cancelAllUnclaimed(cancel, now)
	writeSetupStart(w, status, request, machine, left)
}

// msgSetupTooMany is why an address may send no more setup codes for now.
const msgSetupTooMany = "Too many setup codes were tried from here. Wait a few minutes, then make a new code and try again."

// setupTryCounted counts a setup code sent from addr in the database, over
// every copy, or answers why it can't be (false then).
func (s *Server) setupTryCounted(w http.ResponseWriter, r *http.Request, db SignInStore, addr string, now time.Time) bool {
	ctx, cancel := context.WithTimeout(r.Context(), signInTimeout)
	defer cancel()
	ok, err := db.AddDeviceCount(ctx, setupTry, addr, setupTriesPerAddr, deviceAddrsMax, now.Add(-setupCodeFor), now)
	switch {
	case err != nil:
		s.Log.Warn("counting a setup code try in the database", "err", err)
		writeErr(w, http.StatusServiceUnavailable, msgSetupNotChecked)
		return false
	case ok:
		return true
	}
	w.Header().Set("Retry-After", "60")
	if s.deviceAddrRefused(ctx, db, setupTry, addr, setupTriesPerAddr, now) {
		writeErr(w, http.StatusServiceUnavailable, msgDeviceBusy)
	} else {
		writeErr(w, http.StatusTooManyRequests, msgSetupTooMany)
	}
	return false
}

// msgSetupNotChecked: the database couldn't be asked about a setup code.
const msgSetupNotChecked = "Couldn't check the setup code. Try again in a moment."

// useSetup is a machine's use of v (nil: no such code), asking with
// request from addr: the status to answer, and the keys to cancel. Only
// the first use counts: a second one cancels the request, and any keys
// made for it but not taken yet.
func useSetup(v *setupReq, request, machine, addr string, now time.Time) (status int, cancel []string) {
	if v == nil || !now.Before(v.expires) {
		return http.StatusBadRequest, nil
	}
	if v.state != setupWaiting {
		if v.state == setupUsed || v.state == setupApproved {
			cancel = v.tokens
			v.state, v.tokens = setupTwice, nil
		}
		return http.StatusConflict, cancel
	}
	v.state, v.request, v.machine, v.from, v.used = setupUsed, request, machine, addr, now
	return http.StatusOK, nil
}

// writeSetupStart answers a machine's use of a code (useSetup's status).
func writeSetupStart(w http.ResponseWriter, status int, request, machine string, left time.Duration) {
	switch status {
	case http.StatusOK:
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]any{"request": request, "interval": int(setupInterval.Seconds()),
			"expires_in": int(left.Seconds()), "machine": machine})
	case http.StatusConflict:
		writeErr(w, http.StatusConflict, "This code was used twice, so nothing was approved. Make a new one on Agents in Mergepace.")
	default:
		writeErr(w, http.StatusBadRequest, setupBadCode)
	}
}

// setupStartSaved is apiSetupStart for a code in the database: uses on
// every copy take turns on its row.
func (s *Server) setupStartSaved(w http.ResponseWriter, r *http.Request, db SignInStore, code, request, machine, addr string, now time.Time) {
	ctx, cancel := context.WithTimeout(r.Context(), signInTimeout)
	defer cancel()
	status := http.StatusBadRequest
	var toCancel []string
	var left time.Duration
	_, err := s.updateSetup(ctx, db, signInHash(code), false, now, func(sc *store.SetupCode, v *setupReq) bool {
		status, toCancel = useSetup(v, request, machine, addr, now)
		if status == http.StatusOK {
			sc.Request, left = signInHash(request), v.expires.Sub(now)
		}
		return status != http.StatusBadRequest
	})
	if err != nil {
		s.Log.Warn("using a setup code in the database", "err", err)
		writeErr(w, http.StatusServiceUnavailable, msgSetupNotChecked)
		return
	}
	s.cancelAllUnclaimed(toCancel, now)
	writeSetupStart(w, status, request, machine, left)
}

// cleanMachine is a machine name as shown: no control characters, at most
// 64 bytes.
func cleanMachine(m string) string {
	m = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, strings.TrimSpace(m))
	if len(m) > 64 {
		m = m[:64]
	}
	return m
}

// setupKey is one key a machine gets.
type setupKey struct {
	Token   string    `json:"token"`
	Role    string    `json:"role"`
	Repos   []string  `json:"repos"`
	Login   string    `json:"login,omitempty"`
	Expires time.Time `json:"expires"`
}

// apiSetupToken is POST /api/v1/cli/setup/token: {"request": "…"}. It
// answers authorization_pending until the person approves, then the keys
// and the screen's choices, once. access_denied when the person said no,
// used_twice when the code was used again, expired_token when it ended.
func (s *Server) apiSetupToken(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Request string `json:"request"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Request == "" {
		writeErr(w, http.StatusBadRequest, `Send "request".`)
		return
	}
	now := s.Now()
	c := &s.setupCodes
	c.mu.Lock()
	c.pruneLocked(now, func(tok string) { s.cancelUnclaimed(tok, now) })
	v := c.byRequest[req.Request]
	if db := s.signIns(); v == nil && db != nil {
		c.mu.Unlock()
		s.setupPollSaved(w, r, db, req.Request, now)
		return
	}
	var state string
	var toks []string
	var ch setupChoice
	if v != nil {
		if state, toks, ch = pollSetup(v); state == setupDenied || state == setupApproved {
			delete(c.byRequest, req.Request)
		}
	}
	c.mu.Unlock()
	s.writeSetupPoll(w, state, toks, ch, now)
}

// pollSetup is a machine's poll of v: v's state, and when approved, the
// keys and the screen's choices, taken (v is done then).
func pollSetup(v *setupReq) (state string, toks []string, ch setupChoice) {
	state = v.state
	if state == setupApproved {
		toks, ch = v.tokens, v.choice
		v.tokens, v.state = nil, setupDone
	}
	return state, toks, ch
}

// setupPollSaved is apiSetupToken for a code in the database: polls on
// every copy take turns on its row, and the keys go out once.
func (s *Server) setupPollSaved(w http.ResponseWriter, r *http.Request, db SignInStore, request string, now time.Time) {
	ctx, cancel := context.WithTimeout(r.Context(), signInTimeout)
	defer cancel()
	var state string
	var toks []string
	var ch setupChoice
	_, err := s.updateSetup(ctx, db, signInHash(request), true, now, func(sc *store.SetupCode, v *setupReq) bool {
		if state, toks, ch = pollSetup(v); state == setupDenied || state == setupApproved {
			// Answered for good: the request ends.
			sc.Request = ""
			return true
		}
		return false
	})
	if err != nil {
		s.Log.Warn("reading a setup code from the database", "err", err)
		writeErr(w, http.StatusServiceUnavailable, "Couldn't check the setup. Try again in a moment.")
		return
	}
	s.writeSetupPoll(w, state, toks, ch, now)
}

// writeSetupPoll answers a machine's poll (pollSetup's state; "" when the
// request is unknown or ended).
func (s *Server) writeSetupPoll(w http.ResponseWriter, state string, toks []string, ch setupChoice, now time.Time) {
	switch state {
	case setupUsed:
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "authorization_pending", "interval": int(setupInterval.Seconds())})
		return
	case setupDenied:
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "access_denied",
			"error_description": "The person who made the code said no on Mergepace's screen. Nothing was set up."})
		return
	case setupTwice:
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "used_twice",
			"error_description": "This code was used twice, so nothing was approved. Make a new one on Agents in Mergepace."})
		return
	case setupApproved:
	default:
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "expired_token",
			"error_description": "This setup ended. Make a new code on Agents in Mergepace."})
		return
	}
	keys := make([]setupKey, 0, len(toks))
	for _, tok := range toks {
		cl, err := s.Tokens.Check(tok, now)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "expired_token",
				"error_description": "The keys ended before they were taken. Make a new code on Agents in Mergepace."})
			return
		}
		keys = append(keys, setupKey{Token: tok, Role: cl.Role, Repos: cl.Repos, Login: cl.By, Expires: time.Unix(cl.Expires, 0).UTC()})
	}
	w.Header().Set("Cache-Control", "no-store")
	out := map[string]any{"keys": keys, "tiers": ch.Tiers, "slots": ch.Slots}
	// #2274: no agent named, none sent: the machine finds its own.
	if ch.Agent != "" {
		out["agent"] = ch.Agent
	}
	writeJSON(w, http.StatusOK, out)
}

// cgnat is the shared address space hosting networks use inside: never a
// visitor's address from the internet.
var cgnat = netip.MustParsePrefix("100.64.0.0/10")

// parseShown reads a counting key from addrKey (an address, or an IPv6 /64
// written as a prefix) and returns its address.
func parseShown(addr string) (netip.Addr, bool) {
	addr = strings.Trim(strings.TrimSpace(addr), "[]")
	if p, err := netip.ParsePrefix(addr); err == nil {
		return p.Addr().Unmap(), true
	}
	ip, err := netip.ParseAddr(addr)
	if err != nil {
		return netip.Addr{}, false
	}
	return ip.WithZone("").Unmap(), true
}

// publicAddr is true for an address a visitor can have from the internet.
func publicAddr(addr string) bool {
	ip, ok := parseShown(addr)
	if !ok {
		return false
	}
	return ip.IsGlobalUnicast() && !ip.IsPrivate() && !cgnat.Contains(ip)
}

// shownAddress is the address to show as where a computer is, or "" when
// Mergepace doesn't really know: none, one it can't read, or one that
// can't be a visitor's from the internet (private, link-local, loopback),
// as behind a proxy that MERGEPACE_CLIENT_IP_HEADER isn't set for. Where the
// person who looks comes from a non-public address too, the server is
// reached inside a private network, and the address is shown. Only what is
// shown changes: the counting of wrong tries keeps the stored address.
func shownAddress(addr, viewer string) string {
	ip, ok := parseShown(addr)
	if !ok {
		return ""
	}
	if publicAddr(addr) {
		return addr
	}
	if v, vok := parseShown(viewer); vok && !publicAddr(viewer) && v.IsValid() && ip.IsValid() {
		return addr
	}
	return ""
}

// fromSuffix is " (from <address>)" for a shown address, else nothing.
func fromSuffix(shown string) string {
	if shown == "" {
		return ""
	}
	return " (from " + shown + ")"
}

// fromDetail is ", from <address>" inside an event's parentheses for a shown
// address, else nothing.
func fromDetail(shown string) string {
	if shown == "" {
		return ""
	}
	return ", from " + shown
}
