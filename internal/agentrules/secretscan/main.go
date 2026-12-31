// Command secretscan prints the lines a change adds that the merge rule "No
// secrets in the code" would block, so a builder sees them before the push.
// It reads `git diff <base>...HEAD` and uses agentrules.SecretPattern, the
// rule's own pattern.
//
// Usage: go run ./internal/agentrules/secretscan [base]   (default origin/main)
package main

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"

	"github.com/mergepace/mergepace/internal/agentrules"
)

var secretRe = regexp.MustCompile(agentrules.SecretPattern)

// Hit is one added line the rule matches.
type Hit struct {
	File string
	Line int
	Text string
}

// scan reads a unified diff (git diff -U0 output) and returns the added
// lines that match the rule.
func scan(diff io.Reader) ([]Hit, error) {
	var hits []Hit
	var file string
	line := 0
	sc := bufio.NewScanner(diff)
	sc.Buffer(make([]byte, 1<<20), 16<<20)
	for sc.Scan() {
		t := sc.Text()
		switch {
		case strings.HasPrefix(t, "+++ "):
			file = strings.TrimPrefix(strings.TrimPrefix(t, "+++ "), "b/")
		case strings.HasPrefix(t, "--- "):
		case strings.HasPrefix(t, "@@ "):
			line = newStart(t)
		case strings.HasPrefix(t, "+"):
			if secretRe.MatchString(t[1:]) {
				hits = append(hits, Hit{File: file, Line: line, Text: strings.TrimSpace(t[1:])})
			}
			line++
		case strings.HasPrefix(t, " "):
			line++
		}
	}
	return hits, sc.Err()
}

// newStart reads c from "@@ -a,b +c,d @@".
func newStart(h string) int {
	_, rest, _ := strings.Cut(h, "+")
	rest, _, _ = strings.Cut(rest, " ")
	rest, _, _ = strings.Cut(rest, ",")
	n, _ := strconv.Atoi(rest)
	return n
}

const advice = `These added lines look like a secret, and the merge rule "No secrets in the code" blocks them.
Fix: give a fake value a name that doesn't match (not secret, token, password or api key
followed by : or = and a quoted value of 12 or more characters), or build it in the test
(strings.Repeat, json.Marshal). Never weaken the rule.`

func main() {
	base := "origin/main"
	if len(os.Args) > 1 {
		base = os.Args[1]
	}
	cmd := exec.Command("git", "diff", "-U0", "--no-color", "--diff-filter=AMR", base+"...HEAD")
	out, err := cmd.StdoutPipe()
	if err == nil {
		err = cmd.Start()
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "secretscan: can't run git diff:", err)
		os.Exit(2)
	}
	hits, err := scan(out)
	if werr := cmd.Wait(); err == nil {
		err = werr
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "secretscan: can't read the diff against %s: %v\nFetch origin/main, or pass a base.\n", base, err)
		os.Exit(2)
	}
	for _, h := range hits {
		fmt.Printf("%s:%d: %s\n", h.File, h.Line, h.Text)
	}
	if len(hits) > 0 {
		fmt.Println(advice)
		os.Exit(1)
	}
}
