# Mergepace design (v0, 31 Oct 2026)

## Goal

Maximize **changes landed per hour** for a repository where coding agents do much
of the work. Run as many agents as the git host, CI and review can absorb, and
keep every agent busy on work that won't collide. Mergepace never builds its own
coding agent or CI runners; it works with the ones a team already has. It uses the
code host's merge queue when there is one, and its own merge train when there isn't
(launch design, amendment 2026-12-05).

## What we measure

- Changes landed per hour, and time from pull request to merge.
- Overlap: how many other open pull requests touched the same file at the same time.
- CI minutes spent on runs that were later cancelled; idle runner time.
- Hours with the default branch red.

## Parts

| Part | Command | Status |
|---|---|---|
| Replay: read recent history and report | `mergepace replay`, web `/` | v0 (works) |
| Web app: one page per repository (now, up next, last days), add agents, per-repository settings | `mergepace serve` | done |
| Adaptive agent count | `internal/pace` | v0: decides whether `next` may start one more agent |
| Task routing with file leases | `mergepace next`, `claim`, `renew`, `release` + `/api/v1` | v0: CLI and HTTP API; MCP next |
| CI first step: settle, skip superseded runs | `mergepace ci` | v0 (see docs/ci.md); picking runners next |
| GitHub App: installation tokens, signed webhooks | `mergepace serve` | done |
| GitHub sign-in, live board, release claims on merge | `mergepace serve` | done |
| Opt-in auto-revert, daily digest, MCP tool | | next |
| Daily digest (Slack, email) | | later |
| GitLab | | later |

## Adaptive agent count (`internal/pace`)

The rule is the same one network congestion control uses: add one agent at a time
while work lands on time, and cut back fast when it doesn't.
- Main red: hold steady (don't pile work on a broken branch).
- Median time to merge over 2× the target: halve.
- CI queue over 4 jobs per runner: one fewer.
- Slightly over target, or plenty of open pull requests already waiting: hold.
- Otherwise: one more.

Always between `pace.min_agents` and `pace.max_agents`.

## Task routing (v0)

- **Tasks** are open issues with the `tasks.label` label (default `agent-ready`), oldest first.
- **Each task says which files it will touch** in a `Paths:` line (comma-separated, globs allowed; each entry must name a folder or file, and entries made only of wildcards, `**`, `*` or `**/*`, are ignored; an entry that starts with words and names a path later, like "and their _test.go files", holds the task until the issue is corrected: write each file or folder as its own entry) or a `Paths:` line followed by a bullet list (checkboxes are fine). Each entry's first word is the path; a note after it is ignored. A folder is a path without a dot in its last part (`docs`, `web/src`); write a dotted folder with a trailing slash (`.github/`).
- **`mergepace next`** asks the server for work. The server:
  1. renews the agent's current claim, if it already holds one;
  2. checks the pace: whether one more agent may start now (see below);
  3. hands out the first task whose paths don't overlap the files of any open pull request or another agent's claim.

  The answer says which tasks were skipped and why.
- **`mergepace claim`** lets an agent claim files for a task it chose itself; the same checks apply. A task held by another session of the same owner (the part before "/" in the agent name: the signed-in login on the connector, the access key's maker on the API) is taken over only after a missed renewal plus 15 minutes without news (75 minutes with the default 2-hour claim); until then the answer is "<agent> is still working on this task (last news N min ago). Pick another task." On the API, a name may only start with the key maker's login, and the server-wide access key and keys without a maker take names without "/" (see [connector.md](connector.md)).
- **Claims last `leases.ttl_minutes`** (default 120) unless renewed.
- **Reads from the git host are cached for one minute**, so many agents can ask at once.
- **Exit codes,** for scripts: 0 assigned, 3 wait, 4 nothing to do, 5 files busy.
- **Next:**
  - an MCP tool with the same calls;
  - releasing a claim automatically when its pull request merges;
  - guessing paths for issues that list none;
  - checking whether an existing open lease format (e.g. git refs) can be reused.

## Automatic revert (built as `merge.auto_revert`, opt-in)

`merge.auto_revert` does this (see the merge rules); the older `revert.enabled` and `revert.max_age_minutes` were never used and an old `revert:` section is ignored. The plan below is the original one.

When the default branch goes red after a merge:
1. Find the merge that turned it red (the first failing run after the last green one).
2. If it is recent (a recent merge) and reverts cleanly, open and merge a revert pull request with a plain note.
3. Reopen the original work for its author.

Off by default. Never reverts a revert.

## Hosting

- One Go binary with server-rendered pages and htmx for live updates.
- No model calls on our side: the rules are plain code, so hosting stays cheap (about US$53 a month on Cloud Run, or about US$43 with Neon's free database: see `docs/hosting.md`).
- State is read from the git host. PostgreSQL (`DATABASE_URL`, optional) keeps claims, keys, approvals, settings, events and finished replays across restarts. Claims, keys, approvals and settings are written as they change, events within 2 seconds, replays every 10 minutes. While the database is down, approvals are refused and merges wait.

### Safety today, and before the hosted app is public

- **Today:**
  - `serve` listens on 127.0.0.1 unless `MERGEPACE_UI_TOKEN` (a web password) is set;
  - the web password is typed on a Sign in page (`/login`), not in the browser's password box. A right password starts a session: a random ID kept in the database when one is set up (else in the server's memory), never the password, that ends after 8 hours, on sign-out, on a restart (memory only) or when the password changes. After 10 wrong tries from one address within any minute, that address waits a minute (an IPv6 address counts by its /64). Scripts can still send the password with HTTP basic auth. A browser whose session ended goes to the Sign in page, also when it sends a form. Served over https, set `MERGEPACE_PUBLIC_URL` to the https address in password mode too, so the session cookie is only sent over https (it is also when the request itself came over TLS);
  - behind a proxy, every visitor seems to come from the proxy's address, so one person's wrong tries would make everyone wait. Set `MERGEPACE_CLIENT_IP_HEADER` to the header the proxy fills with the visitor's address: `X-Forwarded-For` on Cloud Run reached at its own `run.app` address (Mergepace takes the last entry, the one Google's front end adds; behind a Google load balancer the last entry is the balancer, so don't use it there). Without the setting, Mergepace uses the connection's address and ignores those headers, so set it only behind a proxy that writes the header, or anyone could fake their address. A header value that isn't an IP address is ignored too (the connection's address counts);
  - at most 2 replays run at once and the last 20 are kept;
  - form bodies are capped at 16 KB;
  - htmx is served from the app itself, behind a Content-Security-Policy;
  - repository names can't contain `.` or `..` segments.
- **Before public hosting:**
  - sign in with GitHub and per-installation tokens (today one server token reads every repository, so anyone with the password can replay any of them);
  - replay limits per user;
  - cached results.

## Agnostic by design

- **Agents:** any. Detection uses branch prefixes and authors, and `next` is plain CLI and MCP.
- **Git host:** GitHub first. GitLab next, behind the same small client interface.
- **CI:** read through the git host's API for now. `mergepace ci` is one command that any CI can call.
