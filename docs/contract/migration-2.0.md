# Migrating to contract 2.0

Today's `--json` output is unversioned; this page calls it contract 1. 2.0
is a clean cutover with no deprecated aliases (D2). Sources: the interface
audit in `~/spindle-audit/` (report.md, findings.json; finding IDs such as
`X-003` and `A4-010` below refer to it), re-verified against the code at
commit `d2c9695`.

## Breaking changes that apply to every command

| # | Contract 1 | Contract 2.0 | Findings |
| --- | --- | --- | --- |
| B1 | Each command prints its own top-level object (some an envelope, some a bare object) | `{schema, contract, meta, data}`; the old fields are under `data`, reshaped per command (below) | X-019, A2-001 |
| B2 | Error: `{error, fix, note, candidates, suggestions, problems, exit_code}` | `{schema, contract, error: {code, exit_code, message, details, retry, match, problems, actions, partial}}`. `fix` becomes `actions[].argv` (an argv array, never a shell string); `note` becomes `message` and typed `details`; `candidates` becomes `match`; `suggestions` becomes `problems[].match` | X-002, X-003, X-005, X-006, A6-002, A6-022 |
| B3 | Problems: `{where, error, fix, candidates, suggestions}`, prose locations, first problem only in places | `Problem` with `code`, a structured `location` (pointer, line, column, arg), `phase`, `value`; every problem in one pass | X-004, A5-002, A4-003, A5-008 |
| B4 | Exit codes 1, 2, 3, 4, 69, 75 with mixed causes | New table: 5 conflict with state, 6 version skew, 130 interrupted. Remaps: plan state conflicts 1 → 5; vocabulary conflicts 2 → 5; database newer than binary 1 → 6; Spotify 5xx and network 1 → 75; lock and SQLite busy 1 → 75; SIGINT/SIGTERM 1 → 130; malformed config 1 → 4; missing input file 1 or 3 → 2; `sql` unknown table 1 → 2; nothing to undo 1 → 3; stopped apply 1 → the cause's exit; unsupported locking 1 → 69 | X-003, A6-005, A6-007, A3-015, A4-010 |
| B5 | With `--json`, failures could print a partial document on stdout and an error on stderr | One document per invocation: stdout on exit 0, stderr otherwise; partial work in `error.partial` | A6-015, A3-007 |
| B6 | Help, a command group with no subcommand, `--version` and `completion` print text and exit 0 under `--json` | `help` documents, `version` command; a group without a subcommand is `usage` (exit 2); `completion` is exempt | A6-013 |
| B7 | Timestamps: mixed second precision, some local times in prose | UTC, exactly milliseconds, `Z`; dates of variable precision as `{date, precision}` | X-014, A2-014 |
| B8 | `omitempty` drops absent values and empty lists | Every key always present; null or `[]` | X-015, A6-022 |
| B9 | Lists: `{items, total, shown, hint}` and variants (`truncated`, `narrow_by`) | `List`: `{items, total, limit, offset, next_offset, order}`; `--offset` added; negative `--limit` refused; no prose hints | A2-001, A2-002, A2-003, A1-017 |
| B10 | Mixed entity shapes (`detail` strings, ID-only references) | One shape per entity: `TrackRef`, `ArtistRef`, `AlbumRef`, `PlaylistRef`, `TagRef` | X-002, A1-010, A1-011 |
| B11 | Unspecified tie order | Every order declared, ending in a unique key, echoed in `order` | A1-009, A2-005, A2-006 |
| B12 | Name lookups accept a unique substring; edition and version matches act silently | The match model: only `id`, `plan_ref`, `exact`, `alias`, `renamed`, `edition` may act, and an `edition` match warns | X-001, A1-002, A1-003 |
| B13 | Positions 0-based in JSON, 1-based in tables, undeclared | 0-based in JSON everywhere, and declared; tables keep 1-based numbers for people | A2-024 |
| B14 | `#` lines skipped in `tag apply`; plain-line stdin lists | Every line input is JSON Lines; `#` is `comment_not_allowed`; stdin subject and resolve lists are JSON strings or objects (D4) | X-020 |
| B15 | Plan files unversioned; any edit invalidates a check | `version: 1`; rationale and descriptions excluded from the plan hash (JCS) | A4-004, A4-006, A4-007 |
| B16 | Reads create or migrate the database | Reads open it read-only; `db_migration_required` until `sync` or `migrate` | X-011 |
| B17 | `sync --quiet` skips silently when locked (exit 0) | `--quiet` affects text only; `--skip-if-locked` skips with exit 0 (D15) | X-010 |
| B18 | `export` defaults to YAML | JSON document; YAML only as a rendering (`--format yaml`) | A5-022 |

