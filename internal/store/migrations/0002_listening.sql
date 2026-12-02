-- Listening history from GET /me/player/recently-played (only the last 50
-- plays are ever available, so hourly syncs accumulate the history).
CREATE TABLE plays (
    played_at   TEXT NOT NULL,
    track_id    TEXT NOT NULL REFERENCES tracks (id),
    context_uri TEXT,
    PRIMARY KEY (played_at, track_id)
);
CREATE INDEX plays_track ON plays (track_id);

-- Top artists and tracks per time range, kept as history: one row per item
-- per capture. A capture is stored only when the ranking changed.
CREATE TABLE top_items (
    kind        TEXT NOT NULL CHECK (kind IN ('artist', 'track')),
    range       TEXT NOT NULL CHECK (range IN ('short_term', 'medium_term', 'long_term')),
    rank        INTEGER NOT NULL,
    item_id     TEXT NOT NULL,
    captured_at TEXT NOT NULL,
    PRIMARY KEY (kind, range, captured_at, rank)
);
CREATE INDEX top_items_item ON top_items (kind, item_id);

CREATE VIEW top_current AS
SELECT t.kind, t.range, t.rank, t.item_id, t.captured_at
FROM top_items t
JOIN (SELECT kind, range, max(captured_at) AS captured_at FROM top_items GROUP BY kind, range) latest
  ON latest.kind = t.kind AND latest.range = t.range AND latest.captured_at = t.captured_at;

-- The one place affinity weights live. spindle schema prints the formula
-- with these values; change them here (in a new migration) to retune.
CREATE VIEW affinity_weights AS
SELECT 3.0  AS saved,            -- track is in Liked Songs
       1.0  AS per_playlist,     -- per owned playlist containing it ...
       5    AS playlist_cap,     -- ... counting at most this many playlists
       1.0  AS saved_album,      -- its album is saved
       1.0  AS followed_artist,  -- any of its artists is followed
       2.0  AS top_short,        -- times (51 - rank) / 50 in the latest top tracks, per range
       3.0  AS top_medium,
       4.0  AS top_long,
       0.5  AS per_play,         -- per play, decayed by exp(-age_days / play_decay_days) ...
       30.0 AS play_decay_days,
       10.0 AS play_cap;         -- ... with the decayed play sum capped here

CREATE VIEW track_affinity AS
WITH
pl AS (SELECT track_id, count(DISTINCT playlist_id) AS n FROM playlist_current WHERE track_id IS NOT NULL GROUP BY track_id),
tp AS (SELECT item_id AS track_id,
              max(CASE WHEN range = 'short_term'  THEN rank END) AS short_rank,
              max(CASE WHEN range = 'medium_term' THEN rank END) AS medium_rank,
              max(CASE WHEN range = 'long_term'   THEN rank END) AS long_rank
       FROM top_current WHERE kind = 'track' GROUP BY item_id),
py AS (SELECT p.track_id, count(*) AS n, max(p.played_at) AS last_played,
              sum(exp(-(julianday('now') - julianday(p.played_at)) / w.play_decay_days)) AS decayed
       FROM plays p CROSS JOIN affinity_weights w GROUP BY p.track_id),
fa AS (SELECT DISTINCT ta.track_id FROM track_artists ta JOIN followed_artists f ON f.artist_id = ta.artist_id),
parts AS (
    SELECT t.id AS track_id,
           s.track_id IS NOT NULL AS saved,
           coalesce(pl.n, 0) AS playlists,
           sa.album_id IS NOT NULL AS album_saved,
           fa.track_id IS NOT NULL AS artist_followed,
           tp.short_rank, tp.medium_rank, tp.long_rank,
           coalesce(py.n, 0) AS plays,
           py.last_played,
           coalesce(py.decayed, 0) AS decayed_plays
    FROM tracks t
    LEFT JOIN saved_tracks s ON s.track_id = t.id
    LEFT JOIN saved_albums sa ON sa.album_id = t.album_id
    LEFT JOIN pl ON pl.track_id = t.id
    LEFT JOIN tp ON tp.track_id = t.id
    LEFT JOIN py ON py.track_id = t.id
    LEFT JOIN fa ON fa.track_id = t.id
)
SELECT parts.*,
       round(
           w.saved * parts.saved
         + w.per_playlist * min(parts.playlists, w.playlist_cap)
         + w.saved_album * parts.album_saved
         + w.followed_artist * parts.artist_followed
         + w.top_short  * coalesce((51 - parts.short_rank)  / 50.0, 0)
         + w.top_medium * coalesce((51 - parts.medium_rank) / 50.0, 0)
         + w.top_long   * coalesce((51 - parts.long_rank)   / 50.0, 0)
         + w.per_play * min(parts.decayed_plays, w.play_cap)
       , 3) AS score
FROM parts CROSS JOIN affinity_weights w;
