# Browser tests

`phone.mjs` opens every app page (Today, Work, a task page, First run, Team,
Rules, Report, Settings, the panel Go away and `/dev/parts`) in light and
dark at 390 and 1280 px, and in light at 1360 px (a small laptop, where the
app bar is narrower), and checks, as `docs/design/app/README.md`
("Accessibility") asks:

- no sideways scroll on the page (wide boards scroll inside their own box);
- on a phone, 44 px targets (links inside a sentence are exempt) and the
  repository tabs as a bar at the bottom;
- no text runs out of its box, under the button or card beside it;
- no words cover other words, in the page or in the app bar, which is filled
  with long names and a full pill first;
- a visible focus ring on the first Tab stops;
- an accessibility scan (axe-core, WCAG 2.2 A and AA, contrast included)
  with no serious or critical findings.

On a phone in light and a computer in dark it also opens every row of each page with Enter alone and checks the panel the
same way: the keyboard goes in, Tab stays in, Escape closes it back onto the
row, and nothing in it is cut off.

The pages come from `internal/web`'s test site: `TestPhonePassBrowser`
(`internal/web/phone_test.go`) starts it and runs this script. The page list
is `phonePages` there; add a new app page to it. `TestFilledPagesBrowser`
(`internal/web/filled_browser_test.go`) runs the same checks on a busy
repository, with long names and many tasks: text that runs out of its box
only shows there. `TestStatesBrowser` (`internal/web/leanstates_test.go`) runs
them on the states of the design's rule 10: a reader, the code host down,
values locked by the workspace, paused, away, a new repository, and Needs you
with items on it.

`rows.mjs` (`TestEveryRowBrowser`, `internal/web/leanstates_test.go`) opens each
row of Work, Agents, Knowledge and Merging, at 390 and 1280 px, picks another
choice, saves it (saying yes to "Looser:"), undoes it, saves it again and opens
it again: the panel always shows what is saved.

`mainmerges.mjs` (`TestMainMergesFitBrowser`, `internal/web/mainmerges_browser_test.go`)
measures the newest merges in main's block at 320 to 1280 px: a title keeps room
to read, whatever its time says.

`refresh.mjs` (`TestRefreshKeepsStateBrowser`, `internal/web/refresh_browser_test.go`)
opens Today signed in, at 390 and 1280 px, and checks that a refresh keeps
the folds, the focus and the scroll position, that a press counts when a
refresh lands in the middle of it, and that what a press did, or why it
failed, is on screen and stays there.

`answers.mjs` (`TestAnswersOnScreenBrowser`, `internal/web/answers_browser_test.go`)
presses buttons that answer with a whole page and checks that what the page
asks is on screen and has the focus; that a level picked on Rules or the first
run is asked about there; that an edit on Customize moves neither
the page nor the focus, however long its answer takes; that − on Team changes
the number beside it and moves nothing else; that Team's hours are on the
browser's own clock, with their form under the picture and their bars on one
scale; that Add a task starts in the title, or in the box that was refused;
that Turn on asks, answers and is undone on Today; that a task card's menu
isn't cut off; and that Customize's Save stays above a phone's tabs.

`staysput.mjs` (`TestPagesStayPutBrowser`, `internal/web/staysput_browser_test.go`)
saves values far down Team, at 390 and 1280 px, and checks that the page stays
where the person is and that what was saved, or is asked, is on screen; and that
Rules keeps its contents when a small part of it answers before the page's own
refresh. It opens a side panel too: the keyboard goes in, stays in and comes
back to the row; Escape, Back and a press beside it close it; its address, its
size on a phone and 44 px targets; and a save, its question and its Undo.

`taskpanel.mjs` (`TestTaskPanelBrowser`, `internal/web/taskpanel_browser_test.go`)
opens Work, at 390 and 1280 px in light and dark, and checks that a task opens
in a side panel from there, from Today, the Report and Needs you: its address,
the keyboard in and back, Back, Stop this run's question, and the task's own
page when the panel can't be loaded. It opens where tasks come from too.

`panelloading.mjs` (`TestPanelLoadingBrowser`, `internal/web/panelloading_browser_test.go`)
presses a Report row while its panel's answer is held back, at 390 and 1280 px:
the panel opens at once with the row's title and "Reading…", a second press asks
nothing again, and Close, Escape and Back each leave the page at the right
address, with the late answer not opening the panel again.

`homesetup.mjs` (`TestHomeSetupBrowser`, `internal/web/homesetup_browser_test.go`)
presses a repository's Setup button on a workspace's Home while its answer is
held back, at 390 and 1280 px: the panel opens at once beside the list, shows
that repository's Setup, and Escape gives the focus back to the button. When the
panel can't be loaded, the press opens the repository's Setup page.

`several.mjs` (`TestSeveralBrowser`, `internal/web/several_browser_test.go`)
turns token counts on for several repositories from a workspace's Home, at 390
and 1280 px, with the keyboard: the lines ask one after the other, a refused one
says so and holds up no other, and one whose answer is lost can be tried again.

