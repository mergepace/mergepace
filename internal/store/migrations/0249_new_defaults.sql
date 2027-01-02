-- What each repository was told about a setting that became on by
-- default (#1916, defaults design section 3): when the notice line was
-- saved, and the answer a person gave (kept, off, or '' for none yet).
-- One row per repository and setting, so a restart, a second server copy
-- or a setting added later never tells anyone the same thing twice.
CREATE TABLE IF NOT EXISTS new_defaults_told (
    repo        text        NOT NULL,
    setting     text        NOT NULL,
    told_at     timestamptz NOT NULL,
    answer      text        NOT NULL DEFAULT '',
    answered_at timestamptz,
    PRIMARY KEY (repo, setting)
);
