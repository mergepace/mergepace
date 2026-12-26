package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/approvals"
)

// stdout is where the agent commands print; tests swap it.
var stdout io.Writer = os.Stdout

// Exit codes for the agent commands, so scripts can branch on them.
const (
	exitAssigned = 0
	exitWait     = 3
	exitEmpty    = 4
	exitConflict = 5
)

type apiResult struct {
	Status       string `json:"status"`
	Reason       string `json:"reason"`
	Error        string `json:"error"`
	Instructions string `json:"instructions"`
	// Branch is the branch to work on, which Mergepace names.
	Branch string `json:"branch"`
	// TaskText is the task's own text (title, link, done-when) in a
	// marked block from outside Mergepace, printed as it comes.
	TaskText string `json:"task_text"`
	Task     *struct {
		Ref   string   `json:"ref"`
		Title string   `json:"title"`
		URL   string   `json:"url"`
		Paths []string `json:"paths"`
		Tier  string   `json:"tier"`
	} `json:"task"`
	Lease *struct {
		ID      string    `json:"id"`
		Expires time.Time `json:"expires"`
	} `json:"lease"`
	Skipped []struct {
		Task      string   `json:"task"`
		With      string   `json:"with"`
		Conflicts []string `json:"conflicts"`
		// Kind says why: "files" for busy files, and others (after, done,
		// review rounds, too big ...) where With is the reason in words.
		Kind string `json:"kind"`
	} `json:"skipped"`
	// Rules are the rules for agents in force, each with where it comes
	// from; RulesVersion names them, and RulesUnchanged says they are
	// left out because the caller already has them.
	Rules []struct {
		Title string `json:"title"`
		Text  string `json:"text"`
		From  struct {
			Label string `json:"label"`
		} `json:"from"`
	} `json:"rules"`
	RulesVersion   string `json:"rules_version"`
	RulesUnchanged bool   `json:"rules_unchanged"`
}

// serverURL is MERGEPACE_URL without a trailing slash, checked: it must be
// an http:// or https:// address with a host.
func serverURL() (*url.URL, error) {
	raw := strings.TrimRight(strings.TrimSpace(os.Getenv("MERGEPACE_URL")), "/")
	if raw == "" {
		return nil, errors.New("set MERGEPACE_URL to your Mergepace server, for example https://mergepace.example.com")
	}
	u, ok := parseServer(raw)
	if !ok {
		return nil, errors.New("MERGEPACE_URL must be the server's address starting with http:// or https://, for example https://mergepace.example.com")
	}
	return u, nil
}

// parseServer reads raw as a Mergepace server's address: http:// or
// https:// and a host, any trailing slash dropped.
func parseServer(raw string) (*url.URL, bool) {
	u, err := url.Parse(strings.TrimRight(strings.TrimSpace(raw), "/"))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, false
	}
	return u, true
}

// shown is the server's address for messages, without any password.
func shown(u *url.URL) string { return u.Redacted() }

// shownRaw is a typed server address for messages, as typed but without
// any user or password, even when it isn't a server's address
// (ftp://user:secret@host, user:secret@host, u:a://b@host), and without a
// query, which can hold a token (ftp://host/?token=…).
func shownRaw(raw string) string {
	raw = strings.TrimSpace(raw)
	if at := strings.LastIndex(raw, "@"); at >= 0 {
		raw = "…" + raw[at:]
	}
	if q := strings.Index(raw, "?"); q >= 0 {
		raw = raw[:q] + "?…"
	}
	return raw
}

// callAPI posts body to the Mergepace server and returns the raw response.
func callAPI(path string, body any) ([]byte, int, error) {
	return doAPI(http.MethodPost, path, nil, body)
}

// getAPI asks the Mergepace server for path (with its query) using GET.
func getAPI(path string, query url.Values) ([]byte, int, error) {
	return doAPI(http.MethodGet, path, query, nil)
}

