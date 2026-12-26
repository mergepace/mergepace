# CI isn't starting

Mergepace shows "CI isn't starting on pull requests" when checks have been
waiting on several pull requests and none has started. Nothing can merge
until tests run. Check these three, in this order.

## 1. No runner has the job's labels

The run is queued and its jobs ask for a runner label (the `runs-on` line in
the workflow) that no online runner has. This happens after a repository
moves off its old self-hosted runners or renames their labels.

Open a queued run on your code host and read the label it waits for. Then
either start a runner with that label, or change `runs-on` in the workflow to
a label a runner has.

## 2. The pull request is on an older workflow

A pull request runs the workflow file from its own branch. Branches opened
before you changed `runs-on` still ask for the old labels, so their jobs wait
forever. Update each such branch from the default branch (merge or rebase it)
and CI starts with the new workflow. Cancel the stuck runs first.

## 3. Your Actions minutes or spending limit ran out

Your code host stops starting jobs when the plan's minutes or the spending
limit is used up. Open your account's billing page on the code host, raise the
limit or wait for the next period, then re-run the checks.

## A pull request that never got CI

If Mergepace shows "no CI on its latest commit" for one pull request, no
check ever started on it. This usually happens when the workflow that covers
its files reached the default branch just after the branch was pushed, so the
code host never ran it for this pull request.

Update the branch from the default branch (merge it in). CI starts on the new
commit. If it still doesn't start, add a workflow that covers the files the
pull request changes.

## Required checks that never started

If Mergepace shows "required checks that never started" for a pull request,
its other checks finished but the ones the branch requires never reported on
its latest commit, so it can't merge. Mergepace names those checks.

This usually happens when the commit message has words that skip CI, such as
`[skip ci]` or `[ci skip]`: the code host then starts none of the workflows,
while checks from other apps still run. Update the branch from the default
branch, or push a new commit whose message doesn't have those words. The
checks start on the new commit.

## Then tell Mergepace

When CI runs again, press **CI is fixed** under **Needs you** on the
repository's **Today** tab. Mergepace also notices on its own when checks start.

See also [Troubleshooting](troubleshooting.md).
