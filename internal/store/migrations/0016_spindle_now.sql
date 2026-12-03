-- track_affinity evaluates play decay at spindle_now(), the evaluation time
-- (spindle --as-of, or now), instead of 'now' (docs/contract/guarantees.md
-- G2). spindle_now() is a function spindle registers: other SQLite clients
-- cannot read this view.
DROP VIEW track_affinity;

CREATE VIEW track_affinity AS
WITH
pl AS (SELECT track_id, count(DISTINCT playlist_id) AS n FROM playlist_current WHERE track_id IS NOT NULL GROUP BY track_id),
tp AS (SELECT item_id AS track_id,
              max(CASE WHEN range = 'short_term'  THEN rank END) AS short_rank,
              max(CASE WHEN range = 'medium_term' THEN rank END) AS medium_rank,
              max(CASE WHEN range = 'long_term'   THEN rank END) AS long_rank
       FROM top_current WHERE kind = 'track' GROUP BY item_id),
py AS (SELECT p.track_id, count(*) AS n, max(p.played_at) AS last_played,
              sum(exp(-(julianday(spindle_now()) - julianday(p.played_at)) / w.play_decay_days)) AS decayed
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
