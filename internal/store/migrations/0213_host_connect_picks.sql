-- What a person picked while connecting a group (#836), kept for the ten
-- minutes they are away on the host allowing it: a browser's cookie has no
-- room for thousands of repositories. id is a hash of the state the host
-- sends back, never the state. Taken once, and swept when the next is kept.
CREATE TABLE IF NOT EXISTS host_connect_picks (
    id      text PRIMARY KEY,
    picks   bytea NOT NULL,
    expires timestamptz NOT NULL
);
CREATE INDEX IF NOT EXISTS host_connect_picks_expires ON host_connect_picks (expires);
