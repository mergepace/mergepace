package web

// `mergepace login --code` for servers without a browser (#467): the OAuth
// device flow (RFC 8628). The CLI asks for a code at /api/v1/cli/device,
// prints the address and a short code, and polls /api/v1/cli/device/token;
// the person signs in from any browser at /cli/device, types the code
// (never pre-filled, RFC 8628 §5.4), sees where the request came from, picks
// a role (the one the CLI's line names already picked) and repositories,
// and approves. Each key made this way is logged and shown to the person on
// their next page. As in the browser sign-in, a CLI that keeps one key per
// role (both) may ask for "Builder and reviewer": one approval, one key per
// role, in one setup group, answered in "keys".

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/store"
)

const (
	// deviceAlphabet has no vowels and no look-alikes: 20 letters, so 8 of
	// them are about 34.6 bits.
	deviceAlphabet = "BCDFGHJKLMNPQRSTVWXZ"
	deviceCodeLen  = 8
	deviceFor      = 10 * time.Minute
	// deviceInterval is the polling interval the CLI starts with; polling
	// faster answers slow_down and adds deviceSlowDown.
	deviceInterval = 5 * time.Second
	deviceSlowDown = 5 * time.Second
	// deviceMax bounds the codes waiting at once (all people).
	deviceMax = 1000
	// Per address, in each deviceFor: codes asked for, and wrong codes typed.
	deviceAsksPerAddr  = 10
	deviceTriesPerAddr = 20
	// deviceNoticesMax bounds the "a key was made" notes kept per person.
	deviceNoticesMax = 20
	// deviceAddrsMax bounds the addresses counted at once; past it, new
	// addresses are refused until old ones age out (fail closed).
	deviceAddrsMax = 50000
	// deviceNoticesFor is how long a note waits in the database for the
	// person's next page.
	deviceNoticesFor = 7 * 24 * time.Hour
	// Kinds of per-address counts in the database.
	deviceAsk = "ask"
	deviceTry = "try"
	// msgDeviceTryAgain: a code couldn't be made.
	msgDeviceTryAgain = "Couldn't make a code. Try again."
	// msgDeviceBusy: the server counts as many addresses, or keeps as many
	// codes, as it may at once; not this address's fault.
	msgDeviceBusy = "The server is busy. Try again in a few minutes."
	// msgDeviceTooMany: too many codes asked for from one address; the
	// wait is deviceFor, as tooManyDeviceAsks's Retry-After.
	msgDeviceTooMany = "Too many sign-in codes were asked for from here. Try again in 10 minutes."
	// msgFormUnread: a form's body couldn't be read (the messages design's
	// words for "Couldn't read the form").
	msgFormUnread = "Something was missing in what you sent. Reload the page and fill it in again."
)

// With SignIns (#918), the codes, the per-address counts and the notes
// live in the database, so the CLI may poll any server copy and the person
// may approve on any; without it, in deviceFlows.

// deviceSealID is what a device code's sealed keys are bound to.
func deviceSealID(hash string) string { return "device-code:" + hash }

type deviceReq struct {
	userCode string
	machine  string
	from     string // the asking address (counted as clientAddr)
	asked    time.Time
	expires  time.Time
	interval time.Duration
	lastPoll time.Time
	// role is the role the CLI's line names (builder, reviewer, or both
	// when the CLI keeps several keys), preselected on the page; "" none.
	role string
	both bool     // the CLI keeps one key per role
	toks []string // set once approved: one per role
}

type deviceFlows struct {
	mu      sync.Mutex
	byCode  map[string]*deviceReq // device_code → request
	byUser  map[string]string     // user code → device_code
	asks    map[string][]time.Time
	tries   map[string][]time.Time
	notices map[string][]string // noticeKey → notes for their next page
	swept   time.Time
}

// recent keeps the times in list within deviceFor before now.
func recent(list []time.Time, now time.Time) []time.Time {
	keep := list[:0]
	for _, t := range list {
		if now.Sub(t) < deviceFor {
			keep = append(keep, t)
		}
	}
	return keep
}

func newUserCode() (string, error) {
	var b strings.Builder
	for i := 0; i < deviceCodeLen; i++ {
		n, err := rand.Int(rand.Reader, big.NewInt(int64(len(deviceAlphabet))))
		if err != nil {
			return "", err
		}
		b.WriteByte(deviceAlphabet[n.Int64()])
	}
	return b.String(), nil
}

