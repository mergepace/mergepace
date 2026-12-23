# Azure DevOps

Mergepace can read your Azure DevOps Repos: repositories, pull requests, the
files each one changes, pipeline runs, votes and comments, and it can complete
a pull request when your merge rules allow it, and it posts its merge check
on each commit. Nothing is wired into the
server yet, so this page says what to prepare.

## Connect it

1. **Type the address of your organization.** On Azure DevOps Services it is
   `https://dev.azure.com/your-organization`. On Azure DevOps Server it is the
   address of your collection, for example
   `https://devops.example/tfs/DefaultCollection`. It must start with
   `https://` and end with the organization's (or collection's) name. The
   person who runs Mergepace lists it in the server's file; it is never taken
   from a form.
2. **Give Mergepace a token.** Use a personal access token, or a Microsoft
   Entra ID token. It needs to read code, pull requests, builds, and the
   people and permissions of the organization. To complete pull requests it
   also needs to write code (the "Code: Read & write" scope), and its account
   needs Contribute to pull requests in each repository. Completing pull
   requests is the only thing Mergepace writes with it.
3. **Pick the repositories.** Repositories are written
   `organization/project/repository`, for example `acme/Web App/api`.

On Setup, Mergepace asks for nothing more on Azure DevOps: writing a pipeline
file and starting agents in CI show as allowed only where the token's account
has Read and Contribute on the repository, and labels and the status issue
show as not available, because Azure Repos has no issues or labels.

Mergepace keeps the token sealed, sends it only to your organization's
address, and never shows it again or writes it in an error.

## The secret Mergepace checks

When Mergepace adds a service hook, it gives the hook a secret in the HTTP
header `X-Mergepace-Token`. Azure DevOps doesn't sign what it sends, so this
secret is the check: a call without the header, with it twice, or with another
value is refused. Don't copy the secret anywhere else.

Azure DevOps keeps one service hook per kind of event, so a repository has one
for pull requests created, updated, merged, pull request comments and pushes.
Mergepace adds each missing one, fixes one that is turned off or sends only some
events, and never adds a second for the same event and address.

If the secret leaks, replace the webhook secret: on its next check Mergepace
writes the new secret to each of the repository's service hooks at its address
(one you added by hand there too), in place, and calls with the old secret are
refused from then on. You don't need to change anything on Azure DevOps.

## What Mergepace reads

| What | How Mergepace treats it |
| --- | --- |
| Pull requests | Active ones are open. Completed is merged, abandoned is closed. A pull request from a fork, or by an account that isn't a signed-in person (a build service, an app), is marked so. |
| Files | Those of the newest push. A renamed file counts under both names. More than 3,000 files is "too many to list": Mergepace then treats the pull request as touching every file. |
| Pipeline runs | Only "succeeded" is a pass. "Partially succeeded", a canceled or unknown ending is not. |
| Votes | Approved and approved with suggestions approve; waiting for the author and rejected ask for changes. Azure DevOps doesn't keep a commit with a vote, so a vote never counts for one commit. |
| Comments | What people wrote. Azure DevOps's own lines and deleted comments are left out. |

Anything Mergepace can't read counts as no access, never as access.

## How Mergepace completes a pull request

Mergepace completes a pull request only at the exact commit its decision is
about. It tells Azure DevOps that commit, so if anyone pushes to the pull
request after Mergepace decided, Azure DevOps refuses and Mergepace checks the
pull request again.

- Your branch policies and merge type apply, as they do for a person. Mergepace
  never bypasses a policy and never turns on auto-complete.
- If the policies aren't met yet (required reviewers, builds or work items),
  or the pull request has merge conflicts, Mergepace says so and leaves it
  open: meet the policies or resolve the conflicts first.
- Azure DevOps finishes the merge a moment later; Mergepace sees it on its
  next read.

## Approvals after a merge of main

When the repository's approval carry-over switch is on, an approval can carry
over to a newer commit of a pull request, but only when the only thing that
changed is that the base branch was merged into it cleanly. Mergepace reads
the commits between the two, whether what was merged in is already on the base
branch, and the files the pull request itself changes. Azure DevOps gives no
patch text, so Mergepace compares each file by its path, how it changed and
its content. If Azure DevOps cuts a list short, or Mergepace can't read
something, the approval does not carry over and the new commit needs a new
approval.

## The merge check

Mergepace posts its merge check on the commit it decided about as the status
`mergepace/merge-rules` (pending, succeeded or failed). To make it count, add
a branch policy "Require a status to succeed" for `mergepace/merge-rules`. The
token needs the "Code (status)" access, which the "Code: Read & write" scope
covers. If Azure DevOps refuses it, Mergepace says so and tries again on the
next change.

## The starter test run

If a repository has no test run, Setup can add an `azure-pipelines.yml` that
runs its tests on every pull request. It picks the way to run them from the
files in the repository (Go, Node, Rust, Python or `make test`) and uses no
variables or secrets. If it finds none, it fails with a line naming the file
to edit, so a build that tested nothing never shows as passing. Azure Repos
runs the file on a pull request only after a build validation policy points
at it: add one under **Project settings › Repositories › Policies**.

## Undo this merge

Undo this merge works on Azure DevOps. Mergepace asks Azure DevOps to revert
the completed pull request into a new branch, `revert-<number>`, and opens a
pull request from it for a person to review and complete. Azure DevOps writes
the revert, Mergepace writes no code. It needs the same account rights as
completing pull requests, plus Create branch. If the branch already exists, or
the revert conflicts with newer changes, Mergepace says so and makes nothing
more: open the branch or revert it by hand on Azure DevOps.

## Reading history from the command line

`mergepace replay --host azuredevops --repo <repository>` reports on the last days of pull requests and CI runs with no server. See [Replay](../replay.md) and the [command line reference](../guide/reference/command-line.md#replay).
