package apperrors

import (
	"html"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// What the helper may see of an error's text (docs/design/errors/
// README.md, "What it may see"): with app_errors.helper_sees text, and
// only then, the helper gets the error's message too, cleaned (Clean) and
// cut to MaxHelperText characters. Cleaning isn't perfect, as the page
// says: a name or a detail can still get through. It errs on taking out
// too much: a cleaned message that lost a useful word costs a worse note,
// one that kept a secret can't be taken back.

// MaxHelperText is the most characters of an error's cleaned text the
// helper gets.
const MaxHelperText = 500

// What Clean puts in place of what it takes out. None holds a digit, a
// quote, "@" or a run a later rule reads as a key, so no rule takes apart
// what an earlier one put in.
const (
	cleanEmail   = "[email]"
	cleanAddress = "[address]"
	cleanKey     = "[key]"
	cleanNumber  = "[number]"
	cleanID      = "[id]"
	cleanQuoted  = "[quoted]"
)

// cleanRule replaces what re matches with to; keep is how many of the
// match's first groups are kept in front of it (a word such as
// "password=" before the value taken out).
type cleanRule struct {
	re   *regexp.Regexp
	to   string
	keep int
	// need, when set, must hold for a match to be replaced.
	need func(string) bool
}

// Each rule in turn, first to last: quotes before the rest (what is in
// them goes whole), addresses before emails and keys, IDs and numbers
// last, so a key or an address isn't cut into numbers first.
var cleanRules = []cleanRule{
	// Quoted text: "…", `…`, the typographic and other languages' quotes,
	// and '…' where it opens and closes words (so "can't" stays). A quote
	// left open takes the rest of the text with it.
	{re: regexp.MustCompile(`"[^"]*"|` + "`[^`]*`" + `|“[^”]*”|„[^“”]*[“”]|‘[^’]*’|‚[^‘’]*[‘’]|«[^»]*»|‹[^›]*›|»[^«]*«|「[^」]*」|『[^』]*』|《[^》]*》|〈[^〉]*〉|【[^】]*】`), to: cleanQuoted},
	{re: regexp.MustCompile(`(^|[\s(\[{<:=,;])'[^']*'`), to: cleanQuoted, keep: 1},
	{re: regexp.MustCompile(`["“„«»「『《]` + "[^\"`“”„«»「」『』《》]*$|`[^`]*$"), to: cleanQuoted},
	// Web and other addresses with a scheme, and www. ones.
	{re: regexp.MustCompile(`(?i)\b[a-z][a-z0-9+.\-]*://\S*|\bwww\.\S+`), to: cleanAddress},
	// Emails, also with spaces around "@".
	{re: regexp.MustCompile(`\S*\s?@\s?\S*`), to: cleanEmail},
	// Tokens with a known shape: JWTs, and keys with a vendor's prefix.
	{re: regexp.MustCompile(`\beyJ[\w\-]*\.[\w\-]+\.?[\w\-]*`), to: cleanKey},
	{re: regexp.MustCompile(`\b(?:sk|pk|rk|gh[pousr]|[a-z]+_pat|glpat|xox[abposr]|AKIA|ASIA|AIza|npm|shpat|SG|whsec)[_\-.]?[A-Za-z0-9_\-]{8,}`), to: cleanKey,
		need: hasDigit},
	{re: regexp.MustCompile(`-----BEGIN[^-]*-----[\s\S]*?(?:-----END[^-]*-----|$)`), to: cleanKey},
	// A secret after its name: password=…, token: …, Bearer …, and the
	// like, in a few languages. The name stays.
	{re: regexp.MustCompile(`(?i)((?:^|[^\p{L}\p{N}_])(?:bearer|basic|token)\s+)[^\s,;)\]}\[][^\s,;)\]}]*`), to: cleanKey, keep: 1, need: notAWord},
	{re: regexp.MustCompile(`(?i)((?:^|[^\p{L}\p{N}_])(?:bearer|basic|token|access[_\-]?token|refresh[_\-]?token|api[_\-]?key|apikey|secret|client[_\-]?secret|password|passwd|pwd|pass|passcode|pin|otp|auth|authorization|cookie|set-cookie|session|sessionid|sid|signature|sig|key|mot de passe|contraseña|passwort|kennwort|senha|пароль|токен|密码|密碼|パスワード|비밀번호)(?:\s*[:=]\s*|\s+(?:is|was|est|ist|es|era|war)\s+))[^\s,;)\]}\[][^\s,;)\]}]*`), to: cleanKey, keep: 1},
	// IDs with a shape of their own: UUIDs.
	{re: regexp.MustCompile(`(?i)\b[0-9a-f]{8}-?[0-9a-f]{4}-?[0-9a-f]{4}-?[0-9a-f]{4}-?[0-9a-f]{12}\b`), to: cleanID},
	// IP addresses (v4, v6) and hardware addresses.
	{re: regexp.MustCompile(`\b\d{1,3}(?:\.\d{1,3}){3}(?::\d+)?\b`), to: cleanAddress},
	{re: regexp.MustCompile(`(?i)(?:\b[0-9a-f]{1,4})?(?::{1,2}[0-9a-f]{0,4}){2,7}(?:%\w+)?`), to: cleanAddress, need: ipv6ish},
	// Host names: words joined by dots that end in a common top-level
	// domain.
	{re: regexp.MustCompile(`(?i)\b(?:[\p{L}\p{N}](?:[\p{L}\p{N}\-]*[\p{L}\p{N}])?\.)+(?:com|net|org|edu|gov|mil|int|io|dev|app|co|info|biz|me|us|uk|de|fr|ca|au|jp|cn|ru|br|in|eu|nl|ch|se|no|es|it|pl|be|at|dk|fi|ie|nz|mx|kr|tw|hk|sg|za|local|localhost|internal|corp|lan|cloud|ai|xyz|online|site|tech|shop)\b(?::\d+)?`), to: cleanAddress},
	// Street addresses and postal codes.
	{re: regexp.MustCompile(`(?i)\b\d{1,6}\s+(?:[\p{L}'\-]+\s+){0,3}(?:street|st|avenue|ave|road|rd|boulevard|blvd|lane|ln|drive|dr|court|ct|way|place|pl|square|sq|rue|chemin|boul|straße|strasse|str|weg|platz|calle|avenida|via|piazza|rua|улица|ул)\b\.?`), to: cleanAddress},
	{re: regexp.MustCompile(`(?i)\b\d{1,6}\s+[\p{L}\-]*(?:straße|strasse|gasse|allee|weg|platz|laan|gade|gatan|vägen)`), to: cleanAddress},
	{re: regexp.MustCompile(`\b[A-Z]\d[A-Z] ?\d[A-Z]\d\b|\b[A-Z]{1,2}\d[A-Z\d]? ?\d[A-Z]{2}\b`), to: cleanAddress},
	// Anything else shaped like a key or token: a long run of letters and
	// digits (base64, hex, random), with both in it.
	{re: regexp.MustCompile(`[A-Za-z0-9+_\-]{20,}={0,2}|[A-Za-z0-9+/]{12,}={1,2}`), to: cleanKey, need: lettersAndDigits},
	{re: regexp.MustCompile(`(?i)\b(?:0x)?[0-9a-f]{12,}\b`), to: cleanID, need: lettersAndDigits},
	// IDs: a number after its name (id 42, user #7, order no. 12), "#"
	// and a number, and words that mix letters and many digits.
	{re: regexp.MustCompile(`(?i)((?:^|[^\p{L}\p{N}_])(?:id|uid|gid|pid|user|userid|user_id|account|customer|client|member|order|invoice|ticket|case|session|device|request|req|trace|span|job|transaction|tx|txn|ref|no|nr|num|number|n°|nº|номер|番号|번호|numéro|nummer|número)\.?\s*(?:[:#=]|is)?\s*)#?[\p{L}\p{N}_\-]*\p{N}[\p{L}\p{N}_\-]*`), to: cleanID, keep: 1},
	{re: regexp.MustCompile(`#\p{N}+`), to: cleanID},
	{re: regexp.MustCompile(`[\p{L}\p{N}]+(?:[_\-][\p{L}\p{N}]+)+|[\p{L}\p{N}]{7,}`), to: cleanID, need: idish},
	// Numbers of more than 4 digits, also split by spaces, dots, dashes
	// and the like (cards, phones, amounts, dates).
	{re: regexp.MustCompile(`\+?\p{Nd}(?:[\s.,'’_/()\-]{0,2}\p{Nd}){4,}`), to: cleanNumber, need: overFourDigits},
}

// Clean is text as the helper may get it: decoded, every rule above
// applied, on one line, and cut to MaxHelperText characters. "" stays "".
func Clean(text string) string {
	s := decodeText(text)
	s = strings.Join(strings.Fields(s), " ")
	for _, r := range cleanRules {
		s = r.apply(s)
	}
	s = strings.Join(strings.Fields(s), " ")
	return cutClean(s, MaxHelperText)
}

func (r cleanRule) apply(s string) string {
	return r.re.ReplaceAllStringFunc(s, func(m string) string {
		if r.need != nil && !r.need(m) {
			return m
		}
		if r.keep == 0 {
			return r.to
		}
		sub := r.re.FindStringSubmatch(m)
		if len(sub) <= r.keep {
			return r.to
		}
		return strings.Join(sub[1:r.keep+1], "") + r.to
	})
}

// decodeText undoes the encodings a message may hide a value in: HTML
// entities, %XX, \uXXXX and \xXX escapes, each a few times over (an
// encoding of an encoding); then the wide forms of letters and digits
// become plain ones and the spelled-out "[at]" and "[dot]" become "@" and
// ".". Control characters become spaces.
func decodeText(s string) string {
	for range 3 {
		was := s
		s = html.UnescapeString(s)
		s = percentRe.ReplaceAllStringFunc(s, func(m string) string {
			n, _ := strconv.ParseUint(m[1:], 16, 8)
			return string(rune(n))
		})
		s = escapeRe.ReplaceAllStringFunc(s, func(m string) string {
			h := strings.Trim(m[2:], "{}")
			n, err := strconv.ParseUint(h, 16, 32)
			if err != nil || n > unicode.MaxRune || !utf8.ValidRune(rune(n)) {
				return m
			}
			return string(rune(n))
		})
		if s == was {
			break
		}
	}
	s = strings.Map(func(r rune) rune {
		switch {
		case r >= 0xFF01 && r <= 0xFF5E: // full-width forms
			return r - 0xFEE0
		case r == '\uFE6B': // small "@"
			return '@'
		case r == '\u3002' || r == '\uFF0E': // ideographic and wide full stops
			return '.'
		case unicode.IsControl(r) || r == '\u2028' || r == '\u2029':
			return ' '
		case unicode.Is(unicode.Cf, r): // zero-width and other format characters
			return -1
		}
		return r
	}, strings.ToValidUTF8(s, " "))
	s = atRe.ReplaceAllString(s, "@")
	return dotRe.ReplaceAllString(s, ".")
}

var (
	percentRe = regexp.MustCompile(`%[0-9A-Fa-f]{2}`)
	escapeRe  = regexp.MustCompile(`\\u\{[0-9A-Fa-f]{1,6}\}|\\u[0-9A-Fa-f]{4}|\\x[0-9A-Fa-f]{2}`)
	atRe      = regexp.MustCompile(`(?i)\s*[\[({<]\s*(?:at|arobase|ät)\s*[\])}>]\s*|\s+(?:at|arobase)\s+(?:\S+\s*[\[({<]\s*dot\s*[\])}>])`)
	dotRe     = regexp.MustCompile(`(?i)\s*[\[({<]\s*(?:dot|point|punkt)\s*[\])}>]\s*`)
)

// cutClean is s cut to at most n characters, never in the middle of a
// character or of one of Clean's own marks.
func cutClean(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	s = string([]rune(s)[:n])
	if i := strings.LastIndexByte(s, '['); i >= 0 && !strings.Contains(s[i:], "]") {
		s = s[:i]
	}
	return strings.TrimSpace(s)
}

func hasDigit(s string) bool { return strings.ContainsFunc(s, unicode.IsDigit) }

func lettersAndDigits(s string) bool {
	return hasDigit(s) && strings.ContainsFunc(s, unicode.IsLetter)
}

// ipv6ish says whether s, a run of hex groups and colons, looks like an
// IPv6 address rather than a name such as Foo::bar: at least three
// colons, or "::" with a digit, and a digit somewhere.
func ipv6ish(s string) bool {
	return hasDigit(s) && (strings.Count(s, ":") >= 3 || strings.Contains(s, "::") && strings.Count(s, ":") >= 2)
}

// idish says whether a word looks like an ID rather than a name from the
// code: at least 4 digits in a word of 7 or more, or 3 in one of 8 or
// more, with a letter too. utf8, sha256, int64 and x86_64 stay.
func idish(s string) bool {
	d, l := 0, 0
	for _, r := range s {
		switch {
		case unicode.IsDigit(r):
			d++
		case unicode.IsLetter(r):
			l++
		}
	}
	if l == 0 {
		return false
	}
	return d >= 4 && len(s) >= 7 || d >= 3 && len(s) >= 8
}

// notAWord says whether the value after "Bearer" or "token" looks like a
// credential rather than the next word of a sentence: a digit, or a long
// run.
func notAWord(s string) bool {
	_, v, _ := strings.Cut(strings.TrimSpace(s), " ")
	return hasDigit(v) || utf8.RuneCountInString(v) >= 16
}

// overFourDigits says whether s holds more than 4 digits.
func overFourDigits(s string) bool {
	n := 0
	for _, r := range s {
		if unicode.IsDigit(r) {
			n++
		}
	}
	return n > 4
}
