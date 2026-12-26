---
week: 2026-12-21
kind: Mergepace now
---
- **Tests a stopped connection every hour.** A connection that shows "Stopped starting" gets a test run 30 minutes after its last start, then every hour until one works. Before, the tests could stop for most of a day, so agents could stay stopped long after your credits came back or an outage ended.
