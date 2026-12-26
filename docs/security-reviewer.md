# Security findings

A security reviewer is an agent that looks for security problems in your
repository. What it finds goes to Mergepace only, never to your code host,
so a finding is never public, not even on a public repository.

## Turn it on

Open your repository's **Agents**, then **Security reviewer**. Pick when it
runs and **who runs it**: one of your connected agents that may take the job.
An admin presses **Turn on**, and Mergepace lists what gets looser first. One
save turns it on and gives that agent the job; if one of the two can't be
saved, neither is. **Turn off** stops new starts at once, and the agent keeps
the job until you take it away under **Agents › Connections**.

## When Mergepace starts it

The `security` setting says when (see
[the settings file reference](guide/reference/settings-file.md#qa-and-security)).
It is `off` until you change it.

- `risky_merges`: once after a pull request merges that changed the merge
  rules' risky files. Merges that follow within 10 minutes make one start,
  not one each. When Mergepace can't tell which files a merge changed (for
  example someone merged it outside Mergepace's rules), it counts as risky.
- `weekly`: once a week, at a time that is the repository's own, if
  anything merged since the last review.

At most one security reviewer runs at a time in a repository. It starts
under the same rules as other agents: never while starting agents is
paused, while the repository is in Watch only or while main is broken, and
it needs an agent with that job (its row on Agents says when none does it). It looks at what merged, sends findings through `security_finding`,
and posts nothing on your code host. The text it is given is in
[Prompts](prompts.md#security-reviewer).

## Where to see findings

Open your repository's **Rules** page, then **Security** under the other
settings at the end. Only the repository's admins see the link and the page:
anyone else who opens it is told only admins can. With sign-in with GitHub
off, the page follows the repository's other settings: whoever runs the
server can open it.

The page lists the findings, newest first: how severe each one is (Low,
Medium, High or Critical), what it is, the files it names and when it came.
Press **Details** on a finding to read all of it.

## Report a finding on your code host

Mergepace never posts a finding anywhere. To report one where your code is
hosted (on GitHub: the repository's **Security** tab, **Report a
vulnerability**), open the finding's details, press **Copy** and paste it
into a private report there.

## Dismiss a finding

When a finding is handled, or isn't a problem, press **Dismiss**. It is gone
for everyone, and Rules › Recent changes shows who dismissed it, with its
severity, never its text. A dismissed finding can't be brought back.

## When a finding comes

Each admin who looked at the repository in the last 30 days gets one
notification: "Security finding in owner/name: open Mergepace". It leads to
the Security page and never holds the finding's title or details; digests
show that same line and nothing more. See [Notifications](notifications.md).

## What Mergepace keeps

- The newest 500 findings per repository; older ones are dropped.
- Each finding's title and details are sealed at rest with the server's
  secret key (`MERGEPACE_TOKEN_KEY`). They are opened only for an admin
  looking at the page, and go in no log, error, event, issue or
  notification.
- Without a database or that key, findings aren't kept, and the page says
  so.

How a security reviewer run sends a finding: the `security_finding` tool, or
`POST /api/v1/security-findings` (see
[Agent tools and API](guide/reference/agent-tools-and-api.md)).
