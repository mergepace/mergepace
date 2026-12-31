package main

import (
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
	"unicode"
)

// readCmd runs a read-only command: it parses --repo and --json, asks path
// and hands the answer to show.
func readCmd(name, path string, args []string, show func(w io.Writer, b []byte) error) (int, error) {
	fs := flag.NewFlagSet(name, flag.ExitOnError)
	repo := fs.String("repo", os.Getenv("MERGEPACE_REPO"), "repository as owner/name")
	asJSON := fs.Bool("json", false, "print the server's JSON answer")
	_ = fs.Parse(args)
	if err := noExtraArgs(fs); err != nil {
		return 2, err
	}
	r, err := repoName(*repo)
	if err != nil {
		return 2, err
	}
	b, code, err := getAPI(path, url.Values{"repo": {r}})
	if err != nil {
		return 1, err
	}
	if code != http.StatusOK {
		return 1, serverError(b, code)
	}
	if *asJSON {
		writeJSONLine(b)
		return 0, nil
	}
	if err := show(stdout, b); err != nil {
		return 1, err
	}
	return 0, nil
}

// runLeases lists the repository's claims.
func runLeases(args []string) (int, error) {
	return readCmd("leases", "/api/v1/leases", args, func(w io.Writer, b []byte) error {
		var list []struct {
			Task    string    `json:"task"`
			Agent   string    `json:"agent"`
			Paths   []string  `json:"paths"`
			Expires time.Time `json:"expires"`
		}
		if err := json.Unmarshal(b, &list); err != nil {
			return errors.New("the server's answer wasn't a list of claims; check MERGEPACE_URL.")
		}
		if len(list) == 0 {
			fmt.Fprintln(w, "No claims.")
			return nil
		}
		for _, l := range list {
			fmt.Fprintf(w, "%s  %s  %s  until %s\n", plain(l.Task), plain(l.Agent), files(l.Paths), clock(l.Expires))
		}
		return nil
	})
}

func files(p []string) string {
	if len(p) == 0 {
		return "no files"
	}
	out := make([]string, len(p))
	for i, s := range p {
		out[i] = plain(s)
	}
	return strings.Join(out, ", ")
}

// plain drops terminal escape sequences whole (noEscapes), then control
// and invisible formatting characters, so text from outside (task names,
// paths, agent names, reasons) can't move the cursor, change colours or
// hide itself in a terminal. The characters it drops are those of
// notPlain in internal/web/mcp.go.
func plain(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, noEscapes(s))
}

// noEscapes drops terminal escape sequences from s whole, not just their
// ESC: a CSI sequence (ESC [ or U+009B, its parameters and final byte),
// an OSC sequence (ESC ] or U+009D, up to BEL, ESC \ or U+009C), and any
// other ESC with the character after it. An OSC left open runs to the end
// and is dropped too. The text of other strings (DCS, SOS, PM, APC) stays.
func noEscapes(s string) string {
	if !strings.ContainsAny(s, "\x1b\u009b\u009d") {
		return s
	}
	var b strings.Builder
	rs := []rune(s)
	for i := 0; i < len(rs); i++ {
		r := rs[i]
		switch {
		case r == 0x1b && i+1 < len(rs) && rs[i+1] == '[', r == 0x9b:
			if r == 0x1b {
				i++
			}
			// Parameters and intermediates (0x20-0x3F), then the final
			// byte (0x40-0x7E).
			for i+1 < len(rs) && rs[i+1] >= 0x20 && rs[i+1] <= 0x3f {
				i++
			}
			if i+1 < len(rs) && rs[i+1] >= 0x40 && rs[i+1] <= 0x7e {
				i++
			}
		case r == 0x1b && i+1 < len(rs) && rs[i+1] == ']', r == 0x9d:
			if r == 0x1b {
				i++
			}
			for i+1 < len(rs) && rs[i+1] != 0x07 && rs[i+1] != 0x9c && !(rs[i+1] == 0x1b && i+2 < len(rs) && rs[i+2] == '\\') {
				i++
			}
			switch {
			case i+1 < len(rs) && (rs[i+1] == 0x07 || rs[i+1] == 0x9c):
				i++
			case i+1 < len(rs):
				i += 2
			}
		case r == 0x1b:
			if i+1 < len(rs) {
				i++
			}
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// runStatus shows how the repository is doing now.
func runStatus(args []string) (int, error) {
	return readCmd("status", "/api/v1/status", args, func(w io.Writer, b []byte) error {
		var st struct {
			Repo          string  `json:"repo"`
			Agents        int     `json:"agents"`
			Target        int     `json:"target"`
			TargetUnknown bool    `json:"target_unknown"`
			PaceReason    string  `json:"pace_reason"`
			MainRed       bool    `json:"main_red"`
			MergeHours    float64 `json:"merge_hours"`
			AgentPulls    int     `json:"agent_pulls"`
			Leases        []struct {
				Task  string   `json:"task"`
				Agent string   `json:"agent"`
				Paths []string `json:"paths"`
				// SamePaths names the in-flight entry whose files these are.
				SamePaths string    `json:"same_paths_as"`
				Expires   time.Time `json:"expires"`
			} `json:"leases"`
			InFlight []struct {
				Source string   `json:"source"`
				Paths  []string `json:"paths"`
			} `json:"in_flight"`
			Stuck []struct {
				Ref string `json:"ref"`
				Why string `json:"why"`
				Fix string `json:"fix"`
			} `json:"stuck"`
			Held []string `json:"held"`
		}
		if err := json.Unmarshal(b, &st); err != nil || st.Repo == "" {
			return errors.New("the server's answer wasn't a status; check MERGEPACE_URL.")
		}
		fmt.Fprintf(w, "%s\n", plain(st.Repo))
		if st.TargetUnknown {
			fmt.Fprintf(w, "Agents: %d working. Mergepace can't tell yet how many it needs. %s\n", st.Agents, plain(st.PaceReason))
		} else {
			fmt.Fprintf(w, "Agents: %d working, %d wanted. %s\n", st.Agents, st.Target, plain(st.PaceReason))
		}
		if st.MainRed {
			fmt.Fprintln(w, "Tests fail on main.")
		} else {
			fmt.Fprintln(w, "No failing tests on main.")
		}
		if st.MergeHours > 0 {
			fmt.Fprintf(w, "Time to merge: %.1f hours (median, last day).\n", st.MergeHours)
		} else {
			fmt.Fprintln(w, "Time to merge: no merges in the last day.")
		}
		fmt.Fprintf(w, "Open agent pull requests: %d\n", st.AgentPulls)
		for _, l := range st.Leases {
			fl := files(l.Paths)
			if l.SamePaths != "" {
				fl = "the files of " + plain(l.SamePaths)
			}
			fmt.Fprintf(w, "Working on %s: %s, until %s  %s\n", plain(l.Task), plain(l.Agent), clock(l.Expires), fl)
		}
		for _, f := range st.InFlight {
			fmt.Fprintf(w, "Files in use by %s: %s\n", plain(f.Source), files(f.Paths))
		}
		for _, s := range st.Stuck {
			ref := plain(s.Ref)
			if ref == "" {
				ref = "repository"
			}
			fmt.Fprintf(w, "Stuck: %s: %s %s\n", ref, plain(s.Why), plain(s.Fix))
		}
		for _, h := range st.Held {
			fmt.Fprintf(w, "Waiting: %s\n", plain(h))
		}
		return nil
	})
}
