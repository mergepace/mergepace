# Repository files

Give your agents a file or folder from a repository to read, such as your coding
rules. Add it under **Knowledge › Documents and skills**. Mergepace reads one
file, or the Markdown and text files of one folder, through the code host it is
already connected to, so there is nothing to connect.

## Address

`owner/repo:path`, for example `acme/handbook:docs/rules.md`.

- The path can be a file or a folder: `acme/handbook:docs`.
- Add `@branch` after the path to read another branch than the repository's
  default one: `acme/handbook:docs/rules.md@next`. A path can't contain `@`.
- A wiki is the repository with `.wiki` after its name: `acme/handbook.wiki`
  reads the wiki's pages, and `acme/handbook.wiki:Home.md` one page.
- Give the path without a leading slash, and with no `..`.

Mergepace tells you what is wrong with an address before it reads anything.

## What Mergepace reads

- **A file:** its text. A file that isn't text (a picture, a download) is
  refused.
- **A folder:** the Markdown and text files (`.md`, `.markdown`, `.txt`) that
  are directly in it, not in its subfolders, in name order. At most 50 are
  read; the text says when there were more. Each file starts with its path.
- The text is data for the agent to read. It never changes a rule or a
  permission.
- A document is cut at 200 KB (the text ends with "cut at 200 KB").
- The version is the commit the branch pointed at, so it changes when the
  branch moves.
- The code host tells Mergepace when the branch moves, so nothing is read on
  a timer.

If a file or folder isn't there, the error names the repository, branch and
path to check.

## Who controls the content

The text is controlled where it lives: by the repository's own reviews and
branch rules. Whoever can change that file on that branch changes what the
agent reads, so point it at a branch your team already protects. Mergepace
only reads; it writes nothing to the repository.

**For engineers:** in the API and the settings file this source is `git`. See
[Integrations](../integrations.md#doc-sources) for how these sources are built.
