package web

import (
	"html"
	"html/template"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/message"
	"github.com/mergepace/mergepace/internal/web/ui"
)

// devParts is the parts gallery's data: every part the app design lists
// (docs/design/app, "Shared parts"), in its usual states, so builders and
// reviewers compare a page with one place. The numbers are examples.
type devParts struct {
	Head     ui.PageHead
	Answer   *ui.Status
	Needs    []ui.Row
	Steps    ui.StepTrack
	Stopped  ui.StepTrack
	Timeline ui.Timeline
	Columns  []ui.Column
	Choices  *ui.Choices
	Bars     ui.Bars
	Empty    ui.Bars
	Spark    ui.Spark
	NoSpark  ui.Spark
	Stack    ui.Stack
	Strip    ui.Strip
	RowBars  *ui.Table
	Section  ui.Section
	Dialog   ui.Dialog
	Features ui.Features
	Panels   []*ui.Panel
	Stepper  stepper
	Hours    ui.RangeBar
	Budget   ui.RangeBar
	Saved    *ui.Saved
	Gates    ui.Gates
	AddAgent *ui.Choices
	Lanes    ui.Lanes
	Agents   []ui.TaskCard
	// Lines are the line on a busy, a quiet and a broken day.
	Lines []ui.Line
	Day   ui.DayLanes
}

