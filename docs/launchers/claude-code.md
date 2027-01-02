# Claude Code routine

A Claude Code routine launcher lets Mergepace start one of your
routines on claude.ai when there is work for it. Each
start is one run of that task, as if you had pressed "Run now". Its kind is
`claude_code_task`.

## Set it up

1. On claude.ai, add the Mergepace connector once: Settings, Connectors, Add
   custom connector. Then press **New routine** and paste the prompt. The
   prompt is the one setup line ([../prompts.md](../prompts.md)), the same
   for every role: Mergepace hands out the role and what to do with each
   start, so one routine serves builders and reviewers. Keep team text out of it: put it in a [rule for agents](../agent-rules.md) for the role, and `start_info` adds it. With
   `runs_as` set (step 5), each reviewer run gets its own approval key from
   `start_info`, so its approvals count even though it signs in as the
   same account as your builders: there's no reviewer key to make
   ([README.md](README.md#when-reviewers-sign-in-as-the-builders-account)).
   It needs no schedule: Mergepace starts it when there is work.
2. **Trigger:** pick **API**. **Repository:** pick the repository. Without
   it the runs can't work.
3. **Connectors** (under **Advanced settings**): keep only Mergepace.
   claude.ai adds all of yours by default.
4. Press **Create** and copy the **token** now: claude.ai shows it once. If
   you lose it, press **Regenerate** on the API trigger and use the new one.
   Then open the menu next to the routine's name, press **Edit** and copy the
   **Fire URL** from the API trigger.
5. In Mergepace, open the repository's **Agents** page, then **Add an
   agent**. Under "One routine for every role", paste the **Fire URL** and
   the **Token**, then press **Save**. You need to be an admin of the
   repository, signed in with GitHub. The roles come from **A ready-made team**, and
   the task runs as you (your GitHub login is its `runs_as`), so there is
   nothing else to type ([README.md](README.md#on-the-agents-page)).
   Mergepace keeps the token encrypted and never shows it again, in a page,
   a log or an export.

   Without sign-in on the server, whoever runs it adds the launcher through
   the API instead, with your GitHub login as `runs_as`
   ([README.md](README.md#add-a-launcher)). Without `runs_as`, its reviewer
   runs get no approval key: **Setup** then offers **Use
   my account for the reviewer connections**, which sets it to your login in
   one press
   ([README.md](README.md#when-reviewers-sign-in-as-the-builders-account)).

6. Mergepace starts the launcher once as a test right after you save it
   (no task, no claim, and it doesn't use the day's starts). The Agents page
   shows **Testing…**, then **Connected** once the run called back and
   opened the code, or **Stopped starting** when it couldn't open it, or why it failed with the one fix: **Test failed** (a wrong token
   or address: remove the launcher and add it again), or **No call-back**
   (the run never called `start_info`: check that the task's prompt is the
   line from the Agents page). Press **Test** on any launcher's row to run
   it again; only a repository's admins can.

The Fire URL must be exactly
`https://api.anthropic.com/v1/claude_code/routines/trig_…/fire`: no port,
no `?part`, no `#part`, nothing added. Anything else is refused with "Paste
the Fire URL from the task's API trigger on claude.ai. It starts with
https://api.anthropic.com/v1/claude_code/routines/."

## When the task can't merge

A scheduled task runs in Auto mode, where Claude Code checks risky commands
before running them. It can refuse the merge command ("Merge Without
Review"), because it can't see that Mergepace's `can_merge` already allowed
that exact commit. An allow rule for the merge command in the repository's
`.claude/settings.json` doesn't change this. The run then stops with the
pull request approved but not merged.

Mergepace merges these itself ([merge-rules.md](../merge-rules.md),
"Mergepace merges"; on by default). If a repository turned that off, a
person merges them: after 30 minutes the board lists the pull request as
stuck ("could be merged … and still isn't"), with the commit to merge in
`can_merge`'s answer.

## When the run can't push

Mergepace tells every run to run its checks, commit and push as separate
commands, and never to chain `git push` with another command (`&&`, `;`).
A push that is chained with other commands can be stopped for the whole
line, with nothing pushed and no clear reason.

If a push is refused, the run tries the push alone once more. If it is
still refused, the run keeps its claim and says on the pull request (or on
the task) that the change is ready but not pushed. It never gives a claim
back while work is unpushed, so the files stay held and the next run can
finish the job.

Tip: a scheduled task can notify you after every run, which is one message
for each start. Turn the task's per-run notifications off on claude.ai
(open the task and press **Edit**), or you get one for every run.

## What Mergepace sends

```
POST https://api.anthropic.com/v1/claude_code/routines/trig_…/fire
Authorization: Bearer <your token>
anthropic-beta: experimental-cc-routine-2026-04-01
anthropic-version: 2023-06-01
Content-Type: application/json

{"text":"2 free tasks in acme/app. Start ID: s-7f3c01a9b2."}
```

The text is why Mergepace started the task, in plain words (one line, at
most 300 bytes), then the start's ID. It never holds a secret. Claude treats
it as untrusted data, so your task's prompt uses it only as a hint: with
the setup line, the run calls `start_info` through the connector with the
start ID and does what it answers.

**End the agent's name with the start ID** on every Mergepace call, e.g.
`builder-a-s-7f3c01a9b2`. That is how Mergepace sees the start worked. After
3 starts in a row that never call in, the launcher is marked broken.

Mergepace follows no redirects and waits at most 10 seconds for an answer.

## What Mergepace records

| Answer | What Mergepace records |
| --- | --- |
| Any `2xx` | Sent, with the run's session ID (`claude_code_session_id`). |
| `429` | Limit reached: no start through this launcher until `Retry-After`, or one hour without it (at most a day). |
| `401` or `403` | Failed: "The token was refused; it may have been regenerated on claude.ai. Paste the new one." |
| No answer in time, after the request was sent | Pending: the task may have started. Never retried automatically. |
| Anything else | Failed, with the status code. |

Mergepace never logs or shows the body of the answer.

## Stop this run

Claude Code's API documents no way to stop one run it started (source:
[Trigger a routine through the API](https://platform.claude.com/docs/en/api/claude-code/routines-fire)),
so **Stop this run** on the Agents page ([README.md](README.md#stopping-one-run))
leaves the run on claude.ai: Mergepace refuses its next call, and the run
ends there. To end it sooner, open the run on claude.ai and stop it.

## Limits

- **30 starts an hour per scheduled task**, shared with "Run now" on
  claude.ai. Mergepace counts its own starts against this per launcher.
- **100 starts an hour per account**, across all your scheduled tasks.
  Mergepace can't see starts made from elsewhere (other launchers on the
  same account, "Run now", other tools), so it can't count this one. When
  either limit is reached, the answer is `429`, and Mergepace waits before
  starting through that launcher again.

## If the token leaks

A token can start only that one scheduled task. But each run uses your
Claude usage and that task's 30-an-hour limit, and acts as your GitHub
account, with whatever access the task has. If you think the token leaked,
open the task on claude.ai, press **Edit**, and **Regenerate** the API
trigger's token: the old one stops working at once. Then paste the new
token into Mergepace: remove the launcher on the Agents page and connect the
routine again with the new token.
