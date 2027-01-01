package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"

	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/runend"
)

// validStartID says whether id looks like a start ID (s- and hex, as
// the server checks it), so a typo gets a plain answer without a call.
func validStartID(id string) bool {
	_, got, ok := launcher.StartIDFromAgent("run-" + id)
	return ok && got == id
}

// runStartInfo prints the instructions of a run Mergepace started (its
// start_info answer's role text), for agents that use the command line
// instead of the MCP tools (trust design §10). It asks with
// MERGEPACE_TOKEN: the run's start key.
func runStartInfo(args []string) (int, error) {
	fs := flag.NewFlagSet("start-info", flag.ExitOnError)
	repo := fs.String("repo", os.Getenv("MERGEPACE_REPO"), "repository as owner/name, optional")
	asJSON := fs.Bool("json", false, "print the server's JSON answer")
	end := fs.String("end", "", "your run's last call: done when you are finished, no_code when you can't open the repository's code")
	// The start ID may come before, between or after the flags:
	// mergepace start-info s-… --json.
	var id string
	rest := args
	for {
		_ = fs.Parse(rest)
		if fs.NArg() == 0 {
			break
		}
		if id != "" {
			return 2, fmt.Errorf("give one start ID only (got %q and %q).", plain(id), plain(fs.Arg(0)))
		}
		id, rest = fs.Arg(0), fs.Args()[1:]
	}
	if id == "" {
		id = os.Getenv("MERGEPACE_START_ID")
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return 2, errors.New("give the start ID from the end of the message that started you: mergepace start-info s-7f3c01a9b2 (or set MERGEPACE_START_ID).")
	}
	if !validStartID(id) {
		return 2, fmt.Errorf("the start ID must look like s-7f3c01a9b2 (got %q): take it from the end of the message that started you.", plain(id))
	}
	q := url.Values{}
	if r := strings.TrimSpace(*repo); r != "" {
		name, err := repoName(r)
		if err != nil {
			return 2, err
		}
		q.Set("repo", name)
	}
	if *end != "" {
		return endStart(id, *end, q, *asJSON)
	}
	b, code, err := getAPI("/api/v1/starts/"+url.PathEscape(id), q)
	if err != nil {
		return 1, err
	}
	if code != http.StatusOK {
		return 1, serverError(b, code)
	}
	var ans struct {
		RoleText string `json:"role_text"`
	}
	if err := json.Unmarshal(b, &ans); err != nil {
		return 1, fmt.Errorf("Mergepace's answer couldn't be read. Try again in a minute.")
	}
	if *asJSON {
		writeJSONLine(b)
		return 0, nil
	}
	if strings.TrimSpace(ans.RoleText) == "" {
		return 1, errors.New("Mergepace sent no instructions for this start. Stop, and ask whoever runs your agents.")
	}
	fmt.Fprintln(stdout, strings.TrimRight(ans.RoleText, "\n"))
	return 0, nil
}

// endStart says that the run of start id ended as end (start_info's end), and
// prints what the server says to do next.
func endStart(id, end string, q url.Values, asJSON bool) (int, error) {
	if !runend.Known(end) {
		return 2, fmt.Errorf("--end must be done or no_code (got %q).", plain(end))
	}
	b, code, err := doAPI(http.MethodPost, "/api/v1/starts/"+url.PathEscape(id)+"/end", q, map[string]any{"end": end})
	if err != nil {
		return 1, err
	}
	if code != http.StatusOK {
		return 1, serverError(b, code)
	}
	if asJSON {
		writeJSONLine(b)
		return 0, nil
	}
	fmt.Fprintln(stdout, runend.Said(id, end).Next)
	return 0, nil
}