// doAPI is the one place that calls the Mergepace server: the address, the
// access key, the time limit and the "Couldn't reach" message. A nil body
// sends none.
func doAPI(method, path string, query url.Values, body any) ([]byte, int, error) {
	u, err := serverURL()
	if err != nil {
		return nil, 0, err
	}
	target := u.String() + path
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, target, rd)
	if err != nil {
		return nil, 0, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Authorization", "Bearer "+os.Getenv("MERGEPACE_TOKEN"))
	resp, err := (&http.Client{Timeout: 2 * time.Minute}).Do(req)
	if err != nil {
		return nil, 0, fmt.Errorf("Couldn't reach Mergepace at %s. Check MERGEPACE_URL (for example https://mergepace.example.com) and that the server is running.", shown(u))
	}
	defer resp.Body.Close()
	var buf bytes.Buffer
	_, err = buf.ReadFrom(resp.Body)
	return buf.Bytes(), resp.StatusCode, err
}

// errNoAgent is returned when an agent command has no name to go by. Each
// agent running at the same time needs its own: two agents sharing a name
// are one agent to the server, and would be handed the same task.
var errNoAgent = errors.New("give this agent a name with --agent builder-1 (or MERGEPACE_AGENT), different for each agent running at the same time.")

// agentName is --agent, else MERGEPACE_AGENT. There is no default: a
// shared one (such as the host name) would give two agents the same task.
func agentName(flagVal string) (string, error) {
	if v := strings.TrimSpace(flagVal); v != "" {
		return v, nil
	}
	if v := strings.TrimSpace(os.Getenv("MERGEPACE_AGENT")); v != "" {
		return v, nil
	}
	return "", errNoAgent
}

// repoName is --repo (or MERGEPACE_REPO), else the repository in
// MERGEPACE_TOKEN when it is an access key for one repository, checked
// before calling the server so the message speaks of the command's flags.
// A --repo or MERGEPACE_REPO naming another repository than the key's is
// sent as given and the server's answer decides (serverErrorFor adds the
// next step if it refuses): the server binds a key to the repository's ID,
// not its name, so a key made before a rename still works for the new name.
// The key is only read, not checked (the CLI has no signing key).
func repoName(flagVal string) (string, error) {
	keyRepo, hasKey := agenttoken.RepoOf(os.Getenv("MERGEPACE_TOKEN"))
	v := strings.TrimSpace(flagVal)
	if v == "" {
		if hasKey {
			return keyRepo, nil
		}
		return "", errors.New("say which repository with --repo owner/name (or set MERGEPACE_REPO).")
	}
	owner, name, ok := strings.Cut(v, "/")
	if !ok || owner == "" || name == "" || strings.Contains(name, "/") {
		return "", fmt.Errorf("--repo must be owner/name, for example --repo acme/app (got %q).", v)
	}
	return v, nil
}

// serverErrorFor is serverError for a call about repo. When the server
// refuses (401 or 403) and repo isn't the one named in the access key, it adds
// the next step: leave out --repo, or make a new key on the Agents tab.
func serverErrorFor(repo string, b []byte, code int) error {
	err := serverError(b, code)
	keyRepo, hasKey := agenttoken.RepoOf(os.Getenv("MERGEPACE_TOKEN"))
	if (code == http.StatusUnauthorized || code == http.StatusForbidden) && hasKey && !strings.EqualFold(repo, keyRepo) {
		return fmt.Errorf("%s This access key was made for %s: leave out --repo to use that, or make a new key for %s on the repository's Agents tab.", err, plain(keyRepo), plain(repo))
	}
	return err
}

// runNext asks the server for this agent's next task.
func runNext(args []string) (int, error) {
	fs := flag.NewFlagSet("next", flag.ExitOnError)
	repo := fs.String("repo", os.Getenv("MERGEPACE_REPO"), "repository as owner/name")
	agent := fs.String("agent", "", "this agent's name, different for each agent (default: MERGEPACE_AGENT)")
	asJSON := fs.Bool("json", false, "print the server's JSON answer")
	_ = fs.Parse(args)
	if err := noExtraArgs(fs); err != nil {
		return 2, err
	}
	name, err := agentName(*agent)
	if err != nil {
		return 2, err
	}
	r, err := repoName(*repo)
	if err != nil {
		return 2, err
	}
	return agentCall("/api/v1/next", map[string]any{"repo": r, "agent": name}, *asJSON)
}

