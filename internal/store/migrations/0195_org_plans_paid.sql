-- Whether an organization pays for its saved plan (#91): an admin of a
-- paying organization is sent to the provider's portal, never to a second
-- checkout.
ALTER TABLE org_plans ADD COLUMN IF NOT EXISTS paid boolean NOT NULL DEFAULT false;
