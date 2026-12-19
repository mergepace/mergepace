# Model connections

A model connection lets Mergepace ask a language model why work is stuck
and which safe action would fix it first. It is used only by recovery
(**When work gets stuck** on Rules), only if your organization picks
**Your own model key** there, and never to merge, approve, or change a rule,
limit or permission.

## What you need

- An API key from your model provider.
- The model's name, as your provider writes it.
- For a chat-completions provider: its API address (`https://…`), the part
  before `/chat/completions`.

## Kinds

| Kind | For | Address |
|---|---|---|
| Chat-completions model | Any provider with a chat-completions API | Required |
| Anthropic | Claude models through Anthropic's API | Filled in for you |

## What Mergepace sends

Only a short case built from Mergepace's own facts: kinds of stuck work,
numbers of pull requests and tasks, how long, how agents' recent starts
ended, and the actions that apply. Never issue or pull request text,
comments, CI logs, code, people's names, email addresses or secrets.

Each question asks for at most a few hundred words back and gives up after
60 seconds. Your key is sent only in a request header to the address you
gave, stored sealed with your organization's own key, and shown only as
"Key ending …abcd".

## When it doesn't work

- **"…answered 401" or "…answered 403"**: the key was refused. Copy it again
  from your provider's page and save it again.
- **"…answered 404"**: check the address and the model's name.
- **"…answered with no text"**: the model name may be wrong, or the provider
  had a problem; try again later.
- Recovery falls back to the rules' own words whenever the model can't be
  reached, so stuck work is still reported.
