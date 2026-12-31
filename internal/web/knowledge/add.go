package knowledge

import (
	"net/url"
	"regexp"
	"slices"
	"strconv"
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

// "Make this a rule?" (docs/design/knowledge/README.md, "What is used";
// #1550): Today and the Report open "Add a house rule" with the files
// reviewers kept asking about and their pull requests, as facts Mergepace
// saved. Never review text: a person types the words.
const (
	// FilesField is the files the reviews were about (a pattern such as
	// internal/web/*.go); PullsField their pull requests, "12,9,4".
	FilesField = "files"
	PullsField = "prs"
	// AppliesField is the add panel's "Only for these files".
	AppliesField = "applies_to"
	// fromPullsMax is the most pull requests linked.
	fromPullsMax = 10
)

// FromReviews is what the add panel opened from repeated findings is
// given: the files' pattern and the pull requests whose reviews named it.
type FromReviews struct {
	Files string
	Pulls []int
}

// filesText is a file pattern as review findings keep it: a folder (or
// none) and "*." and an extension.
var filesText = regexp.MustCompile(`^([A-Za-z0-9_.@+-]+/)*\*\.[A-Za-z0-9_+-]+$`)

// ReviewsQuery is the add panel's address fields for f: open=addrule and
// the files and pull requests.
func ReviewsQuery(f FromReviews) url.Values {
	q := url.Values{"open": {"addrule"}, FilesField: {f.Files}}
	prs := make([]string, 0, min(len(f.Pulls), fromPullsMax))
	for _, n := range f.Pulls {
		if n > 0 && len(prs) < fromPullsMax {
			prs = append(prs, strconv.Itoa(n))
		}
	}
	if len(prs) > 0 {
		q.Set(PullsField, strings.Join(prs, ","))
	}
	return q
}

// ReviewsOf reads FromReviews back from fields (an address's or a posted
// form's): ok is false unless the files are a pattern as findings keep it.
// Anything else in the fields, a number that isn't one included, is left
// out, so no other text reaches the panel this way.
func ReviewsOf(fields url.Values) (FromReviews, bool) {
	files := fields.Get(FilesField)
	if len(files) > 300 || !filesText.MatchString(files) || strings.Contains(files, "..") {
		return FromReviews{}, false
	}
	f := FromReviews{Files: files}
	for _, s := range strings.Split(fields.Get(PullsField), ",") {
		if n, err := strconv.Atoi(strings.TrimSpace(s)); err == nil && n > 0 && len(f.Pulls) < fromPullsMax && !slices.Contains(f.Pulls, n) {
			f.Pulls = append(f.Pulls, n)
		}
	}
	return f, true
}
