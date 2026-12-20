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

## Who works it out

Under the question, **Who works it out** (advanced) chooses what writes the
cause:

- **Rules only**: no model. The message is Mergepace's own words. Always
  there, and the default on a server with no hosted model.
- **The hosted model**: shown only when your server has one and your plan has
  checks left this month. It says how many checks a month your plan has. On a
  server with a hosted model it is the default, unless you pick another.
- **Your own model key**: one for each key you added (below). Mergepace calls
  your provider directly, and your provider bills you.

When the hosted model has no checks left for your organization (your plan has
none, or this month's are used up), Mergepace uses your own model key if you
added one, counted against that key's own **Most checks a month**. With no
key, or that key's month used up too, it uses rules only. Rules shows the
helper Mergepace would use now next to **Who works it out**, and each message
says which helper wrote it.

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
