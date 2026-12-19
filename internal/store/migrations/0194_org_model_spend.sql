-- What each organization's checks with the hosted service's own model cost
-- a calendar month (UTC), in cents, so a plan's included model use (#91)
-- holds across restarts and server copies. Only numbers: never a question
-- or an answer. Months before the last one go as new spend is added.
CREATE TABLE IF NOT EXISTS org_model_spend (
    org   text   NOT NULL,
    month date   NOT NULL,
    cents bigint NOT NULL,
    PRIMARY KEY (org, month)
);