// normalUserCode reads a typed code: case, spaces and dashes don't matter.
func normalUserCode(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '-' || r == ' ' {
			return -1
		}
		return r
	}, strings.ToUpper(strings.TrimSpace(s)))
}

// showUserCode is how a code is printed: BCDF-GHJK.
func showUserCode(c string) string { return c[:4] + "-" + c[4:] }

// pruneLocked drops ended codes, cancelling any key approved but never
// collected (nobody holds it), and, once a minute, the addresses with no
// recent asks or tries.
func (d *deviceFlows) pruneLocked(now time.Time, cancel func(token string)) {
	for k, v := range d.byCode {
		if !now.Before(v.expires) {
			delete(d.byCode, k)
			delete(d.byUser, v.userCode)
			for _, tok := range v.toks {
				cancel(tok)
			}
		}
	}
	if now.Sub(d.swept) < time.Minute {
		return
	}
	d.swept = now
	for _, m := range []map[string][]time.Time{d.asks, d.tries} {
		for k, list := range m {
			if list = recent(list, now); len(list) == 0 {
				delete(m, k)
			} else {
				m[k] = list
			}
		}
	}
}

// count adds now to addr's list in m, unless the list holds limit within
// deviceFor or m is full of other addresses; ok is false then.
func count(m map[string][]time.Time, addr string, limit int, now time.Time) bool {
	list, known := m[addr]
	if !known && len(m) >= deviceAddrsMax {
		return false
	}
	list = recent(list, now)
	if len(list) >= limit {
		m[addr] = list
		return false
	}
	m[addr] = append(list, now)
	return true
}

// tooManyDeviceAsks refuses a code to an address that asked for
// deviceAsksPerAddr in the last deviceFor. Each ask counts for deviceFor,
// so that is the longest wait: Retry-After and the words both say it.
func tooManyDeviceAsks(w http.ResponseWriter) {
	w.Header().Set("Retry-After", strconv.Itoa(int(deviceFor.Seconds())))
	writeErr(w, http.StatusTooManyRequests, msgDeviceTooMany)
}