func exampleParts() *devParts {
	steps := []string{"Up next", "Working", "Pull request", "Tests", "Review", "Merged"}
	stepsDone := ui.NewStepTrack(steps, 3, false)
	stepsDone.Label = "Where the task is"
	stopped := ui.NewStepTrack(steps, 4, true)
	stopped.Label = "Where the task is, stopped"
	stopped.Steps[0].When, stopped.Steps[3].When, stopped.Steps[4].When = "Mon 09:12", "passed in 6 min", "waiting 3 h"
	answer := &ui.Action{Label: "Answer it", Href: "#", Primary: true}
	return &devParts{
		Head:   ui.PageHead{Title: "Parts", Line: "What every page is built from, in light and dark. Pages use only these."},
		Answer: &ui.Status{Title: "2 things need you", Text: "Everything else runs: tests pass on main, 1 agent is working.", Tone: ui.ToneWarn, Action: &ui.Action{Label: "Pause everything", Href: "#"}},
		Needs: []ui.Row{
			{Title: "An agent has a question for you on #10", Line: "It stopped 3 h ago.", Action: answer},
			{Title: "Tests fail on main", Line: "Since 14:02, after #168 merged.", Action: &ui.Action{Label: "Make one task to fix it", Href: "#"}},
		},
		Steps:   stepsDone,
		Stopped: stopped,
		Timeline: ui.Timeline{Events: []ui.Event{
			{When: "Mon 09:12", What: "Added to Up next", Why: "From issue #42.", State: ui.StateNext},
			{When: "Mon 09:14", What: "An agent started", Why: "It took the organizations folder, so no one else changes it at the same time.", State: ui.StateNow},
			{When: "Mon 09:46", What: "Tests passed", Why: "Every check is green.", State: ui.StateDone},
			{When: "Mon 10:01", What: "Stopped to ask you", Why: "Mergepace never guesses on product choices.", State: ui.StateStop},
		}},
		Columns: []ui.Column{
			{Name: "Up next", Count: 22, Help: "Ready for the next free agent.", Cards: []ui.TaskCard{{Title: "Faster sign-in page", Note: "Starts when web pages are free", Href: "#", State: ui.StateNext,
				Menu: []*ui.Action{{Label: "Edit", Href: "#"}, {Label: "Move up", Href: "#"}, {Label: "Remove", Href: "#"}}}}, More: &ui.Action{Label: "19 more", Href: "#"}},
			{Name: "Pull request", Count: 2, Help: "Opened, waiting for tests.", Cards: []ui.TaskCard{{Title: "Weekly report email", Note: "#168 · tests running 4 min", Href: "#", State: ui.StateHold}}},
			{Name: "Review", Count: 1, Help: "A reviewer reads it.", Cards: []ui.TaskCard{{Title: "Owner-less organizations", Note: "#10 · has a question for you", Href: "#", State: ui.StateStop}}},
			{Name: "Merged today", Count: 31, Help: "Done.", Cards: []ui.TaskCard{{Title: "Pricing page", Note: "#15 · 2 h ago", Href: "#", State: ui.StateDone}}},
		},
		Choices: &ui.Choices{Name: "level", Label: "How careful", Items: []ui.Choice{
			{Value: "careful", Title: "Careful", Line: "A reviewer reads every change."},
			{Value: "balanced", Title: "Balanced", Line: "Risky changes get a reviewer.", On: true},
			{Value: "fast", Title: "Fast", Line: "Green tests are enough."},
		}},
		Bars:    ui.Bars{Label: "Merged per day", Items: []ui.Bar{{Label: "Sun", Value: 18}, {Label: "Mon", Value: 26}, {Label: "Tue", Value: 32}, {Label: "Wed", Value: 24}, {Label: "Thu", Value: 36}, {Label: "Fri", Value: 22}, {Label: "Sat", Value: 6, Muted: true}}, Ref: 19, RefLabel: "last week's daily average"},
		Empty:   ui.Bars{Label: "Merged per day, a quiet week", Items: []ui.Bar{{Label: "Mon"}, {Label: "Tue"}, {Label: "Wed"}}},
		Spark:   ui.Spark{Label: "Merged per day this week: rising", Values: []float64{18, 26, 32, 24, 36, 22, 6}},
		NoSpark: ui.Spark{Label: "No merges yet"},
		Stack:   ui.Stack{Label: "Where a change spends its time", Unit: "min", Items: []ui.Segment{{Label: "Writing", Value: 22, State: ui.StateDone}, {Label: "Tests", Value: 8, State: ui.StateNow}, {Label: "Review", Value: 6, State: ui.StateHold}, {Label: "Waiting in line", Value: 4}}},
		Strip: ui.Strip{Label: "Was main green", Rows: []ui.StripRow{
			{Label: "Mon", Green: brokenHours(24, 9, 11)}, {Label: "Tue", Green: brokenHours(24, 14, 21)}, {Label: "Wed", Green: brokenHours(24, 0, 0)}}},
		RowBars: &ui.Table{Label: "What each agent did", Head: []string{"Agent", "Merged"}, RowHead: true, Rows: [][]template.HTML{
			{cellText("Builder 1"), cellBar(71, 71, "71", false)}, {cellText("Builder 2"), cellBar(52, 71, "52", false)}, {cellText("Builder 3"), cellBar(8, 71, "8", false)}}},
		Section: ui.Section{ID: "how-many", Title: "How many agents at once?", Line: "More agents finish more work, until they wait on each other's folders.",
			Body: template.HTML(`<p>A section holds one question; its control goes under it.</p>`)},
		Stepper: intStepper("agents", "Agents at once", 3, 1, 6),
		Features: ui.Features{ID: "how-much", Title: "How much", Rows: []ui.Row{
			{ID: "feature-atonce", Title: "Agents at once", Line: "More agents finish more work, until they wait on each other.", Value: "6", Href: "/dev/parts"},
			{ID: "feature-hours", Title: "Hours", Line: "When agents may start new tasks.", Value: "Any time", Href: "/dev/parts", Pill: &ui.Pill{Text: "Set by the workspace"}},
		}},
		Panels: examplePanels(),
		Dialog: ui.Dialog{ID: "away", Title: "Going away?", Text: "Only urgent alerts reach you. Rules and budgets stay as they are.",
			Body:    template.HTML(`<p class="hint">A dialog may hold its own fields here, which Confirm sends.</p>`),
			Confirm: &ui.Action{Label: "Start away mode", Href: "#", Primary: true}, Cancel: &ui.Action{Label: "Cancel", Href: "#"}},
		Hours:  ui.RangeBar{Label: "Mon–Fri", From: 8, To: 22, Max: 24, Text: "08:00 to 22:00"},
		Budget: ui.RangeBar{Label: "This week", From: 0, To: 3.1, Max: 5, Text: "3.1M of 5M used"},
		Saved:  &ui.Saved{What: "agents at once 3 → 4", Undo: &ui.Action{Label: "Undo", Href: "#"}},
		Gates: ui.Gates{Label: "What happens to each change", End: "main", Items: []ui.Gate{
			{Title: "Tests pass", Line: "Every check is green."},
			{Title: "Reviewer reads it", Line: "Skipped: green tests are enough.", Off: true},
			{Title: "Up to date with main", Line: "Re-tested on the newest main."},
			{Title: "One at a time", Line: "Merges wait their turn."}}},
		AddAgent: &ui.Choices{Name: "how", Label: "Add an agent", Items: []ui.Choice{
			{Value: "connector", Title: "A chat app", Line: "An app that takes connectors.", Icon: "chat"},
			{Value: "routine", Title: "A routine on claude.ai", Line: "Started when there is work.", Icon: "clock", On: true},
			{Value: "computer", Title: "A computer or server", Line: "A worker that keeps running and takes tasks.", Icon: "server"},
			{Value: "ci", Title: "Your CI", Line: "A workflow file starts the agent on each event.", Icon: "ci"},
		}},
		Lanes: ui.Lanes{N: 4, Calm: 3},
		Agents: []ui.TaskCard{{Title: "Builder 1", Note: "Working", State: ui.StateNow}, {Title: "Builder 2", Note: "Waiting for a folder", State: ui.StateHold},
			{Title: "Builder 3", Note: "Not seen for 2 days", State: ui.StateNext}},
		Day:   exampleDay(),
		Lines: exampleLines(),
	}
}