## Per command

Beyond B1 to B18. The schema for each row is `schemas/out/<schema>.v2.json`;
it is exact, so this table lists only what a contract-1 consumer must
change.

| Command (schema) | Contract 1 | Contract 2.0 | Findings |
| --- | --- | --- | --- |
| `find` (`find`) | `{items[{type,id,name,detail,score,exact,...}], total, shown}` | `data` is a `MatchResult`: `query`, `status`, `top`, `tie_break`, `candidates` (List of `Candidate` with `rank`, `score`, `match_type`, `matched_fields`, `entity`). `exact: true` is `match_type: "exact"`; `detail` is gone; substring matches no longer appear | X-001, A1-002, A1-003, A1-010 |
| `resolve` (`resolve`) | `{items[{query,artist,title,best,alternatives,quality}], unresolved, remaining[]}` | `{outcome, counts, results[{index, line, why, status, deferred_reason, retry, match}]}` in input order; `quality` becomes `match_type`/`score`; `remaining` becomes results with `status: "deferred"`; exit 0 when complete (D3) | A1-015, A1-016, A1-017, A3-020, A6-015 |
| `show track` (`show.track`) | flat track; `album {id,name}`; `release_date`; `affinity` number; `plays`; `tags` strings; `playlists[{id,name,position}]` | `TrackRef` plus `release`, `isrc`, `saved_at`, `last_played_at`, `play_count`, `affinity` (`Affinity`), `tags` (`TagEntry`), `notes` (complete List), `playlists` (List of `{playlist, position}`, paged) | A2-014, A2-015, A2-001 |
| `show artist` (`show.artist`) | `saved_tracks`, `saved_albums`, `tracks[{id,name}]` | `saved_track_count`, `saved_album_count`, `tracks` (List of `{track, saved_at}`, order `-saved_at, name_key, id`) | A2-005 |
| `show album` (`show.album`) | `release_date`, `total_tracks`, `saved_at: ""` | `AlbumRef` plus `release`, `total_track_count`, `album_type` enum, `saved_at` null; `tracks` List of `{disc_number, track_number, track}` | A2-014, A2-006 |
| `show playlist` (`show.playlist`) | `tracks[{track_id, name, artist_names, position, ...}]` | `PlaylistRef` plus nullable `description`, `snapshot_id`, `fetched_at`; `entries` List of `PlaylistEntry {position, kind: track\|episode\|local\|unavailable, uri, track, name, added_at}` | A2-023, A2-024 |
| `profile` (`profile`) | `ProfileItem` rows with overloaded `detail`, `score`; `last_sync`; `gaps` strings; `your_tags`, `your_notes`, `on_repeat_30d`, `play_gaps_30d`, decades as `"1990s"` | Typed sections: `library{*_count}`, `plays{...}`, `top_artists`/`top_tracks` keyed by range, `tags`, `notes`, `on_repeat`, `play_gaps`, `decades{decade: 1990}`, `top_affinity` with `Affinity`; `gaps` as `{code, message, details, actions}`; `last_sync` removed (freshness in `meta`) | A2-008, A2-003, A2-015, X-012 |
| `top artists`, `top tracks` (`top.artists`, `top.tracks`) | `kind`, `note`, `prev_captured_at`, entries with `detail`, `new` | `state: ok\|empty_capture`, `previous_captured_at`, entries `{rank, artist\|track, previous_rank, movement: new\|up\|down\|same\|unknown}` | A2-025, X-016 |
| `top tags` (`top.tags`) | `top_artists`, `score`, `artists`, `example_artists` string, source `yours` | `top_artist_count`, `weight`, `artist_count`, `example_artists` (up to 3 `ArtistRef`), source `tag` | A2-015, A2-003 |
| `tag ls` (`tag.ls`) | `{type,id,name,uri,tags:[string],affinity}` | `{subject, tags: [TagRef], affinity: Affinity\|null, last_judgment_id}` | X-017, A2-015 |
| `playlist ls` (`playlist.ls`) | `tracks`, `removed_at` | `PlaylistRef` (`track_count`) plus `description`, `collaborative`, `created_by_spindle`, `snapshot_id`, `last_added_at`, `fetched_at` | A2-001 |
| `audit` (`audit`) | duplicates `{playlist_id, playlist, name, artists, uris, positions, kind: "same track"}`; stale `reason` prose | duplicates `{playlist, kind: same_track\|same_song, copies: [PlaylistEntry]}`; unplaylisted `{track, saved_at}`; stale `reason: empty\|inactive`, `days_since_added`; `skipped` playlists listed | A2-022, A2-024, X-016 |
| `sql` (`sql`) | `columns: [string]`, `items` as objects | `columns [{name, decltype}]` (duplicates kept), `rows` List of arrays; unsafe integers `{"integer": "..."}`, blobs `{"blob": base64}`; `limit` null under the query's own LIMIT | A2-016, A2-017, A2-004 |
| `schema` (`schema`) | `db`, per-column `pk`, `references` string, `notes` prose | `database {path, schema_version}`, `primary_key[]`, `references {table, column}`, `affinity {formula, weights}` | A2-018 |
| `export` (`export`, `export.write`) | YAML by default; `version`, `exported_at`; `{judgments, path, vocab}` on `--output` | JSON document: `vocab` (`VocabTag`), `judgments` with `subject`, `cause`, `cause_ref`; `--output` returns `{path, format, bytes, sha256, vocab_tag_count, judgment_count}` | A5-022, A5-023, A5-024, A5-014 |
| `tag add`, `tag rm`, `tag apply` (`tag.write`) | list envelope with `op`, `aliases` map, `added`/`removed`/`replaced`/`unchanged`, `judgments_added` | `{command, recorded_at, results[{index, location, subject, match, status, reason, tags[{op, given, tag, match_type, status, judgment_id}], judgments}], counts, warnings}`; `already_tagged`/`not_tagged`; replaced energy tags as judgments with `cause: energy_replaced` | A5-010, A5-011, A5-012, A5-014 |
| `note` (`note.write`) | `{subject, judgment_id}` | `results[{index, location, subject, match, status: recorded\|already_noted, note}]`, `counts`, `warnings` | A5-016, A5-017 |
| `vocab ls` (`vocab.ls`) | omitempty fields | List of `VocabTag`, every key present, order `kind, rank, name` | X-015 |
| `vocab add`, `alias`, `unalias`, `rename`, `rm` (`vocab.change`) | four shapes; `old_name` holding a state | One shape `{command, action, tag, old_name, old_name_state, alias, reason, match, recorded_at, affected[{subject, judgments}], counts}` | A5-018, A5-019 |
| `playlist manage`, `unmanage` (`playlist.manage`) | `[{id, name, managed, changed}]` | `{command, managed, results[{index, location, playlist, match, changed, collaborative}], counts}` | A1-020, X-004 |
| `plan check` (`plan.check`) | `file`; playlists with `id: ""` for creates, `new`, `before`/`after`, `renamed_from`, `moves`, `requests` int; diff entries with joined `name`/`artists`; warnings as strings | `check_id`, `checked_at`, `expires_at`, `plan_hash`, `document_hash`, `normalized_plan`, `source {kind, path}`; playlists keyed by `key` with `created`, `before_track_count`, `after_track_count`, `changes{name, description, public}`, `move_count`, `base_snapshot_id`; diff entries `{position, uri, item_type, name, track, source, why}`; `progress`, `requests`; warnings as `Problem` | A4-014, A4-016, A4-017, A4-019, A4-020, A4-026, X-008 |
| `plan apply` (`plan.apply`) | `plan_id`, `resumed`, `requests` int; per playlist `new`, `tracks`, `removed`; stops reported in `note` prose | `apply_id`, `check_id`, `outcome: applied\|resumed\|already_applied\|stopped`, `status`, `progress`, `requests`, `unsure`, `started_at`, `finished_at`, `waits`; per playlist `key`, `created`, `track_count`, `deleted`, `restored`, `progress`; a stop carries this document in `error.partial` | A4-008, A4-010, A4-012, X-009 |
| `plan log` (`plan.log`) | `done`/`total`, `status`, `error` string, `file` | List ordered `-id`; `progress`, `status: running\|interrupted\|stopped\|superseded\|ok`, `resume` action, `check_id`/`apply_id` links, `error {code, message}`, `source` | A4-024, A4-025 |
| `undo` (`undo`) | `--plan`; `path` as given; per playlist `playlist_id`, `from_plan`, `to_snapshot`, `removes`/`adds`, `skipped`, `kept_copies` | `--apply`; absolute `path`, `plan_hash`, `apply_id`, `later_applies`; per playlist `key`, `id`, `name`, `apply_id`, `restore_snapshot_id`, `remove_count`, `add_count`, `skipped_local_uris`, `kept_local_copy_uris`; `--overwrite` | A4-014, A4-022, X-007 |
| `sync` (`sync`) | `{steps[{skipped (prose), error (string), duration (Go string), requests int, counts}], backup}`; `top_skipped`, `plays_maybe_missed`, per-step artist lookup counts | `{outcome, skip, started_at, duration_ms, steps[{status, skip{reason, code, ...}, error{code, exit_code, message, retry}, duration_ms, requests, counts (typed per step)}], artist_lookups, warnings, requests, waits, freshness, backup, backups_removed}`; exit 0 only when complete (G5) | A3-006, A3-007, A3-008, A3-009, A3-013, X-010 |
| `sync status` (`sync.status`) | `user`, `steps[].ok_at`, `rate_limited_until`, `rate_limit_reason`, `sync_running`, `db_bytes`, `last_backup`, darwin-only `schedule` | `account`, freshness for every kind in `meta`, `backoffs [Backoff]`, `lock {held, holder}`, `database {path, bytes, schema_version, supported_version}`, `backups [Backup]`, `schedule` on every platform, `last_attempt`, `policy` | A3-005, A3-010, A3-012, A3-014, A3-017, A3-021 |
| `auth status`, `auth login` (`auth.status`) | `user_id`, `display_name`, `expires_at` (ns); login's own shape | `logged_in`, `refreshable`, `token_file`, `access_token_expires_at`, `missing_scopes`, `account {status, skip_reason, user_id, display_name, error}`; one shape for login and status | A3-018, X-014 |
| `auth logout` (`auth.logout`) | `{removed}` | `{removed, token_file}` | |
| `config` (`config`, `config.change`) | `keys[{key, value, source: "env SPINDLE_CLIENT_ID"}]`, `paths{config, token, db, backup}`; set/unset `{key, status}` | `keys` keyed by name with `source`, `env`, `file_value`, `default`, `secret`, `redacted`; every path; set/unset `{op, key, changed, previous_file_value, entry, config_file}` | A6-020 |
| `schedule` (`schedule`) | per-platform shapes; Linux `fix` crontab string; install/uninstall shapes differ | One shape on every platform (`platform`, `mechanism`, `installed`, `loaded`, `last_run` integers, `job.argv` with `--skip-if-locked`, `crontab_line`, `external_actions`), `change: installed\|removed\|unchanged` | A3-021 |
| `--version`, `help` (`version`, `help`) | text only | `spindle version` and `--version --json`: versions of binary, contract, database schema, input formats, match key; `help` `{topic, media_type, text}` | X-019, A6-013 |
| new: `contract`, `contract schema`, `migrate` | | The manifest, one schema, and an explicit migration | X-018, X-011 |

