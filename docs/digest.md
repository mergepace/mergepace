# Daily digest

The daily digest says, once a day, what happened in a repository: what
merged, what is stuck, what needs you, how many tasks are ready, which agents
worked, whether tests pass on main, which version of Mergepace runs, and how
the team's improvements, deploys and questions stand. It
comes from what Mergepace already knows, so you don't write a prompt or run
an agent for it.

## Improvements, deploys and questions

Each digest also has these lines (the last two only when Mergepace knows):

- **Questions waiting:** how many open issues and pull requests carry the
  question label (`needs-answer`, or the label the repository picked) and wait
  for a person to answer.
- **Improvements:** "N ideas, N accepted, N not taken", with the last two accepted.
  Ideas are `idea` issues opened in the digest's time. Accepted and not taken
  are the planner's comments starting "Accepted:" and "Not taken:" written in
  that time (closed ideas count too); a comment counts only from an account
  with write access (Mergepace asks the code host, so a member whose
  membership is private counts too), and one per idea. The last two are picked by when the "Accepted:" comment was written. In the text they are
  only numbers; the titles are on the page, each linking to its issue, and in
  the JSON. The line is left out when the code host can't list issues, and
  Mergepace says it couldn't read the improvements when a read fails or
  more than 30 ideas changed in the time or too many accounts needed checking.
- **Deploy:** "main is live" or "not deployed for 2 h" (counted from when its
  tests passed). It comes from the deploy fact Mergepace keeps from your code
  host's deployments or your deploy workflow. It is left out when Mergepace
  hasn't read it yet or has never seen this repository deploy.
- **New security findings** (the number only, never the details) and the
  **usage guard**'s state: left out until those features are on.

A day with questions waiting, a deploy missing, or an idea accepted or not
taken is worth sending, so the digest isn't skipped as quiet.

## What Mergepace changed

When Mergepace changed a setting by itself for a suggestion (adding a file
to "One pull request at a time", or handing a task out first) in the
digest's time, the digest says so under **Mergepace did**, in the same
words and numbers as the notification: "Mergepace added `go.sum` to “One pull request at a time”
because Most pull requests at once: 4." While Undo still works
(7 days), the line has an **Undo** link to the Report. A day with such a
change is worth sending, so the digest isn't skipped as quiet. In the JSON
it is the `applied` list (`text`, `link`), left out when nothing changed.
Admins also get a [notification](notifications.md) for each change, except
while away mode is on: then the digest is where it is told.

## This week

On Mondays (in the repository's time zone) the digest also carries **This
week**: the last 7 days against the 7 before, and the top 3 suggestions. The
top 3 are the first three of the [Report](guide/how-to/read-the-report.md)'s
**What to change**; the numbers are worked out from the same stored numbers as the
Report's **This week in one line**.

- The numbers are the six headline numbers, the same as **Last 7 days** on
  Today: merged a day, from start to merged (the usual
  time, and what 1 in 10 took over), merged without a fix, runs that did
  nothing, main was working, and the biggest wait of finished changes. Each has
  last week's value and, only when it changed by 20% or more, an arrow with
  "better" or "worse". Under 5 pull requests from agents ended in a week, the
  numbers other than merged a day read "Shows after 5 finished pull requests from
  agents (N so far)". A number that can't
  be worked out yet (nothing merged) shows "–".
- The suggestions are in the order of the Org page's "What to change", each
  with its numbers and at most one link. It says "Nothing to change this
  week." when none holds, and that it needs at least 5 pull requests from
  agents in the week when there are fewer. Mergepace makes a suggested change
  by itself only when it is never looser and costs nothing, and you can undo
  it on that repository's Report for 7 days (see
  [Read the Report](guide/how-to/read-the-report.md)).
- It is on with the digest. To turn it off, set **Weekly summary** to **off**
  on the card **A daily message to a chat tool** (option `weekly_summary`: `on` or `off`).
- A Monday digest is sent even when the day was quiet, as long as the week
  has numbers.
- In the JSON it is the `week` object (`numbers`, `suggestions`, `note`), only
  on Mondays.

## See it

- **One repository:** `/r/<owner>/<name>/digest`, or **See what it would say now**
  on the repository's card **A daily message to a chat tool** (see "Have it sent").
- **All your repositories:** **Your digest**, folded under **What reaches you** in **Settings**, or
  `/account/digest` (up to 20).
- **As JSON:** `GET /api/v1/digest?repo=<owner>/<name>` (see "API" below).

It covers the time since the last daily digest time (20:30 UTC, or the time
the repository picked), up to now.

The page opens with the last digest Mergepace built, saying when it was
updated, and the newest fills in a moment later; the first time, each
repository says "Loading…" until its digest is ready. If the newest can't be
loaded, the page says so instead: reload in a minute. A digest with parts
Mergepace couldn't read never replaces a complete one, so the page doesn't
open with a half-read digest when a complete one was built before.

## Have it sent

From the repository, open **Settings**, then **What reaches you**: the **Daily
digest** card is there. An admin of the repository, signed in with GitHub:

1. Pastes the address that gets it under **Send to**: any `https://` address,
   such as a chat tool's incoming webhook.
