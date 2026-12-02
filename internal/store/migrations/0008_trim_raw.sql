-- raw columns drop what spindle stores elsewhere: fields held in columns or
-- linked tables, and links rebuilt from the ID. The same rules apply to new
-- rows (internal/store/raw.go). An artist list stays when an artist has no
-- ID, and a track's album when the track has no album_id, since the link
-- tables cannot hold those. compact.pending makes spindle VACUUM the file
-- afterwards, since shrinking rows frees no pages by itself.

UPDATE tracks SET raw = json_remove(raw,
    '$.external_urls', '$.href', '$.uri', '$.type',
    '$.id', '$.name', '$.duration_ms', '$.explicit', '$.disc_number', '$.track_number',
    '$.external_ids.isrc')
WHERE json_valid(raw) AND json_type(raw) = 'object';

UPDATE tracks SET raw = json_remove(raw, '$.external_ids')
WHERE json_valid(raw) AND raw -> '$.external_ids' = '{}';

UPDATE tracks SET raw = json_remove(raw, '$.album')
WHERE json_valid(raw) AND album_id IS NOT NULL;

UPDATE tracks SET raw = json_remove(raw, '$.artists')
WHERE json_valid(raw) AND json_type(raw) = 'object'
    AND NOT EXISTS (SELECT 1 FROM json_each(tracks.raw, '$.artists') WHERE coalesce(value ->> 'id', '') = '');

UPDATE albums SET raw = json_remove(raw,
    '$.external_urls', '$.href', '$.uri', '$.type',
    '$.id', '$.name', '$.album_type', '$.release_date', '$.total_tracks')
WHERE json_valid(raw) AND json_type(raw) = 'object';

UPDATE albums SET raw = json_remove(raw, '$.artists')
WHERE json_valid(raw) AND json_type(raw) = 'object'
    AND NOT EXISTS (SELECT 1 FROM json_each(albums.raw, '$.artists') WHERE coalesce(value ->> 'id', '') = '');

UPDATE artists SET raw = json_remove(raw,
    '$.external_urls', '$.href', '$.uri', '$.type',
    '$.id', '$.name', '$.genres')
WHERE json_valid(raw) AND json_type(raw) = 'object';

UPDATE playlists SET raw = json_remove(raw,
    '$.external_urls', '$.href', '$.uri', '$.type',
    '$.id', '$.name', '$.description', '$.public', '$.collaborative', '$.items', '$.tracks',
    '$.owner.external_urls', '$.owner.href', '$.owner.uri', '$.owner.type', '$.owner.id')
WHERE json_valid(raw) AND json_type(raw) = 'object';

UPDATE playlists SET raw = json_remove(raw, '$.owner')
WHERE json_valid(raw) AND raw -> '$.owner' = '{}';

INSERT OR REPLACE INTO sync_state (key, value, updated_at)
VALUES ('compact.pending', '0008_trim_raw', strftime('%Y-%m-%dT%H:%M:%SZ', 'now'));