## Divergences from the audit

The audit was treated as strong evidence; all 126 findings were
re-verified (see below). Where this contract departs from its proposals:

| # | Audit proposed | 2.0 does | Why |
| --- | --- | --- | --- |
| D1 | A contract version per output | One semver (`contract`) on every document; one major for all outputs; input formats have their own majors | Consumers pin one number; plan files outlive binaries, so they version separately |
| D2 | Keep deprecated aliases (`fix`, `where`, `last_sync`, `sync_running`, `rate_limited_*`, `detail`) through a transition | No aliases in 2.0 | Breaking changes are allowed and there is no released 2.x to stay compatible with; aliases would double every schema |
| D3 | `find` and `resolve` exit 3 when nothing matches (A1-015) | Both exit 0 when the lookups ran, with `status` per query | A lookup that finds nothing has answered; exit 3 would make "no match" indistinguishable from "no database" for scripts that branch on exit codes |
| D4 | Keep plain-line stdin lists for `tag add -`, `tag rm -`, `note -`, `resolve -` | JSON Lines of strings or objects | P1 (JSON canonical) and P7 (located problems); a line like `Tyler, The Creator` cannot otherwise be told from a typo |
| D5 | Keep `shown`, `truncated`, `hint`, `narrow_by` beside the new List fields | Dropped | Derivable from `total`, `limit`, `offset`; `hint` is prose |
| D6 | Candidates as a plain array | `candidates` is a List; `status` and `top` computed before truncation | Ambiguity must not depend on `--limit` |
| D7 | `--check-id` required with `--json` | Optional everywhere; apply binds to the newest check and echoes it | Requiring a flag only in JSON mode makes the two modes differ; agents are told to pass it |
| D8 | `plan apply --resume <apply_id>` | Not added; rerun `plan apply` with the recorded absolute path (or the same plan on stdin) | A new feature; the existing rerun-to-resume path covers it once paths are absolute |
| D9 | Batch notes inside `tag apply`; structured reason provenance `{text, sources, actor}` (A5-015); `sql --jsonl`; search caching | Not adopted | New features. A5-015 is a principle gap: see Decisions |
| D10 | Add `cause` and `cause_ref` columns and backfill them | Store causes in a side table keyed by judgment ID | The `judgments_no_update` trigger forbids UPDATE; judgments stay append-only |
| D11 | Backfill causes from reason prefixes | Backfill only reasons that match the known generated prefixes exactly; others read `cause: requested` | Prefix parsing is ambiguous for user-written reasons that start the same way |
| D12 | Prune applied checks with the others | Checks with an apply are kept | Check binding and idempotent replay need the check |
| D13 | Distinct exit codes for SIGINT and SIGTERM | 130 for both | One "interrupted, resumable" class; the signal is in `details` |
| D14 | Fix templates as shell strings with `<placeholder>` text | `argv` arrays; `{name}` placeholders fill a whole element; argv keeps the caller's flags including `--json` | No shell quoting; directly executable |
| D15 | Change `--quiet` to never skip | `--quiet` is text-only; new `--skip-if-locked` for the scheduled job | Keeps the scheduled job's lock skip without overloading `--quiet` |
| D16 | Schemas under `internal/` | Top-level `schemas/` Go package, files `<name>.v<major>.json` | They are public artifacts; go:embed needs a package next to them |
| D17 | Open schemas | Closed schemas; open enums marked `x-open-enum`; consumers on older minors ignore unknown keys | Contract tests catch drift only against exact schemas |
| D18 | Keep the back-off at second precision | Millisecond storage (new migration); old rows read as `source: recorded`, `cause: null` | B7, and exact `not_before` values |
| D19 | `migrate` runs freely | `migrate` requires confirmation | It changes the database in a way older binaries refuse |
| D20 | A catalog quota during sync is a step error | Warning `artist_lookups_paused`; the outcome stays complete | Artist lookups are secondary; the step's own data was read |
| D21 | No paging beyond `--limit` | `--offset` | Needed for complete reads of large lists without `--limit 0` (judgment call) |
| D22 | `meta` on error documents | No `meta` on errors | Freshness and `as_of` describe results, not failures; partial results carry their own document |
| D23 | Match key stored in `name_key`, replacing `fold()` | New `match_key()` SQL function and new key columns; `fold()` unchanged | `fold()` is visible to `spindle sql` users and used by migration 0004 |
| D24 | `--version --json` only | Also a `spindle version` command | Every machine output should be reachable as a command that takes `--json` |
| D25 | An `apply_stopped` code that exits 75 (A4-010) | No such code: a stopped apply fails with its cause's code and exit, with progress in `error.partial` | One code per cause; a stop caused by a 403 must not look retryable |
| D26 | Refused batches exit with an aggregate code | `error.code` and `exit_code` are those of the first problem in severity order 2 > 4 > 5 > 3 > 75 | Deterministic and derivable from `problems` |
| D27 | Tag suggestions as a separate `suggestions` map | Tag names go through the match model; suggestions are `problems[].match` candidates of types `word`, `stem`, `typo`, `description` | One match model (P6) |
| D28 | (not covered) a failed backup makes `sync` exit 1 | Warning `backup_failed`; the run's outcome stands | The synced data is valid; the backup is a side task |
| D29 | (not covered) | `top tags` source `yours` renamed `tag`; `score` renamed `weight` | `yours` is prose; `score` is reserved for match relevance |
| D30 | A `trigger` (manual or scheduled) on `last_attempt` (A3-017) | Not added | Nothing records it today; detecting it needs a new flag or variable, a new feature |
| D31 | `idempotency` as one value | A list (`plan apply` is both `replay` and `resumable`) | Accuracy |