// apiDeviceStart answers the CLI's request for a code:
// {"machine": "<host name>", "role": "builder|reviewer|both", "both": true}.
// role (optional) is preselected on the page; both says the CLI keeps one
// key per role, so "Builder and reviewer" may be picked.
func (s *Server) apiDeviceStart(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Machine string `json:"machine"`
		Role    string `json:"role"`
		Both    bool   `json:"both"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	_ = json.NewDecoder(r.Body).Decode(&req)
	machine := strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, strings.TrimSpace(req.Machine))
	if len(machine) > 64 {
		machine = machine[:64]
	}
	if s.Tokens == nil {
		writeErr(w, http.StatusServiceUnavailable, "This server doesn't make access keys: whoever runs it hasn't set MERGEPACE_TOKEN_KEY.")
		return
	}
	now, addr := s.Now(), s.clientAddr(r)
	// The same reading as the browser sign-in's line: an unknown role, or
	// both from a CLI that keeps one key, picks nothing.
	q, _ := readCLILogin(func(k string) string {
		switch k {
		case "role":
			return req.Role
		case "both":
			if req.Both {
				return "1"
			}
		}
		return ""
	})
	if db := s.signIns(); db != nil {
		s.deviceStartSaved(w, r, db, machine, addr, q, now)
		return
	}
	d := &s.devices
	d.mu.Lock()
	defer d.mu.Unlock()
	d.pruneLocked(now, func(tok string) { s.cancelUnclaimed(tok, now) })
	if d.asks == nil {
		d.byCode, d.byUser, d.asks, d.tries = map[string]*deviceReq{}, map[string]string{}, map[string][]time.Time{}, map[string][]time.Time{}
	}
	if _, known := d.asks[addr]; len(d.byCode) >= deviceMax || (!known && len(d.asks) >= deviceAddrsMax) {
		w.Header().Set("Retry-After", "60")
		writeErr(w, http.StatusServiceUnavailable, msgDeviceBusy)
		return
	}
	if !count(d.asks, addr, deviceAsksPerAddr, now) {
		tooManyDeviceAsks(w)
		return
	}
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		writeErr(w, http.StatusInternalServerError, msgDeviceTryAgain)
		return
	}
	device := base64.RawURLEncoding.EncodeToString(b)
	var user string
	for range 5 {
		u, err := newUserCode()
		if err != nil {
			writeErr(w, http.StatusInternalServerError, msgDeviceTryAgain)
			return
		}
		if _, taken := d.byUser[u]; !taken {
			user = u
			break
		}
	}
	if user == "" {
		writeErr(w, http.StatusServiceUnavailable, msgDeviceTryAgain)
		return
	}
	d.byCode[device] = &deviceReq{userCode: user, machine: machine, from: addr, asked: now, expires: now.Add(deviceFor), interval: deviceInterval,
		role: q.Role, both: q.Both}
	d.byUser[user] = device
	s.writeDeviceCode(w, device, user)
}

// deviceAddrRefused reports whether AddDeviceCount refused addr for the
// cap on addresses (deviceAddrsMax) rather than for addr's own limit:
// addr has fewer than limit counts. It asks only when the database can
// count one address (store.DB can); otherwise, or when the count fails,
// the refusal is addr's own (the stricter words).
func (s *Server) deviceAddrRefused(ctx context.Context, db SignInStore, kind, addr string, limit int, now time.Time) bool {
	c, ok := db.(interface {
		DeviceCount(ctx context.Context, kind, addr string, since time.Time) (int, error)
	})
	if !ok {
		return false
	}
	n, err := c.DeviceCount(ctx, kind, addr, now.Add(-deviceFor))
	return err == nil && n < limit
}

// writeDeviceCode answers the CLI's request for a code.
func (s *Server) writeDeviceCode(w http.ResponseWriter, device, user string) {
	// The CLI prints its own server address + /cli/device, the address it
	// just reached; verification_uri is the public one when known.
	out := map[string]any{"device_code": device, "user_code": showUserCode(user),
		"expires_in": int(deviceFor.Seconds()), "interval": int(deviceInterval.Seconds())}
	if base := s.publicBase(); base != "" {
		out["verification_uri"] = base + "/cli/device"
	}
	writeJSON(w, http.StatusOK, out)
}

// deviceStartSaved is apiDeviceStart with the codes in the database: the
// asks from addr and the codes waiting are counted over every copy.
func (s *Server) deviceStartSaved(w http.ResponseWriter, r *http.Request, db SignInStore, machine, addr string, q cliLoginReq, now time.Time) {
	ctx, cancel := context.WithTimeout(r.Context(), signInTimeout)
	defer cancel()
	busy := func() {
		w.Header().Set("Retry-After", "60")
		writeErr(w, http.StatusServiceUnavailable, msgDeviceBusy)
	}
	ok, err := db.AddDeviceCount(ctx, deviceAsk, addr, deviceAsksPerAddr, deviceAddrsMax, now.Add(-deviceFor), now)
	if err != nil {
		s.Log.Warn("counting a device code ask in the database", "err", err)
		writeErr(w, http.StatusServiceUnavailable, msgDeviceTryAgain)
		return
	}
	if !ok {
		if s.deviceAddrRefused(ctx, db, deviceAsk, addr, deviceAsksPerAddr, now) {
			busy()
			return
		}
		tooManyDeviceAsks(w)
		return
	}
	// The ask counts only once a code is made: on any other answer below,
	// it is given back.
	made := false
	defer func() {
		if made {
			return
		}
		gctx, gcancel := context.WithTimeout(context.WithoutCancel(ctx), signInTimeout)
		defer gcancel()
		if err := db.DropDeviceCount(gctx, deviceAsk, addr, now); err != nil {
			s.Log.Warn("device code: couldn't give back the ask for a code not made", "err", err)
		}
	}()
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		writeErr(w, http.StatusInternalServerError, msgDeviceTryAgain)
		return
	}
	device := base64.RawURLEncoding.EncodeToString(b)
	dc := store.DeviceCode{ID: signInHash(device), Machine: machine, From: addr, Role: q.Role, Both: q.Both,
		Asked: now, Expires: now.Add(deviceFor), Interval: deviceInterval}
	for range 5 {
		u, err := newUserCode()
		if err != nil {
			writeErr(w, http.StatusInternalServerError, msgDeviceTryAgain)
			return
		}
		dc.UserCode = u
		taken, err := db.StartDevice(ctx, dc, deviceMax, now)
		switch {
		case errors.Is(err, store.ErrFull):
			busy() // as many codes wait as may, from everyone
			return
		case err != nil:
			s.Log.Warn("keeping a device code in the database", "err", err)
			writeErr(w, http.StatusServiceUnavailable, msgDeviceTryAgain)
			return
		case !taken:
			made = true
			s.writeDeviceCode(w, device, u)
			return
		}
	}
	writeErr(w, http.StatusServiceUnavailable, msgDeviceTryAgain)
}

// apiDeviceToken is the CLI's poll: {"device_code": "…"}. Answers follow
// RFC 8628 §3.5: authorization_pending, slow_down, expired_token, or the
// key (once).
func (s *Server) apiDeviceToken(w http.ResponseWriter, r *http.Request) {
	var req struct {
		DeviceCode string `json:"device_code"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.DeviceCode == "" {
		writeErr(w, http.StatusBadRequest, `Send "device_code".`)
		return
	}
	now := s.Now()
	d := &s.devices
	d.mu.Lock()
	d.pruneLocked(now, func(tok string) { s.cancelUnclaimed(tok, now) })
	dr, ok := d.byCode[req.DeviceCode]
	if db := s.signIns(); !ok && db != nil {
		d.mu.Unlock()
		s.devicePollSaved(w, r, db, req.DeviceCode, now)
		return
	}
	if !ok {
		d.mu.Unlock()
		writeDeviceExpired(w)
		return
	}
	if !dr.lastPoll.IsZero() && now.Sub(dr.lastPoll) < dr.interval {
		dr.interval += deviceSlowDown
		dr.lastPoll = now
		iv := dr.interval
		d.mu.Unlock()
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "slow_down", "interval": int(iv.Seconds())})
		return
	}
	dr.lastPoll = now
	if len(dr.toks) == 0 {
		d.mu.Unlock()
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "authorization_pending"})
		return
	}
	toks := dr.toks
	delete(d.byCode, req.DeviceCode)
	delete(d.byUser, dr.userCode)
	d.mu.Unlock()
	s.writeDeviceKeys(w, r, toks, now)
}

