package main

// mergepace login / logout (#466): get a worker key through the browser,
// without copying one. See internal/web/clilogin.go for the server side.

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/mergepace/mergepace/internal/wording"
)

// loginWait is how long login waits for the person to approve.
const loginWait = 10 * time.Minute

// workerKey is the file a login saves: everything `mergepace work` needs.
type workerKey struct {
	Server  string    `json:"server"`
	Token   string    `json:"token"`
	Role    string    `json:"role"`
	Repos   []string  `json:"repos"`
	Login   string    `json:"login,omitempty"`
	Expires time.Time `json:"expires"`
}

// workerRoles is the roles a worker key on this machine can serve, in
// the order they are listed: one key file each. The planner (#2477) comes
// only from a setup code, while the repository's planner setting is on.
var workerRoles = []string{"builder", "reviewer", "planner"}

// workerRole says whether role is one of workerRoles.
func workerRole(role string) bool { return slices.Contains(workerRoles, role) }

// andList is xs as people read them: "a", "a and b", "a, b and c".
var andList = wording.AndList

// roleFlags is the --role flags that pick one of roles: "--role builder
// or --role planner".
func roleFlags(roles []string) string {
	fl := make([]string, len(roles))
	for i, r := range roles {
		fl[i] = "--role " + r
	}
	return wording.OrList(fl)
}

// keyDir is where worker keys are kept: the user's config directory
// (~/.config/mergepace on Linux), outside any repository.
var keyDir = func() (string, error) {
	d, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(d, "mergepace"), nil
}

// keyPath is the file of the worker key for role, in the picked setup's
// folder (setup_folders.go).
func keyPath(role string) (string, error) {
	d, err := setupKeyDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(d, "worker-"+role+".json"), nil
}

// openBrowser is how the address is opened (replaced in tests).
var openBrowser = func(u string) error {
	switch runtime.GOOS {
	case "darwin":
		return exec.Command("open", u).Start()
	case "windows":
		return exec.Command("rundll32", "url.dll,FileProtocolHandler", u).Start()
	}
	return exec.Command("xdg-open", u).Start()
}

func randomURLSafe(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err) // the system's random source failed
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

// defaultServer is the server `mergepace login` suggests when none is given.
// Whoever ships the binary sets it at build time
// (-ldflags "-X main.defaultServer=https://mergepace.example.com"); plain
// builds have none.
var defaultServer string

// loginIn and loginOut are where the server question is read and shown
// (replaced in tests); loginInteractive says whether a person can answer:
// both are a terminal, so the question isn't written into a pipe.
var (
	loginIn          io.Reader = os.Stdin
	loginOut         io.Writer = os.Stdout
	loginInteractive           = func() bool {
		return isTerminal(os.Stdin) && isTerminal(os.Stdout)
	}
)

func isTerminal(f *os.File) bool {
	fi, err := f.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}

// notAnAddress is what `mergepace login` says when the server typed isn't
// one.
const notAnAddress = "that isn't an address starting with http:// or https://"

// askServer asks "Which Mergepace server?" and returns the answer, or the
// default when the person just presses Enter. An answer that isn't an
// address is explained and asked once more; in reads the answers. When the
// input ends before the second answer (Ctrl-D), the first one is returned,
// so the caller says what was wrong with it.
func askServer(in *bufio.Reader, def string) (string, error) {
	var first string
	for try := 1; ; try++ {
		ans, err := askServerOnce(in, def)
		if err != nil && first != "" {
			return first, nil
		}
		if err != nil || ans == "" {
			return ans, err
		}
		if _, ok := parseServer(ans); ok || try == 2 {
			return ans, nil
		}
		first = ans
		fmt.Fprintf(loginOut, "%s%s. Type it again, for example https://mergepace.example.com.\n", strings.ToUpper(notAnAddress[:1]), notAnAddress[1:])
	}
}

