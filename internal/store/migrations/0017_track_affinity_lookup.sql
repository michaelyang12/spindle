-- track_affinity computes each track's signals with correlated subqueries
-- instead of grouping every playlist, play and top item first, so that
-- looking up one track (WHERE track_id = ?) reads only that track's rows.
-- INDEXED BY keeps the top-rank lookups on (kind, item_id). The columns
-- and values are those of 0016.
DROP VIEW track_affinity;

CREATE VIEW track_affinity AS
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
FROM (
    SELECT t.id AS track_id,
           EXISTS (SELECT 1 FROM saved_tracks s WHERE s.track_id = t.id) AS saved,
           (SELECT count(DISTINCT pc.playlist_id) FROM playlist_current pc WHERE pc.track_id = t.id) AS playlists,
           EXISTS (SELECT 1 FROM saved_albums sa WHERE sa.album_id = t.album_id) AS album_saved,
           EXISTS (SELECT 1 FROM track_artists ta JOIN followed_artists f ON f.artist_id = ta.artist_id
                   WHERE ta.track_id = t.id) AS artist_followed,
           (SELECT max(i.rank) FROM top_items i INDEXED BY top_items_item WHERE i.kind = 'track' AND i.item_id = t.id AND i.range = 'short_term'
               AND i.captured_at = (SELECT max(c.captured_at) FROM top_captures c WHERE c.kind = 'track' AND c.range = 'short_term')) AS short_rank,
           (SELECT max(i.rank) FROM top_items i INDEXED BY top_items_item WHERE i.kind = 'track' AND i.item_id = t.id AND i.range = 'medium_term'
               AND i.captured_at = (SELECT max(c.captured_at) FROM top_captures c WHERE c.kind = 'track' AND c.range = 'medium_term')) AS medium_rank,
           (SELECT max(i.rank) FROM top_items i INDEXED BY top_items_item WHERE i.kind = 'track' AND i.item_id = t.id AND i.range = 'long_term'
               AND i.captured_at = (SELECT max(c.captured_at) FROM top_captures c WHERE c.kind = 'track' AND c.range = 'long_term')) AS long_rank,
           (SELECT count(*) FROM plays p WHERE p.track_id = t.id) AS plays,
           (SELECT max(p.played_at) FROM plays p WHERE p.track_id = t.id) AS last_played,
           coalesce((SELECT sum(exp(-(julianday(spindle_now()) - julianday(p.played_at)) / w.play_decay_days))
                     FROM plays p CROSS JOIN affinity_weights w WHERE p.track_id = t.id), 0) AS decayed_plays
    FROM tracks t
) parts CROSS JOIN affinity_weights w;
