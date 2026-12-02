-- Claude's (and your) judgments: a fixed tag vocabulary, aliases for it, and
-- an append-only history of tag additions, removals and notes.

CREATE TABLE tag_vocab (
    name        TEXT PRIMARY KEY CHECK (name <> '' AND name = lower(trim(name))),
    kind        TEXT NOT NULL CHECK (kind IN ('mood', 'energy', 'context', 'genre')),
    -- Orders the energy scale (low 10 < mid 20 < high 30 < peak 40); NULL
    -- for other kinds.
    rank        INTEGER CHECK ((kind = 'energy') = (rank IS NOT NULL)),
    description TEXT,
    created_at  TEXT NOT NULL
);
CREATE UNIQUE INDEX tag_vocab_energy_rank ON tag_vocab (rank) WHERE kind = 'energy';

CREATE TABLE tag_alias (
    alias      TEXT PRIMARY KEY CHECK (alias <> '' AND alias = lower(trim(alias))),
    tag        TEXT NOT NULL REFERENCES tag_vocab (name),
    created_at TEXT NOT NULL
);

CREATE TRIGGER tag_alias_not_a_tag BEFORE INSERT ON tag_alias
WHEN EXISTS (SELECT 1 FROM tag_vocab WHERE name = NEW.alias)
BEGIN
    SELECT RAISE(ABORT, 'alias is already a tag');
END;

CREATE TRIGGER tag_vocab_not_an_alias BEFORE INSERT ON tag_vocab
WHEN EXISTS (SELECT 1 FROM tag_alias WHERE alias = NEW.name)
BEGIN
    SELECT RAISE(ABORT, 'tag is already an alias');
END;

CREATE TABLE judgments (
    id           INTEGER PRIMARY KEY,
    subject_type TEXT NOT NULL CHECK (subject_type IN ('track', 'artist', 'album', 'playlist')),
    subject_id   TEXT NOT NULL,
    op           TEXT NOT NULL CHECK (op IN ('add', 'remove', 'note')),
    tag          TEXT REFERENCES tag_vocab (name),
    note         TEXT,
    reason       TEXT,
    created_at   TEXT NOT NULL,
    CHECK ((op = 'note') = (tag IS NULL)),
    CHECK (op <> 'note' OR (note IS NOT NULL AND note <> ''))
);
CREATE INDEX judgments_subject ON judgments (subject_type, subject_id, id);
CREATE INDEX judgments_tag ON judgments (tag, id);

CREATE TRIGGER judgments_no_update BEFORE UPDATE ON judgments
BEGIN
    SELECT RAISE(ABORT, 'judgments are append-only');
END;

CREATE TRIGGER judgments_no_delete BEFORE DELETE ON judgments
BEGIN
    SELECT RAISE(ABORT, 'judgments are append-only');
END;

-- A tag is current on a subject when its latest add or remove is an add.
CREATE VIEW current_tags AS
SELECT x.subject_type, x.subject_id, x.tag, v.kind, v.rank, x.created_at AS tagged_at, x.reason, x.id AS judgment_id
FROM (
    SELECT j.*, row_number() OVER (PARTITION BY j.subject_type, j.subject_id, j.tag ORDER BY j.id DESC) AS rn
    FROM judgments j
    WHERE j.op IN ('add', 'remove')
) x
JOIN tag_vocab v ON v.name = x.tag
WHERE x.rn = 1 AND x.op = 'add';

