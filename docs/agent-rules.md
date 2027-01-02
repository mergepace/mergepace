# Rules for agents

Rules for agents are short notes, each with a title, that every agent working in your repositories gets from Mergepace, whatever tool or vendor it comes from. Builders get them with each task. Reviewers get them when they ask whether a pull request may merge, so they can check the pull request against them.

Use them for the things every change must respect: "Anything external goes through the shared integrations base", "No vendor names outside adapters", "Every change ships with its tests". Keep each rule short. Detailed explanations belong in your repository's docs, and a rule can name the file to read.

## Write them on Knowledge

Open a repository's **Knowledge** page. **House rules** is one list of everything the team wants from every change. Each line says whether agents are **told** it or it is **checked**, and where it comes from ("From the workspace", "From the server"). A line from above has no button here: it says who can change it.

- **What should agents know?** is the one box that adds something. A link or a file's address goes on to **Paste an address**, with the address filled in. A sentence opens a panel that asks which it is: **A rule for every change** goes on with the check that fits, and **A decision we made** goes on to **Decisions**. **Browse files and pages** opens **Documents and skills**. Nothing is saved before the last button. If someone else saved meanwhile, you are asked again and nothing you typed is lost.
- **Already in** your repository offers up to 3 documents and skills found in its files, while agents get fewer than 3: the architecture, contributing and security documents first, then skills. Documents are ticked for you and skills are not, because agents act on them. Nothing is sent before someone presses **Add what is ticked**. **Not now** hides it for good, for everyone on the repository.
- **Add a house rule** (in **Find**, or from the box): write it as you would say it, and tick who reads it. Mergepace offers a ready-made check only when your words ask for what it does, such as "Every change needs a test", "Never commit a secret" or "At most 300 lines in one change". A rule that says no, has an exception ("unless", "except", "if") or only mentions the word gets none: a reviewer reads it instead. To change a rule, open its line, edit it and press **Save**; **Remove** takes it off, and **Undo** puts it back. A change to one rule is refused only if that rule changed meanwhile: you see what it says now, with what you typed still in the boxes. If it was removed meanwhile you are told so, and **Add it again** brings back what you typed. Adding a rule with the same words as one you have (capital letters, extra spaces and a full stop at the end don't count) says "You already have this rule." with a link to it. A rule, document title or decision that looks like it holds a password or key isn't saved, and the text stays in the box; words about secrets ("Never put passwords in code") are fine.
- **Documents and skills** (references, see below): tick documents, folders and skills from your files, and press **Add what is ticked**. Search by any part of a name, and pick another repository of your workspace that you can read. A folder counts as one and gives agents the text files directly in it. A skill asks when agents use it. One agents already get says **Added**, or where it comes from. The list is the one Mergepace keeps of your files, so nothing waits for the code host; when a repository is too big to list whole, it says so. **Paste an address** takes a web page, a page from a connected app, or a file the list doesn't have. Each saved document shows the version pinned and when it was last read well: a read that failed doesn't change that day. Mergepace reads a document you add by its address once before it saves it, and works out from the address whether it is a page or a file. One that is missing, private, moved or longer than 200 KB says so, with **Add anyway**; a page that moved for good also offers **Use the new address**, and Mergepace never follows a move by itself. **Its address** can be changed on the document's own panel: whether agents must read it, who reads it and its name stay as they were, and it is read once more. A document that can't be read later comes first in the list and says why, the page's row counts it, and it shows once under **Needs you** on Today for the repository's admins. Two or more pages read through one connected app are one item there ("Fix Confluence: 7 pages can't be read"), with the shared reason or "They fail for different reasons." and the pages under it (10 at most). A document in a repository (`git`) must be in this repository's workspace and one you can read yourself: Mergepace asks the code host when you save, and refuses one you can't read ("You can't read … yourself, so you can't add it here").
- **A document your workspace's connection can't read yet** (Confluence, Jira, Notion, Google Docs, SharePoint): when you add it, the page says, for example, "Confluence can't read this document yet." Someone who may change the workspace's connection sees what gets looser ("Confluence for this workspace may also read spaces: ENG.") and a button that names it (**Let Mergepace read the space ENG**): one press adds the document and the one space, project, page, document or site it needs, both or neither, and both are recorded. Mergepace works out that entry from the address; nobody types an ID. Anyone else reads "Ask an admin of the workspace." and nothing is saved. Nothing else widens a connection: not an agent, a task, or a document that links to another. The connection's form under **Knowledge › Documents** lists what it may read, by the title of a document on Knowledge where one is known, each with **Remove**.
- **Who gets it?** In a repository that is in a workspace with other repositories, every add panel (a rule, a document, a skill, the picker's ticked files, a decision) asks who gets it: **Only** this repository, picked first, or **Everyone in** the workspace, with how many repositories that reaches and how many of them are public. Public repositories never get a file from a private one, and there only people and agents with write access get the workspace's rules and decisions. Someone who may not change what everyone gets sees one line instead, saying who can. The workspace keeps only rules agents are told: a rule Mergepace should check is added for one repository at a time, and its panel offers both. A page of another app is given to everyone on the workspace's own Knowledge page, where its connection is chosen.
- **Give it to everyone in** the workspace, on the panel of one of the repository's own told rules, documents or skills, moves it in one save: it is added for everyone and removed here. **Undo** moves it back, in one save too; as taking a rule from everyone can let a pull request through elsewhere, it lists what gets looser first. A move of something that changed since the panel was opened is refused, and nothing moves.
- A rule or document can't be longer or more than the limits below; a save over a limit is refused with what to shorten, and nothing is saved. A new document is refused when the workspace's references already hold 10 MB.
- Taking a rule off, or changing the title or text of one, can let a pull request through that was held back before (the rule as it was is no longer sent), so it first lists what gets looser and saves only when you confirm. It asks the same at a workspace. Adding a rule asks nothing.

A workspace's admins can lock rules from its **Defaults** page: under **House
rules for everyone** (once rules are set there) they choose whether repositories
may add their own; see [Set rules for a workspace](guide/how-to/set-rules-for-a-workspace.md#set-rules-for-agents-here).

When the workspace above locked rules, the section says so ("acme locked rules: nothing new can be added here …"). This repository's rules set before the lock show as text, marked "Added before acme locked rules", with only **Remove**.

Only the repository's admins can change them; everyone else sees the rules as text, with nothing to press. On a public repository, someone without write access sees "From workspace acme (not shown)" instead of the workspace's rules, as agents with read access get them. Documents show only to people who can push to the repository (and its admins); anyone else sees how many aren't shown, with no titles, addresses or versions. Never put secrets in rules: every agent reads them.

## Gaps Setup points out

A repository's **Setup** page has two optional warnings about rules. They never count against "Setup is done" and never hold back a task or a merge. They come from what Mergepace has saved, so they cost no extra calls to the code host.

- **Only the starter rules apply here**: no workspace or repository sets rules. **Add rules here** opens **Add a house rule** on this repository's Knowledge page. Admins of the workspace also get **Set rules for the workspace**. The row goes away once any level sets rules.
- **A reference can't be read**: a document your rules point to failed its last read. The row lists each one with the reason and **Fix the reference**, which opens the page of the level that lists it. Agents keep getting the last text that was read, if there is one. The row goes away once every reference reads.

## Where rules come from, and how they add up

Rules are set at each level, and they **add up**. An agent gets all of them, in this order:

1. **The server's rules**: `agent_rules` in the server's `.mergepace.yml`.
2. **The workspace's rules**: set for every repository in the workspace ([Set rules for a workspace](guide/how-to/set-rules-for-a-workspace.md)).
3. **The project's rules**, when the repository is in a project.
4. **The repository's own rules**: saved with the repository's settings. Principles (a rule that is checked) are written on the repository's **Knowledge** page, under **House rules**: see below.

A lower level can only add rules. It can never change, hide or remove a rule from above. If two rules disagree, the higher level wins: server, then workspace, then project, then repository.

**On a public repository**, the workspace's rules go only to people with write access to it, and their agents (through the connector, an access key from the repository's Agents page, or a run's start key). Anyone with read access only, and the server-wide access key (`MERGEPACE_API_TOKEN`), get the server's rules and the repository's own, and a `rules_version` for just those. When Mergepace can't tell whether the repository is public just now, it counts as public. On a private repository everyone who can read it gets them all.

**When some rules can't be read.** If Mergepace can't read the repository's settings, or its workspace's and project's, just then, the answer lists only the server's rules and `rules_note` says which couldn't be read and to ask again before approving or merging. Nothing is left out without saying so, and Mergepace merges nothing in that repository until the rules can be read again.

## Rules for one role

A rule can name the roles it is for: `builder`, `reviewer`, `planner` or `improver`. Leave `roles` out and the rule is for every role, as before. Use it for team text that only one role needs, such as planner steps or house rules for builders, so you keep it here once instead of pasting it into each scheduled task or agent setup.

- A start's `start_info` answer adds the rules for its role to the end of its `role_text`: the server's first, then the repository's. A rule for every role is in every role's text.
- Task and merge answers (`next_task`, `claim_task`, `renew_claim`, `can_merge`, `approve_pr`) carry the rules for every role and those naming `builder` or `reviewer`, each with its `roles`. Rules only for `planner` or `improver` are in those roles' `role_text` only.
- **On the Knowledge page.** Each house rule agents are told says who reads it, in **Add a house rule** and on every rule you can edit: tick the roles it is for, or tick none (or all four) for every role. The list shows who each rule is for. Changing who a rule is for is a change like editing its text, so Mergepace asks you to confirm it first, the same way.
- **One kind of reviewer.** Where [kinds of reviewers](design/kinds/README.md) are on, a rule (or a skill or document, below) can name one kind: `reviewer/<kind>`, such as `reviewer/database` (the kind's name in lower case). Only that kind's reviewer reads it. `reviewer` still means every reviewer, each kind's included, so a rule for `reviewer` reaches them all. Such a reviewer reads the change beside the general one. The merge waits for its approval, unless you picked **advice only** for that kind.
- **One kind of builder.** A skill or document can name `builder/<kind>`, such as `builder/database`, as it can `reviewer/<kind>`. A builder is offered it only on a task given that kind (by its files or labels, see [kinds of builders](design/kinds/builders.md)); a builder on a task of no kind, or of another, is not. `builder` still means every builder on every task. A must-read skill or document for one kind is asked for only on that kind's tasks. A skill or document whose role names a kind that isn't on is refused when saved, and the message lists the kinds that are.
- A role name on a rule that isn't one of the four, or `reviewer/<kind>`, is refused when saved (`builder/<kind>` works only on skills and documents, and is refused on a rule), and stops the server at start for the server's file, with a message listing them. It never means "every role". The limits per rule and per level stay the same.

```yaml
agent_rules:
  - title: Planner steps
    text: Write at most 5 tasks per issue.
    roles: [planner]
  - title: Migrations
    text: Check that the old version still runs beside each migration.
    roles: [reviewer/database]
```

## Rules from improvement proposals

The improver can propose a new text for what one role is told. Each proposal shows to the repository's admins under **Needs you** on the repository's page, with what it changes and why, and two buttons:

- **Apply** sets the text of that role's own rule, titled **For builders** (or **For reviewers**, **For planners**, **For improvers**): a rule for that role alone, added to the repository's rules when there is none, changed when there is one, and taken off when the proposed text is empty. It counts toward the limits above. The next start of that role gets it at the end of its `role_text`. The Saved line has **Undo**, which puts the text from before back.
- **Skip** hides the proposal. The same change isn't proposed again for 30 days.

A proposal for a rule setting works the same way: **Apply** saves it with "Saved: X → Y" and **Undo**, and one that makes a rule looser first lists what gets looser under "Looser:" and saves only when you confirm (**Keep** leaves it as it is). A proposal to file an issue opens it on the code host only when you press **Apply**. People who aren't admins see the proposals without the buttons. Each Apply and Skip is a line in What happened, with who pressed it.

The proposal's title, why and text are what the improver wrote: read them before you apply. Nothing changes until an admin presses Apply.

## Principles: rules that are checked

A principle is a rule with a check. Besides its title and text, it says **how it's checked** and **what happens when it fails**. On a repository's **Knowledge** page, the lines of **House rules** marked **Checked** are the principles in force; open one for how it's checked, what happens when it fails and which level it comes from.

**Write one.** Write it in **What should agents know?** and press **A rule for every change**. Its line then has:

- **Who checks it?** Mergepace, a reviewer, or both. Mergepace looks only at facts (changed files, lines and added text) and never asks an AI. Pick what it looks for from the list: code changed without tests, files changed without a change in the docs paths you name, a file outside the task's Paths changed, more lines or files than a number, a file in (or outside) some paths changed, or a line added that holds some text. In a language whose tests Mergepace doesn't know, a reviewer answers "code changed without tests" instead, and the check says so ([which files count](merge-rules.md#which-files-count-as-code-and-tests)).
- **A number in the words.** For a check with a number of lines or files, saving new words that give one other number ("400 lines" → "50 lines") asks "Mergepace still checks 400 lines. Check 50 too?": **Check 50** changes the check in the same save, **Only change the words** leaves it. When the words hold no number or several, the rule says what is checked ("Checked: 400 lines") and the number can be changed there. A number that lets more through asks first, as every loosening does. The saved line and the history say it: "400 lines → 50 lines".
- **When the check fails**: **Warn** (shown on the merge rules check; the merge goes ahead), **Block merge** (no merge until a newer commit passes) or **Send back** (Block merge, and a builder is sent to fix it). It starts at Warn. When the reviewer checks it, Block merge and Send back start a reviewer agent for each change the rule applies to, whatever your merge rules ask ([more](merge-rules.md#reviewer-answers)). The rule's panel says how many of the last 20 merged pull requests that is, so you know before you turn it on.
- Under **For engineers**: **Looks only in these folders** (every file when none is ticked) and **Never looks in these folders**. Tick them from your repository's top folders; for any other path, open **Other folder** and type it, one per line. Ticking a folder saves the same as typing it (`internal/**` for `internal/`). When Mergepace can't read your folders just then, you type the paths instead.

**Edit or remove.** Press its line to change it; **Remove** takes it off. Every save shows what changed ("Saved: … → …") with **Undo**, and adds a line to **Setup › What changed here**.

**Looser changes ask first.** An edit that could let a pull request through that failed before (a move down from Send back, removing a check, a bigger number, removing a principle that isn't Advise) lists what gets looser under "Looser:" and saves only when you confirm. It also becomes a Needs-you item for the repository's admins.

**From above.** A principle from the server, your workspace shows in the list, read only, marked with where it comes from. On a public repository, the workspace's principles show only to people with write access, as in the API; everyone else sees the server's. Your repository can't edit or remove it, only **make it stricter here**: pick a stricter "when it fails" for this repository. Only stricter choices are offered: a principle already at Block merge offers Send back alone. Picking "As set by …" (the server, workspace or project that set it) again takes your override off, which is looser, so it asks first. The stricter "when it fails" is the one in force for this repository: agents get it with their rules and the merge rules check decides the principle with it.

**Ready-made sets.** While a repository has no house rules, **Knowledge** starts with **Start with ready-made rules**: press **Add** beside a set, and change or remove each rule after. Later they are in **Find**, as **Ready-made sets**. What each set asks of agents, and what happens to a change that doesn't follow it:

| Set | What it asks | What happens |
|---|---|---|
| **Security basics** | Keep passwords and keys out of the code. Changes to risky files wait for a reviewer agent on a strong AI model. | A change that adds a password or a key can't merge. Risky files wait for a reviewer agent on a strong AI model, and a person approves them when none is connected: this turns on the merge rule for risky files if it was off (a stricter change, so no question). The set also adds a rule asking agents to call other services from one place, which nothing checks yet: only you know what a call looks like in your code. To have it checked, open the rule, pick Mergepace under "Who checks it?", pick "A line with the text below is added" and type the text to look for. |
| **Small pull requests** | Change at most 400 lines in 20 files at once, and only the files the task names. | A warning. |
| **Tests with code** | Add a test with every change to code. | The change goes back to the agent. |
| **Docs in step** | Change the docs together with what they describe. | The reviewer warns. No folder or file ending is built in, so it works in any language. |
| **Clean code** | Use clear names, copy nothing, leave no dead code, and write errors that say what to do next. | The reviewer warns. |

Pack principles count toward the level's limits (10 blocks, 4,000 characters). A pack that doesn't fit is refused, with how many there would be and what to remove. A pack already on shows **Added**.

After you add a pack, the Saved line ("Saved: added Security basics (3 principles)") has **Undo**: it takes out, in one step, the principles that pack added. One you changed since stays, and the line says so. Taking principles out is looser, so Undo lists what gets looser and asks first. The merge rule for risky files that Security basics turned on stays on; change it in the merge rules.

**Other settings leave them alone.** Putting a setting back to its default, one
panel at a time, leaves your principles and your stricter overrides as they are. To take one off, use its **Remove** (or pick "As set by …" again), which shows what gets looser first.

Only the repository's admins can change principles; everyone else sees the list read only.

**On a public repository.** Principles set by a workspace show on the merge rules check, and in `can_merge` for anyone with read access only, as a count ("3 principles from workspace fabrikam: 2 pass, 1 fails"), with no titles or reasons. A reviewer whose GitHub account has write access to the repository (through the connector, or an access key made by such a person) gets them in `can_merge`'s `principles` with their `id` and `text`, marked `approve_pr_only`: it answers them only through the `principles` of `approve_pr` or `POST /api/v1/approve`, never in a comment, since everyone can read the pull request's comments. The shared API token never gets them.

## Starter rules

Until you set your own, the server sends five starter rules, shown to agents as "Starter rules from Mergepace":

- **Stay inside the task's Paths**: change only the files you hold. If you need another file, add it with `add_files`; ask on the task only for files it refuses.
- **Never push to main**: work on your own branch and open a pull request; never push to the default branch.
- **Never put secrets in code, logs or messages.**
- **Read before you build**: read the repository's AGENTS.md and the design sections the task names first.
- **Ask when something is unclear**: when the task, AGENTS.md or the design disagree or leave something open, ask on the task instead of guessing.

## Setting the server's rules

In the server's `.mergepace.yml`:

```yaml
agent_rules:
  - title: Anything external goes through the shared base
    text: |
      Every call to another service uses internal/integration.
      Don't add your own HTTP client.
  - title: No vendor names outside adapters
    text: Vendor names appear only inside their adapter's package.
```

Setting `agent_rules` replaces the starter rules. To send no server rules at all, write `agent_rules: []`.

A rule can also be a principle: write its `id` by hand (such as `p1`), and it
is checked and named. See [settings file](guide/reference/settings-file.md#agent_rules).

Limits, so the rules are always sent whole and nothing is ever cut:

- at most 10 rules per level;
- at most 2,000 characters per rule (title and text together), and 120 for a title;
- at most 4,000 characters per level in all.

A file or a save over a limit is refused, with what to shorten. Titles are one line; texts may have line breaks. Never put secrets in rules: every agent reads them.

## References: documents your rules point to

Rules stay short; the detail can live in documents, such as an architecture guide or a handbook. List them as **references**: up to 10 for the server, up to 10 for each workspace (on its **Defaults** page, under **House rules for everyone**, see [set rules for a workspace](guide/how-to/set-rules-for-a-workspace.md#set-rules-for-agents-here)), and up to 10 for each repository. They add up like the rules: a repository gets the server's, then its workspace's, then its own. In the server's `.mergepace.yml`:

```yaml
agent_references:
  - source: web
    address: https://docs.example.com/handbook
    title: Engineering handbook
  - source: git
    address: acme/handbook:docs/architecture.md
    title: Architecture guide
```

- `source` is where the document is: one of the doc sources this server reads, such as [`web`](doc-sources/web.md) (a page on the internet) or [`git`](doc-sources/git.md) (a file or folder in a repository).
- `address` is the document's address there, in the form its doc source's page shows.
- `title` is the name you give it. Mergepace never takes it from the document.

A reference with a source Mergepace doesn't know, an address its source can't use, no title, or the same document twice is refused, saying what to fix. Adding a reference never loosens a rule. Removing one asks first, with a "Looser: references: … no longer sent to agents" line.

**Pinned.** Mergepace reads each reference soon after it's added and **pins** the version it read. A page is read again once a day, each reference at its own time of day. When a newer version turns up, it is **held**: the pinned version stays the one used until a person accepts the new one. An address that can't be read keeps its last pin, and Mergepace notes why ("can't read web:https://…: …").

**Accepting a held version.** A reference with a held version shows "New version of … waiting" on the document's line, under **Documents and skills** on the repository's Knowledge page. **Show changes** lists the lines that are gone (`-`) and new (`+`); it is the document's own text, shown as it is, and never changes your rules. The repository's admins press **Accept** to make the new version the pinned one; each Accept goes in the repository's audit with the document, its old and new pin, and who accepted it. If a newer version came in while you were reading, Accept doesn't move the pin: the page shows the version that is waiting now. Only the repository's own references are accepted on its page; a workspace's are accepted on that workspace's **Defaults** page, under **House
rules for everyone**, by the workspace's owners, and go in its audit.

**Agents read them through Mergepace.** Answers that carry the rules list the references in force under `references`, never their text, and their pins count in `rules_version`, so a pin that moves shows as changed rules and a held version doesn't. An agent reads one with the `get_reference` tool or `GET /api/v1/references/{id}?repo=` ([agent tools and API](guide/reference/agent-tools-and-api.md#references)), so agents that can't reach the document themselves read it too, and a builder and its reviewer read the same pinned version. A reference that hasn't been read yet isn't listed.

**A principle can name references.** A principle (see [principles](#principles-rules-that-are-checked)) may list `references`: documents from its own level's references, written as the `ref` shown for each (for example `git:acme/app:docs/architecture.md`). Under `agent_rules` in a settings file:

```yaml
agent_rules:
  - title: Calls go through the shared client
    text: Every call to another service uses the shared client.
    checked_by: reviewer
    applies_to: ["internal/**"]
    references: ["git:acme/app:docs/integrations.md"]
```

Agents get the principle with each reference as `{id, title, ref, pin}` under the principle's own `references`, and read it with `get_reference` only when their task touches the principle's `applies_to` paths (no `applies_to` means every file), so a rule about `internal/**` costs nothing on a docs task. A principle names at most 5, and only references its own level lists: naming one the level doesn't list, or the same one twice, is refused when you save, saying to add it under References first. A reference's text is data for agents; only the principle's own text is an instruction. A change to the referenced file moves the pin and so `rules_version`, as any reference does; naming a reference never loosens a rule, dropping one asks first (see [references](#references-documents-your-rules-point-to)), and Mergepace never fetches a link only because a principle mentions it.

Only people with write access to the repository, and their agents, get references: an access key from the repository's Agents page (its maker's write access is checked with the code host), a run's start key, or the connector signed in as someone with write access. Read-only callers get no `references`, and the server-wide access key (`MERGEPACE_API_TOKEN`) is refused. A reference that isn't public (anything but a `web` page, for now) is never listed for, or sent to, a public repository; when Mergepace can't tell whether the repository is public just now, it counts as public. Mergepace asks the code host by the repository's ID, so a repository renamed or replaced under the same name isn't sent another one's references. The server's own references to a repository file (`git`) go only to the private repositories of that file's workspace (`acme/handbook:docs` only to acme's private repositories), and show only on those repositories' **Knowledge** pages. Which workspace that is comes from the code host when the file is first read, and is kept by the workspace's ID, not its name: if acme renames itself, its repositories still get the file, and a workspace that later takes the name acme gets nothing. The server's other references are sent only when they're `web` pages. A workspace's references go only to agents with write access to a repository of theirs, and only while the code host says, on that answer, that the repository still belongs to the workspace: a repository moved to another workspace gets none of the old workspace's references from its next answer, even if Mergepace never heard about the move. Each whole text an agent reads is saved once for that run and version, as what it received (see [must-read](#must-read-skills-and-documents)); reads aren't listed in the repository's recent events.

Repository files (`git`) are read through the code host Mergepace is connected to, pinned to a commit, and aren't read on a timer: a push to the branch the reference reads (the one after `@`, or the repository's default branch) has it read at once. When the code host reports that branch protected with required reviews (a ruleset's pull request rule, or classic branch protection, asking for at least one approval), the pin **moves on its own** to the pushed commit, since the repository's own reviews decided the change; Mergepace records each such move with the old and new pin and who pushed it. A push to any other branch, or one whose protection Mergepace can't read just then, is read and **held** for **Accept** like any new version. Reading classic branch protection needs the App's optional Administration permission (see [the GitHub App](github-app.md)); without it, a branch protected only by classic rules always holds a pushed version for **Accept**. A ruleset needs no extra permission. A wiki (`owner/repo.wiki`) isn't read on a push. The first read keeps the repository's ID, so a renamed or moved repository is still read under its new name, and a repository that takes its old name is never read in its place. A repository's `git` reference is read only if, at that first read, the file's repository still belongs to the same workspace: one moved to another workspace before it was first read isn't read, and says "… belongs to another workspace now" under its name, with nothing pinned. Copy the document into a repository of your workspace instead. After that, every read first asks the code host who owns the repository now, by its ID, even if Mergepace never heard about a move. If it moved to another workspace, Mergepace reads nothing from it, keeps no new version, drops any version waiting for **Accept**, and stops sending the reference to agents. Under its name it says "Can't send … : it moved to another workspace", followed by what to do. The same happens at the server level. If Mergepace can't tell who owns it just then (the repository was deleted, Mergepace can no longer see it, or there's no code host connection), it stops sending it the same way and says "Can't send … : Mergepace couldn't check which workspace …". A stopped reference is read again about once a day; once its repository is back with the workspace it was added for, the pinned version is sent again, and any newer version waits for **Accept** as usual. A `git` reference is never sent to a public repository, even when the file's repository is public.

**Kept in the database.** The pinned and held text is saved, so a restart or another copy of the server uses the same pins and reads nothing again. The references of one workspace hold at most 10 MB of text together (and the server's at most 10 MB): past that, a new version isn't kept, the pin stays, and adding a reference is refused: "References at acme already hold 10 MB. Remove one first."

## Skills: how-tos your agents follow

A **skill** teaches an agent one kind of work, such as debugging or reviewing, in the open Agent Skills format: a folder with a `SKILL.md` at its top, and maybe other files. Most agent tools read skills. List one as a reference with `kind: skill`, the folder's `name`, one line saying `when` to use it, and the `roles` it's for (builder, reviewer, planner or improver, or `reviewer/<kind>` or `builder/<kind>` for one kind of work; leave it out for every role):

```yaml
agent_references:
  - source: git
    address: acme/skills:systematic-debugging
    kind: skill
    name: systematic-debugging
    when: Before fixing any bug or failing test
    roles: [builder]
```

A skill is a folder in a repository (`git`), never a page. It counts in the level's 10 references, and it's pinned, held and checked like any other reference. Names are unique among the skills in force: when two levels list a skill of the same name, the higher level's is sent and the other one isn't.

**Add a skill in the app.** Open **Documents and skills** on a repository's
Knowledge page, tick the skill (a folder with a `SKILL.md`), and say when
agents use it. **Paste an address** takes one the list doesn't have, such as
`acme/skills:systematic-debugging`: pick **It is a skill** there. On a
workspace's **Defaults** page it is under **House rules for everyone**: fill in
**Add a skill**, with its name (leave it empty to use the folder's), when agents
use it, who it's for (tick none for every role) and its folder. The folder must
be in your workspace, where you can read it yourself, or in any public
repository. Each skill shows its pin, who it's for and when to use it. A folder with anything beside `SKILL.md` and Markdown shows **Has scripts:** and those files, on the page and on a new version waiting for **Accept**, so you see code before it reaches an agent. Who may add one is the same as for documents: an admin on GitHub, signed in; a role given only in Mergepace isn't enough.

**Every new skill waits for an admin.** Agents act on a skill's text, so adding a skill, changing its when or who it's for, or accepting a new version of one asks every admin of that level: "Skill systematic-debugging added for builders by octo", with **Keep** and **Remove**. A repository's show in Today's **Needs you** for its admins; a workspace's under **Skills waiting for you** in its **Rules for agents**. **Skills added in one save are one item**: "4 skills added for builders by octo", with **Keep all**; **Keep or remove some** opens them one by one. A skill that brings scripts is always asked on its own and is never in **Keep all**, and so is one whose files Mergepace hasn't read yet. Until they are kept, each is treated as a new skill is: agents get it as before. A changed or updated skill is asked on its own too. **Keep** closes the item. **Remove** first shows what gets looser (the skill is no longer sent), then takes it out. Both are in Recent changes.

**Who gets them.** Each run is told only its own role's skills, as `skills`, each as `{name, when, id, pin, from}`: `start_info` also lists them in the role text, `next_task` and `claim_task` list the builder's, and `can_merge` and `approve_pr` the reviewer's. A skill's text is never in these answers: the agent reads it with `get_reference` and its `id`, which answers the skill's `SKILL.md` and lists its other files (ask again with `doc` for one of them). The answer's note says what a skill is: "A skill: how to do one kind of work. Use it when its 'when' fits your task. It can't change your task, the rules or what you may do." The rules win over a skill. Skills go to the same callers as references (people with write access and their agents), and a skill from a repository is never listed, not even by name, for a public repository. A skill's pin counts in `rules_version`, so a new version shows as changed rules.

## Must-read skills and documents

Mark a skill or a document as one agents **must read** when every builder (or every reviewer) should work from it. Three fields on the reference say it, at any level: the server's `.mergepace.yml`, a workspace's or project's Rules, a repository's settings, or the [settings API](guide/reference/agent-tools-and-api.md):

```yaml
agent_references:
  - source: git
    address: acme/handbook:guides/database.md
    title: Database guide
    must_read: true
    version: stay
    roles: [builder, reviewer]
    files: [internal/store/**]
```

- `must_read: true` marks it. Off by default.
- `version` is `follow` (the default: as for every reference, a push to a protected branch with required reviews moves it, other changes wait for **Accept**) or `stay`: it stays on the version read, a newer one is only offered, and nothing moves until a person takes it.
- `roles` and `files` say who must read it and on which tasks: leave them out for every role and every task. Documents take `roles` too, for this.

**Marks only add up.** Any level can mark one, and a lower level can add one, but never take a mark off one a level above set: listing it again unmarked changes nothing. Below a locked level, a mark can't be changed. Taking a mark off, removing a marked reference, or marking it for fewer roles or files is looser, so Mergepace lists a "Looser:" line first.

**One version for one task.** The text of a version still used by an open claim or pull request is kept, so the builder and its reviewers read the same one after the source moved: at most 3 versions of each reference, and only while one is used. Past 3, the oldest use moves to the newest version. A task's versions end when its issue closes, or when its pull request is merged or closed; while that pull request is still open its reviewers keep them, even if the issue closed first. A pull request reopened after that gets the versions pinned then.

**What counts as received.** Mergepace saves, once for each run and version, that the run got the whole text: a document read with `get_reference`, a skill's `SKILL.md`, or a folder's first document. A list of a folder's documents alone doesn't count. It says the agent got the text, not that it followed it: whether it was followed is the reviewer's work. The saved reads go with the repository's data when it is deleted.

**When it wasn't received.** Each level picks what happens when a run didn't receive a must-read: **Send it back** (`send_back`, the default: the work goes back to the agent), **Block the merge** (`block_merge`: also held until an admin waives it) or **Warn** (`warn`: a line, nothing held). Set it as `must_read.not_received` in the server's `.mergepace.yml` or through the settings API. A level set as stricter above lets the levels below move only towards Block the merge. Moving towards Warn is looser, so Mergepace lists a "Looser:" line first.

**On Knowledge.** Open a skill or document and use the switch **Agents must read this**. Off shows nothing more. On shows **Which version?** (**Follow the source**, the default, or **Stay on** the version now pinned) and **Only for tasks that change these files** (empty is every task), and above them how big it is ("About 2,300 tokens each time it is sent") and how many tasks got it in the last 30 days, from the receipts Mergepace saved. On one that stays, a newer version waits: **See what changed** shows it and **Take it** moves to it; nothing moves before. Changing a document from **Stay on** to **Follow the source** says the version can then change by itself. One a level above marked says "Set by …" and has no switch. Each document and skill row also says "Sent with 12 tasks in the last 30 days". A document listed for 30 days and sent to no task is listed together under "Not used lately"; neither is said while no task has run in that time, so a number that isn't known never shows as 0. A workspace's Knowledge page says, for each repository you can see, how many tasks got a document or skill. Turning a mark off, or making it reach fewer roles or tasks, lists a "Looser:" line first.

`start_info`, `next_task` and `claim_task` list the must-read texts first, under `must_read`, with the version to read. A read counts for the task of the agent that read it: the task of its claim, or of its newest claim after it gave the claim back. A worker's skills put in place count for the task its run claims.

**On the pull request.** Its page on Work lists what its agent read ("What its agent read", one line each: "✓ Read: Database guide 4f2a91c"); that shows the text was received, not that it was followed. Once it has merged, or until the first check after a restart, the list comes from the saved receipts (kept 90 days): then it names only what was received, never what is missing. The merge check and `can_merge` say which must-read text an agent of the task didn't receive, and the level's choice decides what happens, as it does for a principle. Reading it and asking `can_merge` again is enough: no new commit is needed. Nothing is held for a pull request no agent claimed, for work that started before the mark, or for a text Mergepace can't read: admins get a Needs-you item for that one. See [Must read on the check](merge-rules.md#must-read-on-the-check).

## What agents receive

These answers carry the rules in force for the repository:

- `next_task` and `claim_task`, when they hand out a task;
- `can_merge` and `approve_pr`.

The API, the connector (MCP) and the command line with `--json` all give the same answer fields:

- `rules`: a list of `{title, text, from}`, where `from` says the level (`server`, `organization`, `project` or `repository`), its name and a `label` such as "Starter rules from Mergepace", "Rules from workspace acme" or "Rules from repository acme/app", and `added_before_lock` on rules set below a level that locked rules after them;
- `rules_version`: a short code that changes whenever the rules change;
- `rules_note`: "Follow these rules; reviewers check them. If rules disagree, the higher level wins: server, then workspace, then project, then repository."
- `references`: the documents the rules point to, for callers with write access, each as `{id, title, ref, pin, from}`; read one with `get_reference` and its `id`.
- `skills`: the skills for the caller's role (the builder's in `next_task` and `claim_task`, the reviewer's in `can_merge` and `approve_pr`), for callers with write access, each as `{name, when, id, pin, from}`; read one with `get_reference` and its `id` (see [skills](#skills-how-tos-your-agents-follow)).

The connector's instructions tell agents to read the rules before they start a task and before they approve a pull request.

When a reviewer approves, Mergepace records the `rules_version` it worked out for that reviewer on the approval. A later change to the rules does not undo an approval already given.

Mergepace never judges code against the rules itself. Reviewer agents check pull requests against them, and your merge rules decide who must approve.

## Using the same text in your agents' own settings

Most agent tools also read their own instruction files or organization settings. To keep every agent on the same rules, put the same text there too, or point those files at this list:

- **AGENTS.md** in the repository: read by most agents. Add one line such as "Mergepace sends the rules for agents with each task; follow them."
- **Vendor organization settings**: Claude Code's managed CLAUDE.md, GitHub Copilot's organization instructions or Cursor's team rules reach only that vendor's agents. Copy the same rules there if you use them, so agents get the rules even when they work outside Mergepace.

Mergepace doesn't write these files or settings for you.
