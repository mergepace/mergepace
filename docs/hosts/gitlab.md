# GitLab

Mergepace works with repositories on GitLab: gitlab.com or a server your
company runs. This page says what to type, what works there and what
Mergepace reads and checks.

> GitLab is new here. You can sign in with it, connect a group, hand out
> tasks, have merge requests reviewed and merged by your rules, undo a merge
> and read the Report. On mergepace.com the GitLab sign-in button isn't shown
> yet: sign in with GitHub, then link your GitLab account in **Settings**,
> under **How you sign in**.

## What doesn't work there yet

- Setup can't check a repository on GitLab, so it lists no steps.
- Changes merge one at a time: there are no merge trains.
- Mergepace starts no agent from GitLab CI, and doesn't bring a merge
  request's branch up to date with `main` by itself.
- GitLab's own issues become tasks only with a token, as a tracker
  ([GitLab issues](../tasks/gitlab.md)). Mergepace's own task list works.

## How to connect

1. Whoever runs your Mergepace server adds the GitLab server to the
   server's file, under `hosts:`. For gitlab.com that is one line with
   its address, `https://gitlab.com`. The address must start with
   `https://`. Mergepace only talks to servers listed there.
2. Mergepace calls GitLab with an access token for your group: a
   token Mergepace gets when you connect the group, or a group or project
   access token you paste once. Give it `read_api` to read, and `api` once
   Mergepace should also merge and post its check.
3. Mergepace adds one webhook to each repository, with a secret only it
   knows. You type nothing for the secret.

A group goes to the organization you already run on Mergepace, when you
run exactly one; otherwise connecting it makes an organization named
after the group, with you as its owner. The page says which before you
connect.

Mergepace looks at each repository's webhook once a day and adds it back
if someone removed it. A group with nothing happening for 7 days (no
events from its repositories, no change, and nobody opening the Connect
a group page) is left alone: the next event, or opening that page, starts
the daily look again.

## What Mergepace reads

| On GitLab | In Mergepace |
|---|---|
| project | repository (its number stays the same when you rename or move it) |
| top-level group, or a person's own space | the owner. A repository in `top/sub/app` belongs to `top` |
| merge request (`!12`) | pull request: title, branches, head commit, draft, labels, author |
| files of a merge request | the paths it changes. Over 3000 files, Mergepace lists none and treats the change as touching everything |
| pipelines on a branch | the tests. Newest first. A pipeline waiting for a person (`manual`) or in a state Mergepace doesn't know never counts as passed |
| approvals | who approved. GitLab doesn't say which commit an approval was for, so Mergepace doesn't count it for any one commit |
| comments | a merge request's comments. GitLab's own notes ("added 1 commit") are left out |

Anything Mergepace can't read counts as no access: a project the token
can't see looks the same as one that isn't there.

## Merging

Mergepace merges only the exact commit its decision is about. It tells
GitLab that commit when it merges, so if anyone pushes to the merge
request after Mergepace checked it, GitLab refuses and Mergepace checks
the merge request again. It never sets a merge request to merge later
("auto-merge" or "merge when pipeline succeeds"): it merges now, or not
at all.

Your project's own merge settings apply: its merge method (merge commit,
fast-forward), squashing, and whether the merge request deletes its
source branch.

If GitLab won't merge, Mergepace says why and what to do:

- a draft, a closed merge request, open threads, or approvals or a
  passing pipeline still needed: fix that on GitLab;
- conflicts with the target branch: merge the target branch into it or
  rebase it, and push;
- GitLab didn't let Mergepace merge: the token needs `api` and the right
  to merge into the target branch.

When GitLab's answer doesn't say the merge request merged, Mergepace
never takes it as merged.

## The merge check

Mergepace posts its check as the commit status `mergepace` on the head
commit, one per commit. It is part of the merge request's pipeline. The
connection needs `api` for it.

To have GitLab refuse a merge your rules don't allow, on any plan:

1. Open the project's **Settings → Merge requests**.
2. Under **Merge checks**, tick **Pipelines must succeed**.
3. Press **Save changes**.

Until Mergepace's check passes, the pipeline still runs, so GitLab holds the
merge. Mergepace can't see or change this setting: Merging shows the same
steps under **Enforced on GitLab**. Someone who may push to `main` directly
still can: that is under **Settings → Repository → Protected branches**.

## Security alerts

Mergepace reads the project's vulnerability report. One that was detected or
confirmed, and not dismissed or resolved since, counts as an open alert: then
every change needs a reviewer. GitLab has the report on its Ultimate plan
only. Where Mergepace can't read it, it can't tell whether an alert is open,
so every change needs a reviewer there too.

## History

Mergepace shows what happened in a repository from the time GitLab says the
project was created. Events from before that belong to an older project that
had the same name.

## A starter test run

If a repository's merge requests run no tests, Setup can add a
`.gitlab-ci.yml` with one `tests` job. It runs only on merge requests and
needs no runner tags and no CI/CD variables. It looks at the files in the
repository to pick what to run: `go test ./...` (Go), `npm ci` and
`npm test` (Node), `cargo test` (Rust), `pytest` (Python) or `make test`.
It uses the Node and Python versions in `.nvmrc`, `.node-version` and
`.python-version` when those files exist. If it finds none of these, the
job fails with a line that names the file to edit, so a green check always
means tests ran. Edit the file to run your own command.

## Undoing a merge

Undo this merge works on GitLab. Mergepace makes the branch
`revert-<number>` from the target branch, has GitLab revert the merge (or
squash) commit onto it, and opens a merge request for you to review and
merge. GitLab writes the code, not Mergepace. The token needs `api`. It
can't undo a merge request that isn't merged, or one merged by
fast-forward (no single commit to revert), and says so; if `revert-<number>`
already exists, delete it on GitLab first.

## Roles

Mergepace reads a person's level in the repository from GitLab.
Reporter is a viewer, Developer is a member (write), Maintainer is an
admin.

Who owns the group or person's space a repository belongs to:

- a top-level group: its Owners. A Maintainer of the group is an admin
  of its repositories, not an owner;
- a person's own space (`alice/app`): that person, and nobody else.
  Mergepace finds them by their GitLab account number, not by the name,
  so it needs to see at least one of their own projects. If it can't,
  nobody owns the space in Mergepace.

Guest, Planner, Minimal access, a level Mergepace doesn't know, a
blocked account or a membership that is still waiting all count as no
access.

## The webhook secret

GitLab sends the secret with every webhook in the `X-Gitlab-Token`
header. Mergepace compares it with the secret it set on that repository's
webhook and refuses anything that is missing, repeated or different. If
you add the webhook by hand, paste the secret Mergepace shows you, once,
when it makes it. Never share it: anyone who has it can send events that
look like GitLab's.

If the webhook secret is replaced, Mergepace rewrites each repository's
webhook with the new one the next time it checks that webhook. There is
nothing to do on GitLab, and it never adds a second webhook. A webhook
you added by hand at Mergepace's address gets the new secret too. From
then on, events that carry the old secret are refused.

## Reading history from the command line

`mergepace replay --host gitlab --repo <repository>` reports on the last days of pull requests and CI runs with no server. See [Replay](../replay.md) and the [command line reference](../guide/reference/command-line.md#replay).
