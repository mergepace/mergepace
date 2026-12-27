# Knowledge made easy (design, 2026-12-27)

Owner request (owner, 2026-12-27): documents, skills, rules and decisions are set in a different way for a repository and for a workspace, and they are hard to use, to start with and to pick files for. "It has to be easy for the users."

> This design adds to the lean pages design ([`lean`](../lean/README.md)), which keeps deciding how pages, rows and panels work. It changes two lines of other designs, named under "What changes in other designs". Must-read documents ([`mustread`](../mustread/README.md)), connected apps ([`docsources`](../docsources/README.md)) and the text agents get ([`prompts`](../prompts/README.md)) hold as they are.

Preview: [preview.html](preview.html). Open it in a browser. Names and numbers in it are made up, and it also shows groups, which are step 2 below.

## Problem

| | A repository | A workspace |
| --- | --- | --- |
| Page | Knowledge | none: two rows on Defaults |
| Add a rule | words, and Mergepace offers a check | an older form, told only |
| Documents and skills | a short form | inside "House rules for everyone", under the rules |
| Decisions | add and list | list only |

- A file is added by typing its address (`acme/handbook:docs/rules.md`). Nothing can be picked.
- A page from another app takes three places: connect the app, tick the repositories, paste the address somewhere else.
- On the first day nothing says what a repository already has.

**It works when** someone who has never seen the page adds a rule, a file or a page, for one repository or for all of them, without typing an address.

**It fails if** a document reaches a repository or a person it wasn't meant for, if a saved value changes because it moved, or if a page waits for the code host.

## The pages

A repository and a workspace have the same Knowledge page: the same box, rows and panels. A workspace with one repository shows only the repository's.

1. **One box: "What should agents know?"** A sentence is a rule or a decision, and the panel asks which. A link is a page. **Browse files and pages** opens the picker.
2. **Already in api** (a repository's page only): up to 3 documents and skills Mergepace found in its files. Documents are ticked. Skills are not, because agents act on them. Nothing is sent before someone presses Add. Not now hides it for good.
3. **The list**, with search: what was added here first, then what comes from the workspace, each saying so.
4. **What an agent gets here**, with the exact text one press away.

The workspace's page has "For everyone", then "Further down": how many each repository added, with search over all of them. "Move it", for the same rule set in many repositories, moves here from Defaults.

## The picker

- **Files:** one repository at a time, starting with this one. Search by name, 8 at a time, with the total. It reads the file lists Mergepace already keeps and updates on a push; it adds no timer. A list not kept yet says "Reading the files of acme/api". A list the code host cut short says so, and an address can always be pasted.
- **A skill** is a folder with a `SKILL.md`. **A folder** can be added whole and counts as one.
- **Pages:** titles from a connected app, only those its connection may read. An app that isn't connected offers Connect in the picker, and you come back to it. Google keeps its own file chooser.
- What agents already get says so ("From acme"), so nothing is added twice.
- Several can be ticked and added in one save, with one Undo.

**Who sees what:** a person is offered a repository only when they can read it. A repository they can't read gets the same answer as one that doesn't exist. Titles are shown only to people who may add a document there, and are never saved or logged.

## Who gets it?

Asked in the same panel, with the answer that fits already picked: only this repository, or everyone in the workspace. Only what the person may change is offered. The panel says how many repositories it reaches, and how many public ones don't get it, because private files never go there. Moving one from a repository to everyone is one save, with one Undo.

## Decisions for a workspace

A decision can hold for a whole workspace. Its repositories' agents get it, marked with where it comes from. The people who may change the workspace's rules may record and strike it. On a public repository only people with write access, and their agents, get it, as for the workspace's rules.

## What is used

- A document or skill says how often it was sent in the last 30 days. "Not used lately" lists those that weren't, once they have been listed for 30 days and tasks ran. A number that isn't known is never shown as 0.
- **"Make this a rule?"** When reviews asked for changes on files of one kind in 3 or more pull requests in 14 days (the Report's rule, unchanged), Today offers it. It opens the add panel with the folder filled in and the reviews linked. **A person types the words.** Review text is outside text: it is never copied into a rule.
- Skills added in one save ask the admins one question. One that brings scripts is always asked on its own.

## Limits

As today: 10 documents and skills, 10 rules and 4,000 characters of rules for each repository and each workspace. They are counted where a thing was added, so adding something for everyone never overfills one repository.

## What changes in other designs

- **`lean`:** Knowledge moves from Defaults to a workspace page of its own. Agents and Merging stay on Defaults.
- **`docsources`, "Never":** the rule against searching stays for agents, and for anything outside what a connection may read. A person who may add a document can look through titles while picking.

## Never

- An agent, a task or a document that starts a search, or adds something by itself.
- A document, or its title, shown to a public repository or to someone who can't read it.
- Text from a review, a page or a file treated as a rule.
- A value that changes because it moved to another page.

## Ways considered

| Way | For | Against |
| --- | --- | --- |
| **The same page for a repository and a workspace, and "Who gets it?" in the panel (picked)** | One thing to learn. You can't start in the wrong place | The most work |
| The same page, without the question | Less work | You must first go to the right place |
| Better forms on today's pages | Fast | The split stays |

## Step 2: groups (not part of this design)

The owner wants groups of repositories to have the same Agents, Knowledge and Merging pages. That brings back a place for settings that was removed on 2026-12-24, so it needs a design of its own, approved first. It has to settle:

- Limits for a group (agents at once, budget) count for its repositories together. Today a workspace's "Agents at once" is what each repository starts with.
- Merge rules are used as a whole set, so a row can't say it comes from somewhere else than the rest.
- Moving a repository to another group changes its rules: who may do it, and the "Looser:" list first.
- A person must see in one glance where a value comes from.

## To check while building

- That the read-only key each app asks for today can list titles in one space, page tree or site. An app whose key can't keeps "Paste its link".
- With real people: 5 who don't know the page add a document and give it to everyone. Good when 4 do it without help.
