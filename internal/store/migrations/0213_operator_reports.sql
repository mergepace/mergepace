-- Reports people send with "Report a problem" (docs/design/operator/README.md,
-- "Report a problem", "What is kept"; #860). Each report is its own
-- operator case (source 'report', cause 'report:<case id>', so it never
-- joins another), deleted with it: when the owner's data or the sender's
-- account is deleted, and 180 days after it closed.
--
-- operator_reports: one row per report.
--   case_id          its case
--   person, login    the sender's code host user ID and login
--   owner            the workspace the page was about, in lower case, as
--                    the case's owner ('' for a page of no workspace)
--   route, version   the page's route pattern and the server's version
--   names            the names on the page the sender agreed to send
--   happened, expected  what they wrote: outside text, data only, never in
--                    the server's log
--   sent             when they sent it (counts toward 5 a day)
CREATE TABLE IF NOT EXISTS operator_reports (
    case_id  bigint      PRIMARY KEY REFERENCES operator_cases (id) ON DELETE CASCADE,
    person   bigint      NOT NULL,
    login    text        NOT NULL,
    owner    text        NOT NULL DEFAULT '',
    route    text        NOT NULL DEFAULT '',
    version  text        NOT NULL DEFAULT '',
    names    text[]      NOT NULL DEFAULT '{}',
    happened text        NOT NULL,
    expected text        NOT NULL,
    sent     timestamptz NOT NULL
);
CREATE INDEX IF NOT EXISTS operator_reports_person ON operator_reports (person, case_id DESC);
CREATE INDEX IF NOT EXISTS operator_reports_sent ON operator_reports (person, sent);

-- operator_report_messages: the messages on a report, in order (id):
-- from the sender (from_team false: 20 a day count) or from the team
-- (by_login, who wrote it).
CREATE TABLE IF NOT EXISTS operator_report_messages (
    id        bigserial   PRIMARY KEY,
    case_id   bigint      NOT NULL REFERENCES operator_reports (case_id) ON DELETE CASCADE,
    from_team boolean     NOT NULL,
    by_login  text        NOT NULL,
    body      text        NOT NULL,
    at        timestamptz NOT NULL
);
CREATE INDEX IF NOT EXISTS operator_report_messages_case ON operator_report_messages (case_id, id);
CREATE INDEX IF NOT EXISTS operator_report_messages_sent ON operator_report_messages (case_id, at) WHERE NOT from_team;
CREATE INDEX IF NOT EXISTS operator_report_messages_by ON operator_report_messages (lower(by_login)) WHERE from_team;
