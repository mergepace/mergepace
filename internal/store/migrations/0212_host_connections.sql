-- The connection of a code host's group (docs/design/hosts, "Connecting a
-- host"), for a host with no app to install: the second authorization a
-- person gave, which Mergepace acts with there, and the repositories picked.
--   * id is the group's ID on the host, a colon and the host's config ID.
--   * pair is its token pair, sealed with the server key. NULL means it has
--     to be connected again (ended_at says since when): the host refused to
--     renew it. Its repositories stay listed, and nothing is read or written.
--   * hook_secret, sealed too, is what each repository's webhook secret is
--     made from.
-- It goes with the link of the group's top-level owner to its organization,
-- so also with the organization, and with the account that connected it.
CREATE TABLE IF NOT EXISTS host_connections (
    id          text PRIMARY KEY,
    host        text NOT NULL,
    group_id    text NOT NULL,
    group_path  text NOT NULL,
    owner_id    text NOT NULL,
    account_id  bigint NOT NULL REFERENCES accounts (id) ON DELETE CASCADE,
    login       text NOT NULL,
    pair        bytea,
    hook_secret bytea NOT NULL,
    made_at     timestamptz NOT NULL,
    ended_at    timestamptz,
    UNIQUE (id, host),
    FOREIGN KEY (host, owner_id) REFERENCES workspace_sources (host, owner_id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS host_connections_owner ON host_connections (host, owner_id);
CREATE INDEX IF NOT EXISTS host_connections_account ON host_connections (account_id);

-- A repository is in one connection at most, by its ID on the host.
CREATE TABLE IF NOT EXISTS host_connection_repos (
    host          text NOT NULL,
    repo_id       text NOT NULL,
    repo_path     text NOT NULL,
    connection_id text NOT NULL,
    PRIMARY KEY (host, repo_id),
    FOREIGN KEY (connection_id, host) REFERENCES host_connections (id, host) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS host_connection_repos_connection ON host_connection_repos (connection_id);
