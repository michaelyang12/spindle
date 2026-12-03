-- Why spindle recorded a judgment it generated (docs/contract/guarantees.md
-- G8): an energy tag replaced by another, or a tag renamed, merged or
-- retired. A judgment with no row here was requested. judgments forbid
-- UPDATE, so causes live in this side table, append-only like judgments.
-- cause_ref is the other tag involved: on a remove, the tag that replaced,
-- renamed or absorbed the removed one; on an add, the tag it was renamed or
-- merged from; null for a retirement.
CREATE TABLE judgment_causes (
    judgment_id INTEGER PRIMARY KEY REFERENCES judgments (id),
    cause       TEXT NOT NULL CHECK (cause IN ('energy_replaced', 'vocab_renamed', 'vocab_merged', 'vocab_retired')),
    cause_ref   TEXT
);

CREATE TRIGGER judgment_causes_no_update BEFORE UPDATE ON judgment_causes
BEGIN
    SELECT RAISE(ABORT, 'judgment causes are append-only');
END;

CREATE TRIGGER judgment_causes_no_delete BEFORE DELETE ON judgment_causes
BEGIN
    SELECT RAISE(ABORT, 'judgment causes are append-only');
END;

-- Backfill from the reasons earlier versions wrote for generated judgments
-- ("replaced by X: ...", "renamed to X: ...", "merged into X: ...", "tag
-- retired: ..."). Only those exact, case-sensitive prefixes count (decision D11); tag names
-- cannot contain ':', so X ends at the first ': '. Other reasons stay
-- requested. The reasons themselves are kept as written.
INSERT INTO judgment_causes (judgment_id, cause, cause_ref)
SELECT id, 'energy_replaced', substr(reason, 13, instr(reason, ': ') - 13)
FROM judgments WHERE op = 'remove' AND reason GLOB 'replaced by *: *' AND instr(reason, ': ') > 13;

INSERT INTO judgment_causes (judgment_id, cause, cause_ref)
SELECT id, 'vocab_renamed', substr(reason, 12, instr(reason, ': ') - 12)
FROM judgments WHERE op = 'remove' AND reason GLOB 'renamed to *: *' AND instr(reason, ': ') > 12;

INSERT INTO judgment_causes (judgment_id, cause, cause_ref)
SELECT id, 'vocab_merged', substr(reason, 13, instr(reason, ': ') - 13)
FROM judgments WHERE op = 'remove' AND reason GLOB 'merged into *: *' AND instr(reason, ': ') > 13;

INSERT INTO judgment_causes (judgment_id, cause, cause_ref)
SELECT id, 'vocab_retired', NULL
FROM judgments WHERE op = 'remove' AND reason GLOB 'tag retired: *';

-- The add side of a rename or merge names the tag it came from: the remove
-- recorded with it, on the same subject at the same time with the same
-- reason.
INSERT INTO judgment_causes (judgment_id, cause, cause_ref)
SELECT a.id, CASE WHEN a.reason GLOB 'renamed to *' THEN 'vocab_renamed' ELSE 'vocab_merged' END,
    (SELECT r.tag FROM judgments r WHERE r.op = 'remove' AND r.subject_type = a.subject_type AND r.subject_id = a.subject_id
        AND r.created_at = a.created_at AND r.reason = a.reason ORDER BY r.id DESC LIMIT 1)
FROM judgments a
-- GLOB is case-sensitive, and tag names hold no *, ? or [, so this is an
-- exact prefix match.
WHERE a.op = 'add' AND (a.reason GLOB 'renamed to ' || a.tag || ': *' OR a.reason GLOB 'merged into ' || a.tag || ': *');
