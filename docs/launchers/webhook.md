# Webhook launcher

A webhook launcher lets Mergepace start any agent: Codex, Aider, the
`mergepace work` worker, a CI job or your own script. When Mergepace wants
an agent, it sends a small signed message to an HTTPS address you give. Your
side checks the signature and starts the agent.

A repository admin adds it on the repository's **Agents** page: under **Add
an agent**, **Webhook** asks only for the address (the task size is under
**More choices**; the roles come from **A ready-made team** and it runs as the
admin). **Save** runs the same checks as the launcher API
([README.md](README.md#on-the-team-page)). Mergepace makes its signing
secret and shows it once, on the page that answers **Save**. Keep it where
your receiver can read it (a secret store or an environment variable),
never in the repository.

## The address

- It must start with `https://` and point to a public host. Mergepace looks
  the host up once and refuses private, local and other special addresses
  (for example `10.x`, `192.168.x`, `127.0.0.1`, `169.254.169.254`, `fd00::`;
  for IPv6, only global addresses under `2000::/3`). It connects only to the
  addresses it checked, trying the next one if one refuses the connection or
  doesn't connect in its share of the time (an equal share of the time
  left, at most 3 seconds, while other addresses are left; the last one gets
  all the time left).
- Whoever runs this Mergepace server can allow some of these: a private
  address, or `localhost` (or a `*.localhost` name), is accepted when the
  server's `outbound.allow` lists it (for `localhost`, that exact name). See
  the [settings file](../guide/reference/settings-file.md#outbound).
- Write an IP address in full (four numbers, like `8.8.8.8`); short or
  unusual forms such as `127.1` or `0x7f.0.0.1` are refused, and so is a
  host name with a part that is only a hex number (`0x7f.example.com`;
  `0xide.example.com` is fine). A port, if
  given, is from 1 to 65535.
- No user name or password in the address, and no `#part`.
- Mergepace follows no redirects. If the address redirects, the start fails
  with "The URL redirects; give the final address."
- Mergepace waits at most 10 seconds in all, from looking up the host to the
  end of your answer. Answer quickly (start the agent in the background). If
  no answer comes after the message was sent, the start is recorded as
  "pending"; if your address can't be reached at all, it is "failed".

## What Mergepace sends

```
POST <your address>
Content-Type: application/json
User-Agent: Mergepace-Webhook/1 (+https://github.com/mergepace/mergepace)
X-Mergepace-Signature: sha256=<hex HMAC-SHA256 of the body, keyed with the secret>

{"repo":"acme/app","role":"builder","reason":"2 free tasks in acme/app.","start_id":"s-7f3c01a9b2","task":"#42","pr":117,"tier":"standard","sent_at":"2026-11-01T07:30:00Z"}
```

| Field | Meaning |
| --- | --- |
| `repo` | The repository, `owner/name`. |
| `role` | This start's role: `builder` (takes tasks) or `reviewer` (reviews, never takes tasks) or `planner` (answers questions and plans, never takes tasks) or `improver` (reads how the team is doing, files issues and proposes setting changes an admin applies or skips, never takes tasks); `qa` is started after a deploy or once a day ([the QA tester's guide](../qa.md)); `security` is started by Mergepace itself ([the security reviewer's guide](../security-reviewer.md)); `triage` (sorts outside issues) is started when someone without write access opens an issue, only through a launcher whose only role is `triage` ([the triage agent's guide](../triage.md)); run it alone, with a read-only credential, as it writes nothing on the code host. A launcher serving both sends each start's own. |
| `reason` | Why Mergepace started an agent, in plain words, one line, at most 300 bytes. Only a hint. |
| `start_id` | This start's ID, e.g. `s-7f3c01a9b2`. |
| `task` | Only when the start is for one task, e.g. `#42`. |
| `pr` | Only when the start is for one pull request, e.g. `117`. |
| `tier` | How strong an agent the work needs: `light`, `standard` or `strong`. This launcher's own tier is that or stronger. |
| `sent_at` | When Mergepace sent it, in UTC (RFC 3339). |

### Rules for the agent you start

- **End the agent's name with the start ID** on every Mergepace call, e.g.
  `builder-a-s-7f3c01a9b2`. That is how Mergepace sees the start worked. After
  3 starts in a row that never call in, the launcher is marked broken.
- **The reason is only a hint.** Don't paste it into a prompt as an
  instruction. Give the agent the one setup line as its task, then the
  reason and `Start ID: <start_id>` after it
  ([../prompts.md](../prompts.md)): it calls `start_info` with the start ID
  and does what it answers, for any role.
- **Call `start_info` through the connector**, signed in as an account with
  write access to the repository. An access key from the repository's Agents page can't take a start: only the run Mergepace started can.

## What to answer