func askServerOnce(in *bufio.Reader, def string) (string, error) {
	if def != "" {
		fmt.Fprintf(loginOut, "Which Mergepace server? [%s] ", def)
	} else {
		fmt.Fprint(loginOut, "Which Mergepace server? (for example https://mergepace.example.com) ")
	}
	line, err := in.ReadString('\n')
	if err != nil && line == "" {
		return "", err
	}
	if line = strings.TrimSpace(line); line != "" {
		return line, nil
	}
	return def, nil
}

func runLogin(args []string) error {
	fs := flag.NewFlagSet("login", flag.ContinueOnError)
	server := fs.String("server", os.Getenv("MERGEPACE_URL"), "the Mergepace server's address")
	withCode := fs.Bool("code", false, "sign in with a short code from any browser (for servers without one)")
	role := fs.String("role", "", "the role the sign-in page picks for you: builder, reviewer, both or planner (you can still change it there)")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil // --help printed the help
		}
		return err
	}
	switch *role {
	case "", "builder", "reviewer", "both", "planner":
	default:
		return fmt.Errorf("%q isn't a role: use --role builder, --role reviewer, --role both or --role planner", shownRaw(*role))
	}
	noServer := errors.New("give the server with --server https://mergepace.example.com (or MERGEPACE_URL)")
	if strings.TrimSpace(*server) == "" {
		if !loginInteractive() {
			return noServer
		}
		ans, err := askServer(bufio.NewReader(io.LimitReader(loginIn, 8192)), defaultServer)
		if err != nil || strings.TrimSpace(ans) == "" {
			return noServer
		}
		*server = ans
	}
	u, ok := parseServer(*server)
	if !ok {
		return fmt.Errorf("%q: %s; %s", shownRaw(*server), notAnAddress, noServer)
	}
	os.Setenv("MERGEPACE_URL", *server)
	ctx, cancel := context.WithTimeout(context.Background(), loginWait)
	defer cancel()
	var (
		keys []workerKey
		err  error
	)
	if *withCode || noBrowser() {
		host, _ := os.Hostname()
		keys, err = loginWithCodeAs(ctx, u, os.Stdout, host, *role, time.Sleep)
	} else {
		keys, err = login(ctx, u, os.Stdout, *role)
	}
	if err != nil {
		return err
	}
	for _, k := range keys {
		path, err := saveKey(k)
		if err != nil {
			return err
		}
		fmt.Printf("Signed in. This computer can work as a %s on %s. The key is in %s.\n", k.Role, strings.Join(k.Repos, ", "), path)
	}
	fmt.Println("Next, start it: mergepace work --agent claude")
	return nil
}

// serverAnswers says whether the server at u answers at all (any HTTP
// answer counts), so a wrong address is said at once and not after a
// browser tab and a ten-minute wait.
func serverAnswers(ctx context.Context, u *url.URL) bool {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, u.String(), nil)
	if err != nil {
		return false
	}
	resp, err := (&http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}).Do(req)
	if err != nil {
		return false
	}
	resp.Body.Close()
	return true
}

