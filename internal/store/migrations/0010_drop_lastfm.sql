-- spindle no longer uses Last.fm: its tags, similar-artist cache and lookup
-- bookkeeping go, with the sync tags step's recorded results. Genres now
-- come from genre tags in judgments and from Spotify. artists.name_key and
-- tracks.name_key stay: library lookups by name use them.
DROP VIEW IF EXISTS artist_tag_map;
DROP TABLE IF EXISTS artist_tags;
DROP TABLE IF EXISTS track_tags;
DROP TABLE IF EXISTS similar_cache;
DROP TABLE IF EXISTS lastfm_fetches;
DELETE FROM sync_state WHERE key LIKE 'step.tags.%';
