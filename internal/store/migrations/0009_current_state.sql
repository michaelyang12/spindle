-- Playlists keep their current contents only: playlist_items loses its
-- snapshot dimension (playlists.snapshot_id names the version the rows are)
-- and playlist_snapshots goes. Undo reads the ordered track list each plan
-- check and apply records in plan_log.state (before.<playlist>.items),
-- backfilled here from the stored snapshots; a before whose snapshot was
-- never stored gets no items, and undo refuses it rather than guess. Checks
-- of a plan applied since are dropped: apply only needs the latest check of
-- a plan it has not applied yet.

UPDATE plan_log SET state = json_set(state, '$.before', (
    SELECT json_group_object(b.key, json(CASE
        WHEN EXISTS (SELECT 1 FROM playlist_snapshots s
            WHERE s.playlist_id = b.key AND s.snapshot_id = b.value ->> '$.snapshot')
        THEN json_set(b.value, '$.items', (
            SELECT json_group_array(pi.uri ORDER BY pi.position) FROM playlist_items pi
            WHERE pi.playlist_id = b.key AND pi.snapshot_id = b.value ->> '$.snapshot' AND pi.uri IS NOT NULL))
        ELSE b.value END))
    FROM json_each(plan_log.state, '$.before') b))
WHERE json_valid(state) AND json_type(state, '$.before') = 'object';

DELETE FROM plan_log WHERE action = 'check' AND EXISTS (
    SELECT 1 FROM plan_log a WHERE a.action = 'apply' AND a.plan_hash = plan_log.plan_hash AND a.id > plan_log.id);

-- Rebuilt without ALTER TABLE ... RENAME, which re-parses every view and
-- fails while playlist_current (and track_affinity on it) point at a
-- dropped table.
CREATE TABLE playlist_items_keep AS
SELECT pi.playlist_id, pi.position, pi.uri, pi.track_id, pi.name, pi.added_at, pi.added_by, pi.is_local
FROM playlist_items pi JOIN playlists p ON p.id = pi.playlist_id AND p.snapshot_id = pi.snapshot_id;

DROP TABLE playlist_items;
DROP TABLE playlist_snapshots;

CREATE TABLE playlist_items (
    playlist_id TEXT NOT NULL REFERENCES playlists (id),
    position    INTEGER NOT NULL,
    uri         TEXT,
    track_id    TEXT REFERENCES tracks (id),
    name        TEXT,
    added_at    TEXT,
    added_by    TEXT,
    is_local    INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (playlist_id, position)
);
CREATE INDEX playlist_items_track ON playlist_items (track_id);

INSERT INTO playlist_items (playlist_id, position, uri, track_id, name, added_at, added_by, is_local)
SELECT playlist_id, position, uri, track_id, name, added_at, added_by, is_local FROM playlist_items_keep;
DROP TABLE playlist_items_keep;

DROP VIEW playlist_current;
CREATE VIEW playlist_current AS
SELECT pi.playlist_id, p.name AS playlist_name, p.snapshot_id, pi.position, pi.uri, pi.track_id,
       pi.name, pi.added_at, pi.added_by, pi.is_local
FROM playlists p
JOIN playlist_items pi ON pi.playlist_id = p.id
WHERE p.removed_at IS NULL;

INSERT OR REPLACE INTO sync_state (key, value, updated_at)
VALUES ('compact.pending', '0009_current_state', strftime('%Y-%m-%dT%H:%M:%SZ', 'now'));