// deviceKeysNotChecked is the device code's error when its keys couldn't
// be checked against the key list (agenttoken.ErrNotRead): the sign-in is
// cancelled all the same, and trying again soon may work. Any other
// refusal (a key cancelled meanwhile, among others) answers access_denied
// (RFC 8628) instead, with deviceRefused's words.
const deviceKeysNotChecked = "keys_not_checked"

// deviceRefused says, in plain words, why an approved code's keys were
// refused when the CLI came to collect them (access_denied), and what to
// do: signInRefused for mergepace login --code.
func deviceRefused(err error) string {
	return signInRefused(err, "mergepace login --code")
}

// signInRefused says, in plain words, why a sign-in's keys were refused
// when the CLI came to collect them (the device code's poll, or the
// browser's exchange), and what to do. Every refusal ends the same way:
// the sign-in is cancelled and the person signs in again with again (the
// command to run).
func signInRefused(err error, again string) string {
	what := "This sign-in's keys no longer work on this server."
	switch {
	case errors.Is(err, agenttoken.ErrNotListed):
		// Before ErrCancelled: an unlisted key also matches it.
		what = "Mergepace has no record of this sign-in's keys any more, so it can't hand them out."
	case errors.Is(err, agenttoken.ErrCancelled):
		what = "This sign-in's keys were cancelled after it was approved."
	case errors.Is(err, agenttoken.ErrReplaced):
		what = "A repository picked for this sign-in was replaced by another with the same name after it was approved."
	case errors.Is(err, agenttoken.ErrExpired):
		what = "This sign-in's keys ran out before they were collected."
	}
	return what + " Sign in again: run " + again + "."
}

func writeDeviceExpired(w http.ResponseWriter) {
	writeJSON(w, http.StatusBadRequest, map[string]string{"error": "expired_token", "error_description": "This code is too old or unknown. Run mergepace login again."})
}

