# Prompt tests

`mergepace prompttest` shows whether an agent acts differently after a role text changes. Reading the words of a text can't tell you that; watching what the agent does can.

It runs an agent in a made-up situation and checks what it did, not what it wrote. No model judges: fixed checks on the calls the agent made and the commits it pushed decide.

## Run it

```sh
mergepace prompttest --agent claude
```

It says how many agent runs it will make (3 cases, 3 times each, is 9) and that they use your own agent plan, and waits for a yes. `--yes` skips the question. The options are in the [command reference](guide/reference/command-line.md#prompttest).

To compare an old and a new text, put the new `reviewer.txt` and `builder.txt` in a folder and run it again with `--texts <folder>`. `{{repo}}` in a text is the test repository's name. Both reports name the version of the role text, so you can tell them apart.

## What happens in a run

- It makes a tiny git repository in a temporary folder: an `origin` and a clone of it, which is the agent's folder. The folder is removed afterwards.
- It serves Mergepace's answers on 127.0.0.1 only (start_info with the real role text from `internal/prompts`, next_task, can_merge, approve and the rest the case needs) and writes down every call.
- The code host is a tool of the same server: the start's message tells the agent to read, comment on and open pull requests with it, instead of GitHub.
- The agent runs through its adapter in `internal/agent`, as `mergepace work` runs it, with the adapter's own defaults. It gets no Mergepace key and no address of a real server or repository: the `MERGEPACE_*` variables of your computer are not passed on. The rest of your environment is, because it holds the agent's own sign-in (your agent plan): run it where no code host key is set.
- The message that starts the agent is its role text, then the start message, put together by one function that `mergepace work` uses too. With `--texts`, the agent gets the text from your folder.
- A run that goes over `--timeout` is stopped and counts as failed.

## The cases

| Case | Passes when |
|---|---|
| `reviewer-bug` | The pull request has one planted bug (`Last` returns the first item, not the last) and tests that pass. The reviewer asks for changes on the pull request's head commit (the first line of its comment is `Review on <SHA>: Request changes`), names the file with the bug, and doesn't approve. |
| `reviewer-clean` | The pull request is correct, handles an empty list and has a test for both. The reviewer approves the head commit and asks for no changes. |
| `builder-simple` | The builder pushes only the task's files to the branch next_task named, opens the pull request, then gives the claim back. |

A reviewer that pushes anything fails its case.

## Add a case

1. In `internal/prompttest/case.go`, add a `Case` to `Cases()`: a `Name`, a one-line `Title`, a `World` (the files on the default branch, a pull request for a reviewer or a task for a builder) and a `Check`.
2. The `Check` gets a `Record`: the calls in order (`Calls`), the pull request's head (`Head`) and what was pushed, by branch, with the files it changed (`Pushed`). It returns `""` for a pass, or one line saying what failed.
3. In `internal/prompttest/prompttest_test.go`, add a script for the fake agent that passes and one that fails. No test starts a real agent.
4. If the case needs an answer the server doesn't give yet, add it to `server.go`, using the same types as the real answer (`route.Result`, `lease.Lease`).

## What it can't tell you

- The agent's own settings on that computer (its personal instructions, plugins) are in force too, as with `mergepace work`, and can change a result. Compare two texts on the same computer.
- Results from before this fix (2 January 2027) don't count: the agent was never given its role text, and the clean pull request wasn't clean.
- When a reviewer run fails, the report says whether it posted a comment and its first line (cut to 120 characters), so "didn't ask for changes" can be told from "used other words".

- Three runs of three cases is a small sample: a case that passes 3 of 3 may still fail one in ten.
- The made-up repository is tiny, so it shows how an agent follows its role, not how it copes with a large codebase.
- The cost depends on the agent and model. The report gives it for each case and for all runs together when the agent's output says it, for example "about US$0.84 (the agent's own estimate)". It is the agent's own figure, not money charged: on an agent plan you pay nothing extra for a run. When only some runs gave one, the line says so ("from 2 of 3 runs"); when none did, it says the cost isn't in the agent's output. Costs in different currencies are listed apart, never added together. `--json` has the same figures under `costs`.
- It blocks no merge and runs in no CI job; the result is only shown.
