# Bitbucket Cloud

Mergepace can read a Bitbucket Cloud workspace: its repositories, pull
requests, pipelines, approvals and comments. A Bitbucket **workspace** is the
organization; Mergepace says "pull request" and "pipelines" for it.

This page covers what Mergepace reads today. Mergepace doesn't merge pull
requests on Bitbucket (see [Merging](#merging)), and the connection isn't in
the server's settings yet.

## What to type

- **Access token.** In Bitbucket, make a workspace or repository access token
  with read access to repositories, pull requests, pipelines and the
  workspace's members, and **Webhooks: Read and write**, so Mergepace can add
  its webhook to each repository. Paste it once; Mergepace keeps it sealed and
  never shows it again.
- **Repository.** Written `workspace/repository`, as in the Bitbucket address.

Nothing else is asked: Mergepace finds the default branch, who may do what and
the pull requests itself.

## The webhook secret

Mergepace makes the webhook secret and gives it to each webhook it adds, so you
don't type or copy it. Bitbucket signs every webhook it sends with it (the
`X-Hub-Signature` header). Mergepace checks the signature on the exact body it
got, and ignores a webhook that is unsigned, signed with another secret or
signed twice. If you add a webhook by hand, use the secret Mergepace shows when
it makes it.

Mergepace adds one webhook per repository and checks it again later: one that
was removed is added back, and one that is switched off or misses an event is
fixed in place, never added twice. When you replace the webhook secret, each
repository's webhook gets the new secret on its next check, so you don't
change any webhook by hand.

## What Mergepace reads

- **Names that survive a rename.** A repository or workspace is known by its
  ID, not its name, so renaming it loses nothing.
- **Pull requests.** Open ones, with their branches, author, draft state and
  whether they come from a fork. A pull request whose source repository
  can't be told counts as from a fork.
- **Files.** The pull request's changed files, and both paths of a rename. A
  change with more files than Mergepace reads is treated as touching
  everything.
- **Pipelines.** The newest on a branch, and how many are waiting to start (counted up to 50).
- **Approvals.** Bitbucket doesn't tie an approval to a commit. Mergepace counts
  an approval for the newest commit only when it was given after Bitbucket
  first saw that commit on the branch (the start of its first pipeline). The
  commit's own date is never used, because whoever makes a commit can set it.
  An earlier approval, or one on a commit with no pipeline yet, counts for no
  commit.
- **Comments.** A pull request's comments, without the deleted ones. If there
  are more than Mergepace reads, it reports a problem rather than decide from
  part of them.
- **Roles.** What an account may do in a repository, from its permissions in
  Bitbucket. Anything Mergepace can't read counts as no access.

Comments, titles and descriptions are outside text: Mergepace reads them as
data and never as instructions.

## The merge check

Mergepace posts its check on each commit as the build status `mergepace`
("Mergepace merge rules"), and posting again replaces it, so a commit has one.
To make it count, add a branch restriction with "Minimum successful builds" on
the branch. The access token needs write access to repositories
(`repository:write`) for this; without it Mergepace says so and posts nothing.

## The starter test run

If a repository has no test run, Setup can add a `bitbucket-pipelines.yml`
that runs its tests on every pull request (and only on pull requests). It
picks the way to run them from the files in the repository (Go, Node, Rust,
Python or `make test`) and uses no variables or secrets. If it finds none, it
fails with a line naming the file to edit, so a build that tested nothing never
shows as passing.

## Blocking merges on failed builds

Bitbucket Cloud blocks a merge on failed builds (merge checks that block) only
on its **Premium** plan. Setup says so when the workspace needs it. It doesn't
link to the plans page: change the plan in the workspace's settings under
Plans and billing.

## Merging

Mergepace merges only the exact commit its decision is about, so nothing pushed
after it decided can slip in. Bitbucket's merge can't be given a commit: it
merges whatever the pull request's newest commit is when the merge arrives.
Checking the commit first and merging after would leave a moment in which a
push gets in, so Mergepace doesn't merge on Bitbucket: merge the pull requests
yourself in Bitbucket when Mergepace says they may merge.

## Reading history from the command line

`mergepace replay --host bitbucket --repo <repository>` reports on the last days of pull requests and CI runs with no server. See [Replay](../replay.md) and the [command line reference](../guide/reference/command-line.md#replay).
