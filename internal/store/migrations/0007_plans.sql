-- Playlist changes. Every plan check and plan apply is logged with the plan
-- it ran; state holds what apply needs: each playlist's snapshot, name and
-- description before the plan, the Spotify requests, the expected result,
-- created playlist IDs and the latest snapshot seen while applying.

CREATE TABLE plan_log (
    id          INTEGER PRIMARY KEY,
    action      TEXT NOT NULL CHECK (action IN ('check', 'apply')),
    plan_hash   TEXT NOT NULL,
    plan        TEXT NOT NULL,
    file        TEXT NOT NULL DEFAULT '',
    status      TEXT NOT NULL CHECK (status IN ('ok', 'running', 'partial')),
    state       TEXT NOT NULL DEFAULT '{}',
    done        INTEGER NOT NULL DEFAULT 0,
    total       INTEGER NOT NULL DEFAULT 0,
    error       TEXT,
    created_at  TEXT NOT NULL,
    finished_at TEXT
);
CREATE INDEX plan_log_hash ON plan_log (plan_hash, id);

ALTER TABLE playlist_snapshots ADD COLUMN plan_id INTEGER REFERENCES plan_log (id);
