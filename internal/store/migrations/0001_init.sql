-- Spotify catalog objects. raw holds the JSON object exactly as Spotify sent it.
CREATE TABLE artists (
    id               TEXT PRIMARY KEY,
    name             TEXT NOT NULL,
    genres           TEXT NOT NULL DEFAULT '[]',
    raw              TEXT,
    fetched_at       TEXT,
    lookup_failed_at TEXT
);

CREATE TABLE albums (
    id           TEXT PRIMARY KEY,
    name         TEXT NOT NULL,
    album_type   TEXT,
    release_date TEXT,
    total_tracks INTEGER,
    is_full      INTEGER NOT NULL DEFAULT 0,
    raw          TEXT NOT NULL,
    fetched_at   TEXT NOT NULL
);

CREATE TABLE album_artists (
    album_id  TEXT NOT NULL REFERENCES albums (id) ON DELETE CASCADE,
    position  INTEGER NOT NULL,
    artist_id TEXT NOT NULL REFERENCES artists (id),
    PRIMARY KEY (album_id, position)
);
CREATE INDEX album_artists_artist ON album_artists (artist_id);

CREATE TABLE tracks (
    id           TEXT PRIMARY KEY,
    name         TEXT NOT NULL,
    album_id     TEXT REFERENCES albums (id),
    duration_ms  INTEGER,
    explicit     INTEGER NOT NULL DEFAULT 0,
    isrc         TEXT,
    disc_number  INTEGER,
    track_number INTEGER,
    raw          TEXT NOT NULL,
    fetched_at   TEXT NOT NULL
);
CREATE INDEX tracks_album ON tracks (album_id);
CREATE INDEX tracks_isrc ON tracks (isrc);

CREATE TABLE track_artists (
    track_id  TEXT NOT NULL REFERENCES tracks (id) ON DELETE CASCADE,
    position  INTEGER NOT NULL,
    artist_id TEXT NOT NULL REFERENCES artists (id),
    PRIMARY KEY (track_id, position)
);
CREATE INDEX track_artists_artist ON track_artists (artist_id);

-- The user's library.
CREATE TABLE saved_tracks (
    track_id TEXT PRIMARY KEY REFERENCES tracks (id),
    added_at TEXT NOT NULL
);
CREATE INDEX saved_tracks_added ON saved_tracks (added_at);

CREATE TABLE saved_albums (
    album_id TEXT PRIMARY KEY REFERENCES albums (id),
    added_at TEXT NOT NULL
);

CREATE TABLE followed_artists (
    artist_id     TEXT PRIMARY KEY REFERENCES artists (id),
    first_seen_at TEXT NOT NULL
);

-- Playlists the user owns. Followed playlists are never stored.
CREATE TABLE playlists (
    id                 TEXT PRIMARY KEY,
    name               TEXT NOT NULL,
    description        TEXT NOT NULL DEFAULT '',
    owner_id           TEXT NOT NULL,
    public             INTEGER,
    collaborative      INTEGER NOT NULL DEFAULT 0,
    snapshot_id        TEXT,
    total              INTEGER NOT NULL DEFAULT 0,
    managed            INTEGER NOT NULL DEFAULT 0,
    created_by_spindle INTEGER NOT NULL DEFAULT 0,
    raw                TEXT,
    fetched_at         TEXT,
    removed_at         TEXT
);

-- Every snapshot ever stored, so undo can restore any of them.
CREATE TABLE playlist_snapshots (
    playlist_id TEXT NOT NULL REFERENCES playlists (id),
    snapshot_id TEXT NOT NULL,
    captured_at TEXT NOT NULL,
    source      TEXT NOT NULL DEFAULT 'sync',
    PRIMARY KEY (playlist_id, snapshot_id)
);

CREATE TABLE playlist_items (
    playlist_id TEXT NOT NULL,
    snapshot_id TEXT NOT NULL,
    position    INTEGER NOT NULL,
    uri         TEXT,
    track_id    TEXT REFERENCES tracks (id),
    name        TEXT,
    added_at    TEXT,
    added_by    TEXT,
    is_local    INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (playlist_id, snapshot_id, position),
    FOREIGN KEY (playlist_id, snapshot_id) REFERENCES playlist_snapshots (playlist_id, snapshot_id) ON DELETE CASCADE
);
CREATE INDEX playlist_items_track ON playlist_items (track_id);

CREATE TABLE sync_state (
    key        TEXT PRIMARY KEY,
    value      TEXT NOT NULL,
    updated_at TEXT NOT NULL
);

CREATE VIEW playlist_current AS
SELECT pi.playlist_id, p.name AS playlist_name, pi.snapshot_id, pi.position, pi.uri, pi.track_id,
       pi.name, pi.added_at, pi.added_by, pi.is_local
FROM playlists p
JOIN playlist_items pi ON pi.playlist_id = p.id AND pi.snapshot_id = p.snapshot_id
WHERE p.removed_at IS NULL;
