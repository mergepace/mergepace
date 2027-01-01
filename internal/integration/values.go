package integration

import (
	"cmp"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Limits on the values a person gives an integration.
const (
	// MaxValue is the longest value of one option, in characters (a list
	// counts all its lines).
	MaxValue = 4000
	// MaxLine is the longest line of a text, URL or list value, in
	// characters.
	MaxLine = 500
	// MaxScopeEntries is the most entries a connection's scope holds, all
	// scope options together (docs/design/access, "Data").
	MaxScopeEntries = 200
	// maxListEntries is the most lines one list option holds.
	maxListEntries = 200
)

// CheckOptions checks the options a person gave against s.Options and
// returns them as saved: a key s doesn't declare is refused, each value is
// checked against its kind and its Validate, and an option not given (or
// given empty) gets its Default. A list is kept one entry per line, with
// blank lines and spaces around entries dropped. The error says what to
// fix, in plain words; it never repeats a value.
func (s Spec) CheckOptions(given map[string]string) (map[string]string, error) {
	return checkValues(s.Title, "option", s.Options, given)
}

// CheckScope checks a connection's scope against s.Scope, as CheckOptions
// does, and refuses more than MaxScopeEntries entries in all.
func (s Spec) CheckScope(given map[string]string) (map[string]string, error) {
	out, err := checkValues(s.Title, "scope option", s.Scope, given)
	if err != nil {
		return nil, err
	}
	n := 0
	for _, o := range s.Scope {
		if v := out[o.Key]; v != "" {
			if o.Kind == OptionList {
				n += strings.Count(v, "\n") + 1
			} else {
				n++
			}
		}
	}
	if n > MaxScopeEntries {
		return nil, fmt.Errorf("The scope has %d entries; %s can reach at most %d. Remove some, then save again.", n, s.Title, MaxScopeEntries)
	}
	return out, nil
}

func checkValues(title, what string, opts []Option, given map[string]string) (map[string]string, error) {
	var unknown []string
	for k := range given {
		if !slices.ContainsFunc(opts, func(o Option) bool { return o.Key == k }) {
			unknown = append(unknown, k)
		}
	}
	if len(unknown) > 0 {
		slices.Sort(unknown)
		if len(unknown) > 5 {
			unknown = append(unknown[:5], "…")
		}
		known := make([]string, 0, len(opts))
		for _, o := range opts {
			known = append(known, o.Key)
		}
		hint := fmt.Sprintf("%s has no %ss.", title, what)
		if len(known) > 0 {
			hint = fmt.Sprintf("Its %ss are: %s.", what, strings.Join(known, ", "))
		}
		return nil, fmt.Errorf("%s has no %s named %s. %s", title, what, quoteAll(unknown), hint)
	}
	out := make(map[string]string, len(opts))
	for _, o := range opts {
		v := given[o.Key]
		if strings.TrimSpace(v) == "" {
			if o.Default != "" {
				out[o.Key] = o.Default
			}
			continue
		}
		clean, err := checkValue(o, v)
		if err != nil {
			label := o.Label
			if label == "" {
				label = o.Key
			}
			return nil, fmt.Errorf("%s: %w", label, err)
		}
		out[o.Key] = clean
	}
	return out, nil
}

// checkValue checks one value given for o and returns it as saved.
func checkValue(o Option, v string) (string, error) {
	if !utf8.ValidString(v) {
		return "", errors.New("it isn't valid text; type it again")
	}
	if utf8.RuneCountInString(v) > MaxValue {
		return "", fmt.Errorf("it is longer than %d characters; shorten it", MaxValue)
	}
	if o.Kind == OptionList {
		var lines []string
		for line := range strings.SplitSeq(strings.ReplaceAll(v, "\r\n", "\n"), "\n") {
			line = strings.TrimSpace(line)
			if line == "" {
				continue
			}
			if err := checkLine(line); err != nil {
				return "", err
			}
			if o.Clean != nil {
				line = o.Clean(line)
			}
			if o.Validate != nil {
				if err := o.Validate(line); err != nil {
					return "", err
				}
			}
			lines = append(lines, line)
		}
		if len(lines) > maxListEntries {
			return "", fmt.Errorf("it has %d entries; at most %d fit", len(lines), maxListEntries)
		}
		return strings.Join(lines, "\n"), nil
	}
	v = strings.TrimSpace(v)
	if err := checkLine(v); err != nil {
		return "", err
	}
	if o.Clean != nil {
		v = o.Clean(v)
	}
	switch o.Kind {
	case OptionChoice:
		if !slices.Contains(o.Choices, v) {
			return "", fmt.Errorf("pick one of: %s", strings.Join(o.Choices, ", "))
		}
	case OptionNumber:
		if _, err := strconv.ParseFloat(v, 64); err != nil {
			return "", errors.New("it must be a number, such as 10")
		}
	case OptionURL:
		u, err := url.Parse(v)
		if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
			return "", errors.New("give a full https:// address, without a name or password in it")
		}
	case OptionText:
	default:
		return "", errors.New("this kind of option can't be set yet; this is a bug in Mergepace")
	}
	if o.Validate != nil {
		if err := o.Validate(v); err != nil {
			return "", err
		}
	}
	return v, nil
}

