# Integrations

Everything Mergepace talks to outside itself is an integration: launchers
(which start agents), and later task sources, notifiers, usage reporters,
code hosts, CI and doc sources. They all sit on one shared base in `internal/integration`,
so adding a vendor or a new kind of integration is one file, its test and one
docs page. Nothing outside an integration's own file names its vendor.

## What the base gives

| Piece | Package | What it does |
| --- | --- | --- |
| Safe client | `internal/integration/safehttp` | Makes outgoing calls to addresses people type in. It refuses private, local and other special addresses (also when a name changes its answer between two lookups), except those the server's operator allows in the server's own file (`outbound.allow`, applied at start with `SetOutbound`; a form that checks an address before saving it uses `safehttp.Allowed`, so it agrees with the calls). It follows no redirects, uses no proxy from the environment (only the operator's `outbound.proxy`, if set) and gives up after 10 seconds. |
| Secrets | `internal/integration/secret` | `Sealer` seals a secret (a token, a signing secret) with AES-256-GCM under a key derived from `MERGEPACE_TOKEN_KEY`, bound to the record it belongs to. Only the sealed bytes are stored; a sealed secret copied onto another record won't open. `SealOrg` seals a secret that belongs to an organization: on a hosted server (`MERGEPACE_HOSTED=1`) with that organization's own key (kept in the database, sealed with a key derived from `MERGEPACE_TOKEN_KEY`), so deleting the organization's data destroys its secrets; elsewhere as `Seal` does. `OpenContext` opens either kind. |
| Signatures | `internal/integration/sign` | `Sign` and `Verify` for `sha256=<hex HMAC-SHA256>` of the exact bytes, compared in constant time. `SignAt` and `VerifyAt` also sign a timestamp and refuse messages outside a time window, so an old message sent again is refused. `TokenEqual` checks a shared token a service sends as it is (a per-webhook secret in a header) in constant time; a token that was never set matches nothing. |
| Client | `internal/integration` | `Client` makes every call an integration sends, on top of the safe client: JSON over HTTPS, a time limit per call (30 seconds, retries included), retries with backoff and jitter that follow `Retry-After` and the usual rate-limit headers, at most 4 calls at once to one host, `Pages` to read a list page by page (a cursor, a page number or a `Link` header, never onto another host) up to 500 items, and errors in plain words that never contain the address's path or query, a header, a secret or the answer's body. |
| Sign-in (OAuth) | `internal/integration/oauthclient` | The OAuth 2 sign-in every code host or tracker uses, built once: see "Adding sign-in" below. |
| Health | `internal/integration` | `Health` keeps how each integration's targets answer: working, slow (over 5 seconds), or unavailable since when and why, e.g. "unavailable since Nov 1, 14:02 UTC (no answer in time)". It is kept in memory for at most 10,000 targets. A target that keeps failing is backed off: from the second failure in a row, the client waits 30 seconds before calling it again, doubling up to 15 minutes. |
| Conformance kit | `internal/integration/integrationtest` | `Run(t, spec, newFake)` plays the outside service and checks any integration: secrets never in errors, logs or answers; private addresses refused; a service that never answers gives up in time; a rate limit, then success; an outage, backed off, then recovery; the `Spec`'s options refuse what they must; and a launcher's setup `Steps` cover its whole setup. Area kits (task sources) add their own checks on top. |
| Agent adapters | `internal/agent`, `internal/agent/agenttest` | One adapter for each coding agent `mergepace work --agent <name>` runs by name (today `claude`, `codex`, `opencode` and `antigravity`, area `agent`): its headless command (the person's own arguments, then `--` and the task as the last argument; an agent that takes the task as an option's value, such as `antigravity` with `-p`, says so with `TaskOptioner` in `internal/agent/agent.go`, and gets the task there instead), and the collector that reads its usage. `agenttest.Run(t, adapter)` is the conformance kit: the `Spec` is sound, the task is always one argument after `--`, the person's arguments pass through unchanged, and every run gets a new collector. An adapter also gives its headless `Defaults` (what runs when the person gives nothing, never a skip-every-permission option), `SetByDefaults` (which of the person's arguments set what the defaults set, so the worker refuses the clash), its `Tier` presets (`light`, `standard`, `strong`) and `SetByTier`, and its `Setup` (check, install and sign-in commands). The person's side is `mergepace work` with `--tiers`, `--light`, `--standard`, `--strong`, `--agent-args` (replaces the defaults) and `--print` (shows what runs): see [the worker](worker.md). Adding an agent is one file in `internal/agent`, its test and a docs page; `cmd/mergepace` names no agent. |
| Registry | `internal/integration` | `Registry[T]` holds one area's integrations by name: register at start-up (a repeated or badly formed name stops the program), list in name order, look up by name. |
| Description | `internal/integration` | `Spec` says what an integration is: its `Name`, `Title`, `Area` (`launcher`, `task_source`, `notifier`, `usage`, `code_host`, `ci`, `agent`, `doc_source`, `identity`, `model`, or a new one), its `Docs` page, the `Options` a person fills in (text, URL, list, choice or number, each with a label, help, default and check), its `Scope` options (what a connection may reach in the service: projects, teams, spaces; typed in like options) the `Secrets` it keeps (pasted by the person, or made by Mergepace and shown once), and its setup `Steps` (see "Setup steps" below). Two optional fields say where repository files are: `HostFolder` (a git host adapter's own folder where a file such as a pull request template also counts, e.g. a hidden folder at the root, written without a leading or trailing `/`) and `InstructionFiles` (the files a launcher kind's agent reads, from the repository root, a trailing `/` for a folder). [Repository files](design/projects/README.md) checks use them: the setup check looks in the root, `docs/` and the `HostFolder`, and tells people to point each instruction file at AGENTS.md. Nothing else names a vendor's folder or file. `Spec.CheckOptions` and `Spec.CheckScope` check what a person gave: a key the `Spec` doesn't declare is refused, each value is checked against its kind and its check, and defaults are filled in. |
| Plan providers | `internal/integration/plans`, `planstest` | On a shared server, sells plans through an adapter kept outside this repository (area `plans`): `plans.Provider` gives the address to start a paid plan for an organization (`Checkout`), the address to manage it (`Portal`) and `Verify`, which turns the provider's signed webhook into "organization X is on plan Y". Events arrive at `/hooks/plans/<name>`; an unverified one changes nothing, and each is saved once, so a replay changes nothing twice. Off unless the server file's `plans.provider` names a registered one. `planstest.Run` is its conformance kit and `planstest.Fake` a fake provider: see [How to sell plans on a shared server](guide/how-to/plan-providers.md). |
| Connections | `internal/integration`, `internal/store`, `internal/web` | Each repository's options, scope and secrets for every integration it connects to (task sources, notifiers and later ones; launchers keep their own table for now), kept once for all of them: see "Options and credentials" below. |

