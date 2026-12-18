---
week: 2026-12-14
kind: You can now
---
- **Cap each organization's merges a month on a shared server.** Whoever runs a server many organizations share can set `org_limits.merges_per_month` in the server's file. An organization that merged that many agent pull requests this month gets no new work until the month ends, and Stuck now says so; reviews, fixes and merges of open pull requests go on. Unset, nothing changes. See [the settings file](../reference/settings-file.md#org_limits).