## Verification of the audit

Four read-only passes re-checked all 126 findings against the current code.
None was wrong or stale. Twelve were partly right; the design uses the
corrected facts:

| Finding | Correction |
| --- | --- |
| X-005 | The bucket is named in `error`, not `note`; back-offs are stored at second precision |
| X-006 | The contradiction between the docs is smaller than stated |
| X-018 | docs_test already checks more than stated (help topics, permissions) |
| A1-009 | Candidates sort saved-first only for tracks and albums |
| A1-017 | `shown` semantics differ by command; reordering happens only on back-off |
| A2-001 | More commands already use the list envelope than stated |
| A2-015 | Only `profile`'s `score` is `omitempty` there |
| A4-010 | A stop caused by a 401 exits 4, not 1 |
| A4-018 | Check pruning is documented, in `internal/store/schema.go` |
| A5-002 | Unknown tags are all collected; only invalid names stop at the first |
| A5-027 | Deleting an unused tag fails with a foreign-key error |
| A6-006 | Only five `withFix` call sites drop an exit code (auth.go:67, playlists.go:270 and 668, judgments.go:299 and 853) |

Conflicts between findings, and how the design settles them:

- A1-006 (22-character names fall through to name lookup) must keep
  restore-by-ID for deleted playlists: IDs are tried first.