The two launcher kinds already use it: `webhook` (signs each message with
`sign`) and `claude_code_task`. Both call out through `integration.Client`
(on `safehttp`) and pass the conformance kit, keep their
secret sealed with `secret.Sealer` (`SealOrg`, opened with `OpenContext`), register in a `launcher.Registry` (a
`Registry` of launcher kinds) and describe themselves with a `Spec`.
Mergepace's own GitHub webhook check uses `sign.Verify` too.

Secrets sealed before this base existed still open: the key and the sealed
format didn't change.

### Configured hosts

An address the server's operator or an admin configured, such as the git
host's API (`api.github.com`, or a GitHub Enterprise server on a private
network), isn't one a person typed in, so it may be private and may need
the proxy the server already uses. For those, set `ConfiguredHost: true` on
the `safehttp.Client` (the `HTTP` of an `integration.Client`): no address is
checked, and the proxy comes from the environment (`HTTPS_PROXY`,
`NO_PROXY` and the rest, as Go's default HTTP client reads them) instead of
`outbound.proxy`. Everything else stays: `https://` only, no redirects, the
time limit, and errors without the address's path or query; the
`integration.Client` on top keeps its retries, rate-limit waits, `Health`
and secret-free errors. Set it in code only, for a configured host: never
from a setting, a form or a payload. Launcher URLs, webhooks, tracker URLs
and any other address a person types in never use it.

### GitHub is an integration too

GitHub registers a `Spec` (`githubhost.Host{}.Spec()`: name `github`, area
`code_host`, docs `docs/github-app.md`; no options, since the App's ID and
key stay server environment variables) and passes the conformance kit
(`TestConformance` in `internal/codehost/githubhost`). Every call to the
git host records in one `Health`, under the name `github`. "Is GitHub
answering?" is read from there only, through `github.Client.Status()` (and
`RetryIn()`, how long the shared backoff says to wait): the repository
page's "GitHub isn't answering" banner (`hostNotice`) and the merge check's
wait (`runCheck`) follow it instead of each keeping its own
state. GitHub's own calls are not refused while it is backed off (one
failing endpoint must not hold up every other read): the waits are for the
merge check. An outage and the recovery after it are one change each way. In
tests, `github.Client.Call` runs GitHub through the kit.

