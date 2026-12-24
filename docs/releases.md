# Releases

A release is one version of Mergepace to run yourself: the program for Linux
and macOS, the server's image, and notes on what changed. They are on
[the releases page](https://github.com/mergepace/mergepace/releases). The
hosted app doesn't wait for them.

## Get one

**The server's image** has everything the server needs, and the worker's
builds it hands out:

```sh
docker pull ghcr.io/mergepace/mergepace:latest   # or one version, such as :v0.1.1
```

[Hosting](hosting.md#start-from-a-release) starts it in one command.

**The program** is one file for each machine: `mergepace-linux-amd64`,
`mergepace-linux-arm64`, `mergepace-darwin-amd64` (macOS, Intel) and
`mergepace-darwin-arm64` (macOS, Apple chips). Download yours and
`SHA256SUMS` from the release, then check it and give it its name:

```sh
sha256sum -c --ignore-missing SHA256SUMS         # macOS: shasum -a 256 -c --ignore-missing SHA256SUMS
chmod +x mergepace-linux-amd64
mv mergepace-linux-amd64 mergepace               # an agent looks for this name
./mergepace version
```

A worker doesn't need this: its server gives it the matching build
([Worker](worker.md#install)).

## Update

Read the release's notes first. When they have a line **Upgrade notes**, the
first start changes data in your database: back it up and stop every old
server copy before you start the new version
([Upgrade notes](hosting.md#upgrade-notes)). Then start the new image with the
same settings. Going back afterwards:
[Going back to an older version](hosting.md#going-back-to-an-older-version).

## Make one

For whoever maintains this repository, or a copy of it.

1. Pick a commit of `main` whose tests passed, and the next version:
   `v1.2.3`, always three numbers.
2. Tag it and push the tag:

   ```sh
   git tag -a v1.2.3 -m v1.2.3 <commit>
   git push origin v1.2.3
   ```

The `release` workflow does the rest: it checks that the commit is on `main`
and that all its tests passed, builds the program and the image, and publishes
the release with its notes. The notes list the pull requests merged since the
release before, and name the database migrations that change data. It never
changes a release that exists: to fix one, make the next.

**Once, before the first release:**

- **Ask a person before anything is published.** Anyone who can push can push
  a tag, agents too. In the repository's **Settings › Environments**, make one
  named `release`, and add yourself under **Required reviewers**.

**Once, after the first release:**

- **Let everyone get the image.** GitHub may make a new package private, and
  the workflow then says so. Open the package `mergepace` from the
  repository's page, then **Package settings › Change visibility › Public**.