// brokenHours is a day's cells: green except from broken to back (an hour each).
func brokenHours(n, broken, back int) []bool {
	out := make([]bool, n)
	for i := range out {
		out[i] = i < broken || i >= back
	}
	return out
}

// examplePanels are the side panel in its states: a question with a value
// that is none of the choices, a looser choice asked first, one that can't be
// changed, and one that can't be undone.
func examplePanels() []*ui.Panel {
	done := &ui.Action{Label: "Close", Href: "/dev/parts"}
	busy := func(id string, off bool) ui.Choices {
		return ui.Choices{Name: id, Label: "How busy?", Items: []ui.Choice{{Value: "2", Title: "Low, 2", Disabled: off}, {Value: "8", Title: "Normal, 8", Disabled: off},
			{Value: "20", Title: "High, 20", Disabled: off}, {Value: "6", Title: "6 agents", Line: "What is in force now.", On: true, Disabled: off}},
			Other: &ui.PanelField{Name: id + ".other", Label: "Another number", Unit: "agents", Number: true, Disabled: off}}
	}
	return []*ui.Panel{
		{ID: "atonce", Example: true, Title: "Agents at once", About: "More agents finish more work, until they wait on each other.", Cost: "Each run uses your own agent plan.",
			Groups: []ui.Choices{busy("example-busy", false)}, Saved: &ui.Saved{What: "Agents at once 8 → 6", Undo: &ui.Action{Label: "Undo", Href: "/dev/parts"}},
			Save: &ui.Action{Label: "Save", Href: "/dev/parts", Primary: true}, Close: done,
			Rare: []ui.Row{{Title: "Agent starts a day", Line: "After this, none starts until tomorrow.", Value: "24", Href: "/dev/parts"}}},
		{ID: "atonce-ask", Example: true, Title: "Agents at once", Close: done, Looser: &ui.Looser{ID: "example-looser", Lines: []string{"More agents may work at once: 20, instead of 6."},
			Says: "More agents may work at the same time.", Use: &ui.Action{Label: "Allow more", Href: "/dev/parts", Primary: true}, Keep: &ui.Action{Label: "Keep it as it is", Href: "/dev/parts"}}},
		{ID: "atonce-locked", Example: true, Title: "Agents at once", Close: done, Back: &ui.Action{Label: "Back", Href: "/dev/parts"},
			Groups: []ui.Choices{busy("example-locked", true)}, Locked: "Only the repository's admins can change this."},
		{ID: "ws5", Example: true, Title: "Delete this workspace", About: "Its rules, roles, numbers and connections go. Your code stays where it is.", Final: true, Close: done,
			Fields: []ui.PanelField{{Name: "name", Label: "Type its name to delete it", Placeholder: "acme"}}, Problem: "Type acme to go on.", Save: &ui.Action{Label: "Delete it", Href: "/dev/parts", Danger: true}},
		{ID: "docs2", Example: true, Title: "Documents and skills", About: "A file, a web page, a skill, or a page from another app.", Close: done, RowsLast: true,
			Fields: []ui.PanelField{{Name: "app", Label: "Which app, if it is in one", Options: []ui.PanelOption{{Value: "a", Text: "The wiki", On: true}, {Value: "b", Text: "The shared folder"}}},
				{Name: "folders_pick", Label: "Looks only in these folders", Hint: "None means every file.", Multi: true, Options: []ui.PanelOption{{Value: "cmd/**", Text: "cmd/", On: true}, {Value: "docs/**", Text: "docs/"}}},
				{Name: "days", Label: "On these days", Buttons: true, Options: []ui.PanelOption{{Value: "mon", Text: "Mon", On: true}, {Value: "tue", Text: "Tue"}}}},
			Texts: []ui.PanelText{{Title: "What agents get", Text: "- Mostly Go.\n- Tests sit beside the code they test."}, {Title: "The words agents get:", Text: "Never push to main.", Folded: true}},
			Rows:  []ui.Row{{Title: "Engineering handbook", Line: "Web page: https://docs.example.com/handbook", Value: "Always read", Action: &ui.Action{Label: "Open", Aria: "Open Engineering handbook", Href: "/dev/parts"}}},
			Save:  &ui.Action{Label: "Add it", Href: "/dev/parts"},
			Rare:  []ui.Row{{Title: "Files every repository should have", Line: "A row whose value needs a look.", Value: "4 missing", Tone: ui.ToneWarn, Href: "/dev/parts"}, {Title: "What Mergepace worked out", Line: "A row that is on.", Value: "Sent", Tone: ui.ToneOK, Href: "/dev/parts"}}},
	}
}

