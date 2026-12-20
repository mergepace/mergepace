# How to set merge rules for a solo owner

Your agents open pull requests under your account, and GitHub doesn't let
you approve your own. So pick rules that don't wait for your approval.
Every detail is in [Merge rules in detail](../reference/merge-rules-in-detail.md).

The quick way: on **Team › Advanced › Who works here**, pick **Small team** (Mergepace
recommends it when nobody else can approve). A reviewer agent then approves
instead of you. Press **Save**, then add the reviewer it lists.

## What the rules ask

- **Tests** come first: failing or missing tests block the merge.
- **Risky files** (sign-in, keys, merge rules, CI) need an approval.
- **Everything else** follows the answer you pick.

## Pick an answer

On **Rules**, press **Change who may merge** and pick one:

- **Only people approve**: a person approves each pull request. Right when
  you have a second approver.
- **A reviewer agent checks** (recommended): small docs changes merge on
  their own; a reviewer agent approves the rest.
- **Agents merge small changes**: up to 300 lines and 15 files merge on
  their own; a reviewer agent approves the rest.
- **Agents merge when tests pass**: everything merges once tests pass,
  except risky files.

A looser answer lists its "Looser:" lines first and waits for **Use it**.

## Set for you

Under **What's on now**, **Set for you** shows what Mergepace worked out
for your repository. Each choice saves when you pick it.

## Customize your rules

Need a rule none of the answers has? Press **Change in Customize** and edit
the lines one by one.

## When an organization or project sets the rules

Each rule says where it comes from. **Locked by** means you can't change
it here; **only stricter** means you can only tighten it.

## Turn merging off

On **Rules › Set for you**, switch off **Mergepace merges** to press merge
yourself. Agents' pull requests then wait under **Needs you** on Today.

Next: [How to add a second agent](add-a-second-agent.md).
