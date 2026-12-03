-- The contract error code (docs/contract/errors.md) of a stopped apply, so
-- plan log reports why it stopped as {code, message}. Rows from before
-- spindle kept it have none.
ALTER TABLE plan_log ADD COLUMN error_code TEXT;
