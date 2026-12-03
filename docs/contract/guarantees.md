# Guarantees

Each guarantee here is also published as data in the manifest
(`spindle contract --json`) and covered by tests.

## G1 Freshness

Every result that draws on synced data carries `meta.freshness` (schema
`Freshness`), limited to the **data kinds** it reads. `sync status` returns
every kind.

| Kind | Read by sync step | Extra fields |
| --- | --- | --- |
| `plays` | `plays` | `newest_item_at`: the newest stored play |
| `saved_tracks` | `library` | |
| `saved_albums` | `library` | |
| `followed_artists` | `library` | |
| `playlists` | `playlists` | `list_read_at`: when the playlist list was read; `oldest_item_read_at`: the oldest per-playlist read among the user's playlists |
| `top` | `top` | |
| `artist_details` | every step (artist lookups) | `pending` (artists not yet looked up), `paused` (lookups held back) |

Every kind except `artist_details` is
`{read_at, due_at, blocked_until, last_error}`:

- `read_at`: when spindle last read this data from Spotify. Only real
  reads move it. A skipped step does not; for `playlists`, the refreshes
  `plan check`, `plan apply` and `undo` make move `oldest_item_read_at` but
  not `list_read_at`.
- `due_at`: when the sync policy next re-reads it (`read_at` plus the
  step's minimum interval); null when never read.
- `blocked_until`: the end of a back-off that holds this kind's bucket, or
  null.
- `last_error`: the error code of the last failed read since the last
  successful one, or null.

`profile` no longer reports a single `last_sync`.

## G2 Determinism

For identical database state, inputs and `as_of`, `data` is byte-identical.

- **Stored times are wall-clock.** `--as-of` changes how data is
  evaluated, never the times spindle records (`recorded_at`, `checked_at`).
- **The clock is an input.** Every command whose result depends on the time
  (affinity decay, 7- and 30-day windows, stale cutoffs, due times,
  back-off expiry) accepts `--as-of <timestamp>` and echoes it as
  `meta.as_of`; without the flag `as_of` is now. Affinity is computed from
  `as_of` through the SQL function `spindle_now()`, which a migration puts in
  place of `julianday('now')` in the `track_affinity` view.
- **Every ordering is total** and is declared in the List's `order` and in
  the schema.
- **Run measurements are volatile**: `meta.generated_at`, and in `sync` and
  `plan apply` results `started_at`, `finished_at`, `duration_ms`,
  `requests` and `waits`. Their schemas
  mark them `"x-volatile": true`; they are outside the byte-identity
  guarantee.
- **Remote results** (`resolve`'s Spotify candidates, `plan check`'s view of
  Spotify) are deterministic given the recorded remote state: candidates
  carry `source_rank` and `retrieved_at` and are re-ranked by the published
  order.
- `export` is byte-identical for identical database state apart from
  `meta.generated_at`, which is the export time.

## G3 Effects and quota

Every command declares its effects in the manifest:

```json
{"spotify": {"calls": "read", "buckets": [{"bucket": "playlists", "when": "always"}, {"bucket": "catalog", "when": "tracks not stored locally"}], "gated_by_backoffs": true},
 "db": {"access": "write", "creates": false, "migrates": false},
 "lock": null,
 "reads_kinds": ["playlists"],
 "idempotency": "repeatable",
 "requires_confirmation": false}
```

- `spotify.calls` is `none`, `read` or `write`; `buckets` lists every bucket
  the command may spend, with the condition. `gated_by_backoffs` is true for
  every command that calls Spotify: a back-off in force refuses it
  (`backed_off`) unless `--force`.
- `db.access` is `none`, `read` or `write`; `creates` and `migrates` say
  whether it may create or migrate the database (only `sync` and `migrate`
  do; see G9).
- `idempotency` is a list of one or more of: `read_only`; `repeatable` (running it again with
  the same input changes nothing more, e.g. `tag apply`, `note`,
  `playlist manage`); `replay` (a repeat returns the stored result, e.g.
  `plan apply` of an applied check); `resumable` (a repeat continues where
  a stopped run ended, e.g. `plan apply`, `sync`); `append` (each run adds a
  record: `plan check` adds a check).

The local, quota-free commands are those with `spotify.calls: none`:
`find`, `show`, `profile`, `top`, `tag ls`, `tag add`, `tag rm`, `tag apply`,
`note`, `vocab *`, `export`, `playlist ls`, `playlist manage`, `playlist
unmanage`, `audit`, `sql`, `schema`, `plan log`, `sync status`, `config`,
`schedule *`, `contract`, `version`, `help`, `migrate`, `auth logout`. The
Spotify-calling commands are `sync`, `resolve` (only for queries the
library cannot answer), `plan check`, `plan apply`, `undo`, `auth login`
and `auth status`.

### The quota model (version 1)

Spotify publishes neither its quota groups nor how much quota remains.
spindle guarantees only its own declared model, the back-offs it observed,
and the requests it sent:

| Bucket | Endpoints |
| --- | --- |
| `playlists` | `/me/playlists`, `/playlists/...` |
| `library` | `/me/tracks`, `/me/albums`, `/me/following`, `/me/library` |
| `plays` | `/me/player/...` |
| `top` | `/me/top/...` |
| `catalog` | `/artists`, `/tracks`, `/albums`, `/search` |
| `account` | `/me`; a quota error here holds every bucket (scope `all`) |

The window behaves like a rolling 24 hours; that is observed, not
promised. Remaining quota is always null. Requests are reported per bucket,
counting every HTTP attempt including spindle's own retries.

## G4 Back-offs

A 429 from Spotify records a back-off (schema `Backoff`):

```json
{"scope": "bucket", "bucket": "library", "cause": "quota_exceeded", "until": "2026-12-03T17:20:08.000Z",
 "recorded_at": "2026-12-03T15:20:08.000Z", "retry_after_seconds": 7200, "source": "header",
 "blocks": {"steps": ["library"], "commands": ["sync", "plan apply"]}}
```

- `scope` is `all` for a rate limit or an `account` quota, `bucket` for a
  quota on one bucket. `until` is `recorded_at` plus Spotify's
  `Retry-After` (seconds or an HTTP-date), or the default (rate limit 60 s,
  quota 3600 s) with `source: "default"`.
- Every Spotify-calling command, `resolve` and `auth status` included,
  checks back-offs before calling and records a 429 it receives.
- A back-off ends at the earlier of `until` and the first non-429 response
  in its scope (any response for `all`), whichever command receives it.
- `--force` skips the check, never the recording.
- Back-offs recorded by older versions read as `cause: null`,
  `source: "recorded"`.

## G5 Sync outcome

`sync` lists every requested step, always, with `status` `ok`, `error` or
`skipped`, and for a skip a reason: `not_due` (the step's minimum interval
has not passed), `backed_off`, `bucket_exhausted_this_run`,
`stopped_after_rate_limit`, or `stopped_after_error` (an earlier step's
auth, config, forbidden or interrupt failure ended the run). Every skip also carries
the `code` that caused it (null for `not_due`), so the exit rule below is
computable from the result.

- A step named with `--only`, and every step under `--full`, runs whatever
  its interval: `top`'s 20-hour rule is a `not_due` skip like the others.
- `outcome` is `complete` (every requested step `ok` or `not_due`),
  `partial` (some ran, some did not), or `none` (nothing ran).
- **Exit 0 if and only if the outcome is complete**, or the run was
  skipped by `--skip-if-locked` (outcome `none`, `skip.reason: "locked"`,
  `steps: []`). Otherwise the run
  fails with the code of its first non-ok step in step order, the result in
  `error.partial`: a retry-class code (exit 75) when every non-ok step is
  retry-class, else that step's own class (for example `auth_required`,
  exit 4).