// devPartsPage shows the parts gallery to server admins; everyone else gets
// a 404, as if it weren't there.
func (s *Server) devPartsPage(w http.ResponseWriter, r *http.Request) {
	s.devGallery(w, r, "devparts", pageData{Title: "Parts", Parts: exampleParts()})
}

// devGallery is every dev gallery's page: server admins see the template
// with its data, everyone else gets a 404, as if it weren't there.
func (s *Server) devGallery(w http.ResponseWriter, r *http.Request, tmpl string, data pageData) {
	if !s.serverAdmin(r) {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	s.render(w, tmpl, "layout.html", s.page(r, data))
}

// stateWord is ui.StateWord for the templates (server.go has no ui import).
var stateWord = ui.StateWord

// devMessages is the messages gallery's data: every message of the
// catalogue (internal/message), in each place it appears, with example
// data, so all of them can be read in one sitting (docs/design/messages,
// "How it stays this way").
type devMessages struct {
	Head     ui.PageHead
	Sections []ui.Section
}

func exampleMessages() *devMessages {
	d := &devMessages{Head: ui.PageHead{Title: "Messages", Line: "Every message Mergepace writes, in each place it appears. The examples are made up."}}
	for i, e := range message.Catalogue() {
		var b strings.Builder
		for _, p := range e.Places {
			r := message.Render(p, e.Message)
			if p == message.PlaceEmail {
				r = message.Email(e.Message, e.Reason)
			}
			b.WriteString("<h3>" + html.EscapeString(string(p)) + "</h3><pre>")
			if r.Title != "" {
				b.WriteString("<strong>" + html.EscapeString(r.Title) + "</strong>\n\n")
			}
			b.WriteString(html.EscapeString(r.Body) + "</pre>")
		}
		if probs := message.Problems(e); len(probs) > 0 {
			b.WriteString("<p class=\"hint\">Still to fix: " + html.EscapeString(strings.Join(probs, "; ")) + "</p>")
		}
		d.Sections = append(d.Sections, ui.Section{ID: "msg-" + strconv.Itoa(i), Title: e.Name, Body: template.HTML(b.String())})
	}
	return d
}

// devMessagesPage shows the messages gallery to server admins; everyone
// else gets a 404, as if it weren't there.
func (s *Server) devMessagesPage(w http.ResponseWriter, r *http.Request) {
	s.devGallery(w, r, "devmessages", pageData{Title: "Messages", MessagesGallery: exampleMessages()})
}

// exampleDay is the last-24-hours picture of cases: four sources, each shape.
func exampleDay() ui.DayLanes {
	to := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	from := to.Add(-24 * time.Hour)
	at := func(h float64) time.Time { return from.Add(time.Duration(h * float64(time.Hour))) }
	return ui.NewDayLanes(from, to, []ui.DayLane{
		{Name: "Reports", Marks: []ui.DayMark{{At: at(2), State: ui.StateDone}, {At: at(24), State: ui.StateStop}}},
		{Name: "Stuck work", Marks: []ui.DayMark{{At: at(4), State: ui.StateDone}, {At: at(12), State: ui.StateDone}, {At: at(18), State: ui.StateNow}, {At: at(21), State: ui.StateStop}}},
		{Name: "Server errors", Marks: []ui.DayMark{{At: at(9), State: ui.StateStop}}},
		{Name: "Plan", Marks: []ui.DayMark{{At: at(0), State: ui.StateDone}}},
	})
}

// exampleLines are the line's days in the gallery: busy, quiet, and one with
// main's tests failing and a long title.
func exampleLines() []ui.Line {
	last := []ui.MergedPull{{Ref: "#172", Title: "feat: search", Href: "#", When: "2 minutes ago"}, {Ref: "#170", Href: "#", When: "1 hour ago"},
		{Ref: "#161", Title: "feat: The website says what Mergepace really…", Href: "#", When: "Wed Dec 23, 18:28 UTC"}} // over a day old: a full date
	return []ui.Line{
		{Title: "5 changes on the way to main", All: "#", More: 2,
			Rows: []ui.LineRow{
				{Title: "Import orders from a file", Href: "#", Who: "Agent, #103", Words: "Needs you", State: ui.StateStop, Place: ui.PlaceReview},
				{Title: "Search finds archived orders", Href: "#", Who: "Agent, #168", Words: "Next to merge", State: ui.StateNow, Place: ui.PlaceMerging},
				{Title: "Two-step sign-in, part 2", Href: "#", Who: "Agent, #164", Words: "Waits for review", State: ui.StateHold, Place: ui.PlaceReview},
				{Title: "The export is always up to date", Href: "#", Who: "Agent, #171", Words: "Testing", State: ui.StateNow, Place: ui.PlaceTests},
				{Title: "Roles for a whole team", Href: "#", Who: "builder-1, #97", Words: "Writing, 25 min", State: ui.StateNow},
			},
			Main:  ui.MainBlock{State: "Tests pass", Merged: 23, Known: true, Last: last},
			Waits: []ui.WaitGroup{{N: 17, Text: "wait for another task to finish"}, {N: 11, Text: "wait for a busy folder, web"}, {N: 2, Text: "wait for a file"}}},
		{Title: "Nothing is moving right now", Text: "Add a task and an agent starts on it by itself.", Action: &ui.Action{Label: "Add a task", Href: "#"}, All: "#",
			Rows: []ui.LineRow{{Title: "Privacy wording", Href: "#", Who: "Agent, #31", Words: "Draft", State: ui.StateNext}},
			Main: ui.MainBlock{State: "Tests pass", Known: true}},
		{Title: "1 change waits for the fix", All: "#",
			Rows: []ui.LineRow{{Title: strings.Repeat("A very long title that keeps going ", 6) + "<b>and has a tag</b>", Href: "#", Who: "Agent, #168", Words: "Held", State: ui.StateHold, Place: ui.PlaceMerging}},
			Main: ui.MainBlock{Red: true, State: "Tests fail since 3 minutes ago"}},
	}
}
