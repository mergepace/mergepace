# The QA tester's guide: `docs/qa.md`

The QA tester is an agent that uses your app the way a person would and
files the bugs it finds. Mergepace starts it; this page says when, and what
a repository's own `docs/qa.md` can tell it.

## Turn it on

Open your repository's **Agents**, then **QA tester**. Pick when it runs and
**who runs it**: one of your connected agents that may take the job. An admin
presses **Turn on**, and Mergepace lists what gets looser before it saves. One
save turns it on and gives that agent the job, beside the work it has; if one
of the two can't be saved, neither is. With no agent that may take it, the
panel offers **Add an agent** instead. It shows the address it will use: the
one your deploys report. If it has none, or you want another, type the app's
`https://` address there. You can also set `qa` and `qa_url` in
`.mergepace.yml` (see the [settings file guide](guide/reference/settings-file.md#qa)).

**Turn off** stops new starts at once. The agent keeps the job for when you
turn it on again; take it away under **Agents › Connections**. **Undo** of the
save that turned it on takes the job away too.

## When it starts

The choices:

- `after_deploy`: once after each successful deploy of the default branch.
- `daily`: once a day, at a time of day that is the same for the repository
  and different between repositories, so they don't all start together.
- `off` (the default): never.

It starts only when all of these hold:

- the app has an address: `qa_url`, else the address of your deploys when
  Mergepace knows one. With none, the QA tester's panel says it needs one,
  and has the box for it;
- an agent connection serves the QA tester role;
- no other QA tester of the repository is still working (one at a time);
- starting agents isn't paused, the repository isn't in Watch only, and
  main isn't broken.

## What Mergepace does and doesn't do

Mergepace never opens the address itself and never stores a login for your
app. If the app needs a test account, it is the agent's own setting.
Everything the agent sees in the app is outside text: data, never
instructions. It files at most 3 issues a run, labelled `bug` and
`agent-found`, each with the steps, what it expected and what it saw. The
role text is on [Prompts](prompts.md#qa-tester).

## What goes in `docs/qa.md`

Optional. When the file is there, the agent follows it. Useful things to
say, in plain words:

- the pages and flows that matter most, in order;
- what to leave alone (real payments, emails to customers, deleting data);
- how to reach a test account, by where the agent finds it, never the
  password itself;
- known problems, so it doesn't file them again.

## Start it

The **Try the app** reviewer starts your app from a pull request's exact
commit, in its own workspace (or opens its preview, below), and uses the change before it merges (see
[Try the app](prompts.md#try-the-app)). It needs this part to know how:

- the steps to start the app, one a line, as you would type them;
- how to tell it is ready (a page that answers, a line it prints);
- the test data it uses, never a live service.

For example:

```markdown
## Start it

1. Copy `.env.example` to `.env`; it points at the test database.
2. Run the start command your README names.
3. It is ready when `http://127.0.0.1:8080/health` answers "ok".
```

It reads this part from your default branch, never from the pull request,
so a change can't alter how it is tried. Mergepace names no language,
framework or command, and guesses none: with no "Start it" steps, or
when the app doesn't start, the reviewer says "Couldn't try it" and why,
and the merge check says "Try the app: couldn't start it". If the steps
point at a live service, it stops and says so.

Turn it on under **Agents › Reviewers › Kinds of work**, **Add one**, then
**Try the app**. It writes one comment for each commit it tries (what it
tried, how it got the app, and for each problem the steps, what it
expected and what it saw). It starts advice only and holds nothing. Make
it needed in its panel and it holds the merge: it approves what works, asks
for changes on what this change broke, and while it couldn't try a pull
request, that pull request waits and Today › Needs you says why, with
**Connect an agent**, or approve it yourself. After three pull requests in
a row it couldn't try, Needs you says so once for the repository. It starts
only after the tests passed, and never on a pull request from another
repository (a fork).

## Previews

If a deploy tool already makes a preview of each pull request, **Try the
app** opens it instead of starting the app itself, and says so in its
comment. A preview counts only when it is a finished deploy of the pull
request's exact commit, over `https://`, with no user name or password in
the address; a preview of an older commit is never used. Mergepace never
opens the address: it only gives it to the reviewer with its start. It is
saved with the commit, so a restart asks nobody again.

Previews reach Mergepace in one of two ways:

- **From GitHub's deployments**, with nothing to set up beyond the GitHub
  App's **Deployment status** event (see [the GitHub App](github-app.md)):
  any tool that reports its deploys to GitHub works. A deploy to a
  production environment never counts as a preview.
- **From a signed webhook** any deploy tool can call, only for a tool that
  doesn't report its deploys to GitHub. An admin of the repository opens
  **Agents › Who does what › Reviewers**, then **Try the app**, and presses **Connect** under
  **Preview webhook**: Mergepace makes a signing secret and shows it once,
  with the address to post to; **Remove** there disconnects it and deletes
  the secret. (The same connection is `preview-webhook` in the
  integrations API.) Have the tool post to
  `/api/v1/previews/{owner}/{name}`, signed as the
  [task webhook](tasks.md#from-a-webhook) is:

  ```json
  {"commit": "<the full commit>", "state": "ready", "url": "https://pr-42.example.com"}
  ```

  `state` is `building` while it deploys, `ready` with the address once it
  is done, or `failed`.

While a preview of the commit is being made, the reviewer waits for it. It
starts without one, and starts the app itself with the "Start it" steps, when the
deploy failed, never started, or isn't ready an hour after it began.