// devicePollSaved is apiDeviceToken with the codes in the database: polls
// on every copy take turns on the code's row, and the keys go out once.
func (s *Server) devicePollSaved(w http.ResponseWriter, r *http.Request, db SignInStore, device string, now time.Time) {
	ctx, cancel := context.WithTimeout(r.Context(), signInTimeout)
	defer cancel()
	h := signInHash(device)
	var slow time.Duration
	var sealed []byte
	found, err := db.PollDevice(ctx, h, now, func(dc *store.DeviceCode) bool {
		if !dc.LastPoll.IsZero() && now.Sub(dc.LastPoll) < dc.Interval {
			dc.Interval += deviceSlowDown
			dc.LastPoll, slow = now, dc.Interval
			return false
		}
		dc.LastPoll = now
		sealed = dc.Tokens
		return sealed != nil
	})
	switch {
	case err != nil:
		s.Log.Warn("reading a device code from the database", "err", err)
		writeErr(w, http.StatusServiceUnavailable, "Couldn't check the code. Nothing changed. Try again in 1 minute.")
	case !found:
		writeDeviceExpired(w)
	case slow > 0:
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "slow_down", "interval": int(slow.Seconds())})
	case sealed == nil:
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "authorization_pending"})
	default:
		toks, err := s.openTokens(deviceSealID(h), sealed)
		if err != nil || len(toks) == 0 {
			// Nothing to cancel: the keys are sealed with MERGEPACE_TOKEN_KEY
			// and signed with it too, so keys whose seal no longer opens
			// (the key changed) no longer pass the signature check either.
			s.Log.Warn("a device code's keys can't be opened (MERGEPACE_TOKEN_KEY changed?); they no longer work either")
			writeDeviceExpired(w)
			return
		}
		s.writeDeviceKeys(w, r, toks, now)
	}
}

// writeDeviceKeys hands the CLI the keys of an approved code.
func (s *Server) writeDeviceKeys(w http.ResponseWriter, r *http.Request, toks []string, now time.Time) {
	// As cliExchange: the first key at the top (for a CLI from before
	// "keys"), and every one in "keys".
	var keys []map[string]any
	for _, tok := range toks {
		// The key list, not the signature alone: a key cancelled meanwhile,
		// or one the list can't vouch for, isn't handed out (fail closed).
		// Handing a key out isn't using it: its "last used" stays as it was.
		cl, err := s.Issued.CheckUnused(r.Context(), s.Tokens, tok, now)
		if err != nil {
			// Cancelled meanwhile, or the list can't be read right now: none
			// of this sign-in is handed out.
			s.cancelAllUnclaimed(toks, now)
			if errors.Is(err, agenttoken.ErrNotRead) {
				writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": deviceKeysNotChecked,
					"error_description": "Couldn't check the keys. Run mergepace login --code again in a moment."})
				return
			}
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "access_denied",
				"error_description": deviceRefused(err)})
			return
		}
		keys = append(keys, map[string]any{"token": tok, "role": cl.Role, "repos": cl.Repos,
			"login": cl.By, "expires": time.Unix(cl.Expires, 0).UTC()})
	}
	out := map[string]any{"keys": keys}
	for k, v := range keys[0] {
		out[k] = v
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, out)
}

type devicePage = cliLoginPage

