# How to set merge rules for a solo owner

Your agents open pull requests under your account, and GitHub doesn't let
you approve your own. So pick rules that don't wait for your approval.
Every detail is in [Merge rules in detail](../reference/merge-rules-in-detail.md).

The quick way: on **Agents › Connections › A ready-made team**, pick **Small team** (Mergepace
recommends it when nobody else can approve). A reviewer agent then approves
instead of you. Press **Save**, then add the reviewer it lists.

## What the rules ask

- **Tests** come first: failing or missing tests block the merge.
- **Risky files** (sign-in, keys, merge rules, test setup) need an approval.
- **Everything else** follows the answer you pick.

## Pick how careful

On **Merging**, open **How careful**, pick one of three choices and save:

- **Careful** (the default): a reviewer agent reads every change; small
  docs changes merge on their own.
- **Balanced**: changes up to 300 lines and 15 files merge on their own; a
  reviewer agent approves the rest.
- **Fast**: everything merges once tests pass, except risky files.

A looser choice lists its "Looser:" lines first and waits for **Use it**. Since
nobody but you can approve, it also says that a reviewer agent reads risky files
instead of a person; the choices you pick later keep that.

Right when you have a second approver: **Only people approve**, where a
person approves each pull request. It is the fourth choice in **How careful**.
Pick it while nobody else can approve and it warns you first that nothing will
merge: press **Add someone** to give a person access on GitHub, or **Save
anyway**.

## Set for you

The other rows under **Your choices** on **Merging** show what is in force for
your repository, such as **Who merges** and **Risky files**. Open a row to change
it.

## Customize your rules

Need a rule none of the choices has, or other rules for some folders? Open **Folders with their own rule**, press **Change the rules** and edit the
lines one by one.

## When an organization or project sets the rules

A rule says where it comes from. **Set by the workspace** means you can't change
it here; where repositories may only be stricter, you can only tighten it.

## Turn merging off

On **Merging**, open **Who merges** and pick **People** to press merge
yourself. Agents' pull requests then wait under **Needs you** on Today.

Next: [How to add a second agent](add-a-second-agent.md).
