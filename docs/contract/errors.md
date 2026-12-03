# Errors

Schemas: `urn:spindle:error:2` (`schemas/out/error.v2.json`), and
`Error`, `Problem`, `Location`, `Action`, `Param`, `Retry` in
`schemas/common.v2.json`.

## The error document

On any non-zero exit, with `--json`, stderr carries exactly one document
and stdout is empty:

```json
{
  "schema": "urn:spindle:error:2",
  "contract": "2.0.0",
  "error": {
    "code": "backed_off",
    "exit_code": 75,
    "message": "not calling Spotify until 2026-12-03 17:20 (local time): its library quota is used up",
    "details": {"step": "library"},
    "retry": {"not_before": "2026-12-03T17:20:08.000Z", "retry_after_seconds": 7200, "scope": "bucket",
              "bucket": "library", "cause": "quota_exceeded", "source": "recorded"},
    "match": null,
    "problems": [],
    "actions": [
      {"kind": "retry", "description": "rerun after the back-off ends", "argv": ["spindle", "sync", "--only", "library", "--json"],
       "params": {}, "not_before": "2026-12-03T17:20:08.000Z", "requires_confirmation": false,
       "spends_quota": ["library", "catalog"], "shell": null, "url": null},
      {"kind": "override", "description": "ignore Spotify's back-off and call it now", "argv": ["spindle", "sync", "--only", "library", "--force", "--json"],
       "params": {}, "not_before": null, "requires_confirmation": true,
       "spends_quota": ["library", "catalog"], "shell": null, "url": null}
    ],
    "partial": null
  }
}
```

Every key is always present:

| Key | Meaning |
| --- | --- |
| `code` | what went wrong; the table below. Open enum: an unknown code is handled by its `exit_code`. |
| `exit_code` | the process exit code; a pure function of `code`. |
| `message` | one line for a person. Not a contract: never match on it. |
| `details` | code-specific data, defined per code in the error schema (`{}` when the code has none). |
| `retry` | when and how to retry, for retry-class codes (exit 75); otherwise null. |
| `match` | the match result, when a single lookup failed (`not_found`, `ambiguous`, `kind_mismatch`); otherwise null. |
| `problems` | every problem of a refused batch, plan or argument list; `[]` otherwise. |
| `actions` | what can be done next, most direct first; may be `[]`. |
| `partial` | the work done before the failure, as `{"schema": "<urn of the command's result schema>", "data": {...}}`; otherwise null. |

## Codes and the exit-code table

`exit_code` is determined by `code` alone. The error schema encodes the
mapping, so a validator rejects a document whose exit code does not match.