`panelsaid.mjs` (`TestPanelSaysItBrowser`, `internal/web/panelsaid_browser_test.go`)
presses buttons in side panels, at 360, 390 and 1280 px in light and dark: a
press that failed, a session that ended and a save are said in the panel with
the focus on them; Today's Pause and Go away open their panels and change the
page behind; the shade behind a panel is darker than the page; and a phone's
six tabs fit.

`knowledge.mjs` (`TestKnowledgeAddBrowser`, `internal/web/knowledge_browser_test.go`)
adds a rule, a decision and a file on Knowledge with the keyboard only, at phone
and computer width, and checks that each is on the page after it.

`find.mjs` (`TestFindBrowser`, `internal/web/findbox_test.go`) uses Find, the
box in the app bar, at 390 and 1280 px, in light and dark: what it lists
empty, typed and with nothing found; Ctrl K, the arrows, Enter and Escape; 44 px
targets and the accessibility scan; a server that doesn't answer; and the page
it is without script.

`press.mjs` (`TestPressEverythingBrowser`, `internal/web/pressall_browser_test.go`)
presses every button, fold and choice on every page, at phone width, in each
of `TestPressEverything`'s worlds (an admin, a writer, a reader, nobody
signed in, the code host down, …). A press fails the test when nothing on
screen changes, something covers the control, a script fails, a request
answers 404 or 500, or the next refresh takes away what the press said.
Pick a world with `-run 'TestPressEverythingBrowser/^admin$'`: each takes a
few minutes.

`workspace.mjs` (`TestWorkspaceInviteJoinBrowser`, `internal/web/workspace_browser_test.go`)
makes a workspace on **New workspace** with an account's code, invites by link
(a second person opens it and joins) and by email (a third joins through the
link the email carries), as the workspace design asks. It needs a database too:
set `MERGEPACE_TEST_DATABASE_URL`, or it skips.

`journey.mjs` (`TestJourneyBrowser`, `internal/web/journey_browser_test.go`)
follows a person through a whole journey on the test site with the fake code
host, as a new team does it: the first run (install, connect an agent, pick how
careful, first task taken) to done; then Add a task, an agent takes it, its pull
request opens, its tests pass and it merges, with Today and Work showing each
step. A second pass signs in as someone who may only read and checks that no
button or form that changes anything is on Today or Work. The agent's and the
code host's parts are steps the script asks the Go test for by name (the merge
arrives as a signed webhook, as GitHub's does). A failure names the step and
keeps its screenshot in `E2E_SHOTS` (default: `mergepace-journey` in the
temporary folder). It takes about 25 seconds; run it with
`MERGEPACE_E2E=1 go test -count=1 -run TestJourneyBrowser ./internal/web`.

Add a journey when a person has to do several things in a row for the product
to work for them (a new kind of first run, a new way a task reaches an agent):
the other scripts check one page or one press, this one checks that the steps
connect. Each step is a `step("name", …)` in the script, so a failure says where
the journey broke.

## In CI

The job `test (browser)` (`.github/workflows/ci.yml`) runs all of these but
`press.mjs`, which takes minutes for each world, and `workspace.mjs`, which
needs a database. It runs on pull requests that change `internal/web`, `e2e` or
the workflow, and on merge trains. A failed run keeps its screenshots for 7
days, under the run's artifacts. A new test joins by itself when its name ends
in `Browser`: check first that it passes many times in a row, as a shaky one
stops every merge.

A step that finds something on the page and then uses it does both in one
`page.evaluate`: the page's own refresh can redraw it in between.

## Run it

Once, from the repository's root:

```sh
npm ci --prefix e2e
npx --prefix e2e playwright install --with-deps chromium webkit
```

Then:

```sh
MERGEPACE_E2E=1 go test -count=1 -run TestPhonePassBrowser ./internal/web
```

Without `MERGEPACE_E2E=1` the test skips, so `go test ./...` needs no Node.
Options: `E2E_BROWSER=webkit` runs in Safari's engine; `E2E_CHANNEL=chrome`
uses an installed Chrome instead of Playwright's Chromium; `E2E_SHOTS=<folder>` saves a screenshot of each page
and size, to compare with `docs/design/app/mockups/`.

`slowanswers.mjs` (`TestSlowAnswersStayPutBrowser`, `internal/web/slowanswers_browser_test.go`)
opens Setup and Rules at 390 and 1280 px with every part the page asks for
after its first paint answering 2.5 seconds late, and looks every 100 ms: no
button or link on screen may move by more than 8 px from where the first paint
put it (a part that comes in below what is on screen is no move). Run it with
`MERGEPACE_E2E=1 go test -count=1 -run TestSlowAnswersStayPutBrowser ./internal/web`;
`E2E_DELAY` (ms) changes the delay.
