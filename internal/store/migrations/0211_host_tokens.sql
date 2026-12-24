-- A person's own sign-in with a code host that isn't the main one (#821;
-- docs/design/hosts, "One refresh at a time"): its access and refresh token,
-- sealed with the server key, for as long as the web session it was made in.
-- id is the session's hash, a colon and the host's config ID, so a session
-- has at most one per host. It goes with its session: signing out, signing
-- out everywhere, the sweep of ended sessions and deleting the account.
CREATE TABLE IF NOT EXISTS host_tokens (
    id           text PRIMARY KEY,
    session_hash text NOT NULL REFERENCES sign_in_sessions (id) ON DELETE CASCADE,
    pair         bytea NOT NULL,
    changed      timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS host_tokens_session ON host_tokens (session_hash);
