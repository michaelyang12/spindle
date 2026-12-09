-- Scheduled jobs. A job is a definition the user approved once (job add,
-- then job enable): steps that are plan ops whose tracks come from a
-- read-only SQL query. The scheduled run (spindle tick) runs each due job
-- after sync: it builds a plan from the queries and checks and applies it
-- like any plan, so its applies are in plan_log (file 'job:<name>').

CREATE TABLE jobs (
    name          TEXT PRIMARY KEY,
    source        TEXT NOT NULL,
    definition    TEXT NOT NULL,
    hash          TEXT NOT NULL,
    file          TEXT NOT NULL DEFAULT '',
    state         TEXT NOT NULL DEFAULT 'disabled' CHECK (state IN ('disabled', 'enabled', 'paused')),
    failures      INTEGER NOT NULL DEFAULT 0,
    last_run_at   TEXT,
    last_result   TEXT,
    last_message  TEXT,
    -- A stopped apply of the job at or before this plan_log id is not
    -- resumed: it was made under another definition, or can no longer be
    -- resumed safely.
    abandoned_plan_id INTEGER NOT NULL DEFAULT 0,
    created_at    TEXT NOT NULL,
    updated_at    TEXT NOT NULL
);

-- Runs that did something: applied, over its limits, or failed. Runs that
-- found nothing to do only update jobs.last_run_at.
CREATE TABLE job_runs (
    id          INTEGER PRIMARY KEY,
    job         TEXT NOT NULL REFERENCES jobs (name) ON DELETE CASCADE,
    result      TEXT NOT NULL CHECK (result IN ('applied', 'over_limit', 'failed')),
    plan_id     INTEGER,
    ops_hash    TEXT NOT NULL DEFAULT '',
    added       INTEGER NOT NULL DEFAULT 0,
    removed     INTEGER NOT NULL DEFAULT 0,
    message     TEXT,
    review_file TEXT,
    created_at  TEXT NOT NULL
);
CREATE INDEX job_runs_job ON job_runs (job, id);

-- Tracks a job's add steps have put in (or found already in) a playlist.
-- Add steps leave them out from then on, so a track the user removes from
-- the playlist stays out.
CREATE TABLE job_tracks (
    job         TEXT NOT NULL REFERENCES jobs (name) ON DELETE CASCADE,
    playlist_id TEXT NOT NULL,
    uri         TEXT NOT NULL,
    plan_id     INTEGER,
    added_at    TEXT NOT NULL,
    PRIMARY KEY (job, playlist_id, uri)
);
