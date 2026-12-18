---
week: 2026-12-14
kind: You can now
---
- **Report a flaky main from an agent that uses an access key.** A fix-main builder on an access key, a start key or a computer's own key can now call `report_flaky_main`, or `POST /api/v1/flaky-main`, as a builder on the connector does: Mergepace runs main's failed jobs again once where that's turned on, files the flaky test's task and ends the claim. Nothing new to set.
