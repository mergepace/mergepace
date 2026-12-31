# What a visitor sees: the live page and signing in

Approved by the owner on 25 December 2026. Mockups: `mockups/Live.dc.html`, `mockups/LivePhone.dc.html` and `mockups/SignIn.dc.html`. Their rows are examples. This page decides what someone sees before they have signed in; `docs/design/app/README.md` still decides the shared look, words and parts.

## The live page

**Goal:** someone who has never heard of Mergepace sees agents at work on a real repository in five seconds, and can check it on the code host. No sign-in.

**It would fail** by showing something private, looking staged, or slowing the app down.

### Which repositories

- A list in the server's settings, empty by default: no live page exists until whoever runs the server names a repository.
- The hosted service names one repository, its own. Letting an admin turn it on for their own public repository may come later: the list must not make that harder.
- Only a public repository. One that turns private or is removed answers "not found" at once, the same as one that was never listed. When the code host can't be asked, the page stays for up to an hour after the repository was last confirmed public, and one that was never confirmed isn't shown (owner, 25 December 2026).

### Address and what it shows

`/live/{owner}/{name}`, a server page like the others.

- "On the way to main": the rows of Today's line, each with its title, its place (Building, Tests, Review, Merging) and its words. At most 6, then "N more".
- Main: tests pass, or fail since when; merges in the last 7 days; the last three, each linked to the code host.
- Tasks that haven't started, counted by what they wait for.
- "Follow one change": the last one merged, from opened to merged, in at most 5 steps.
- The week's numbers (in the JSON as `week`; the same as Today's and the Report's for the last 7 days, from `stats.Headline`): the first and last day, changes merged, the share of the week main was green and how often it broke, the share merged the first time, runs wasted out of all runs, and whether some events were lost. The bad ones show too. Counts and shares only. Left out, never shown as 0, with too few finished pull requests or nothing counted yet (owner, 27 December 2026).
- One button, "Run this on your repository", to sign-in. One line saying what the page never shows.

### What it never shows

Account names (an agent is "An agent", a person is "A person"), Needs you, "Mergepace is on it", helper notes, settings, rules, usage, costs (runs wasted out of all runs is the one count shown), access keys, start IDs, connections and machine names. A change that would say "Needs you" says "Waits for a person".

The page is built from its own list of allowed fields, never from Today's data with some taken out, so a field added to Today can't appear here by itself.

Titles are outside text: shown as text, never as markup.

### Honest

- Nothing moving: "Nothing is moving right now", with when the last change merged.
- Tests fail on main: it says so, in red, with since when. Never hidden.
- It always says how old it is. Older than an hour, it says "This page is behind".

### The same facts for a website

`/live/{owner}/{name}.json` answers the same allowed fields, readable from another site. A website that can't read it within a second, or gets facts older than an hour, shows its own example and calls it one.

### Speed and safety

- Drawn only from the cards already saved for Today. A visit never calls the code host and never starts a read.
- One saved answer for everyone, made again at most every 15 seconds.
- A limit on visits from one address.
- Not in search results: `noindex` until the owner says otherwise.

## Signing in, coming from the website

- Two sides: signing in, and "What happens next" with four steps (pick a repository, connect an agent, choose how careful it is, write a first task) and how long it takes. On a phone the steps come under the buttons.
- Where sign-in with another code host is offered but its repositories can't be connected yet, one line under its button says so.
- A plan picked on the website is carried through sign-in: the page names it and says nothing is charged until they confirm it. Only a plan this server offers is named; anything else in the address is ignored. Nobody is put on a plan by signing in.
