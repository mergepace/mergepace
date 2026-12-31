package knowledge

import (
	"net/url"
	"regexp"
	"strings"

	"github.com/mergepace/mergepace/internal/docpick"
	"github.com/mergepace/mergepace/internal/web/ui"
)

// "What should agents know?" (docs/design/knowledge/README.md, "The pages"):
// the one box that adds something. A link or a file goes on to "Paste an
// address"; a sentence is asked about once, as it is a rule or a decision.

// What a text typed in the box means.
const (
	MeantWords = "words"
	MeantPage  = "page"
	MeantFile  = "file"
)

// Meant is what somebody typed: for a page or a file, its Address. A file's
// has no repository when none was typed ("docs/a.md").
type Meant struct{ Kind, Address string }

var (
	webText  = regexp.MustCompile(`^(?i:https?://)[^\s/]+\.?[^\s]*$`)
	hostText = regexp.MustCompile(`^[A-Za-z0-9-]+(\.[A-Za-z0-9-]+)*\.[A-Za-z]{2,}(:\d+)?(/\S*)?$`)
	repoText = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+(:\S+|\.wiki)$`)
)

// Guess is what text means. Anything of more than one word is a sentence, also
// with a link in it.
func Guess(text string) Meant {
	text = strings.TrimSpace(text)
	switch top, _, inFolder := strings.Cut(text, "/"); {
	case webText.MatchString(text):
		return Meant{MeantPage, text}
	case strings.ContainsAny(text, " \t\r\n"):
	case repoText.MatchString(text):
		return Meant{MeantFile, text}
	case docpick.IsText(text) && !strings.Contains(text, ":") && (!inFolder || !strings.Contains(strings.TrimPrefix(top, "."), ".")):
		return Meant{MeantFile, strings.TrimPrefix(text, "/")}
	case hostText.MatchString(text):
		return Meant{MeantPage, "https://" + text}
	}
	return Meant{Kind: MeantWords}
}

// The box's own fields: the text, and which of the two a sentence is.
const (
	TextField = "text"
	AsField   = "as"
	AsRule    = "rule"
	AsDecides = "decision"
)

// Box is the box as the page draws it, and the question about a sentence as
// its panel does.
type Box struct {
	// To is where the text goes.
	To, Text string
	// Pick opens the picker.
	Pick *ui.Action
}

// Open is where the box's text goes on: the panel's id and the fields it is
// opened with (the text, and as). as is what the person said a sentence is
// (AsRule or AsDecides), or empty. repo is the repository the box is in, empty
// at a workspace; decisions says whether there is a panel for a decision. A
// file named without a repository, with none to put it in, is words.
func Open(text, as, repo string, decisions bool) (string, url.Values) {
	text = strings.TrimSpace(text)
	id := "addrule"
	switch meant := Guess(text); {
	case as == AsDecides && decisions:
		id = "dec"
	case as == AsRule || as == AsDecides:
		as = AsRule
	case meant.Kind == MeantPage:
		id, text, as = AddressID, meant.Address, "web"
	case meant.Kind == MeantFile && (repo != "" || InRepo(meant.Address, "x") == meant.Address):
		id, text, as = AddressID, InRepo(meant.Address, repo), "git"
	default:
		as = ""
	}
	q := url.Values{TextField: {text}}
	if as != "" {
		q.Set(AsField, as)
	}
	return id, q
}