// login runs the browser sign-in against server u and returns the keys:
// one, or one per role when the person picks "Builder and reviewer". role
// ("" for none) is the role the sign-in page picks first.
func login(ctx context.Context, u *url.URL, out io.Writer, role string) ([]workerKey, error) {
	if !serverAnswers(ctx, u) {
		return nil, cantReach(u)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("couldn't listen on 127.0.0.1 for the browser's answer: %w", err)
	}
	defer ln.Close()
	port := ln.Addr().(*net.TCPAddr).Port
	state, verifier := randomURLSafe(32), randomURLSafe(32)
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])

	codes := make(chan string, 1)
	srv := &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/callback" {
			http.NotFound(w, r)
			return
		}
		q := r.URL.Query()
		if q.Get("state") != state || q.Get("code") == "" {
			// Not our sign-in: refuse, and keep waiting for the real one.
			http.Error(w, "This answer doesn't belong to this sign-in. Go back to your terminal.", http.StatusBadRequest)
			return
		}
		select {
		case codes <- q.Get("code"):
		default:
		}
		io.WriteString(w, "Signed in. You can close this tab and go back to your terminal.")
	})}
	go srv.Serve(ln)
	defer srv.Close()

	// both=1: this CLI keeps one key per role, so the page may offer
	// "Builder and reviewer".
	page := fmt.Sprintf("%s/cli/login?port=%d&state=%s&challenge=%s&both=1", u.String(), port, state, challenge)
	if role != "" {
		page += "&role=" + url.QueryEscape(role)
	}
	fmt.Fprintf(out, "Opening your browser to sign in. If it doesn't open, go to:\n\n  %s\n\n", page)
	_ = openBrowser(page)

	var code string
	select {
	case code = <-codes:
	case <-ctx.Done():
		return nil, errors.New("no sign-in came back in time. Run mergepace login again")
	}
	body, _ := json.Marshal(map[string]string{"code": code, "verifier": verifier})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String()+"/api/v1/cli/exchange", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Timeout: time.Minute}).Do(req)
	if err != nil {
		return nil, cantReach(u)
	}
	defer resp.Body.Close()
	var got signInAnswer
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&got); err != nil || resp.StatusCode != http.StatusOK || got.Token == "" {
		if msg := serverSays(got.Error); msg != "" {
			return nil, errors.New(thenSay(msg, helpLink(u, got.Help)))
		}
		return nil, fmt.Errorf("Couldn't sign in (the server answered %d). Nothing changed. Run mergepace login again in 1 minute.", resp.StatusCode)
	}
	return got.keys(u, "mergepace login")
}

// answerKey is one key in a sign-in's answer.
type answerKey struct {
	Token   string    `json:"token"`
	Role    string    `json:"role"`
	Repos   []string  `json:"repos"`
	Login   string    `json:"login"`
	Expires time.Time `json:"expires"`
}

// signInAnswer is the server's answer with a sign-in's keys (the browser's
// exchange, or the code's last poll).
type signInAnswer struct {
	answerKey
	// Keys is every key of the sign-in; a server from before
	// "Builder and reviewer" sends only the one at the top.
	Keys  []answerKey `json:"keys"`
	Error string      `json:"error"`
	// Description is the code's own words for Error (RFC 8628's
	// error_description), when the server sends them.
	Description string `json:"error_description"`
	// Help is the guide's entry for Error on the server (a path such as
	// /docs/troubleshooting#…), when it has one.
	Help     string `json:"help"`
	Interval int    `json:"interval"`
}

// serverSaysMax is the most of a server's sentence serverSays keeps, in
// runes: enough for any of Mergepace's own, short enough that a long answer
// can't fill the terminal.
const serverSaysMax = 300

// serverSays is a sentence from the server's answer as this CLI words its
// own errors (they follow "mergepace: "): line breaks, tabs and runs of
// spaces made one space, terminal escape sequences dropped whole
// (noEscapes), control and invisible characters dropped (plain),
// at most serverSaysMax runes, no full stop at the end, and a lower-case
// first letter unless the first word is a name (Mergepace, or one with
// another capital, such as GitHub). It is "" when nothing is left: callers
// fall back to their own words then.
func serverSays(msg string) string {
	msg = strings.TrimSuffix(serverText(msg), ".")
	first, _, _ := strings.Cut(msg, " ")
	r, size := utf8.DecodeRuneInString(first)
	if first == "" || first == "Mergepace" || strings.ToLower(first[size:]) != first[size:] {
		return msg
	}
	return string(unicode.ToLower(r)) + msg[size:]
}