// checkLine refuses a line too long or with control or invisible
// characters, which could hide what a value says.
func checkLine(line string) error {
	if utf8.RuneCountInString(line) > MaxLine {
		return fmt.Errorf("a line is longer than %d characters; shorten it", MaxLine)
	}
	for _, r := range line {
		if unicode.IsControl(r) || unicode.In(r, unicode.Cf) {
			return errors.New("it holds a control or invisible character; type it again")
		}
	}
	return nil
}

func quoteAll(keys []string) string {
	q := make([]string, len(keys))
	for i, k := range keys {
		if k == "…" {
			q[i] = k
			continue
		}
		if r := []rune(k); len(r) > 40 {
			k = string(r[:40]) + "…"
		}
		q[i] = strconv.Quote(k)
	}
	return strings.Join(q, ", ")
}

// Kept is what is saved of a connection, for trying a form that changes it:
// nothing for a new one. Its secrets never leave the server.
type Kept struct{ Options, Secrets map[string]string }

// SecretsFor are the secrets to try a form with before it is saved, or what
// to paste. options and typed are the form's. A kept secret is never sent to
// another address than the one it was given for.
func (s Spec) SecretsFor(options, typed map[string]string, was Kept) (secrets map[string]string, problem string) {
	moved := ""
	for _, o := range s.Options {
		now := cmp.Or(strings.TrimSpace(options[o.Key]), o.Default)
		if o.Kind == OptionURL && !strings.EqualFold(strings.TrimRight(now, "/"), strings.TrimRight(was.Options[o.Key], "/")) {
			moved = o.Label
		}
	}
	signedIn := s.SignIn != nil && was.Secrets[s.SignIn.Secret] != "" && len(typed) == 0
	out := map[string]string{}
	for _, sec := range s.Secrets {
		switch t, k := typed[sec.Key], was.Secrets[sec.Key]; {
		case t != "":
			out[sec.Key] = t
		case k == "" && (sec.SignedIn || signedIn), sec.SignedIn && !signedIn:
			// Made by a sign-in, or not needed beside one.
		case k == "":
			return nil, "Paste the " + InSentence(sec.Label) + "."
		case moved != "":
			return nil, fmt.Sprintf("The %s changed, so paste the %s too: a saved one is never sent to a new address.", InSentence(moved), InSentence(sec.Label))
		default:
			out[sec.Key] = k
		}
	}
	return out, ""
}

// InSentence is a label inside a sentence: "Jira site" becomes "jira site",
// and "API token" stays as it is.
func InSentence(label string) string {
	if len(label) > 1 && label[1] >= 'A' && label[1] <= 'Z' {
		return label
	}
	return strings.ToLower(label[:min(1, len(label))]) + label[min(1, len(label)):]
}
