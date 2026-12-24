-- What a plan includes (#719): company sign-in and the audit log download.
-- Off unless the provider says so, so a plan saved before this has both
-- off.
ALTER TABLE org_plans ADD COLUMN IF NOT EXISTS company_sign_in boolean NOT NULL DEFAULT false;
ALTER TABLE org_plans ADD COLUMN IF NOT EXISTS audit_log boolean NOT NULL DEFAULT false;
