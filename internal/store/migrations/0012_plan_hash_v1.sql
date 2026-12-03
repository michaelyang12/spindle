-- Plan hash, format 1 (docs/contract/inputs.md#the-plan-hash): SHA-256 of
-- JCS(normalize(plan)). plan_hash_v1() is an SQL function spindle registers;
-- it returns '' for a plan it cannot read, which keeps its old hash. Every
-- recorded check and apply is rehashed, so a plan checked, running or
-- stopped before the upgrade still matches its file.
UPDATE plan_log SET plan_hash = coalesce(nullif(plan_hash_v1(plan), ''), plan_hash);
