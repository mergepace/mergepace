-- Proposals of kind kind_files (#1521, docs/design/kinds/README.md, "Which
-- files, in any language"): one of the team's agents proposes which files a
-- kind of work reads, and an admin accepts or skips it.
ALTER TABLE proposals DROP CONSTRAINT IF EXISTS proposals_kind_check;
ALTER TABLE proposals ADD CONSTRAINT proposals_kind_check
    CHECK (kind IN ('setting', 'instructions', 'issue', 'split', 'kind_files'));
