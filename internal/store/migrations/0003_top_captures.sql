-- Every top-items capture, including empty ones (size 0), so a range for
-- which Spotify returns nothing stops showing an old ranking as current.
CREATE TABLE top_captures (
    kind        TEXT NOT NULL CHECK (kind IN ('artist', 'track')),
    range       TEXT NOT NULL CHECK (range IN ('short_term', 'medium_term', 'long_term')),
    captured_at TEXT NOT NULL,
    size        INTEGER NOT NULL,
    PRIMARY KEY (kind, range, captured_at)
);
INSERT INTO top_captures (kind, range, captured_at, size)
SELECT kind, range, captured_at, count(*) FROM top_items GROUP BY kind, range, captured_at;

DROP VIEW top_current;
CREATE VIEW top_current AS
SELECT t.kind, t.range, t.rank, t.item_id, t.captured_at
FROM top_items t
JOIN (SELECT kind, range, max(captured_at) AS captured_at FROM top_captures GROUP BY kind, range) latest
  ON latest.kind = t.kind AND latest.range = t.range AND latest.captured_at = t.captured_at;
