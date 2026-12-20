# How to choose what happens when work gets stuck

Mergepace's rules already catch most stuck work and fix what they safely can.
When that didn't help, or something stays stuck for 30 minutes, Mergepace can
look into it once for the whole repository and tell you the cause and the one
button to press. This page is where you choose how.

## Choose what happens

1. Open the organization's **Rules** (or a project's) and find
   **When work gets stuck**. Press **Change**.
2. Pick one:
   - **Tell me** (the default): Mergepace says what is stuck, why, and the
     one button. It does nothing for you.
   - **Fix what's safe, then tell me**: Mergepace does one safe thing from a
     fixed list, then tells you what it did and whether it helped. Before it
     saves, Mergepace shows what gets looser: *Mergepace may hand out tasks
     again, pause a connection, update a branch, run checks again, end a dead
     claim and start one extra fixer without asking you.* Press **Use it** to
     go on, or keep what you have.
   - **Off**: rules only, as before.

It never merges, approves, closes, comments, pushes, or changes a setting, a
rule, a limit or a permission, whatever you pick.

## What you see

When Mergepace tells you, the repository's **Today** shows one item under
**Needs you**:

- the cause in quotes, labelled **Suggested by** the model or agent that
  worked it out (or what Mergepace did, with rules only). It is a
  suggestion, never a fact Mergepace acts on;
- **What Mergepace did**, when it took a safe step;
- one button: the fix (for example **Hand it out again**, or the stuck pull
  request), or **Undo** when Mergepace paused a connection (admins only);
- **Why**: what was stuck, and the answer it got.

The item goes once the stuck things change, and after a day at most.

The repository's admins also get a notification, even in away mode. If your
server has an alert address, it gets one email for each stuck thing, once;
several that come within 10 minutes arrive in one email
([Email](../../email.md#alert-emails)).

## Who works it out

Under the question, **Who works it out** (advanced) chooses what writes the
cause:

- **Rules only**: no model. The message is Mergepace's own words. Always
  there.
- **The hosted model**: shown only when your server has one and your plan has
  checks left this month. It says how many checks a month your plan has.
- **Your own model key**: one for each key you added (below). Mergepace calls
  your provider directly, and your provider bills you.

Only Mergepace's own facts go to a model: numbers, states and how long. Never
titles, comments, code, logs, names of people or secrets.

## Add a model key

1. On **Who works it out**, press **Add a model key**, or open
   `/o/<organization>/model-key`.
2. Choose the provider, type the model's name as your provider writes it and
   paste the key. The provider's own address is folded under **Advanced**;
   change it only if your account uses another one.
3. Press **Test and save**. Mergepace makes one small test call first. If it
   fails, nothing is saved, and the message says what to fix (for a refused
   key: copy it again from your provider's page).

The key is sealed and never shown again. You see only **Key ending …abcd**.
To replace a key, **Remove** it and add the new one. Only the organization's
admins can add or remove keys. Details: [Model connections](../reference/model-connections.md).

## Advanced numbers

- **Recover after**: how long something stays stuck before Mergepace looks
  into it (10 minutes to 24 hours; the default is 30 minutes).
- **Most actions a day**: for each repository (1 to 50; the default is 10).
- **Most checks a month**: for each model key (the default is 300). When it is
  reached, Mergepace uses rules only and tells the admins once.

Each can be set for the organization, a project or a repository below it, and
a level above can lock or limit it, as for any rule.