- A1-020 ("one managed playlist wins") is intentional and kept as the
  declared tie-break `managed`.
- A6-013 (help on a bare group exits 0) is intentional for people; 2.0
  makes it `usage` (exit 2) and still prints the help text in text mode.
- A6-014 and A6-021 disagree on boolean flag grammar: 2.0 accepts the
  `strconv.ParseBool` spellings.
- A3-006: the `login_required` skip reason can never occur; no login now
  gives outcome `none` with `auth_required` (exit 4).

## Implementation order (Phase 2)

The audit's order (report section 6), adjusted. It interleaved additive
steps under contract 1 (codes and `actions` beside `fix`) before the 2.0
cutover; since 2.0 is a clean break, those are folded into the cutover
instead of being built twice. Every commit keeps `go build`, `go vet`,
`go test` (docs tests included) green. Nothing is released between steps 3
and 9; until step 9 the binary reports contract `2.0.0-dev`.

| Step | Scope | Audit steps |
| --- | --- | --- |
| 0 | Test harness: golden `--json` fixtures over `internal/fakespotify`; schema validation in tests (a contract test that validates every command's output and error against `schemas/`, enabled per command as each is converted, and finally for all) | 0 |
| 1 | Bug fixes with no contract change: classification before decoration, the `--json` pre-scan, undo messages, resolve clearing back-offs, true ambiguity counts, `top` honouring `--only`, validation inside the write transaction, total orders, HTTP-date `Retry-After`, `vocab add` re-reading its row, `top` totals | 1 |
| 2 | `schemas/` package embedded; `spindle contract`, `contract schema`, `version`, `help --json`; the manifest built from cobra annotations | 3 |
| 3 | Common layer cutover: result and error documents, the error model (codes, problems, locations, actions, retry, partial), the exit table, the one-document rule, timestamps, the null rule, entity shapes, List | 2, 7a |
| 4 | Match engine: `match_key()` and key columns (migration), the shared `store.Match`, acceptance rule, find and resolve outputs, subjects, playlist refs, tag names | 6, 7c |
| 5 | Plan input v1 and plan outputs: parser by key, pointers and lines, JCS hash (migration rehashing running and partial applies), `why`, `undoes`, diff `source` and `why`, playlist `key`, steps vs requests | 4, 7d |
| 6 | Judgment inputs and outputs: strict JSON Lines, subject and resolve lines, causes side table (migration), idempotent notes, write results, `vocab` changes, JSON export | 5, 7e |
| 7 | Read outputs: show, profile, top, tag ls, playlist ls, audit, sql, schema | 7b |
| 8 | Sync, auth, config and schedule outputs; `--skip-if-locked` | 7f |
| 9 | Guarantees: read-only opens and `migrate`, freshness, `--as-of` (`spindle_now()` migration), lock holders, `last_attempt`, check binding, replay, the apply state machine, absolute paths, check expiry, `--overwrite`, millisecond back-offs (migration); then AGENTS.md, README and SKILL.md point to the contract; contract `2.0.0` | 8, 9 |

## Decisions

Settled with the user when Phase 1 was approved (2026-12-03):

| Question | Decision |
| --- | --- |
| Structured reason provenance `{text, sources, actor}` (A5-015) | Not in 2.0. `reason` stays a string; accepting the object form later is an additive input change |
| stdin lists for `tag add -`, `tag rm -`, `note -`, `resolve -` | Strict JSON Lines (D4); no plain-text fallback |
| `find` and `resolve` exit codes | Exit 0 when the lookups ran, with per-query `status` (D3) |
| `--offset` | Adopted (D21) |
| JSON Schema validator dependency for contract tests | `github.com/santhosh-tekuri/jsonschema/v6` |
| `plan apply --resume`, notes in `tag apply`, `sql --jsonl`, sync `trigger` | Not added (D8, D9, D30) |