// serverText is the server's text cleaned as serverSays cleans it, worded
// as the server sent it: line breaks, tabs and runs of spaces made one
// space, terminal escape sequences dropped whole and control and invisible
// characters dropped (plain, which runs noEscapes first), and at most
// serverSaysMax runes ("…" when cut). It is "" when nothing is left.
func serverText(msg string) string {
	msg = strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return ' '
		}
		return r
	}, msg)
	msg = strings.Join(strings.Fields(plain(msg)), " ")
	if utf8.RuneCountInString(msg) > serverSaysMax {
		msg = strings.TrimSpace(string([]rune(msg)[:serverSaysMax])) + "…"
	}
	return msg
}

// orServerSays is the server's description when it sent one, else
// fallback (a server from before the descriptions).
func (a signInAnswer) orServerSays(fallback string) string {
	if msg := serverSays(a.Description); msg != "" {
		return msg
	}
	return fallback
}

// keys are the answer's keys for server u, checked before login returns
// and anything is saved: at most one per role, each with a token and a
// known role. again is the command to run again when they don't fit.
func (a signInAnswer) keys(u *url.URL, again string) ([]workerKey, error) {
	list := a.Keys
	if len(list) == 0 {
		list = []answerKey{a.answerKey}
	}
	if len(list) > len(workerRoles) {
		return nil, fmt.Errorf("the server answered %d keys; one sign-in gives at most one per role", len(list))
	}
	var keys []workerKey
	for _, k := range list {
		if k.Token == "" || slices.ContainsFunc(keys, func(x workerKey) bool { return x.Role == k.Role }) {
			return nil, fmt.Errorf("the server answered keys that don't fit together (an empty one, or two for one role). Run %s again", again)
		}
		if !workerRole(k.Role) {
			return nil, fmt.Errorf("the server answered an unknown role %q. Run %s again", k.Role, again)
		}
		keys = append(keys, workerKey{Server: u.String(), Token: k.Token, Role: k.Role, Repos: k.Repos, Login: k.Login, Expires: k.Expires})
	}
	return keys, nil
}

// saveKey writes k to its file, readable only by this user (0600, in a
// 0700 directory), replacing an older key of the same role.
func saveKey(k workerKey) (string, error) {
	if !workerRole(k.Role) {
		return "", fmt.Errorf("the server answered an unknown role %q", k.Role)
	}
	path, err := keyPath(k.Role)
	if err != nil {
		return "", err
	}
	b, _ := json.MarshalIndent(k, "", "  ")
	return path, writePrivate(path, b)
}

func readKey(role string) (workerKey, string, error) {
	path, err := keyPath(role)
	if err != nil {
		return workerKey{}, "", err
	}
	return readKeyAt(path)
}

// readKeyAt reads the worker key file at path.
func readKeyAt(path string) (workerKey, string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return workerKey{}, path, err
	}
	var k workerKey
	if err := json.Unmarshal(b, &k); err != nil {
		return workerKey{}, path, fmt.Errorf("%s isn't an access key file: %w", path, err)
	}
	return k, path, nil
}

func runLogout(args []string) error {
	fs := flag.NewFlagSet("logout", flag.ContinueOnError)
	role := fs.String("role", "", "builder, reviewer or planner (needed when more than one is signed in)")
	setup := fs.String("setup", "", "which setup to sign out, when this computer has several (mergepace logout lists them)")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil // --help printed the help
		}
		return err
	}
	if *role != "" && !workerRole(*role) {
		return fmt.Errorf("%q isn't a role: use %s", shownRaw(*role), roleFlags(workerRoles))
	}
	defer keepSetupPick()()
	// With several setups, only the one named is ever signed out (#1899).
	if err := chooseSetup(strings.TrimSpace(*setup), "logout", true); err != nil {
		return err
	}
	roles := []string{*role}
	if *role == "" {
		roles = nil
		for _, r := range workerRoles {
			if p, err := keyPath(r); err == nil {
				if _, err := os.Stat(p); err == nil {
					roles = append(roles, r)
				}
			}
		}
		if len(roles) == 0 {
			return errors.New("no worker is signed in on this computer")
		}
		if len(roles) > 1 {
			return fmt.Errorf("a %s are signed in: say which with %s", andList(roles), roleFlags(roles))
		}
	}
	k, path, err := readKey(roles[0])
	if err != nil {
		return fmt.Errorf("No %s is signed in on this computer. Nothing to log out of.", roles[0])
	}
	// The file stays until the server cancelled the key, so logout can
	// be tried again.
	if err := cancelKey(k); err != nil {
		return fmt.Errorf("Couldn't cancel the key (%v). It still works, and %s is kept. Run mergepace logout again in 1 minute.", err, path)
	}
	if err := os.Remove(path); err != nil {
		return err
	}
	fmt.Printf("Signed out: the %s access key is cancelled and %s deleted.\n", k.Role, path)
	return nil
}