-- Proposed seed vocabulary; extend with spindle vocab add and alias.
INSERT INTO tag_vocab (name, kind, rank, description, created_at) VALUES
    ('low',        'energy', 10, 'still, sparse, quiet',                  '2026-12-01T00:00:00Z'),
    ('mid',        'energy', 20, 'steady, moving but relaxed',            '2026-12-01T00:00:00Z'),
    ('high',       'energy', 30, 'driving, upbeat',                       '2026-12-01T00:00:00Z'),
    ('peak',       'energy', 40, 'maximum intensity',                     '2026-12-01T00:00:00Z'),
    ('calm',       'mood',   NULL, 'relaxed, unhurried',                  '2026-12-01T00:00:00Z'),
    ('warm',       'mood',   NULL, 'comforting, soulful',                 '2026-12-01T00:00:00Z'),
    ('melancholy', 'mood',   NULL, 'sad, wistful',                        '2026-12-01T00:00:00Z'),
    ('euphoric',   'mood',   NULL, 'joyful, uplifting',                   '2026-12-01T00:00:00Z'),
    ('dark',       'mood',   NULL, 'brooding, ominous',                   '2026-12-01T00:00:00Z'),
    ('dreamy',     'mood',   NULL, 'hazy, floating',                      '2026-12-01T00:00:00Z'),
    ('playful',    'mood',   NULL, 'light, fun',                          '2026-12-01T00:00:00Z'),
    ('tense',      'mood',   NULL, 'anxious, suspenseful',                '2026-12-01T00:00:00Z'),
    ('romantic',   'mood',   NULL, 'tender, intimate',                    '2026-12-01T00:00:00Z'),
    ('nostalgic',  'mood',   NULL, 'evokes the past',                     '2026-12-01T00:00:00Z'),
    ('focus',      'context', NULL, 'work or study without distraction',  '2026-12-01T00:00:00Z'),
    ('workout',    'context', NULL, 'exercise',                           '2026-12-01T00:00:00Z'),
    ('commute',    'context', NULL, 'travel, walking',                    '2026-12-01T00:00:00Z'),
    ('party',      'context', NULL, 'social, dancing',                    '2026-12-01T00:00:00Z'),
    ('dinner',     'context', NULL, 'cooking, eating with others',        '2026-12-01T00:00:00Z'),
    ('morning',    'context', NULL, 'waking up, slow starts',             '2026-12-01T00:00:00Z'),
    ('late night', 'context', NULL, 'after dark, winding down',           '2026-12-01T00:00:00Z'),
    ('sleep',      'context', NULL, 'falling asleep',                     '2026-12-01T00:00:00Z'),
    ('road trip',  'context', NULL, 'long drives',                        '2026-12-01T00:00:00Z'),
    ('soul',       'genre',  NULL, NULL,                                  '2026-12-01T00:00:00Z'),
    ('funk',       'genre',  NULL, NULL,                                  '2026-12-01T00:00:00Z'),
    ('jazz',       'genre',  NULL, NULL,                                  '2026-12-01T00:00:00Z'),
    ('hip hop',    'genre',  NULL, NULL,                                  '2026-12-01T00:00:00Z'),
    ('r&b',        'genre',  NULL, NULL,                                  '2026-12-01T00:00:00Z'),
    ('electronic', 'genre',  NULL, NULL,                                  '2026-12-01T00:00:00Z'),
    ('ambient',    'genre',  NULL, NULL,                                  '2026-12-01T00:00:00Z'),
    ('house',      'genre',  NULL, NULL,                                  '2026-12-01T00:00:00Z'),
    ('rock',       'genre',  NULL, NULL,                                  '2026-12-01T00:00:00Z'),
    ('indie',      'genre',  NULL, NULL,                                  '2026-12-01T00:00:00Z'),
    ('folk',       'genre',  NULL, NULL,                                  '2026-12-01T00:00:00Z'),
    ('pop',        'genre',  NULL, NULL,                                  '2026-12-01T00:00:00Z'),
    ('classical',  'genre',  NULL, NULL,                                  '2026-12-01T00:00:00Z'),
    ('latin',      'genre',  NULL, NULL,                                  '2026-12-01T00:00:00Z'),
    ('psychedelic','genre',  NULL, NULL,                                  '2026-12-01T00:00:00Z');

INSERT INTO tag_alias (alias, tag, created_at) VALUES
    ('chill',     'calm',       '2026-12-01T00:00:00Z'),
    ('relaxing',  'calm',       '2026-12-01T00:00:00Z'),
    ('sad',       'melancholy', '2026-12-01T00:00:00Z'),
    ('happy',     'euphoric',   '2026-12-01T00:00:00Z'),
    ('study',     'focus',      '2026-12-01T00:00:00Z'),
    ('work',      'focus',      '2026-12-01T00:00:00Z'),
    ('gym',       'workout',    '2026-12-01T00:00:00Z'),
    ('running',   'workout',    '2026-12-01T00:00:00Z'),
    ('night',     'late night', '2026-12-01T00:00:00Z'),
    ('hip-hop',   'hip hop',    '2026-12-01T00:00:00Z'),
    ('hiphop',    'hip hop',    '2026-12-01T00:00:00Z'),
    ('rnb',       'r&b',        '2026-12-01T00:00:00Z'),
    ('medium',    'mid',        '2026-12-01T00:00:00Z');