| Exit | Class | Codes |
| --- | --- | --- |
| 0 | success | (no error document) |
| 1 | internal | `internal` |
| 2 | usage, invalid input | `usage`, `unknown_help_topic`, `kind_mismatch`, `invalid_input`, `invalid_query`, and every input problem code in [Problem codes](#problem-codes) |
| 3 | not found | `no_database`, `not_found`, `ambiguous`, `unknown_tag`, `no_data_yet`, `nothing_to_undo`, `no_apply_changed_playlist` |
| 4 | auth, config | `auth_required`, `config_missing`, `config_invalid`, `forbidden` |
| 5 | conflict with state | `conflict`, `output_exists`, `not_checked`, `check_superseded`, `check_expired`, `check_mismatch`, `playlist_changed_since_check`, `resume_conflict`, `not_managed`, `playlist_not_in_library`, `playlist_deleted`, `create_name_taken` |
| 6 | version skew | `db_schema_newer`, `db_migration_required` |
| 69 | unsupported | `unsupported_platform` |
| 75 | retry later | `rate_limited`, `quota_exceeded`, `backed_off`, `locked`, `busy`, `stale_read`, `spotify_unavailable`, `create_pending`, `run_cap` |
| 130 | interrupted | `interrupted` (SIGINT or SIGTERM) |

What each code means, its `details`, and the actions it offers:

| Code | Meaning | `details` | Typical actions |
| --- | --- | --- | --- |
| `internal` | a bug or an unclassified failure | `{}` | none |
| `usage` | bad arguments or flags, a flag before the command path, a command group without a subcommand | `{"subcommands": [...]}` for groups, else `{}` | `rerun_with` (corrected argv) or `help` |
| `unknown_help_topic` | `spindle help <x>` for an unknown x | `{"topics": [...]}` | `help` |
| `kind_mismatch` | a URI or URL of another type (`show track spotify:album:...`) | `{"expected": "track", "got": "album"}` | `rerun_with` |
| `invalid_input` | an input file or stdin cannot be read as text: missing, unreadable, a directory, not UTF-8, or starting with a byte-order mark | `{"path": ... or null, "reason": "not_found"\|"unreadable"\|"is_directory"\|"not_utf8"\|"bom"}` | `help` |
| `invalid_query` | `sql` given a statement SQLite rejects or that is not read-only | `{"sqlite_error": "..."}` | `inspect` (`spindle schema`) |
| `no_database` | no database yet | `{"path": ...}` | `run` `spindle sync` |
| `not_found` | a lookup found nothing acceptable | `{}`; the lookup is in `match` (or `problems[].match`) | `run` `spindle find ...`, `run` `spindle sync` for an unknown ID |
| `ambiguous` | a lookup found several equally good candidates | `{}`; `match` | `rerun_with`, binding the subject to `/error/match/candidates/items/*/entity/uri` |
| `unknown_tag` | a tag name is not in the vocabulary | `{"tag": ...}`; `match` holds suggestions | `run` `spindle vocab ls`; `run` `spindle vocab alias` (no confirmation); `run` `spindle vocab add` (confirmation) |
| `no_data_yet` | the data a command reports has never been captured (`top` before the first top read) | `{"kind": ...}` | `run` `spindle sync --only top` |
| `nothing_to_undo` | `undo` found no apply that changed the playlist | `{"playlist": ...}` | `inspect` `spindle plan log` |
| `no_apply_changed_playlist` | `undo --apply N` names an apply that changed nothing | `{"apply_id": N}` | `inspect` |
| `auth_required` | no login, or the login expired | `{}` | `user_only` `spindle auth login` |
| `config_missing` | no client ID | `{"key": "client_id"}` | `user_only` `spindle config set client_id {client_id}`; `external` (dashboard URL) |
| `config_invalid` | malformed config.json or environment variable | `{"source": "file"|"env", "name": ..., "value": ...}` | `user_only` |
| `forbidden` | Spotify refused (403): account not allowed, or a scope is missing | `{"missing_scopes": [...]}` | `inspect` `spindle auth status`; `user_only` `spindle auth login` |
| `conflict` | a write collides with existing state (a vocabulary name or rank taken) | `{"entity": {...}, "field": ...}` | `inspect` |
| `output_exists` | an output path already exists | `{"path": ...}` | `rerun_with` a new `{output}`; `override` `--overwrite` |
| `not_checked` | `plan apply` for a plan with no check | `{"plan_hash": ...}` | `run` `spindle plan check` |
| `check_superseded` | `--check-id` names a check that a newer check of the same plan replaced | `{"check_id": ..., "latest_check_id": ...}` | `run` `spindle plan check` |
| `check_expired` | `--check-id` names a check that was pruned (30 days) or never existed | `{"check_id": ...}` | `run` `spindle plan check` |
| `check_mismatch` | the plan file does not hash to the `--check-id` check's plan | `{"check_id": ..., "check_plan_hash": ..., "file_plan_hash": ...}` | `run` `spindle plan check` |
| `playlist_changed_since_check` | a playlist changed in Spotify after the check | `{"playlist": PlaylistRef, "checked_snapshot": ..., "current_snapshot": ...}` | `run` `spindle plan check` |
| `resume_conflict` | a stopped apply cannot resume safely: the playlist changed since it stopped | `{"apply_id": ..., "playlist": PlaylistRef}` | `run` `spindle undo --apply N -o {output}` |
| `not_managed` | a plan names a playlist that is not managed (anymore) | `{"playlist": PlaylistRef}` | `user_only` `spindle playlist manage` |
| `playlist_not_in_library` | a managed playlist left the user's library | `{"playlist": PlaylistRef}` | `run` `spindle sync --only playlists` |
| `playlist_deleted` | an op names a playlist the plan or the user deleted | `{"playlist": PlaylistRef}` | none |
| `create_name_taken` | a stopped create: a playlist with that name appeared in the meantime | `{"name": ..., "playlist": PlaylistRef}` | `inspect` |
| `db_schema_newer` | the database was migrated by a newer spindle | `{"db_version": N, "supported_version": M}` | `user_only` (upgrade spindle) |
| `db_migration_required` | the database needs a migration this binary can apply | `{"db_version": N, "supported_version": M}` | `run` `spindle migrate` (confirmation) |
| `unsupported_platform` | the command is unavailable here (`schedule install` on Linux, locking on non-unix) | `{"platform": ..., "expected_entry": ...}` | `external` (crontab line), confirmation |
| `rate_limited` | Spotify answered 429 without `QUOTA_EXCEEDED` | `{"bucket": ...}` | `retry` |
| `quota_exceeded` | Spotify answered 429 `QUOTA_EXCEEDED` | `{"bucket": ...}` | `retry`, `override` |
| `backed_off` | refused before calling Spotify: a recorded back-off is in force | `{"step": ...}` when one step is held | `retry`, `override` |
| `locked` | another spindle process holds the lock this command needs | `{"lock": "sync"|"token", "holder": LockHolder|null}` | `retry` |
| `busy` | SQLite stayed busy past the timeout | `{}` | `retry` |
| `stale_read` | `plan check` found Spotify still serving a playlist as it was before the last apply | `{"playlist": PlaylistRef}` | `retry` |
| `spotify_unavailable` | network error or Spotify 5xx, after spindle's own retries | `{"http_status": N|null}` | `retry` |
| `create_pending` | a stopped apply may have created a playlist that Spotify does not list yet | `{"name": ...}` | `retry`; `override` `--resend-create` |
| `run_cap` | `resolve` reached its cap of 50 Spotify searches in one run; the rest are deferred | `{"cap": 50, "deferred": N}` | `rerun_with` the deferred queries |
| `interrupted` | SIGINT or SIGTERM | `{"signal": "SIGINT"|"SIGTERM"}` | `retry` when the command is resumable |

A command that fails part-way (`sync`, `resolve`, `plan apply`) uses the
code of the cause (`rate_limited`, `spotify_unavailable`, `auth_required`,
`interrupted`, ...) and puts its progress in `partial`; for `plan apply`
that includes the apply ID, progress, the playlists touched and whether the
last request may have landed (see [guarantees.md](guarantees.md)).

### Classification

The code comes from the innermost error spindle recognises; code that adds
a hint never changes the code. A wrapper sets a code only when it means to
replace the cause. This is tested by wrapping every error class and
checking the code survives.

## Problems

A problem is one bad item of a batch, a plan or an argument list, or one
warning. Errors and warnings share the shape:

```json
{"code": "unknown_tag", "exit_code": 3, "severity": "error", "message": "not in the tag vocabulary: warmm",
 "location": {"source": "stdin", "path": null, "line": 7, "column": null, "arg": null, "pointer": "/add/1"},
 "related": [], "phase": "resolve", "value": "warmm",
 "match": {"...": "a MatchResult whose candidates are the closest tags"},
 "details": {}, "actions": []}
```

- `severity` is `error` or `warning`. Warnings appear in successful results
  (`plan check`, `plan apply`, `sync`) and never affect the exit code; their
  `exit_code` is null.
- `phase` says which validation pass found it: `syntax`, `schema`,
  `resolve`, `simulate` (plans), or `apply`; null when not applicable.
- `value` is the offending input value, or null.
- `related` lists other locations involved, for example the first
  occurrence of a track listed twice.

### Locations

```json
{"source": "file", "path": "/home/u/.local/share/spindle/plans/x.json", "line": 14, "column": 9, "arg": null, "pointer": "/ops/2/tracks/5"}
```

| Field | Meaning |
| --- | --- |
| `source` | `file`, `stdin` or `args`. |
| `path` | absolute path for `file`, otherwise null. |
| `line` | 1-based physical line: for JSON Lines, the line of the value; for a JSON file, the line where the pointed-to value starts; null for argv. |
| `column` | 1-based column (in Unicode code points) for syntax errors and when known; else null. |
| `arg` | 0-based index of the positional argument after the command path; null otherwise. |
| `pointer` | RFC 6901 pointer, 0-based array indexes. For a file it is relative to the document; for JSON Lines, relative to the value on that line; for argv, `""`. `""` means the whole value. Null for a syntax error, where no value exists. |

A problem points at the most specific element: an unknown key in a plan op
at `/ops/0/why2`, a bad track at `/ops/0/tracks/3`, an ambiguous playlist
name at `/ops/2/playlist`, an unknown tag at `/add/1` on its line.

### Exhaustive validation

A refused input lists **every** problem, ordered by `line`, then `pointer`
(segment by segment, array indexes numerically), then `arg`:

- JSON syntax is checked first; a line or file with a syntax error gets one
  `json_syntax` problem and no further checks.
- Every value that parses is validated against its schema, and every
  violation is reported.
- Every item that passes the schema is resolved (subjects, tags, playlist
  references, tracks), and, for plans, every op that resolved is simulated.
  `error.details.phases_run` lists the phases that ran.

### Refused batches: code and exit code

A refused batch, plan or argument list has `error.code` and
`error.exit_code` equal to those of its **first problem in severity order**
2 > 4 > 5 > 3 > 75, ties broken by location order; `error.details` holds
that problem's details too, so the code's required details are always
present. `problems` lists every problem. So a plan whose only problem is an ambiguous playlist name exits 3
with code `ambiguous`, and a plan with one schema violation and one unknown
track exits 2.

Any command that takes several subjects or lines (`tag add`, `tag rm`,
`tag apply`, `note`, `playlist manage`, `playlist unmanage`, `resolve`)
reports per-item failures in `problems`, whatever their number. Only
commands that take exactly one subject (`show`, `undo <playlist>`) put the
failed lookup in `error.match`.

### Problem codes

Input problems (exit 2):

| Code | Where |
| --- | --- |
| `json_syntax` | not valid JSON (line and column set, pointer null) |
| `unknown_field` | a key the schema does not allow; `details.allowed` lists the allowed keys |
| `missing_field` | a required key is absent; `details.field` |
| `invalid_type` | `details.expected`, `details.got` (JSON types) |
| `invalid_value` | any other schema violation; `details.keyword` is the failing JSON Schema keyword (`enum`, `pattern`, `minimum`, `minItems`, `oneOf`, ...) |
| `comment_not_allowed` | a line starting with `#` in any line input |
| `line_too_long` | a JSON Lines line over 1 MiB; `details.limit_bytes` |
| `version_unsupported` | a plan or line declares a format version this binary does not read; `details.supported` |
| `version_mixed` | lines of one batch declare different versions |
| `invalid_uri` | a track or playlist reference that is not a Spotify URI, URL or ID |
| `kind_mismatch` | a URI of another type where a type is fixed |
| `local_track_not_allowed` | a `spotify:local:` URI where tracks are added |
| `duplicate_track` | a track listed twice in one op; `related` points at the first |
| `duplicate_playlist` | a playlist listed twice in one `delete` or `restore` |
| `duplicate_subject` | a subject on two lines of one `tag apply` batch (after resolution); `related` |
| `position_out_of_range` | `add.position` past the end of the playlist as earlier ops left it |
| `position_with_unavailable` | `add.position` on a playlist holding unavailable entries |
| `reorder_mismatch` | `reorder` misses or repeats entries; `details.missing`, `details.extra` |
| `copies_need_all_copies` | `remove` of a track the playlist holds more than once without `all_copies` |
| `track_not_in_playlist` | `remove` of a track the playlist does not hold |
| `rename_without_change` | `rename` with neither `name` nor `description` |
| `op_on_deleted_playlist` | an op on a playlist an earlier op deleted |
| `op_on_created_playlist` | `rename` or `delete` of a playlist the plan creates |
| `not_deleted` | `restore` of a playlist that is not deleted |
| `reason_required` | a judgment without a non-blank `reason` |
| `no_changes` | a `tag apply` line with neither `add` nor `remove` |
| `multiple_energy` | more than one energy tag added to one subject |
| `add_remove_overlap` | one tag both added and removed |
| `invalid_tag_name` | a tag name that cannot be normalized to a valid name |

Problems that use the error codes above: `not_found`, `ambiguous`,
`unknown_tag` (exit 3); `not_managed`, `playlist_not_in_library`,
`playlist_deleted`, `create_name_taken`, `conflict` (exit 5).

Warning codes (no exit code): `plan_version_missing`, `noop_reorder`,
`noop_rename`, `plan_changes_nothing`, `many_requests`, `readback_stale`,
`result_mismatch`, `prune_failed`, `artist_lookups_paused`,
`plays_maybe_missed`, `edition_match` (a write resolved a name by an
`edition` match), `saved_count_mismatch`, `changed_during_read`,
`backup_failed`.

## Actions

Actions replace today's `fix` string. Each is a typed, shell-free
suggestion:

| Field | Meaning |
| --- | --- |
| `kind` | `run` (another spindle command that resolves the error), `rerun_with` (the failed invocation with an argument changed), `retry` (the same invocation, unchanged, once `not_before` passes), `override` (the same invocation plus an override flag such as `--force`, `--overwrite`, `--resend-create`), `inspect` (a read-only command that explains the state), `help` (`<command> --help`), `user_only` (a step only the person can take, such as `spindle auth login`), `external` (outside spindle). |
| `description` | one line for a person. |
| `argv` | the full argument vector, starting with `spindle`; null for `external`. No shell is involved. |
| `params` | placeholders in `argv` and how to fill them (below); `{}` when argv is complete. |
| `not_before` | do not run before this time; null for "now". |
| `requires_confirmation` | true when the person must agree first. |
| `spends_quota` | the quota buckets the command may spend (`[]` for local commands). |
| `shell` | for `external` only: a POSIX shell command (a crontab edit), else null. |
| `url` | for `external` only: a page to open (the Spotify dashboard), else null. |

`argv` reproduces the failed invocation's flags, `--json` included, and
changes only what the action names.

**Placeholders** occupy a whole argv element and are written `{name}`. Each
has an entry in `params`:

```json
{"subject": {"type": "string", "from": "/error/match/candidates/items/*/entity/uri", "must_not_exist": false, "default": null, "description": "one of the candidates"}}
```

- `from` is a JSON Pointer into the error document; `*` in place of an
  array index means "choose one element". Null when the value comes from
  the person (a path, a client ID).
- `type` is `string`, `integer` or `path`; `must_not_exist` applies to
  paths; `default` is a suggested value or null.

**The automation rule.** A consumer may run an action without asking if and
only if `requires_confirmation` is false, `kind` is not `external`, and the
current time is at or after `not_before`. `override`, `user_only` and
`external` actions always require confirmation, as does any action whose
command needs the person's OK (`plan apply`, `playlist manage`, `vocab add`,
`vocab rename`, `vocab rm`, `config set`, `config unset`, `schedule install`,
`schedule uninstall`, `auth login`, `auth logout`, `migrate`). The manifest
marks these commands and flags.