// runClaim claims files for a task the agent picked itself.
func runClaim(args []string) (int, error) {
	fs := flag.NewFlagSet("claim", flag.ExitOnError)
	repo := fs.String("repo", os.Getenv("MERGEPACE_REPO"), "repository as owner/name")
	agent := fs.String("agent", "", "this agent's name, different for each agent (default: MERGEPACE_AGENT)")
	task := fs.String("task", "", "task name or issue, for example #12")
	paths := fs.String("paths", "", "comma-separated files or globs, for example api/**,web/src/app.ts")
	asJSON := fs.Bool("json", false, "print the server's JSON answer")
	_ = fs.Parse(args)
	if err := noExtraArgs(fs); err != nil {
		return 2, err
	}
	name, err := agentName(*agent)
	if err != nil {
		return 2, err
	}
	r, err := repoName(*repo)
	if err != nil {
		return 2, err
	}
	var list []string
	for _, p := range strings.Split(*paths, ",") {
		if p = strings.TrimSpace(p); p != "" {
			list = append(list, p)
		}
	}
	return agentCall("/api/v1/claim", map[string]any{"repo": r, "agent": name, "task": *task, "paths": list}, *asJSON)
}

// releaseHandBack declares release's flags for a run that can't write to
// the code host itself (#6510): body field → the flag's value.
func releaseHandBack(fs *flag.FlagSet) map[string]*string {
	return map[string]*string{
		"pushed_branch": fs.String("pushed-branch", "", "the branch you pushed when you couldn't open the pull request: Mergepace keeps it with the task (and opens the pull request with handoff.open_pull_request on)"),
		"why":           fs.String("why", "", "one line saying why you give the task back (shown on the activity log and Stuck)"),
		"question":      fs.String("question", "", "a question you can't ask on the task yourself (one line): Mergepace asks it on the task's issue"),
		"after":         fs.String("after", "", "the task this one waits for, as #N, when you can't add the After: line yourself"),
	}
}

// runLeaseOp renews or releases a claim by ID.
func runLeaseOp(op string, args []string) (int, error) {
	fs := flag.NewFlagSet(op, flag.ExitOnError)
	id := fs.String("lease", "", "the claim ID from mergepace next or claim")
	var noDocs *string
	handBack := map[string]*string{} // release's body field → its flag's value (#6510)
	if op == "release" {
		noDocs = fs.String("no-docs-needed", "", "for a docs task (mergepace:docs-…) whose docs need no change: one line saying why; Mergepace closes the task")
		handBack = releaseHandBack(fs)
	}
	_ = fs.Parse(args)
	if err := noExtraArgs(fs); err != nil {
		return 2, err
	}
	if *id == "" {
		return 2, fmt.Errorf("--lease is required: it is the claim ID that mergepace next or mergepace claim printed, for example: mergepace %s --lease f6c6ea8718789c2b", op)
	}
	body := map[string]string{"lease_id": *id}
	closing := false
	if noDocs != nil {
		fs.Visit(func(f *flag.Flag) { closing = closing || f.Name == "no-docs-needed" })
	}
	if closing {
		if strings.TrimSpace(*noDocs) == "" {
			return 2, errors.New(`--no-docs-needed needs one line saying why the docs need no change, for example --no-docs-needed "only tests changed"`)
		}
		body["reason"], body["why"] = "no_docs_needed", *noDocs
	}
	for field, v := range handBack {
		if t := strings.TrimSpace(*v); t != "" && !(field == "why" && closing) {
			body[field] = t
		}
	}
	b, code, err := callAPI("/api/v1/"+op, body)
	if err != nil {
		return 1, err
	}
	if code != http.StatusOK {
		return 1, serverError(b, code)
	}
	var l struct {
		Expires time.Time `json:"expires"`
		Renewed *bool     `json:"renewed"`
		Stop    string    `json:"stop"`
		Reason  string    `json:"reason"`
	}
	known := json.Unmarshal(b, &l) == nil
	if op != "renew" {
		switch {
		case closing:
			fmt.Fprintln(stdout, "Claim released and the docs task closed.")
		case known && l.Reason != "" && (body["pushed_branch"] != "" || body["question"] != "" || body["after"] != ""):
			fmt.Fprintln(stdout, "Claim released. "+plain(l.Reason))
		case known && l.Stop != "" && l.Reason != "":
			// The claim had already ended (#2752): its words say why.
			fmt.Fprintln(stdout, plain(l.Reason))
		default:
			fmt.Fprintln(stdout, "Claim released.")
		}
		return 0, nil
	}
	// Not renewed: the run reached its limit, or its work is no longer
	// needed (stop, #2752). The server's words say why and what to do.
	if known && l.Renewed != nil && !*l.Renewed {
		if l.Reason != "" {
			fmt.Fprintln(stdout, plain(l.Reason))
		} else {
			fmt.Fprintln(stdout, "The claim wasn't renewed: stop, and give it back with mergepace release.")
		}
		return exitWait, nil
	}
	if known && !l.Expires.IsZero() {
		fmt.Fprintf(stdout, "Claim renewed until %s.\n", clock(l.Expires))
	} else {
		fmt.Fprintln(stdout, "Claim renewed.")
	}
	return 0, nil
}