- `sync` carries the full freshness of every kind in its `data` (not in
  `meta`), so a failed run's `error.partial` still reports it.
- A failed backup (`--backup`) is the warning `backup_failed`; the synced
  data stands.
- A catalog quota hit during artist lookups pauses the lookups (warning
  `artist_lookups_paused`, `artist_details.paused`); it does not change the
  outcome.
- Counts are typed per step and null when not measured (a step that failed
  before counting).
- `sync status` reports `last_attempt` `{at, outcome, error_code}` even
  for runs that failed before any step (no login, a back-off). Runs skipped
  by `--skip-if-locked` are not attempts.

Minimum intervals (the policy, published in the manifest and in `sync
status`): `plays` 0, `library` 12 h, `playlists` 12 h, `top` 20 h.

## G6 Concurrency

| Lock | Held by | Others wait |
| --- | --- | --- |
| `sync.lock` | `sync`, `plan apply` | 3 s, then `locked` (exit 75) |
| `token.lock` | token refresh, `auth login`, `auth logout` | 90 s, then `locked` (exit 75) |

- `plan check`, `undo` and `resolve` write to the database without
  `sync.lock`; SQLite serialises writes, and contention beyond 5 s is
  `busy` (exit 75).
- While a lock is held its file holds `{command, argv, pid, started_at}`;
  `sync status` reports `lock: {held, holder}` and `locked` errors carry
  the holder.
- `sync --skip-if-locked` exits 0 with outcome `none` and `skip.reason:
  "locked"` instead of failing; the scheduled job uses it.
- Where file locking is unsupported, commands that need a lock fail with
  `unsupported_platform` (exit 69).

## G7 Plan writes

