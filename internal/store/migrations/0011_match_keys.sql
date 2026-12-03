-- Match keys, version 2 (docs/contract/matching.md#the-match-key-version-2).
-- match_key() and the other key functions are SQL functions spindle
-- registers; triggers keep the keys current on every insert and rename.
-- A new match key version recomputes them in a new migration.
ALTER TABLE tracks ADD COLUMN match_key TEXT;
ALTER TABLE tracks ADD COLUMN edition_key TEXT;
ALTER TABLE tracks ADD COLUMN root_key TEXT;
UPDATE tracks SET match_key = match_key(name), edition_key = edition_key(name), root_key = root_key(name);
CREATE INDEX tracks_match_key ON tracks (match_key);
CREATE INDEX tracks_edition_key ON tracks (edition_key);
CREATE INDEX tracks_root_key ON tracks (root_key);
CREATE TRIGGER tracks_keys_insert AFTER INSERT ON tracks BEGIN
    UPDATE tracks SET match_key = match_key(NEW.name), edition_key = edition_key(NEW.name), root_key = root_key(NEW.name) WHERE id = NEW.id;
END;
CREATE TRIGGER tracks_keys_update AFTER UPDATE OF name ON tracks BEGIN
    UPDATE tracks SET match_key = match_key(NEW.name), edition_key = edition_key(NEW.name), root_key = root_key(NEW.name) WHERE id = NEW.id;
END;

ALTER TABLE albums ADD COLUMN match_key TEXT;
ALTER TABLE albums ADD COLUMN edition_key TEXT;
ALTER TABLE albums ADD COLUMN root_key TEXT;
UPDATE albums SET match_key = match_key(name), edition_key = edition_key(name), root_key = root_key(name);
CREATE INDEX albums_match_key ON albums (match_key);
CREATE INDEX albums_edition_key ON albums (edition_key);
CREATE INDEX albums_root_key ON albums (root_key);
CREATE TRIGGER albums_keys_insert AFTER INSERT ON albums BEGIN
    UPDATE albums SET match_key = match_key(NEW.name), edition_key = edition_key(NEW.name), root_key = root_key(NEW.name) WHERE id = NEW.id;
END;
CREATE TRIGGER albums_keys_update AFTER UPDATE OF name ON albums BEGIN
    UPDATE albums SET match_key = match_key(NEW.name), edition_key = edition_key(NEW.name), root_key = root_key(NEW.name) WHERE id = NEW.id;
END;

ALTER TABLE artists ADD COLUMN match_key TEXT;
ALTER TABLE artists ADD COLUMN artist_key TEXT;
UPDATE artists SET match_key = match_key(name), artist_key = artist_key(name);
CREATE INDEX artists_artist_key ON artists (artist_key);
CREATE TRIGGER artists_keys_insert AFTER INSERT ON artists BEGIN
    UPDATE artists SET match_key = match_key(NEW.name), artist_key = artist_key(NEW.name) WHERE id = NEW.id;
END;
CREATE TRIGGER artists_keys_update AFTER UPDATE OF name ON artists BEGIN
    UPDATE artists SET match_key = match_key(NEW.name), artist_key = artist_key(NEW.name) WHERE id = NEW.id;
END;

ALTER TABLE playlists ADD COLUMN match_key TEXT;
UPDATE playlists SET match_key = match_key(name);
CREATE INDEX playlists_match_key ON playlists (match_key);
CREATE TRIGGER playlists_keys_insert AFTER INSERT ON playlists BEGIN
    UPDATE playlists SET match_key = match_key(NEW.name) WHERE id = NEW.id;
END;
CREATE TRIGGER playlists_keys_update AFTER UPDATE OF name ON playlists BEGIN
    UPDATE playlists SET match_key = match_key(NEW.name) WHERE id = NEW.id;
END;