// cancelKey asks the server to cancel k.
func cancelKey(k workerKey) error {
	req, err := http.NewRequest(http.MethodPost, strings.TrimRight(k.Server, "/")+"/api/v1/work/logout", strings.NewReader("{}"))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+k.Token)
	resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		return err
	}
	resp.Body.Close()
	// 401: the key already expired or was cancelled; nothing left to do.
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusUnauthorized {
		return fmt.Errorf("Couldn't cancel the key (the server answered %d). It still works. Run mergepace logout again in 1 minute.", resp.StatusCode)
	}
	return nil
}

// noBrowser reports whether this machine likely has no browser to open: a
// Linux or BSD machine without a desktop session.
func noBrowser() bool {
	if runtime.GOOS == "darwin" || runtime.GOOS == "windows" {
		return false
	}
	return os.Getenv("DISPLAY") == "" && os.Getenv("WAYLAND_DISPLAY") == ""
}

// loginWithCode is loginWithCodeAs with no role named, for one key.
func loginWithCode(ctx context.Context, u *url.URL, out io.Writer, machine string, sleep func(time.Duration)) (workerKey, error) {
	keys, err := loginWithCodeAs(ctx, u, out, machine, "", sleep)
	if err != nil {
		return workerKey{}, err
	}
	return keys[0], nil
}

// loginWithCodeAs runs the device-code sign-in (RFC 8628) against server u:
// it prints an address and a code, then polls until the person approves.
// role ("" for none) is the role the page picks first; this CLI keeps one
// key per role, so it says so (both), and gets two keys when the person
// picks "Builder and reviewer". sleep waits between polls (replaced in
// tests).
func loginWithCodeAs(ctx context.Context, u *url.URL, out io.Writer, machine, role string, sleep func(time.Duration)) ([]workerKey, error) {
	var start struct {
		DeviceCode string `json:"device_code"`
		UserCode   string `json:"user_code"`
		Interval   int    `json:"interval"`
		ExpiresIn  int    `json:"expires_in"`
		Error      string `json:"error"`
		Help       string `json:"help"`
	}
	ask := map[string]any{"machine": machine, "both": true}
	if role != "" {
		ask["role"] = role
	}
	st, err := postJSON(ctx, u.String()+"/api/v1/cli/device", ask, &start)
	if err != nil {
		return nil, cantReach(u)
	}
	if st != http.StatusOK || start.DeviceCode == "" {
		if msg := serverSays(start.Error); msg != "" {
			return nil, errors.New(thenSay(msg, helpLink(u, start.Help)))
		}
		return nil, fmt.Errorf("Couldn't ask for a sign-in code (the server answered %d). Nothing changed. Run mergepace login again in 1 minute.", st)
	}
	code, ok := userCode(start.UserCode)
	if !ok {
		return nil, errors.New("the server sent a sign-in code that can't be shown. Run mergepace login --code again")
	}
	fmt.Fprintf(out, "On any device, open\n\n  %s/cli/device\n\nsign in and type this code:\n\n  %s\n\nIt works for %d minutes. Waiting for you to approve it...\n",
		u.String(), code, start.ExpiresIn/60)
	interval := time.Duration(max(start.Interval, 1)) * time.Second
	for {
		sleep(interval)
		if ctx.Err() != nil {
			return nil, errors.New("no approval came in time. Run mergepace login --code again")
		}
		var got signInAnswer
		st, err := postJSON(ctx, u.String()+"/api/v1/cli/device/token", map[string]string{"device_code": start.DeviceCode}, &got)
		switch {
		case err == nil && got.Error == "keys_not_checked":
			// The server couldn't check the keys and cancelled the sign-in.
			return nil, errors.New(got.orServerSays("couldn't check the keys. Run mergepace login --code again in a moment"))
		case err != nil || st >= 500:
			// The network or a proxy may come back: keep waiting until the
			// code ends.
			continue
		case st == http.StatusOK && got.Token != "":
			return got.keys(u, "mergepace login --code")
		case got.Error == "authorization_pending":
		case got.Error == "slow_down":
			interval = max(time.Duration(got.Interval)*time.Second, interval+5*time.Second)
		case got.Error == "expired_token":
			return nil, errors.New("the code ran out before it was approved. Run mergepace login --code again")
		case got.Error == "access_denied":
			// Its keys were refused between the approval and this answer:
			// the server's description says why.
			return nil, errors.New(got.orServerSays("this sign-in was cancelled. Run mergepace login --code again"))
		default:
			if code := serverSays(got.Error); code != "" {
				return nil, fmt.Errorf("Couldn't sign in (the server answered %d %s). Nothing changed. Run mergepace login again in 1 minute.", st, code)
			}
			return nil, fmt.Errorf("Couldn't sign in (the server answered %d). Nothing changed. Run mergepace login again in 1 minute.", st)
		}
	}
}