2. Leaves **Send at** (20:30) and **Time zone** (your browser's) as they are,
   or picks others.
3. Presses **Start sending**.

Mergepace then shows the **signing secret** once. Copy it if your address
checks signatures (see "What is sent"); a chat tool's incoming webhook
doesn't need it. **Send a test** sends a short test message, and **Stop
sending** turns the digest off and deletes its secret.

- It is sent once a day at the time you picked, in your time zone, also
  across daylight saving (20:30 stays 20:30). Each repository is sent a few
  minutes after that time (up to 10), the same every day, so not every
  repository sends at once.
- **Nothing is sent on a day when nothing happened and nothing is stuck**:
  nothing merged, no agent worked, nothing is stuck or waiting for you, no
  question is waiting, no idea was decided, main is deployed or not known to
  deploy, and tests pass on main.
- If Mergepace was down at the time, the digest is still sent within 6 hours
  after it; later than that, that day's is skipped and the next one covers
  the time since.
- It is sent once a day even with several server copies or after a restart.
- The card says how the last one went: when it was sent, that the day
  was quiet, or why it failed.

It needs the GitHub App, the database (`DATABASE_URL`), `MERGEPACE_TOKEN_KEY`
(the signing secret is sealed with it) and sign-in with GitHub. Without them
the card says what is missing.

## What is sent

A `POST` with a JSON body, signed like the
[webhook launcher](launchers/webhook.md)'s starts: the
`X-Mergepace-Signature` header is `sha256=` and the hex HMAC-SHA256 of the
exact body, keyed with the signing secret.

```json
{
  "kind": "digest",
  "text": "acme/app: 2 merged, 1 needs you, tests pass on main.\nSince Mon 16 Nov, 20:30 UTC.\n- Merged: #12, #14\n…",
  "sent_at": "2026-11-17T20:31:07Z",
  "digest": {
    "repo": "acme/app",
    "since": "2026-11-16T20:30:00Z",
    "until": "2026-11-17T20:31:07Z",
    "merged": {"count": 2, "pulls": [{"number": 12, "title": "Fix login", "merged_at": "2026-11-17T09:12:00Z"}]},
    "stuck": [{"text": "PR #20: review not started", "link": "https://mergepace.example/r/acme/app"}],
    "needs_you": [{"text": "#21 needs 1 person.", "link": "https://github.com/acme/app/pull/21"}],
    "tasks_ready": 4,
    "agents_seen": {"count": 2, "names": ["octo/builder-1", "octo/reviewer-1"]},
    "new_agents": {"count": 1, "names": ["octo/builder-2"], "waiting": 1, "link": "https://mergepace.example/r/acme/app/agents"},
    "main": {"tests_failing": false},
    "version": "0123456789abcdef",
    "questions_waiting": 1,
    "deploy": {"live": false, "minutes": 125},
    "improvements": {"ideas": 3, "accepted": 1, "not_taken": 1, "best": [{"number": 31, "title": "Start agents faster"}]},
    "link": "https://mergepace.example/r/acme/app/digest"
  }
}
```

- `text` is a few lines most chat tools show as is. Its first line is the
  answer ("2 merged, 1 needs you, tests pass on main."). Then come what needs you,
  what is stuck, what merged and the numbers; a line with nothing to say
  ("Stuck now: 0") is left out, and the server's version is last. A part
  Mergepace couldn't read is never said as "nothing". It holds counts, pull
  request numbers and Mergepace's own words only: titles and agent names are
  only in `digest`, so a title can't mention people or post links in your
  chat.
- `new_agents` is the "New agents" line: how many agents were first seen
  in the digest's time, up to 3 of their names (`more` counts the rest), and,
  with **Only known agents** on, how many wait to be accepted, with a link to
  the repository's Agents page to accept them. It is read from the agents
  Mergepace has already saved, so it costs no reads of the code host, and it
  is left out when no agent is new and none waits. `text` gives the counts and
  the link, not the names. An agent waiting to be accepted makes the digest
  worth sending even on a quiet day.
- `kind` is `test` for **Send a test**, with no `digest`.
- `unread` lists what couldn't be read when it was built (`merged`, `stuck`,
  `needs_you`, `tasks`, `questions`, `improvements`, `deploy`, `agents`, `week`); a digest with something unread is always
  sent.
- Lists are capped: 50 merged pull requests (the count is the whole), 20
  lines each for stuck and needs you, 50 agent names; titles and names are
  cut to 120 characters on one line.

The address must start with `https://` and point to a public host, unless whoever runs this
Mergepace server allows it (`outbound.allow`, see the
[settings file](guide/reference/settings-file.md#outbound)). Mergepace
follows no redirects, waits at most 30 seconds, and tries again after no
answer, a 429 or a 5xx. Any 2xx answer counts as sent; the answer is never
kept.

## API

`GET /api/v1/digest?repo=<owner>/<name>` answers that repository's digest
(the `digest` object above), with the same access as `GET /api/v1/status`.

Without `repo`, it answers the digest of every repository your own key works
on, up to 20 (`{"until": …, "repos": [ … ]}`): use the key `mergepace login`
saved for you, or an access key you made for one repository while signed in
with GitHub. The server-wide access key, a repository's own keys and agents'
start keys are refused.

The digest is set through the integrations API too, as the `digest_webhook`
integration ([Integrations](integrations.md), "Options and credentials"):
options `url`, `send_at` (`HH:MM`, on the hour or half hour; default `20:30`),
`time_zone` (one of the zones the card lists; default `UTC`) and
`weekly_summary` (`on` or `off`; default `on`).
