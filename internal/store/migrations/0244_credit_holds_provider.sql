-- A hold for credits covers one provider's account, not the whole login
-- (#1736; docs/design/resume/README.md, section 5). A hold is now kept for a
-- login and a provider: provider is the short fixed-form name of the
-- provider whose account ran out (from the final usage report, or from the
-- connection's kind when that kind runs one provider's agent only), and
-- connection is a launcher ID when Mergepace can't tell the provider, so
-- only the connection whose run stopped is held. Both are '' on every hold
-- saved before this: such a hold keeps holding every connection of its
-- login until it is freed or runs out, as it did. Both join the primary key.
ALTER TABLE account_holds ADD COLUMN IF NOT EXISTS provider text NOT NULL DEFAULT '';
ALTER TABLE account_holds ADD COLUMN IF NOT EXISTS connection text NOT NULL DEFAULT '';
ALTER TABLE account_holds DROP CONSTRAINT IF EXISTS account_holds_pkey;
ALTER TABLE account_holds ADD CONSTRAINT account_holds_pkey PRIMARY KEY (account, provider, connection);

-- The provider a final usage report with end plan_limit named as the one
-- that refused (usage.Report.Provider): '' when it named none, and on every
-- report saved before this.
ALTER TABLE usage_reports ADD COLUMN IF NOT EXISTS provider text NOT NULL DEFAULT '';