- **Check.** `plan check` records a check (`check_id`, `checked_at`,
  `expires_at` = `checked_at` + 30 days, each playlist's `base_snapshot_id`,
  Spotify requests per bucket) and returns the complete diff. It refreshes
  the playlists it names, and spends catalog quota for tracks not stored
  locally, also when it then refuses the plan; refused checks report that
  spend in `error.details.requests` (`RequestCounts`).
- **Binding.** `plan apply <file> --check-id N` runs exactly check N. It
  refuses with `check_mismatch` when the file's plan hash differs,
  `check_superseded` when a newer check of the same plan exists,
  `check_expired` after 30 days, and `playlist_changed_since_check` when a
  playlist moved off its base snapshot. Without `--check-id`, apply binds
  to the newest check of the plan and echoes its `check_id`. Agents always
  pass `--check-id`.
- **Replay.** A check is applied at most once. Applying an applied check
  again exits 0 with the stored result and `outcome: "already_applied"`.
  Checks with an apply are kept as long as their apply; unapplied checks are
  pruned after 30 days.
- **Lifecycle.** An apply is `running` (its process holds `sync.lock`),
  `interrupted` (recorded as running, but no process holds it), `stopped`
  (an error stopped it), `superseded` (a newer check of the same plan
  exists, so it can no longer resume), or `ok`. It is `resumable` when it
  is `interrupted` or `stopped`; `plan log` gives the `resume` argv.
- **Resume.** Running `plan apply` again for the same check continues from
  the stored step. If the stopped step may have reached Spotify (`unsure`),
  spindle checks the playlist before going on. A plan read from stdin is
  recorded as `source: "stdin"` with no path; resuming it means piping a
  plan with the same plan hash. Plan paths are recorded absolute.
- **Progress** is reported in two units: `steps` (spindle's own resume
  cursor) and `spotify_requests` (HTTP requests after batching: deletes
  and restores go 40 per request). Per-playlist request counts plus
  `shared_spotify_requests` sum to the total.
- **Keys and order.** Each playlist in check, apply and undo output has a
  `key`: its ID, or for a playlist the plan creates, the pointer of the
  creating op (`/ops/0`). Playlists appear in the order the plan first
  references them, in all three outputs.
- **Undo** writes an ordinary plan (with `undoes`) and never applies it.

## G8 Judgment writes

- `tag add`, `tag rm`, `tag apply` and `note` validate and write in one
  `BEGIN IMMEDIATE` transaction. A refused batch records nothing; no exit
  path records part of a batch.
- A subject appears on at most one line of a `tag apply` batch.
- **Replaying is safe.** Adding a tag a subject carries, or removing one it
  does not, records nothing (`already_tagged`, `not_tagged`). A note equal
  to the subject's latest note records nothing (`already_noted`). Running
  the same batch twice records nothing the second time.
- Judgments are append-only. Causes spindle generates (an energy tag
  replaced, a tag renamed, merged or retired) are recorded as `cause` and
  `cause_ref` next to the judgment, never in its `reason`.

## G9 Local side effects

- Commands that only read open the database read-only. They never create,
  migrate or vacuum it.
- With no database, every command except `sync`, `migrate`, `config`,
  `auth`, `schedule`, `contract`, `version` and `help` fails with
  `no_database` (exit 3).
- A database older than the binary makes every other command fail with
  `db_migration_required` (exit 6) until `spindle sync` or `spindle
  migrate` runs; a newer one fails with `db_schema_newer` (exit 6).
  `migrate` with no database exits 0 with outcome `no_database`; only
  `sync` creates one.
  `spindle version` reports both versions without opening the database for
  writing.

## G10 Output files

`undo -o` and `export --output` refuse an existing path with
`output_exists` (exit 5) unless `--overwrite` is given, and write
atomically (a temporary file renamed into place).

## G11 Paging

Lists page with `--limit` and `--offset` over the total order. Paging is
consistent only while the database does not change between pages; pass
the same `--as-of` to every page of a time-dependent list.

## Resolve

`resolve` runs the library pass for every query first; it needs no login
for queries the library answers. Each result has `status` `unique`,
`ambiguous`, `none` or `deferred`. A query is `deferred`, with a reason,
when its Spotify search could not run: a back-off (`backed_off`, with the
retry), a rate limit hit during this run (`rate_limited`,
`quota_exceeded`), no login (`auth_required`), no client ID
(`config_missing`), Spotify failing (`spotify_unavailable`), or the
per-run cap of 50 Spotify searches (`run_cap`). A deferred query's `match`
still holds its library pass (status `none`), so weak library candidates
stay visible.

- `outcome` is `complete` when no query is deferred, otherwise `partial`.
- Exit 0 if and only if the outcome is complete. Otherwise the run fails
  with the reason of its first deferred query as its code (`run_cap` is
  retry-class: exit 75, `not_before` now, `source: "heuristic"`; rerun with
  the deferred queries), and the results are in `error.partial`.
- Results are in input order with `index` (0-based) and, for stdin,
  `line`.