func agentCall(path string, body map[string]any, asJSON bool) (int, error) {
	b, code, err := callAPI(path, body)
	if err != nil {
		return 1, err
	}
	if code != http.StatusOK && code != http.StatusConflict {
		repo, _ := body["repo"].(string)
		return 1, serverErrorFor(repo, b, code)
	}
	var res apiResult
	if err := json.Unmarshal(b, &res); err != nil {
		return 1, fmt.Errorf("unexpected answer from the server: %w", err)
	}
	if asJSON {
		writeJSONLine(b)
	} else {
		printResult(stdout, res)
	}
	switch res.Status {
	case "assigned":
		return exitAssigned, nil
	case "wait":
		return exitWait, nil
	case "empty":
		return exitEmpty, nil
	case "conflict":
		return exitConflict, nil
	}
	return 1, fmt.Errorf("unknown status %q", res.Status)
}

// clock is a time in this computer's zone, with the zone named
// ("23:36 EDT"), so it can't be mixed up with the server's UTC times.
func clock(t time.Time) string { return t.Local().Format("15:04 MST") }

// writeJSONLine prints the server's JSON answer, ending with a new line.
func writeJSONLine(b []byte) {
	stdout.Write(bytes.TrimRight(b, "\n"))
	fmt.Fprintln(stdout)
}

// noExtraArgs refuses words after the flags, which would otherwise be
// ignored without a word.
func noExtraArgs(fs *flag.FlagSet) error {
	if fs.NArg() == 0 {
		return nil
	}
	return fmt.Errorf("unexpected %q after the flags; put every value after its flag, for example --repo acme/app.", strings.Join(fs.Args(), " "))
}

func printResult(w io.Writer, r apiResult) {
	switch r.Status {
	case "assigned":
		if r.Task == nil {
			fmt.Fprintln(w, "Task assigned.")
			break
		}
		fmt.Fprintf(w, "Your task: %s", r.Task.Ref)
		// The title and link come from outside Mergepace: with a task text
		// block they're only in it, so none of it reads as Mergepace's own.
		// An older server sends no block: then they're printed here.
		if r.TaskText == "" && r.Task.Title != "" {
			fmt.Fprintf(w, " %s", r.Task.Title)
		}
		fmt.Fprintln(w)
		if r.TaskText == "" && r.Task.URL != "" {
			fmt.Fprintln(w, "  ", r.Task.URL)
		}
		if len(r.Task.Paths) > 0 {
			fmt.Fprintln(w, "Files you hold:", strings.Join(r.Task.Paths, ", "))
		}
		if r.Branch != "" {
			fmt.Fprintln(w, "Branch:", r.Branch)
		}
		if r.Instructions != "" {
			fmt.Fprintln(w, "What to do:", r.Instructions)
		}
		if r.TaskText != "" {
			fmt.Fprint(w, r.TaskText)
			if !strings.HasSuffix(r.TaskText, "\n") {
				fmt.Fprintln(w)
			}
		}
		printRules(w, r)
		if r.Lease != nil {
			fmt.Fprintf(w, "Claim %s, until %s. Renew with: mergepace renew --lease %s\n", r.Lease.ID, clock(r.Lease.Expires), r.Lease.ID)
		}
	case "wait":
		fmt.Fprintln(w, "Wait:", r.Reason)
	case "empty":
		fmt.Fprintln(w, "Nothing to do:", r.Reason)
	case "conflict":
		fmt.Fprintln(w, "Not now:", r.Reason)
	}
	if len(r.Skipped) > 0 {
		fmt.Fprintln(w, "Skipped:")
		for _, s := range r.Skipped {
			// Busy files read "overlaps"; every other skip (waiting, review
			// rounds, too big, held, a tier ... with or without a kind) says
			// its reason as the server wrote it.
			switch {
			case s.Kind == "files" && len(s.Conflicts) == 0:
				fmt.Fprintf(w, "  %s overlaps %s\n", s.Task, s.With)
			case len(s.Conflicts) > 0:
				fmt.Fprintf(w, "  %s overlaps %s on %s\n", s.Task, s.With, strings.Join(s.Conflicts, ", "))
			default:
				fmt.Fprintf(w, "  %s: %s\n", s.Task, s.With)
			}
		}
	}
	if r.Status == "assigned" && r.Reason != "" && r.Reason != "This task's files are free." {
		fmt.Fprintln(w, "Note:", r.Reason)
	}
}

