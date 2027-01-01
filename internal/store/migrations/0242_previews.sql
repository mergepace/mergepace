-- Previews of a pull request's commit (#1523, internal/deploy, preview.go):
-- a deploy tool's or the code host's report that a deploy of one exact
-- commit is being made, is ready at an https address, or failed. Try the app
-- opens a ready one instead of starting the app itself. Saved with the
-- commit, so a restart or another server copy asks nobody again; a row is
-- forgotten PreviewKeep after it last changed.
CREATE TABLE IF NOT EXISTS previews (
    repo        text        NOT NULL, -- lower-case owner/name
    commit_sha  text        NOT NULL, -- lower-case full commit
    state       text        NOT NULL, -- building, ready or failed
    url         text        NOT NULL DEFAULT '',
    environment text        NOT NULL DEFAULT '',
    source      text        NOT NULL DEFAULT '',
    at          timestamptz NOT NULL,
    updated_at  timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (repo, commit_sha)
);

CREATE INDEX IF NOT EXISTS previews_updated ON previews (repo, updated_at);