### Code host webhooks

A code host adapter that adds and checks its own webhooks implements
`codehost.Hooker` and declares `CapWebhooks`; the core finds it with a type
assertion, never by the host's name. `EnsureWebhook(ctx, repoID, hookURL,
secret, replace)` keeps exactly one hook at Mergepace's address: a complete
one is left alone, unless `replace` is true, when it is written again with
the new secret (hosts never show a hook's secret back, so a replaced
connection secret can only reach a hook this way). `CheckEvent(h, body,
secret)` checks an incoming event in constant time with `sign`; a missing,
repeated, wrong or empty secret is refused. Neither logs, returns or puts
the secret in an error. Its test runs `codehosttest.RunHooker(t,
newFixture)`, where the fixture gives the `Hooker`, a repository, the
address and `Deliver` (what the adapter's fake host sends from each hook it
keeps, with that hook's own secret): the kit checks that an event checks
with the hook's secret only, that ensuring again writes nothing, that a
replaced secret reaches the hook, that an unusable secret or address writes
nothing, and that no error holds a secret.

## Calls, retries and health

- **Reads are retried, starts are not.** A `GET` (or a call marked
  `Idempotent`) is tried up to 2 more times after no answer, a 429 or a 5xx,
  waiting as the answer asks. Anything else, such as starting an agent, is
  sent at most once: a launcher reports a 429 as "limited" and waits out the
  `Retry-After` itself. An answer that asks to wait longer than 30 seconds is
  returned at once, for the caller to back off. "Waiting as the answer asks"
  means `Retry-After` (seconds or a date), or, when `X-RateLimit-Remaining`
  (or `RateLimit-Remaining`) is 0, the reset in `X-RateLimit-Reset` (or
  `RateLimit-Reset`), as seconds to wait or a Unix time; zero or negative
  values say nothing usable, and no wait is taken as longer than a day.
- **Health.** Give a `Client` a `Health` to record each call. Callers read
  `Health.Get(name, target)` to fall back and to show the state on pages;
  while a target is backed off, calls to it fail at once with "… is
  unavailable since … ; Mergepace tries it again in …" and nothing is sent.
  Health counts every attempt, not every call: a read that is tried three
  times and fails each time counts as three failures. "No answer in time"
  is recorded only when one attempt's own time limit ran out, not when the
  caller's deadline or the call's time limit did.
  A restart forgets health, which costs one more try at most.
- **A used-up rate limit stops calls until it resets.** A 429, or a 403
  with no calls left (`X-RateLimit-Remaining` or `RateLimit-Remaining` at
  0), a `Retry-After`, or a body that says "rate limit", is an `*Error` with
  `RateLimited` and `Until` (a minute from now when the answer doesn't say).
  The `Client` remembers it per host, in memory, and until then every call
  to that host fails at once with the same error and nothing is sent. It
  logs one line when a limit starts and one when it ends. Pages and agents
  find a limit with `integration.AsLimit(err)` and say it with its
  `LimitText`: "GitHub's API limit for this installation is used up until
  13:00 UTC (in 8 min)." The GitHub client (`internal/github`) does the same
  per installation with its own `RateLimitError`, until it moves onto this
  client (#349).
- **Say who calls.** `integration.WithCaller(ctx, "page")` names the caller
  ("page", "connector", "api", "dispatcher", …) for the rate-limit log and
  the call counts.
- **A reserve for what matters.** The `Client` keeps each host's latest
  rate-limit numbers (`X-RateLimit-*` or `RateLimit-*`). Below a fifth of
  the budget left, calls marked `integration.WithPriority(ctx,
  integration.Background)` (report history, replays, file trees) wait
  for the reset; below 5%, everything but `integration.Urgent` calls waits. Urgent calls are
  merge checks and reads of repository IDs (settings, launchers and access
  keys need those). A call that waits is an `*Error` with `RateLimited`, and
  its `LimitText` says the budget is nearly used up. The GitHub client keeps
  the same reserve per installation. There, the last fifth is also kept from
  one busy repository: one that made more than half of the limit's calls by
  itself waits for the reset, merge checks included, while the account's
  other repositories go on. An account with one active repository never waits
  for this.
- **Lists are capped.** `Pages` stops after 500 items (or `MaxItems`) or 100
  pages and says there was `More`.

## Options and credentials

An integration a repository connects to with options and secrets (a task
source, a notifier …) implements `integration.Connectable`: its `Spec`, and
`Test`, which does one harmless read and says what it read in plain words
("Read 12 tasks from team ABC."), or what failed. It registers at start-up
with `integration.RegisterConnectable` in `cmd/mergepace/kinds.go`. Nothing
else changes: settings, the API and the fields on the pages come from its
`Spec`.

The first one is the [daily digest](digest.md)'s webhook (`digest_webhook`,
area `notifier`, in `internal/digest`): it sends a repository's digest once
a day, signed with `sign`, through `integration.Client`, to the address an
admin gives under **Settings › What reaches you**, on the card
**A daily message to a chat tool**.

Each repository keeps one **connection** per integration it connects to
(the `connections` table, keyed by level so it can move to an organization
or a project later): its options and its scope as its `Spec` checked them,
its audience (who may use it: the repository's admins), and its secrets,
all sealed together with `secret.Sealer` (`SealOrg`: with the
organization's own key on a hosted server) and bound to the connection.
A repository has at most 50, a scope at most 200 entries.

**Secrets are never shown again.** Answers, pages, the event log and the
server's logs say only when and by whom each was set ("Saved by alex, Mon
Nov 16, 14:02 UTC"). A secret Mergepace makes (a signing secret) is answered
once, when it is made. Removing an integration deletes its secrets with it,
and so does deleting the organization's data. They are never in
`.mergepace.yml`.

**Who may change them.** An admin of the repository (asked fresh from the
code host), signed in with GitHub on Mergepace's pages. Access keys, the
server-wide access key and the connector are refused, and so are requests
from other sites. Without sign-in with GitHub, integrations can only be
listed and removed (or their secrets forgotten), not added, changed or
tested. Every change is recorded in the repository's event log, without a
value. When a person deletes their account, the integrations they added
are removed with their secrets, and the event log entries and the
integrations they only changed show "a deleted account" instead of their
login.

The calls, under `/api/v1/repos/{owner}/{name}/integrations` (JSON, from a
signed-in page):

| Call | What it does |
| --- | --- |
| `GET` | Every integration this server has, connected or not, with its saved options and scope and its secrets' state. Each answer carries `may_serve`, `in_use`, `last_used`, `last_used_by`, `revoked_at` and `revoked_by`. |
| `PUT /{integration}` | Connects the repository, or changes its options: `{"options": {...}, "scope": {...}, "may_serve": ["owner/name"]}`. Options and scope are replaced as sent; an option left out gets its default. `"may_serve"` is a list: `["owner/name"]` (this repository) or `[]` (none), never a public repository. Leave `"may_serve"` out to keep what is saved. `"audience"` may be left out or `"admins"`. Adding, or saving after they were removed, makes the secrets Mergepace makes and answers them once, in `"made"`. |
| `DELETE /{integration}` | Removes the connection and its secrets. |
| `PUT /{integration}/secret` | Sets or replaces secrets: `{"secrets": {"token": "..."}}` for the ones a person pastes, `{"make": ["signing"]}` for a new one Mergepace makes (answered once). Secrets not named are kept. |
| `DELETE /{integration}/secret` | "Revoke the secret": forgets all of the connection's secrets and stops the connection at once; its options stay. Who revoked it and when are recorded (`revoked_at`, `revoked_by`). Once the connection has been in use, a new secret needs admin access. |
| `POST /{integration}/test` | One harmless read through the integration: `{"ok": true, "message": "Read 12 tasks from team ABC."}`, or what failed. A secret never shows in the message. Until every secret is set it only says which to set (or to save, for one Mergepace makes). |

**A workspace's connections** (#1015). Some integrations are connected
once for a whole workspace instead: the doc sources that read only through
a connection (`sources.Through`: Confluence and Jira today, `confluence`
and `jira-docs`). The same calls, answers
and checks are under `/api/v1/workspaces/{slug}/integrations`, and list
only those integrations. They are made by someone who may change the
workspace's settings (asked fresh from the code host, as for a change of
them), signed in on the pages; sign-in with GitHub must be on. The
connection is kept at the workspace's level, under the level ID its
settings use, and its secrets are sealed with the workspace's own key.
`"may_serve"` lists the workspace's own repositories (`owner/name`, at most
500, at most 50 added in one call): each new one is checked with the code
host, and a public one, or one that can't be checked, is refused. Changes
go to the server's log, without a value.

`internal/docconnect` reads with it: a page listed in the workspace's house rules, or in those of a repository the
connection may serve, is read
through it (a page anywhere else is refused in plain words), only inside
its scope and through the shared client, which refuses private addresses.
Every serve checks the connection as it is now: removed, its secret
revoked, the repository or the page's space taken out, and nothing read
through it is served, never the old text. A public repository never gets
it.

**Fields on the pages.** The page part `integration-fields`
(`internal/web/templates/integration_fields.html`) shows any integration's
options, scope ("Can reach") and secrets from its `Spec`, filled with what
is saved (`Server.integrationFields`): no integration has its own template.
A screen puts it in its own form and adds the file to its page's templates:
the card **A daily message to a chat tool** does (`internal/web/digest.go`), and
saves, tests and removes through the same handlers as the API, so the
checks are the same.

## Adding sign-in

An adapter whose service signs people in or connects with OAuth 2 (a code
host, a tracker) uses `internal/integration/oauthclient`, never its own
OAuth code. Its `Config` holds the service's sign-in page and token
addresses (`https://`), the app's client ID, its secret as a function that
reads it only for the call that sends it (nil for an app with PKCE alone),
the scopes, Mergepace's return address, `RotatesRefresh` for a service that
replaces the refresh token on every use, and the adapter's own
`integration.Client`, which makes the calls.