// printRules prints the rules for agents that came with a task, each with
// its title and where it comes from, or says they are unchanged.
func printRules(w io.Writer, r apiResult) {
	if len(r.Rules) == 0 {
		if r.RulesUnchanged {
			fmt.Fprintln(w, "Rules unchanged since your last call.")
		}
		return
	}
	fmt.Fprintln(w, "Rules for agents (follow these; reviewers check them):")
	for _, rule := range r.Rules {
		if rule.From.Label != "" {
			fmt.Fprintf(w, "- %s (%s)\n", rule.Title, rule.From.Label)
		} else {
			fmt.Fprintf(w, "- %s\n", rule.Title)
		}
		for _, line := range strings.Split(strings.TrimSpace(rule.Text), "\n") {
			fmt.Fprintf(w, "    %s\n", line)
		}
	}
}

// serverError turns a refusal into words: the server's own message when it
// sent one, else what to check.
func serverError(b []byte, code int) error {
	u, _ := serverURL() // already checked by callAPI
	where := "the server"
	if u != nil {
		where = shown(u)
	}
	hasPath := u != nil && strings.Trim(u.Path, "/") != ""
	var e struct {
		Error string `json:"error"`
	}
	// The server's text is shown as status shows outside text: without
	// control or invisible formatting characters.
	msg := ""
	if json.Unmarshal(b, &e) == nil {
		msg = plain(e.Error)
	}
	if msg != "" {
		if code == http.StatusNotFound && hasPath {
			return fmt.Errorf("%s Check MERGEPACE_URL: it should be the server's address, without a path.", msg)
		}
		return errors.New(msg)
	}
	if code == http.StatusNotFound {
		return fmt.Errorf("Mergepace at %s answered 404: check MERGEPACE_URL is the server's address, without a path (for example https://mergepace.example.com).", where)
	}
	return fmt.Errorf("%s answered %d. Check MERGEPACE_URL and that the server is running, then try again.", where, code)
}

