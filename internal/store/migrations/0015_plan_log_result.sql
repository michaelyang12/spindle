-- The result document of each finished apply, so that applying its check
-- again replays it (docs/contract/guarantees.md G7) instead of calling
-- Spotify. NULL for checks, unfinished applies and applies from before
-- spindle kept it.
ALTER TABLE plan_log ADD COLUMN result TEXT;
