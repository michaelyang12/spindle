-- Folded names (lower case, no diacritics; see store.Fold) so Last.fm names,
-- which are matched by text, can be joined to Spotify artists and tracks.
-- spindle sets them on every write.
ALTER TABLE artists ADD COLUMN name_key TEXT;
UPDATE artists SET name_key = fold(name);
CREATE INDEX artists_name_key ON artists (name_key);
ALTER TABLE tracks ADD COLUMN name_key TEXT;
UPDATE tracks SET name_key = fold(name);
CREATE INDEX tracks_name_key ON tracks (name_key);

-- Last.fm top tags per artist name. count is Last.fm's weight, 0-100
-- relative to the artist's strongest tag. Personal tags (seen live,
-- favorites) and weak tags are dropped.
CREATE TABLE artist_tags (
    artist_key TEXT NOT NULL,
    tag        TEXT NOT NULL,
    count      INTEGER NOT NULL,
    rank       INTEGER NOT NULL,
    PRIMARY KEY (artist_key, tag)
);
CREATE INDEX artist_tags_tag ON artist_tags (tag);

CREATE TABLE track_tags (
    track_id TEXT NOT NULL REFERENCES tracks (id) ON DELETE CASCADE,
    tag      TEXT NOT NULL,
    count    INTEGER NOT NULL,
    rank     INTEGER NOT NULL,
    PRIMARY KEY (track_id, tag)
);
CREATE INDEX track_tags_tag ON track_tags (tag);

-- Last.fm similar artists (track NULL) or tracks for a seed, best first.
CREATE TABLE similar_cache (
    kind     TEXT NOT NULL CHECK (kind IN ('artist', 'track')),
    seed_key TEXT NOT NULL,
    rank     INTEGER NOT NULL,
    artist   TEXT NOT NULL,
    track    TEXT,
    match    REAL NOT NULL,
    PRIMARY KEY (kind, seed_key, rank)
);

-- When each Last.fm lookup last ran, including ones that found nothing, so
-- cached results know when to refresh.
CREATE TABLE lastfm_fetches (
    method     TEXT NOT NULL,
    key        TEXT NOT NULL,
    fetched_at TEXT NOT NULL,
    status     TEXT NOT NULL CHECK (status IN ('ok', 'not_found')),
    name       TEXT,
    PRIMARY KEY (method, key)
);

CREATE VIEW artist_tag_map AS
SELECT a.id AS artist_id, a.name, t.tag, t.count, t.rank
FROM artists a JOIN artist_tags t ON t.artist_key = a.name_key;
