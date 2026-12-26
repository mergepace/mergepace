package message

// Entry is one message of the catalogue: its example data, and the places
// it appears in. The gallery (/dev/messages) shows every entry in each of
// its places, and the catalogue test checks them all against the design.
type Entry struct {
	Name    string
	Message Message
	Places  []Place
	// Reason is what an email says about why the reader gets it.
	Reason string
}

var (
	checkOnly    = []Place{PlaceCheck}
	checkAndMore = []Place{PlaceCheck, PlaceNeedsYou, PlaceNotification}
	commentOnly  = []Place{PlaceComment}
	errorOnly    = []Place{PlaceError}
)

// Catalogue is every message the package knows, with example data. A new
// kind of message is added here first, so the gallery and the tests see it.
// Later changes move each message's real wording here from where it is
// written today (docs/design/messages, "Build order").
func Catalogue() []Entry {
	why := []Action{{Label: "Why it waits", URL: "https://mergepace.example/r/acme/app/pr/354"}}
	return []Entry{
		{Name: "Ready to merge", Places: checkOnly, Message: Message{State: Ready,
			Why:    "A reviewer agent approved it and tests passed.",
			Next:   "Nothing to do. Mergepace merges it.",
			Facts:  []Fact{{'✓', "Tests passed"}, {'✓', "Approvals: 1 of 1"}, {'✓', "Up to date with `main`"}},
			Detail: []string{"Rule: \"Everything else\", from this repository. Commit `ff90a6b`."}, Links: why}},
		{Name: "Waiting: tests are running", Places: checkAndMore, Message: Message{State: Waiting, What: "tests are running",
			Why: "Tests are running on the latest commit.", Next: "Nothing to do. Mergepace checks again when they finish.",
			Facts: []Fact{{'!', "Tests: running"}, {'✓', "Up to date with `main`"}}, Links: why}},
		{Name: "Blocked: tests failed", Places: []Place{PlaceCheck, PlaceComment, PlaceNotification}, Message: Message{State: Blocked, What: "tests failed",
			Why: "`test (web)` failed on the latest commit.", Next: "Mergepace starts an agent to fix it.", Links: why}},
		{Name: "Needs a person: approve it", Places: []Place{PlaceCheck, PlaceNeedsYou, PlaceEmail}, Message: Message{State: NeedsPerson, What: "approve it",
			Why: "It changes how people sign in.", Next: "A person with write access approves it.",
			Action: &Action{Label: "Review it", URL: "https://mergepace.example/r/acme/app/pr/42"}}, Reason: "You get this because alerts for acme/app are sent to this address."},
		{Name: "Can't tell: main's tests couldn't be read", Places: checkOnly, Message: Message{State: CantTell, What: "main's tests couldn't be read",
			Why: "The host didn't answer, so Mergepace holds this pull request.", Next: "Mergepace tries again in 1 minute."}},
		{Name: "Watching only", Places: checkOnly, Message: Message{State: WatchingOnly, What: "it would merge",
			Why: "Every rule is met.", Next: "Nothing to do. Mergepace changes nothing in this repository."}},
		{Name: "Merged", Places: checkOnly, Message: Message{State: Merged, Why: "It merged as `ff90a6b`."}},
		{Name: "An agent stopped", Places: commentOnly, Message: Message{What: "An agent stopped without fixing this", Why: "It gave no reason.",
			Next:  "Mergepace starts a stronger agent. If that one stops too, a person has to look.",
			Links: []Action{{Label: "What happened", URL: "https://mergepace.example/r/acme/app/task/%2342"}, {Label: "How to turn this off", URL: "https://mergepace.example/r/acme/app/merging"}}}},
		{Name: "Flaky test", Places: []Place{PlaceIssue}, Message: Message{State: None, What: "Flaky test: " + Quote("TestLogin", 80),
			Why:   Quote("TestLogin", 80) + " failed and then passed on the same commit, `d603c74`. Nothing changed in between, so the test is unreliable.",
			Next:  "Find why it fails at random and fix that. Don't skip it or add retries.",
			Links: []Action{{Label: "How to turn this off", URL: "https://mergepace.example/r/acme/app/merging"}}}},
		{Name: "Server error", Places: []Place{PlaceIssue}, Message: Message{State: None, What: "Bug: crash in reportPage (1a2b3c)",
			Why:    "The live server crashed here and went on. Seen 2 times since 23 Dec, 15:04 UTC, in " + Quote("GET /r/{owner}/{name}/report", 100),
			Next:   "find the cause and fix that, with a test that fails without the fix. Don't only hide the log line.",
			Detail: []string{"- From: `internal/web/report.go`, `web.(*Server).reportPage`."}}},
		{Name: "Revert", Places: []Place{PlacePullRequest}, Message: Message{What: "Revert #12: Faster sign-in page",
			Why:    "Undoes #12, which broke `main`: tests passed before it merged and failed after.",
			Next:   "Merge this to get `main` working again, or close it if you fix it another way.",
			Detail: []string{"Merged by Mergepace on Tue 22 Dec, 15:04 UTC under \"Everything else\". Setting: `merge.auto_revert`."}}},
		{Name: "Main is broken", Places: []Place{PlaceNeedsYou, PlaceNotification, PlaceEmail}, Message: Message{State: NeedsPerson, What: "Tests fail on main in acme/app",
			Why: "Nothing merges until they pass.", Next: "See what failed.",
			Action: &Action{Label: "See what failed", URL: "https://mergepace.example/r/acme/app/today"}}, Reason: "You get this because alerts for acme/app are sent to this address."},
		{Name: "Couldn't save", Places: errorOnly, Message: CouldntSave("the address")},
		{Name: "Couldn't read", Places: errorOnly, Message: CouldntRead("the report")},
		{Name: "Couldn't reach the host", Places: errorOnly, Message: CouldntReach("the host", "Your changes are kept")},
		{Name: "Not allowed", Places: errorOnly, Message: NotAllowed("an admin", "change the rules")},
		{Name: "Not set up", Places: errorOnly, Message: NotSetUp("The status issue", "Mergepace can't open issues here", "An admin", "Settings")},
		{Name: "Wrong input", Places: errorOnly, Message: WrongInput("Pick a number from 1 to 50.")},
		{Name: "Changed meanwhile", Places: errorOnly, Message: Changed("This rule")},
		{Name: "Bug in Mergepace", Places: errorOnly, Message: Bug("https://mergepace.example/report")},
	}
}