func (s *Server) renderDevice(w http.ResponseWriter, r *http.Request, code int, p devicePage) {
	p.Device = true
	p.Repos = s.myRepos(r)
	p.Off = s.Tokens == nil
	p.Admin = s.serverAdmin(r)
	if s.Auth != nil {
		if u := s.Auth.Current(r); u != nil {
			p.Login = u.Login
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	s.render(w, "clilogin", "clilogin", p)
}

// cliDevice shows the code box. A code in the address is ignored on
// purpose: a link with the code in it is how device-code phishing works.
func (s *Server) cliDevice(w http.ResponseWriter, r *http.Request) {
	s.renderDevice(w, r, http.StatusOK, devicePage{})
}

// cliDevicePost checks a typed code (step 1: shows where it came from and
// the role and repositories) or approves it (step 2: "approve" set).
func (s *Server) cliDevicePost(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, msgFormUnread, http.StatusBadRequest)
		return
	}
	now, addr := s.Now(), s.clientAddr(r)
	user := normalUserCode(r.PostForm.Get("user_code"))
	db := s.signIns()
	ctx, cancel := context.WithTimeout(r.Context(), signInTimeout)
	defer cancel()
	tooMany := func() {
		s.renderDevice(w, r, http.StatusTooManyRequests, devicePage{Problem: "Too many wrong codes from here. Wait a few minutes, then try again."})
	}
	busy := func() {
		s.renderDevice(w, r, http.StatusServiceUnavailable, devicePage{Problem: msgDeviceBusy})
	}
	d := &s.devices
	d.mu.Lock()
	d.pruneLocked(now, func(tok string) { s.cancelUnclaimed(tok, now) })
	if d.tries == nil {
		d.byCode, d.byUser, d.asks, d.tries = map[string]*deviceReq{}, map[string]string{}, map[string][]time.Time{}, map[string][]time.Time{}
	}
	if t := recent(d.tries[addr], now); len(t) >= deviceTriesPerAddr {
		d.mu.Unlock()
		tooMany()
		return
	} else if len(t) == 0 && len(d.tries) >= deviceAddrsMax {
		d.mu.Unlock()
		busy()
		return
	}
	device, ok := d.byUser[user]
	var dr deviceReq
	if ok && d.byCode[device] != nil && len(d.byCode[device].toks) == 0 {
		dr = *d.byCode[device]
	} else {
		ok = false
		if db == nil {
			// Counted under the same lock as the check, so parallel
			// wrong codes can't pass the limit.
			count(d.tries, addr, deviceTriesPerAddr+1, now)
		}
	}
	d.mu.Unlock()
	// savedID: the code is in the database (its hash), not in memory.
	savedID := ""
	if db != nil {
		// Wrong codes typed on every copy count, and the code may have
		// been asked for on any. The try is counted before the code is
		// looked at, so parallel guesses on any copy can't pass the
		// limit; a right code gives it back.
		counted, err := db.AddDeviceCount(ctx, deviceTry, addr, deviceTriesPerAddr, deviceAddrsMax, now.Add(-deviceFor), now)
		if err == nil && !counted {
			if s.deviceAddrRefused(ctx, db, deviceTry, addr, deviceTriesPerAddr, now) {
				busy()
				return
			}
			tooMany()
			return
		}
		if err == nil && !ok {
			dc, found, derr := db.DeviceByUserCode(ctx, user, now)
			if err = derr; found {
				ok, savedID = true, dc.ID
				dr = deviceReq{userCode: dc.UserCode, machine: dc.Machine, from: dc.From, asked: dc.Asked, expires: dc.Expires, role: dc.Role, both: dc.Both}
			}
		}
		if err != nil {
			s.Log.Warn("reading device codes from the database", "err", err)
			s.renderDevice(w, r, http.StatusServiceUnavailable, devicePage{Problem: "Couldn't check the code. Nothing changed. Try again in 1 minute."})
			return
		}
		if ok {
			if err := db.DropDeviceCount(ctx, deviceTry, addr, now); err != nil {
				s.Log.Warn("device code: couldn't give back the try for a right code", "err", err)
			}
		}
	}
	if !ok {
		s.renderDevice(w, r, http.StatusUnprocessableEntity, devicePage{Problem: "That code is wrong, used or older than 10 minutes. Check your terminal, or run mergepace login --code again."})
		return
	}
	p := devicePage{cliLoginReq: cliLoginReq{Both: dr.both, Role: dr.role, Planner: dr.role == agenttoken.RolePlanner}, UserCode: showUserCode(user), Machine: dr.machine, From: shownAddress(dr.from, s.clientAddr(r)), Asked: dr.asked}
	if r.PostForm.Get("approve") == "" {
		s.renderDevice(w, r, http.StatusOK, p)
		return
	}
	roles := cliRoles(p.cliLoginReq, r.PostForm.Get("role"))
	// The planner and improver roles are accepted, though the page offers
	// the planner only when the CLI's line names it, and the improver not
	// yet (launch design, "Launchers serve several roles", "More roles,
	// started by Mergepace").
	if s.Tokens != nil && !agenttoken.ValidRole(roles[0]) {
		p.Problem = cliPickRole(p.cliLoginReq)
		s.renderDevice(w, r, http.StatusUnprocessableEntity, p)
		return
	}
	group := ""
	if len(roles) > 1 {
		// One setup group, as in the browser sign-in (cliApprove).
		if group = make32(); group == "" {
			p.Problem = "Couldn't make the key. Try again."
			s.renderDevice(w, r, http.StatusServiceUnavailable, p)
			return
		}
		group = "g-" + group[:22]
	}
	toks, cs, status, problem := s.mintWorkerKeys(r, formRepos(r.PostForm["repo"]), roles, group, "device code")
	if problem != "" {
		p.Problem = problem
		s.renderDevice(w, r, status, p)
		return
	}
	usedUp := func() {
		for _, c := range cs {
			s.cancelSignIn(c.Nonce, now)
		}
		s.renderDevice(w, r, http.StatusUnprocessableEntity, devicePage{Problem: "That code was just used or ran out. Run mergepace login --code again."})
	}
	var notes []deviceNote
	for _, c := range cs {
		if c.By != "" {
			notes = append(notes, deviceNote{owner: noticeKey(c.By, c.ID), text: fmt.Sprintf("A %s access key was made with a code for %q%s at %s. If that wasn't you, run mergepace logout there or ask an admin to cancel it.",
				c.Role, cmpOr(dr.machine, "a machine"), fromSuffix(p.From), now.UTC().Format("2 Jan 15:04 UTC"))})
		}
	}
	if savedID != "" {
		approved, err := db.ApproveDevice(ctx, savedID, s.sealTokens(deviceSealID(savedID), toks), now)
		if err != nil || !approved {
			if err != nil {
				s.Log.Warn("approving a device code in the database", "err", err)
			}
			usedUp()
			return
		}
		for _, n := range notes {
			if err := db.AddDeviceNotice(ctx, n.owner, n.text, deviceNoticesMax, now); err != nil {
				s.Log.Warn("keeping a device code note in the database", "err", err)
			}
		}
	} else {
		d.mu.Lock()
		cur := d.byCode[device]
		if cur == nil || len(cur.toks) != 0 || !now.Before(cur.expires) {
			d.mu.Unlock()
			usedUp()
			return
		}
		cur.toks = toks
		for _, n := range notes {
			if d.notices == nil {
				d.notices = map[string][]string{}
			}
			if len(d.notices[n.owner]) < deviceNoticesMax {
				d.notices[n.owner] = append(d.notices[n.owner], n.text)
			}
		}
		d.mu.Unlock()
	}
	for _, c := range cs {
		for _, repo := range c.Repos {
			s.Events.Add(events.Event{Repo: repo, Kind: events.WorkerKeyMade, Agent: c.By,
				Detail: fmt.Sprintf("%s access key for %s, by device code (machine %q%s)", c.Role, strings.Join(c.Repos, ", "), dr.machine, fromDetail(p.From))})
		}
	}
	p.Done = true
	s.renderDevice(w, r, http.StatusOK, p)
}