// runAddFiles adds files a task needs beyond its paths to a claim the
// agent holds (the same as the connector's add_files). Exit 0: every file
// is in the claim; 3: some are busy elsewhere; 5: some need a person to
// allow them.
func runAddFiles(args []string) (int, error) {
	fs := flag.NewFlagSet("add-files", flag.ExitOnError)
	id := fs.String("lease", "", "the claim ID from mergepace next or claim")
	paths := fs.String("paths", "", "comma-separated files to add, for example web/app.ts,web/style.css")
	why := fs.String("why", "", "one line saying why, optional")
	asJSON := fs.Bool("json", false, "print the server's JSON answer")
	_ = fs.Parse(args)
	if err := noExtraArgs(fs); err != nil {
		return 2, err
	}
	if *id == "" {
		return 2, errors.New("--lease is required: it is the claim ID that mergepace next or mergepace claim printed, for example: mergepace add-files --lease f6c6ea8718789c2b --paths web/app.ts,web/style.css")
	}
	var list []string
	for _, p := range strings.Split(*paths, ",") {
		if p = strings.TrimSpace(p); p != "" {
			list = append(list, p)
		}
	}
	if len(list) == 0 {
		return 2, errors.New("--paths is required: the files your task needs beyond its own, all at once, for example: mergepace add-files --lease f6c6ea8718789c2b --paths web/app.ts,web/style.css")
	}
	body := map[string]any{"lease_id": *id, "paths": list}
	if w := strings.TrimSpace(*why); w != "" {
		body["why"] = w
	}
	b, code, err := callAPI("/api/v1/add-files", body)
	if err != nil {
		return 1, err
	}
	if code != http.StatusOK {
		return 1, serverError(b, code)
	}
	var ans struct {
		Status    string   `json:"status"`
		Reason    string   `json:"reason"`
		Paths     []string `json:"paths"`
		Added     []string `json:"added"`
		Conflicts []struct {
			With      string   `json:"with"`
			Conflicts []string `json:"conflicts"`
		} `json:"conflicts"`
		NeedsQuestion []string `json:"needs_question"`
	}
	if err := json.Unmarshal(b, &ans); err != nil {
		return 1, fmt.Errorf("unexpected answer from the server: %w", err)
	}
	if *asJSON {
		writeJSONLine(b)
	} else {
		if len(ans.Added) > 0 {
			fmt.Fprintln(stdout, "Added:", plain(strings.Join(ans.Added, ", ")))
		}
		if ans.Reason != "" {
			fmt.Fprintln(stdout, plain(ans.Reason))
		}
		for _, c := range ans.Conflicts {
			fmt.Fprintf(stdout, "Busy: %s (in progress as %s)\n", plain(strings.Join(c.Conflicts, ", ")), plain(c.With))
		}
		if len(ans.NeedsQuestion) > 0 {
			fmt.Fprintln(stdout, "Only a person can allow:", plain(strings.Join(ans.NeedsQuestion, ", ")), "(ask on the task)")
		}
		if len(ans.Paths) > 0 {
			fmt.Fprintln(stdout, "Files you hold now:", plain(strings.Join(ans.Paths, ", ")))
		}
	}
	switch ans.Status {
	case "added":
		return 0, nil
	case "conflict":
		return exitWait, nil
	case "needs_question":
		return exitConflict, nil
	}
	return 1, fmt.Errorf("unknown status %q", ans.Status)
}

// runCanMerge asks whether a pull request may be merged under the
// repository's merge rules. Exit 0: yes; 3: not yet.
func runCanMerge(args []string) (int, error) {
	fs := flag.NewFlagSet("can-merge", flag.ExitOnError)
	repo := fs.String("repo", os.Getenv("MERGEPACE_REPO"), "repository as owner/name")
	pr := fs.Int("pr", 0, "the pull request number")
	agent := fs.String("agent", "", "this agent's name, optional (default: MERGEPACE_AGENT)")
	asJSON := fs.Bool("json", false, "print the server's JSON answer")
	_ = fs.Parse(args)
	if err := noExtraArgs(fs); err != nil {
		return 2, err
	}
	if *pr <= 0 {
		return 2, errors.New("--pr is required: it is the pull request's number, for example: mergepace can-merge --repo acme/app --pr 42")
	}
	r, err := repoName(*repo)
	if err != nil {
		return 2, err
	}
	body := map[string]any{"repo": r, "pr": *pr}
	if name, err := agentName(*agent); err == nil {
		body["agent"] = name // optional here: it names who asked, for the stats
	}
	b, code, err := callAPI("/api/v1/can-merge", body)
	if err != nil {
		return 1, err
	}
	if code != http.StatusOK {
		return 1, serverErrorFor(r, b, code)
	}
	var ans struct {
		Allowed bool   `json:"allowed"`
		Why     string `json:"why"`
		Needs   string `json:"needs"`
	}
	if err := json.Unmarshal(b, &ans); err != nil {
		return 1, err
	}
	if *asJSON {
		writeJSONLine(b)
	} else {
		fmt.Fprintln(stdout, ans.Why)
		if ans.Needs != "" {
			fmt.Fprintln(stdout, "Needs:", ans.Needs)
		}
	}
	if !ans.Allowed {
		return exitWait, nil
	}
	return 0, nil
}

// principleFlags collects the repeatable --principle flag of approve, in the
// order given. The first malformed value is kept in err, so approve can
// refuse it before any call.
type principleFlags struct {
	answers []approvals.Answer
	err     error
}