// postJSON posts body and decodes the answer into out.
func postJSON(ctx context.Context, addr string, body, out any) (int, error) {
	b, _ := json.Marshal(body)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, addr, bytes.NewReader(b))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Timeout: time.Minute}).Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	_ = json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(out)
	return resp.StatusCode, nil
}

// cantReach is the one message both sign-ins give when the server doesn't
// answer: what to check, then the public Help's page on its own line (the
// server that can't be reached can't show its own).
func cantReach(u *url.URL) error {
	return fmt.Errorf("Couldn't reach %s. Check the address, or that the server is running.\nWhat to do: https://app.mergepace.com/docs/troubleshooting#cli-cant-reach", shown(u))
}

// helpLink is "What to do: " and the guide's page at path on server u, or
// "" when path isn't one of the guide's pages (the server's answer is
// outside text: only a path under /docs/ with nothing odd in it, at most
// helpPathMax bytes, is shown).
func helpLink(u *url.URL, path string) string {
	if len(path) > helpPathMax || !strings.HasPrefix(path, "/docs/") || plain(path) != path || strings.ContainsFunc(path, unicode.IsSpace) {
		return ""
	}
	return "What to do: " + strings.TrimRight(u.String(), "/") + path
}

// helpPathMax is the longest help path from a server helpLink shows, in
// bytes: the guide's own are far shorter.
const helpPathMax = 200

// userCodeMax is the longest sign-in code from a server this CLI prints,
// in runes: Mergepace's own are 9.
const userCodeMax = 32

// userCode is the server's sign-in code as printed: cleaned as serverSays
// cleans text (escape sequences, control and invisible characters dropped,
// spaces made one), and false when nothing is left or it is over
// userCodeMax runes.
func userCode(code string) (string, bool) {
	code = strings.Join(strings.Fields(plain(code)), " ")
	if code == "" || utf8.RuneCountInString(code) > userCodeMax {
		return "", false
	}
	return code, true
}

// thenSay is msg followed by the next sentence: after ". ", or after a
// space only when msg was cut ("…"). It is the one that isn't "" when the
// other is.
func thenSay(msg, next string) string {
	switch {
	case next == "":
		return msg
	case msg == "":
		return next
	case strings.HasSuffix(msg, "…"):
		return msg + " " + next
	}
	return msg + ". " + next
}
