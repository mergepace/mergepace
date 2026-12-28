package web

import (
	"fmt"
	"math"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// contrastPairs is every text-on-background (or control-on-card) pair the
// pages use. A new token pair is one line. min is the WCAG 2.2 AA ratio:
// 4.5 for text, 3 for control borders and signs.
var contrastPairs = []struct {
	fg, bg string
	min    float64
}{
	{"--fg", "--bg", 4.5},
	{"--fg", "--card", 4.5},
	{"--muted", "--bg", 4.5},
	{"--muted", "--card", 4.5},
	{"--accent", "--bg", 4.5},
	{"--accent", "--card", 4.5},
	{"--accent-fg", "--accent", 4.5},
	{"--bad", "--bad-bg", 4.5},
	{"--warn", "--warn-bg", 4.5},
	{"--ok", "--ok-bg", 4.5},
	{"--neutral", "--neutral-bg", 4.5},
	{"--ctl", "--card", 3},
	{"--highlight", "--card", 3},
	{"--state-hold", "--bg", 3},
	{"--state-hold", "--card", 3},
	{"--state-hold", "--panel", 3},
	{"--state-idle", "--bg", 3},
	{"--state-idle", "--card", 3},
	{"--state-idle", "--panel", 3},
}

var cssVarRe = regexp.MustCompile(`(--[a-z-]+):\s*(#[0-9a-fA-F]{6})\b`)

// cssTokens returns the colour tokens declared in a piece of CSS.
func cssTokens(css string) map[string]string {
	m := map[string]string{}
	for _, v := range cssVarRe.FindAllStringSubmatch(css, -1) {
		m[v[1]] = v[2]
	}
	return m
}

func luminance(hex string) float64 {
	var c [3]float64
	for i := range c {
		n, _ := strconv.ParseUint(hex[1+2*i:3+2*i], 16, 8)
		v := float64(n) / 255
		if v <= 0.03928 {
			c[i] = v / 12.92
		} else {
			c[i] = math.Pow((v+0.055)/1.055, 2.4)
		}
	}
	return 0.2126*c[0] + 0.7152*c[1] + 0.0722*c[2]
}

func contrastRatio(a, b string) float64 {
	la, lb := luminance(a), luminance(b)
	if la < lb {
		la, lb = lb, la
	}
	return (la + 0.05) / (lb + 0.05)
}

func TestContrastRatio(t *testing.T) {
	t.Parallel()
	if r := contrastRatio("#000000", "#ffffff"); math.Abs(r-21) > 0.01 {
		t.Errorf("black on white = %.2f, want 21", r)
	}
	if r := contrastRatio("#777777", "#ffffff"); r >= 4.5 {
		t.Errorf("#777 on white = %.2f, want under 4.5", r)
	}
}

// contrastFailures lists every pair in tok that is under its AA ratio.
func contrastFailures(mode string, tok map[string]string) []string {
	var out []string
	for _, p := range contrastPairs {
		fg, bg := tok[p.fg], tok[p.bg]
		if fg == "" || bg == "" {
			out = append(out, mode+": "+p.fg+" or "+p.bg+" is not defined")
			continue
		}
		if r := contrastRatio(fg, bg); r < p.min {
			out = append(out, fmt.Sprintf("%s: %s (%s) on %s (%s) is %.2f:1, needs %.1f:1", mode, p.fg, fg, p.bg, bg, r, p.min))
		}
	}
	return out
}

func TestContrastPageColours(t *testing.T) {
	t.Parallel()
	pal, err := os.ReadFile("static/palette.css")
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile("static/tokens.css")
	if err != nil {
		t.Fatal(err)
	}
	css := string(pal) + string(b)
	i := strings.Index(css, "@media (prefers-color-scheme: dark)")
	if i < 0 {
		t.Fatal("no dark colour block in tokens.css")
	}
	light := cssTokens(css[:i])
	dark := cssTokens(css[i:])
	for k, v := range light { // tokens the dark block doesn't change
		if _, ok := dark[k]; !ok {
			dark[k] = v
		}
	}
	for _, f := range contrastFailures("light", light) {
		t.Error(f)
	}
	for _, f := range contrastFailures("dark", dark) {
		t.Error(f)
	}
}

func TestContrastCatchesFailingPair(t *testing.T) {
	t.Parallel()
	tok := map[string]string{}
	for _, p := range contrastPairs {
		tok[p.fg], tok[p.bg] = "#000000", "#ffffff"
	}
	tok["--accent"], tok["--accent-fg"] = "#000000", "#ffffff"
	if f := contrastFailures("x", tok); len(f) != 0 {
		t.Fatalf("black on white failed: %v", f)
	}
	tok["--muted"] = "#aaaaaa"
	if f := contrastFailures("x", tok); len(f) != 2 {
		t.Fatalf("made-up failing pair: got %v, want 2 failures (--muted on --bg and --card)", f)
	}
}
