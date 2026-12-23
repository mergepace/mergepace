---
week: 2026-12-21
kind: You can now
---
- **Stop pull requests waiting for each other over new release notes.** When every pull request adds its own file to one folder, such as a release note, each merge used to make all the others wait and run their tests again. On the Rules tab, under **Merge safety › Slow merging down**, list that folder in **Folders whose new files stand alone**, and new files there no longer make anyone wait. Changed, renamed and removed files there still do, and so does everything else in the pull request. The list is empty until you fill it in, and the page shows what gets looser before it saves. See [Merge rules](../../merge-rules.md#folders-whose-new-files-stand-alone).