- `NewState` and `NewVerifier` make the state and the PKCE verifier (32
  random bytes each); `AuthURL(state, verifier)` is the address to send the
  person to, with the S256 challenge. For an OpenID Connect sign-in,
  `NewNonce` makes a nonce and `AuthURLNonce(state, verifier, nonce)` sends
  it too.
- `Exchange(ctx, code, verifier)` and `Refresh(ctx, refreshToken)` answer a
  `Token` (access, refresh, expiry, and the ID token an OpenID Connect
  service sends, unchecked: check it with `internal/integration/idtoken`). Each is one `POST`, sent once and never
  tried again (a code or a rotating refresh token works once), with a
  10-second limit (`TokenTimeout`).
- For a service that rotates, a refresh answered without a new refresh token
  is an error: the old one must not be used again. It wraps
  `ErrSignInAgain`, as does a refused code or refresh token
  (`invalid_grant`): the caller shows "Connect it again".
- `Identity` (the service's stable ID, login and display name) is what the
  adapter fills from the service's own "who am I" read; `Check` refuses one
  without the stable ID.
- Errors are plain words that say what to do. They never hold a token, the
  code, the verifier, the app's secret or the service's own error text, and
  printing or logging a `Token` shows no token.

Saving the tokens (sealed with `secret.Sealer`) and the lock that keeps a
rotating refresh to one at a time are the caller's: see the hosts design,
"Connecting a host".

Language models that recovery asks to explain stuck work (area `model`,
[design](design/recovery/README.md)) are adapters in `internal/model`: each
has `Ask` and `Test`, registers in `model.Registry`, and passes the model kit
`internal/model/modeltest` on top of the conformance kit. Today:
`anthropic`, `openai` and `groq` (each a thin adapter that gives the shared
`openaicompat` call its own address, and its reply-limit name through
`openaicompat.Flavor`), and `openaicompat` itself for any other
chat-completions API. An adapter may say where it sits in the provider list
(`model.Ranked`); the rest come last. See
[Model connections](guide/reference/model-connections.md).

People signing in with their company (area `identity`) go through one
adapter for every OpenID Connect provider, `internal/identity/oidc`,
registered in `internal/identity`: see [Company sign-in](company-sign-in.md).

An `OptionURL` a person types in checks its value with
`integration.CheckPublicURL` (https, a host, no user name or #part, and a
public address unless the server's operator allows it), the same rule the
calls follow.

## Setup steps

A launcher's `Spec` lists the steps a person follows to connect it, in
`Steps`, so the "Add an agent" screen draws any kind from its `Spec`: a new
kind is a new adapter, not a new screen. Each `integration.Step` has:

| Field | What it is |
| --- | --- |
| `Title`, `Text` | The step's heading and one or two plain sentences on what to do. A title is required. |
| `Status` | A state the page shows on the step, e.g. `StatusConnector` (is the person's connector added). |
| `Copy`, `CopyLabel` | A text Mergepace fills in for the person to copy, named by a key the page resolves: `CopyConnectorAddress` or `CopyPrompt`. The `Spec` never holds the text, and a secret is never offered to copy. |
| `Open` | A link to the vendor's page for the step (`Label` and an `https://` `URL`). |
| `Fills` | The keys of the `Options` and `Secrets` the person pastes or types in this step. |
| `Picks` | Choices every launcher has, picked from a list: `PickRoles`, `PickRunsAs`, `PickTier`. |
| `ShowsOnce` | The key of a secret Mergepace makes (`Made`), shown once when it is made. |
| `Test` | Makes this the step that tests the connection, with what it shows: `Testing`, `Connected`, `Failed` and `NoCallBack`. |

`Spec.Check` refuses a step with no title, a step that fills a key the
`Spec` doesn't declare (or a secret Mergepace makes), a secret or unknown
key offered to copy, an unknown state or choice, a shown-once secret that
Mergepace doesn't make, a link that isn't `https://`, and a test missing one
of its four texts. The conformance kit also checks a launcher's steps cover
its whole setup: every option and pasted secret is filled by a step, every
secret Mergepace makes is shown once, and exactly one step tests it, the
last. A new kind of text to copy, state or choice is added to the base
(`internal/integration/spec.go`) and to the page that resolves it, never
named after a vendor.

The Claude Code kind lists its four steps (the connector, the routine made
with the copied prompt, its Fire URL and token, Save and test), and the
webhook kind its address, the roles it starts, the signing secret shown
once, and the test Mergepace runs by itself. The CI start event has no
steps yet.

## Adding an integration

1. **One file** in the area's package, e.g. `internal/launcher/<name>/<name>.go`
   for a launcher. It implements the area's interface (for a launcher,
   `launcher.Kind`) and has a `Spec()` that describes it (for a launcher,
   with its setup `Steps`). The vendor's name
   appears only in this file and its test.
2. **Use the base, never your own copy.** Outgoing calls go through
   `integration.Client`; secrets are sealed with `secret.Sealer` (`SealOrg` for
   a secret that belongs to an organization, `OpenContext` to open it) and opened only
   for the one call that needs them; signatures use `sign`; sign-in with OAuth uses `oauthclient`. Don't write a new
   HTTP client, secret storage, signature check or OAuth flow. Never log, return or put a
   secret or a response body in an error.
   If its `Spec` has scope options (what it may reach), it also sets
   `Reaches`, which says what each request reaches, and callers wrap their
   calls with `integration.WithGuard` so `Client` checks the scope before
   sending; the conformance kit checks this.
3. **Register it** at start-up in the area's registry (for launchers,
   `launcher.Register` in `cmd/mergepace/kinds.go`; for an integration a
   repository connects to with options and secrets,
   `integration.RegisterConnectable` there).
4. **Its test** checks `Spec().Check()` passes, tests the calls against an
   `httptest` server (never the real service), and runs the conformance kit:
   `integrationtest.Run(t, k.Spec(), newFake)`, where `newFake` points the
   integration at the kit's `Fake` (its `URL`, `Client` and `Secret`) and
   returns one call of it.
5. **One docs page** at the path its `Spec` names (for launchers,
   `docs/launchers/<name>.md`): what it does, how to set it up, and what
   Mergepace sends and stores.

## Add a task source

A task source is where Mergepace reads its tasks from: GitHub issues, its own
list, and the trackers a repository connects (Linear, Jira, ClickUp, GitLab issues). Adding one is the same
four pieces as any integration, with a ready-made kit for the task parts.

1. **One small package** in `internal/route/sources/<name>` (a vendor's
   name may only appear in such a package). It has a `Source`:
   a `Spec` with `Area: integration.AreaTaskSource` and its docs page, the
   form of ref it owns (`Ref`, e.g. `taskhelp.MustPattern("ENG-[0-9]+")`),
   a few example refs, and `New(opts, secrets, client)`, which makes the
   `route.TaskSource` from what the person gave it (`sources.Tracker` builds the
   whole `Source` around a constructor). It registers itself in
   `sources.Default` in an `init`, and the server imports the package for that,
   one line in `cmd/mergepace/kinds.go`. That is all: `sources/connected` then
   offers it to every repository, opens its connection for each read, keeps its
   outages away from the other sources and remembers how the last read went. Register refuses a source whose refs
   another registered source could also own: **one form of ref per source**. Two
   trackers whose refs start with their project's key (`ENG-12`) set `Keyed` and
   may share the form: a ref is the one's that has it among its tasks.
   Most trackers answer "no tasks" for a team or project the key can't see. So
   give the `route.TaskSource` a `Place` (`sources.Placed`) that looks the place
   up and says which ones the key can see: nothing is saved, and no row says
   Connected, until it answers. Name the options asked for after the key in the
   `Source`'s `Place` and `Label`, and give it `Places` when the tracker can list
   them, so a person picks the place instead of typing it. `Page` of the
   secret's spec is the address of the page where the key is made.
   Calls to the tracker go through `integration.Client` (see above), never
   its own HTTP client.
2. **Use the shared helpers** in `internal/route/sources/taskhelp`, never your
   own copy: `ParsePathsChecked` reads the "Paths:" line from a task's text,
   `ValidPath` checks a path, `Priority` maps the tracker's own scale to
   Mergepace's 0 to 3 (3 is urgent), and `Pattern.Owns` is the source's
   `Owns`. Text from the tracker is data: the source reads only the fields
   the tasks design names (a "Paths:" or "After:" line, labels, the
   priority) and never lets a task's text change a rule.
3. **Its test** runs the kit: `sourcetest.Run(t, spec, newFixture)`.
   `newFixture` starts a fake of the tracker and returns the source pointed at
   it, with `Seed` (put these items in the fake and say their refs),
   `Closed` (was this ref ended), and some `Foreign` refs of other sources'
   forms. The kit checks that tasks map to the fields the router reads
   (title, files, priority from 0 to 3, the source's name), that a list longer
   than a page comes back whole, that the source owns only its own form of
   ref, that `Done` ends only refs it owns, and that an item with no "Paths:"
   line is still a task. If the source calls a service, give the fixture
   `Calls` too, and the kit runs the checks every integration passes
   (`integrationtest.Run`: secrets out of errors, no private addresses,
   time limits). `internal/route/sources/sourcetest/sourcetest_test.go` has a
   made-up tracker that passes it: copy it.
4. **One docs page** at the path the `Spec` names, saying how to connect it,
   which fields it reads and what it writes back (nothing unless the
   repository opts in).

## Doc sources

A doc source is where the documents agents may read come from: a web page,
a file in a git repository, Google Docs, Confluence, Notion, Jira or
SharePoint (one page each under `docs/doc-sources/`). The interface and the limits are in `internal/agentrules/sources`:

- `DocSource` has `Spec()` (area `doc_source`), `Check(address)` (plain words
  on a bad address, saying what a good one looks like), `Read(ctx, address)`
  (a `Doc` with `Title`, `Text` and `Version`) and `Changes()` (`event` when
  the service tells Mergepace, `daily` when Mergepace reads it once a day).
  Sources register in `sources.Default`; nothing switches on a source's name.
- Callers use `sources.Fetch`, which checks the address and applies the limits
  every source shares, so no adapter does: 200 KB of text per document (cut
  with a plain "cut at 200 KB" note), 50 documents per folder
  (`sources.CapFolder`), text as Markdown or plain text.
- Calls go through `integration.Client`, like any integration.
- A source that reads only through a workspace's connection implements
  `sources.Through`: `Through(client, open)` is a copy that reads with that
  connection, and `Within(connection, address)` says, with no call, whether
  the address is inside the connection's scope. `internal/docconnect` finds
  the connection, reads with it and checks every serve against it (see "A
  workspace's connections" above), so a new one (Google Docs, Notion,
  SharePoint) needs nothing more. That includes stopping a connection made
  by signing in once the person who signed in has no role left in the
  workspace (`docconnect.Leaver`), a role through a company group counted
  from the groups kept with their account (`store.DB.CodeHostGrants`). To be connected it also has `Test`
  (`integration.Connectable`); then `cmd/mergepace/kinds.go` offers it
  with no line of its own, once its package is imported there. Its name
  differs from any task source's for the same service (`jira-docs`, not
  `jira`), so a workspace's connection for documents and a repository's for
  tasks are never taken for each other.
- A source that can list the pages its connection may read, for a person
  picking them on Knowledge, implements `sources.Lister`:
  `List(ctx, conn, find, most)` gives titles and addresses, in one space,
  page tree or site at a time. Callers use `sources.ListWithin`, which keeps
  only what `Within` allows, and `docconnect.Pages`, which lists only for a
  private repository the connection serves, through the connection's scope
  check. Titles are never saved or logged. Its test runs
  `sourcetest.List(t, sourcetest.ListFixture{...})`: a page outside the scope
  that the service lists anyway must never show. A source whose key can't
  list (Google Docs, which reads only what its chooser picked) doesn't
  implement it, and the picker offers its own chooser instead.
- Its test runs the suite: `sourcetest.Run(t, sourcetest.Fixture{...})`, in
  `internal/agentrules/sources/sourcetest`. It checks that bad addresses are
  refused, the size limit, that the version changes with the text and not
  otherwise, and (through `integrationtest.Run`) that private addresses are
  refused and no secret or answer shows in an error.
  `sourcetest_test.go` has a made-up source that passes it: copy it.

Each source is one file in `internal/agentrules/sources`, or, when it names
a vendor, its own package `internal/agentrules/sources/<kind>` (the
vendor-name check allows vendor names only in adapter packages; see
[the Jira source](doc-sources/jira.md)), its test and one docs page in
`docs/doc-sources/` (see [the web page source](doc-sources/web.md)); link to
this page, don't repeat it. The built-in `web` source reads an
`https://` page through the shared client, with a daily read for changes.