// deviceNote is a "key made with a code" note for its owner (noticeKey).
type deviceNote struct{ owner, text string }

// noticeKey is whose device-code notes these are: the account ID when
// known (#796), so a renamed login still gets its notes and whoever takes
// the old login doesn't; the lower-case login without sign-in IDs.
func noticeKey(login string, id int64) string {
	if id != 0 {
		return "id:" + strconv.FormatInt(id, 10)
	}
	return "login:" + strings.ToLower(login)
}

// takeKeyNotices returns, once, the notes about keys made by device code
// for the person on r.
func (s *Server) takeKeyNotices(r *http.Request) []string {
	if s.Auth == nil {
		return nil
	}
	u := s.Auth.Current(r)
	if u == nil {
		return nil
	}
	k := noticeKey(u.Login, u.ID)
	d := &s.devices
	d.mu.Lock()
	n := d.notices[k]
	delete(d.notices, k)
	d.mu.Unlock()
	if db := s.signIns(); db != nil {
		ctx, cancel := context.WithTimeout(r.Context(), signInTimeout)
		saved, err := db.TakeDeviceNotices(ctx, k)
		cancel()
		if err != nil {
			s.Log.Warn("reading device code notes from the database", "err", err)
		}
		n = append(n, saved...)
	}
	return n
}

// publicBase is where people reach this server, when it is known.
func (s *Server) publicBase() string {
	if s.Auth != nil {
		return strings.TrimRight(s.Auth.PublicURL(), "/")
	}
	return strings.TrimRight(s.PublicURL, "/")
}