func (p *principleFlags) Set(v string) error {
	bad := func(why string) error {
		return fmt.Errorf("--principle %q: %s Write it as <id>=pass or <id>=fail:<reason>, for example: --principle repo:p2=pass --principle repo:p3=fail:no test for the new flag", v, why)
	}
	id, res, ok := strings.Cut(v, "=")
	id = strings.TrimSpace(id)
	if !ok {
		p.fail(bad("has no \"=\"."))
		return nil
	}
	if id == "" {
		p.fail(bad("has no principle id before the \"=\"."))
		return nil
	}
	result, reason, _ := strings.Cut(res, ":")
	result = strings.ToLower(strings.TrimSpace(result))
	if result != approvals.AnswerPass && result != approvals.AnswerFail {
		p.fail(bad("needs pass or fail after the \"=\"."))
		return nil
	}
	if result == approvals.AnswerPass && strings.Contains(res, ":") {
		p.fail(bad("a pass takes no reason."))
		return nil
	}
	p.answers = append(p.answers, approvals.Answer{ID: id, Result: result, Reason: reason})
	return nil
}

func (p *principleFlags) fail(err error) {
	if p.err == nil {
		p.err = err
	}
}

// runApprove approves a pull request's head commit as a reviewer agent.
func runApprove(args []string) (int, error) {
	fs := flag.NewFlagSet("approve", flag.ExitOnError)
	repo := fs.String("repo", os.Getenv("MERGEPACE_REPO"), "repository as owner/name")
	pr := fs.Int("pr", 0, "the pull request number")
	head := fs.String("head", "", "the commit SHA you reviewed (the pull request's latest)")
	agent := fs.String("agent", "", "this reviewer agent's name, different from every builder's (default: MERGEPACE_AGENT)")
	var principles principleFlags
	fs.Func("principle", "your answer to a principle you checked: <id>=pass or <id>=fail:<reason> (repeat for each)", principles.Set)
	_ = fs.Parse(args)
	if err := noExtraArgs(fs); err != nil {
		return 2, err
	}
	if principles.err != nil {
		return 2, principles.err
	}
	if *pr <= 0 || *head == "" {
		return 2, errors.New("--pr and --head are required: --pr is the pull request's number and --head the full SHA of the commit you reviewed (its latest), for example: mergepace approve --repo acme/app --pr 42 --head 4f2a9c1e8b7d6a5f4e3d2c1b0a9f8e7d6c5b4a39")
	}
	name, err := agentName(*agent)
	if err != nil {
		return 2, err
	}
	r, err := repoName(*repo)
	if err != nil {
		return 2, err
	}
	body := map[string]any{"repo": r, "pr": *pr, "head": *head, "agent": name}
	if len(principles.answers) > 0 {
		// The same checks the server makes, so a bad answer is refused here
		// before any call.
		cleaned, err := approvals.CleanAnswers(principles.answers)
		if err != nil {
			return 2, err
		}
		body["principles"] = cleaned
	}
	b, code, err := callAPI("/api/v1/approve", body)
	if err != nil {
		return 1, err
	}
	if code != http.StatusOK {
		return 1, serverErrorFor(r, b, code)
	}
	// Only approved is recorded and counts. same_reviewer and not_counted
	// are taken but add no reviewer: the answer's message says why. Any
	// other status (not_approved, one this version doesn't know) wasn't
	// recorded: say so and exit non-zero, so a reviewer isn't misled.
	var ans struct {
		Status  string `json:"status"`
		Message string `json:"message"`
		Reason  string `json:"reason"`
	}
	if err := json.Unmarshal(b, &ans); err != nil {
		return 1, errors.New("The approval wasn't recorded: Mergepace's answer couldn't be read. Check with `mergepace can-merge`, then try again.")
	}
	switch ans.Status {
	case "approved":
	case "same_reviewer", "not_counted":
		if ans.Message != "" {
			fmt.Fprintln(stdout, ans.Message)
			return 0, nil
		}
	default:
		text := ans.Reason
		if text == "" {
			text = ans.Message
		}
		if text == "" {
			text = "The approval wasn't recorded: " + ans.Status + "."
		}
		return 1, errors.New(text + " Don't count this review; check the pull request with `mergepace can-merge`.")
	}
	fmt.Fprintf(stdout, "Approved pull request #%d at %s.\n", *pr, *head)
	return 0, nil
}
