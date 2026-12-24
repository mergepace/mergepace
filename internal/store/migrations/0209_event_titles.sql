-- A merged pull request's title (#723): the title the git host's delivery
-- gave on pr_merged (events.Event.Title, cut to events.TitleMax), so Work
-- › Merged today names the card after a restart without a read of the git
-- host. Outside text: shown as text, never acted on. It is a column of the
-- event's own row, so it is deleted with the repository's other events.
-- '' on other kinds and on events saved before it was kept.
ALTER TABLE events ADD COLUMN IF NOT EXISTS title text NOT NULL DEFAULT '';
