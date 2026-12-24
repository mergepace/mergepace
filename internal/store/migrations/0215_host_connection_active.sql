-- When each connected group last had something happen (#967): connected or
-- changed, an event from one of its repositories, or a visit to the Connect a
-- group page. A group quiet for days has its webhooks left alone until then.
ALTER TABLE host_connections ADD COLUMN IF NOT EXISTS active_at timestamptz NOT NULL DEFAULT now();
