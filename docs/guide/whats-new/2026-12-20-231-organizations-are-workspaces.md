---
week: 2026-12-14
kind: Mergepace now
---
- **Calls organizations made in Mergepace workspaces, and gives their pages new addresses.** A workspace's pages are now at `/w/` and its name (`/w/fabrikam`), its **How much** tab at `/w/fabrikam/team` and its **Linked** tab at `/w/fabrikam/settings`; the page heading says "Workspace: fabrikam". Old links and bookmarks still work: every `/o/` address goes to the same page under `/w/`. Nothing else changes: rules, locks, budgets and who may do what stay as they were. The API is at `/api/v1/workspaces`; `/api/v1/orgs` still answers as before, with a `Deprecation` header, until a later release removes it. See [Organizations and projects](../organizations-and-projects.md) and the [API reference](../reference/agent-tools-and-api.md).