Every action of kind `run`, `rerun_with`, `retry`, `override`, `inspect` or
`help`, with its params bound to sample values, parses as a valid spindle
invocation; a test enumerates every error branch to check this.

## Retry

```json
{"not_before": "2026-12-03T17:20:08.000Z", "retry_after_seconds": 7200, "scope": "bucket", "bucket": "library", "cause": "quota_exceeded", "source": "header"}
```

| Field | Meaning |
| --- | --- |
| `not_before` | earliest useful retry, millisecond precision. For back-offs it is the recorded `until`, never recomputed at print time. |
| `retry_after_seconds` | Spotify's `Retry-After` (seconds or HTTP-date, converted), or the default used; null for locks. |
| `scope` | `all` (every Spotify call), `bucket` (one quota bucket), or `local` (a lock, SQLite, a stale read). |
| `bucket` | the bucket for `scope: bucket`, else null. |
| `cause` | `rate_limited`, `quota_exceeded`, `locked`, `busy`, `stale_read`, `spotify_unavailable`, `create_pending`, `interrupted`. |
| `source` | `header` (Spotify said so), `default` (spindle's default because Spotify gave none), `recorded` (read from a back-off recorded earlier), `heuristic` (a polling suggestion: locks, busy, stale reads, pending creates). |

The defaults (quota 3600 s, rate limit 60 s, polling 60 s) are published
in the manifest's `retry_defaults`; the human message is rendered from the
same value.
