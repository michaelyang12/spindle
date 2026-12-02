-- Vocabulary maintenance. A tag that was used cannot be deleted (judgments
-- keep referencing it), so renaming or dropping one retires it instead:
-- retired_at is set, and replaced_by names the tag a rename moved it to.
-- Lookups follow replaced_by like an alias; a retired tag cannot be added.

ALTER TABLE tag_vocab ADD COLUMN retired_at TEXT;
ALTER TABLE tag_vocab ADD COLUMN replaced_by TEXT REFERENCES tag_vocab (name);

DROP INDEX tag_vocab_energy_rank;
CREATE UNIQUE INDEX tag_vocab_energy_rank ON tag_vocab (rank) WHERE kind = 'energy' AND retired_at IS NULL;

CREATE TRIGGER judgments_live_tag BEFORE INSERT ON judgments
WHEN NEW.op = 'add' AND EXISTS (SELECT 1 FROM tag_vocab WHERE name = NEW.tag AND retired_at IS NOT NULL)
BEGIN
    SELECT RAISE(ABORT, 'tag is retired');
END;

-- INSERT OR REPLACE deletes without firing delete triggers.
CREATE TRIGGER judgments_no_replace BEFORE INSERT ON judgments
WHEN NEW.id IS NOT NULL AND EXISTS (SELECT 1 FROM judgments WHERE id = NEW.id)
BEGIN
    SELECT RAISE(ABORT, 'judgments are append-only');
END;

CREATE TRIGGER tag_alias_not_a_tag_update BEFORE UPDATE OF alias ON tag_alias
WHEN EXISTS (SELECT 1 FROM tag_vocab WHERE name = NEW.alias)
BEGIN
    SELECT RAISE(ABORT, 'alias is already a tag');
END;

CREATE TRIGGER tag_vocab_not_an_alias_update BEFORE UPDATE OF name ON tag_vocab
WHEN EXISTS (SELECT 1 FROM tag_alias WHERE alias = NEW.name)
BEGIN
    SELECT RAISE(ABORT, 'tag is already an alias');
END;

-- Tag names now normalize "-" and "_" to spaces, so this alias is the tag.
DELETE FROM tag_alias WHERE alias = 'hip-hop';

INSERT OR IGNORE INTO tag_alias (alias, tag, created_at)
SELECT v.column1, v.column2, '2026-12-01T00:00:00Z' FROM (VALUES
    ('rap',         'hip hop'),
    ('mellow',      'calm'),
    ('relaxed',     'calm'),
    ('upbeat',      'high'),
    ('energetic',   'high'),
    ('intense',     'peak'),
    ('electronica', 'electronic')
) v
WHERE EXISTS (SELECT 1 FROM tag_vocab WHERE name = v.column2)
  AND NOT EXISTS (SELECT 1 FROM tag_vocab WHERE name = v.column1);
