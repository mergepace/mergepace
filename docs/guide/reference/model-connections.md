# Model connections

A model connection lets Mergepace ask a language model why work is stuck
and which safe action would fix it first, and make
[suggestions](../how-to/when-work-gets-stuck.md#what-else-the-helper-may-do)
that a person applies. It is used only if your organization picks
**Your own model key** under
[How to choose what happens when work gets stuck](../how-to/when-work-gets-stuck.md),
and never to merge, approve, or change a rule,
limit or permission.

## What you need

- An API key from your model provider.
- The model's name, as your provider writes it.
- For **Other (chat-completions API)** only: its API address (`https://…`),
  the part before `/chat/completions`. Anthropic, OpenAI and Groq have their
  own address filled in.

## Kinds

| Kind | For | Address |
|---|---|---|
| Anthropic | Claude models through Anthropic's API | Filled in for you |
| OpenAI | GPT models through OpenAI's API | Filled in for you |
| Groq | Open models through Groq's API | Filled in for you |
| Other (chat-completions API) | Any other provider or local server with a chat-completions API | Required |

A workspace keeps one key for each kind, so an OpenAI key and a Groq key can
both be saved; pick either under **AI helper**. **Other** sends the reply limit
as `max_tokens`; if a service answers that it only knows
`max_completion_tokens`, Mergepace asks once more with that name. OpenAI always
gets `max_completion_tokens`.

## What Mergepace sends

Only a short case for each question, built from what Mergepace has:

| Question | What is sent |
|---|---|
| Why work is stuck | Kinds of stuck work, numbers of pull requests and tasks, how long, how agents' recent starts ended, and the actions that apply |
| Approver summary | The pull request's number, the paths of the files it changes, lines added and deleted in all, names and results of its checks, the merge rule, a risk level, and how often it was sent back |
| Prompt suggestions | The repository's name, what each role is told, this repository's rules for agents, and counts of how runs and tasks went |
| Token report | Counts of tokens, runs, tasks and pull requests |
| Task files | The task's number and labels, and paths of files in the repository, such as ones that changed together in recent merges |
| Errors | Names from the code for a new kind of error from your app (its type, file, function and version), how often it was seen and how many people it reached, and the same for up to 20 open error tasks. The error's message only where an organization admin chose "The error's text too" (`app_errors.helper_sees`): cleaned of emails, addresses, keys, long numbers, IDs and quoted text, and cut to 500 characters ([how](../../errors.md#what-the-helper-may-see)). Its answer must come within 30 seconds, or the task is made without notes |

Never issue or pull request text, comments, CI logs, code or secrets, and an
error's message only as the Errors row says.
Mergepace adds no people's names or email addresses. If your admins wrote one
in the rules for agents, prompt suggestions send it with those rules.

Each question asks for a short answer and gives up after 60 seconds. Each
key has a monthly limit (300 unless you change it,
[`recovery.checks_a_month`](settings-file.md#recovery)); past it, the
rules' own words are used. Your key is opened only for each question,
only for repositories of the organization that added it (its checks are
counted there too), and sent only in a
request header to the address you gave, stored sealed with your organization's own key, and shown only as
"Key ending …abcd".

## When it doesn't work

- **"…answered 401" or "…answered 403"**: the key was refused. Copy it again
  from your provider's page and save it again.
- **"…answered 404"**: check the address and the model's name.
- **"…answered with no text"**: the model name may be wrong, or the provider
  had a problem; try again later.
- **AI helper shows None, only the rules** although you chose a key: that key
  was removed. Add one again, or pick another helper.
- **The Stuck line has no "Suggested by your model key"**: the model couldn't
  be reached, or its answer didn't fit, so Mergepace told you in its own
  words; stuck work is still reported. If it keeps happening, remove the key
  and add it again: the test call on saving says what is wrong.