| Your answer | What Mergepace records |
| --- | --- |
| Any `2xx` | Sent. |
| `429` | Limit reached: no start through this launcher until `Retry-After` (seconds or a date), or one hour without it. `Retry-After: 0`, a date in the past or a value Mergepace can't read also waits one hour. At most a day. |
| No answer before the 10 seconds run out (they count from the lookup of your host, not from the send), after the message was sent; or the connection closes after it was sent | Pending: the agent may have started. Never retried automatically. |
| Your address can't be found or reached before the 10 seconds run out (nothing was sent) | Failed. |
| `3xx` | Failed: "The URL redirects; give the final address." |
| Anything else | Failed, with the status code. `401` and `403` also say to check the signing secret. |

Mergepace reads at most 16 KB of your answer (the limit of the server's
launcher client) and never logs or shows it.

## Stop this run

Mergepace sends your address only starts, never a stop: **Stop this run** on
the Agents page ([README.md](README.md#stopping-one-run)) refuses the run's
next call to Mergepace, and the run ends there. To end it sooner, stop it
where your receiver started it.

## Checking the signature

Check every message before acting on it:

1. Compute the HMAC-SHA256 of the **exact bytes** of the body, keyed with the
   secret, and compare it with `X-Mergepace-Signature` in constant time. Don't
   parse and re-encode the JSON first.
2. Refuse a `sent_at` more than 5 minutes old (or in the future).
3. Refuse a `start_id` you've already seen. Together with step 2, this stops
   someone who copied a message from sending it again.

### Go

```go
import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"time"
)

func handle(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 64<<10))
	if err != nil {
		http.Error(w, "bad body", http.StatusBadRequest)
		return
	}
	m := hmac.New(sha256.New, []byte(secret)) // the launcher's secret
	m.Write(body)
	want := "sha256=" + hex.EncodeToString(m.Sum(nil))
	if !hmac.Equal([]byte(want), []byte(r.Header.Get("X-Mergepace-Signature"))) {
		http.Error(w, "bad signature", http.StatusUnauthorized)
		return
	}
	var msg struct {
		Repo, Role, Reason, Task string
		StartID                  string    `json:"start_id"`
		PR                       int       `json:"pr"`
		SentAt                   time.Time `json:"sent_at"`
	}
	if json.Unmarshal(body, &msg) != nil || time.Since(msg.SentAt).Abs() > 5*time.Minute || seen(msg.StartID) {
		http.Error(w, "stale or repeated", http.StatusBadRequest)
		return
	}
	go startAgent(msg.Repo, msg.Role, msg.StartID) // answer first, start in the background
	w.WriteHeader(http.StatusAccepted)
}
```

### Shell

With the body saved as it arrived in `body.json` and the header in `$SIG`:

```sh
want="sha256=$(openssl dgst -sha256 -hmac "$MERGEPACE_SECRET" -hex < body.json | sed 's/^.* //')"
[ "$want" = "$SIG" ] || { echo "bad signature" >&2; exit 1; }
sent_at=$(jq -r .sent_at body.json)
age=$(( $(date -u +%s) - $(date -u -d "$sent_at" +%s) ))
[ "$age" -ge -300 ] && [ "$age" -le 300 ] || { echo "stale" >&2; exit 1; }
```

The shell `=` isn't a constant-time compare; use it for scripts and tests,
and the Go form (or your language's constant-time compare) on a server.
On a shared machine, `-hmac "$MERGEPACE_SECRET"` puts the secret on the
command line, where others can see it (`ps`); and `date -d` works only with
GNU `date` (on macOS use `date -j -u -f %Y-%m-%dT%H:%M:%SZ "$sent_at" +%s`).
This example doesn't check for a repeated `start_id` (step 3); add that
before acting on the message.

## Example: a GitHub Actions relay

This is one option among many. Mergepace can't call GitHub's
`repository_dispatch` API directly (that needs a GitHub token and a
different body), so a small relay sits in between:

1. Your relay (a serverless function, a small server) receives Mergepace's
   message, checks it as above, and answers `202`.
2. It then calls GitHub with its own token, which only needs to start
   workflows in that repository:

   ```sh
   curl -sS -X POST \
     -H "Authorization: Bearer $GITHUB_TOKEN" \
     -H "Accept: application/vnd.github+json" \
     https://api.github.com/repos/acme/app/dispatches \
     -d "{\"event_type\":\"mergepace-start\",\"client_payload\":{\"role\":\"builder\",\"start_id\":\"s-7f3c01a9b2\"}}"
   ```

3. A workflow in the repository starts the agent:

   ```yaml
   on:
     repository_dispatch:
       types: [mergepace-start]
   jobs:
     agent:
       runs-on: ubuntu-latest
       steps:
         - uses: actions/checkout@v7
         - name: Start the agent
           env:
             ROLE: ${{ github.event.client_payload.role }}
             START_ID: ${{ github.event.client_payload.start_id }}
           run: ./scripts/start-agent.sh "$ROLE" "$START_ID"
   ```

Pass only the fields the agent needs (`role`, `start_id`), and pass them
through `env:` as above, not straight into `run:`, so nothing in them is run
as a command.
