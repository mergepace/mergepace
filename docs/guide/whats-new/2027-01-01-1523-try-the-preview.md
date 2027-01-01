---
week: 2026-12-28
kind: You can now
---
- **Let Try the app use your pull request previews.** When your deploy tool makes a preview of a pull request, the **Try the app** reviewer now opens that preview instead of starting the app itself. It uses only a finished deploy of the pull request's exact commit, over `https://`; a preview still being made is waited for, and one that fails or never comes means it starts the app as before. Previews come from GitHub's deployments (tick the GitHub App's **Deployment status** event) or from a signed webhook any deploy tool can call. Mergepace never opens the address itself. See [Previews](../../qa.md#previews).
