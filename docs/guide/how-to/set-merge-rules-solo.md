# How to set merge rules for a solo owner

Your agents open pull requests under your account, and GitHub doesn't let
you approve your own. So pick rules that don't wait for your approval.
Every detail is in [Merge rules in detail](../reference/merge-rules-in-detail.md).

The quick way: on **Team › Advanced › Who works here**, pick **Small team** (Mergepace
recommends it when nobody else can approve). A reviewer agent then approves
instead of you. Press **Save**, then add the reviewer it lists.

## What the rules ask

- **Tests** come first: failing or missing tests block the merge.
- **Risky files** (sign-in, keys, merge rules, test setup) need an approval.
- **Everything else** follows the answer you pick.

## Pick how careful

On **Rules**, pick one of three choices. It saves as soon as you pick it:

- **Careful** (the default): a reviewer agent reads every change; small
  docs changes merge on their own.
- **Balanced**: changes up to 300 lines and 15 files merge on their own; a
  reviewer agent approves the rest.
- **Fast**: everything merges once tests pass, except risky files.

The picture under it, **What happens to each change**, shows the gates
each pull request passes before it joins main. A looser choice lists its
"Looser:" lines under the choice first and waits for **Use it**. Since nobody
but you can approve, it also says that a reviewer agent reads risky files
instead of a person; the choices you pick later keep that.

Right when you have a second approver: **Only people approve**, where a
person approves each pull request. Open **Customize › When agents' pull
requests can merge** and press **Change who may merge** to pick it.

## Set for you

Under **Customize**, **Set for you** shows what Mergepace worked out
for your repository. Each choice saves when you pick it.

## Customize your rules

Need a rule none of the choices has, or other rules for some folders? Open
**Customize › Rules for some folders** and edit the lines one by one.

## When an organization or project sets the rules

Each rule says where it comes from. **Locked by** means you can't change
it here; **only stricter** means you can only tighten it.

## Turn merging off

On **Rules › Customize › Set for you**, switch off **Mergepace merges** to press merge
yourself. Agents' pull requests then wait under **Needs you** on Today.

Next: [How to add a second agent](add-a-second-agent.md).
