# spindle machine contract, version 2.0

*Status: approved 2026-12-03; being implemented (see [migration-2.0.md](migration-2.0.md#implementation-order-phase-2)). Until the last step the binary reports contract `2.0.0-dev`.*

This directory is the contract between spindle and any program or agent
that drives it. The JSON Schemas in [`schemas/`](../../schemas) are the
source of truth for every shape; these pages explain the rules the schemas
cannot express: versioning, errors, matching and guarantees.

| Page | Covers |
| --- | --- |
| [README.md](README.md) (this page) | principles, invocation grammar, documents, versioning, shared shapes |
| [errors.md](errors.md) | the error object, codes and the exit-code table, problems, locations, actions, retry |
| [matching.md](matching.md) | the match model: query grammar, match key, match types, scores, acceptance, ordering |
| [inputs.md](inputs.md) | plan files, tag apply lines, subject and resolve lines, rationale, the plan hash |
| [guarantees.md](guarantees.md) | freshness, determinism, effects and quota, back-offs, sync outcome, locks, writes, paging |
| [commands.md](commands.md) | every command: output schema, effects, error codes |
| [migration-2.0.md](migration-2.0.md) | what changes from today's output, breaking changes, divergences from the audit |

The binary serves the same material: `spindle contract --json` returns the
manifest (commands, effects, codes, exit table, quota model, sync policy),
and `spindle contract schema <name>` prints one schema.

## Principles

| # | Principle |
| --- | --- |
| P1 | **JSON is canonical.** All machine I/O is JSON; streams and batches are JSON Lines. Tables, markdown and YAML are renderings of the JSON document, never a separate contract. The launchd plist stays XML because macOS requires it. |
| P2 | **Schemas are the source of truth.** Every output document, the error document, the plan file and every JSON Lines input has a JSON Schema (2020-12), checked in under `schemas/`, embedded in the binary and printed by `spindle contract schema`. |
| P3 | **Versioned.** Every output document names its schema and the contract version; plan files and JSON Lines inputs carry a format version. The policy below says what is breaking. |
| P4 | **One envelope, one error model, one exit-code table.** |
| P5 | **Deterministic.** For identical (database state, inputs, `as_of`), `data` is byte-identical, including order. The evaluation time is an input (`--as-of`). Every ordering ends in a unique key. Run measurements are marked volatile. Results derived from a live Spotify call are deterministic given the recorded response: they carry `source`, `source_rank` and `retrieved_at`, and spindle re-ranks them by a published order. |
| P6 | **One match model** for every name-to-entity lookup, with one published acceptance rule deciding when a lookup may act without asking. It also governs tag names. |
| P7 | **Located problems.** Every problem carries a structured location: an RFC 6901 pointer into the JSON value, plus the 1-based line (and column, for syntax errors) for files and JSON Lines, or the 0-based argument index for argv. Semantic problems are located as precisely as syntax problems. |
| P8 | **Stated guarantees**, published as data in the manifest: freshness, local vs Spotify-calling effects, quota buckets, idempotency and resume, back-off semantics, locks, paging. The quota guarantee covers spindle's declared bucket model, the back-offs spindle observed and the requests it sent; Spotify publishes neither its grouping nor the remaining quota, so neither is promised. |
| P9 | **Rationale is data.** Plan ops and plan tracks take an optional `why`; judgments take a `reason`. No input has a comment syntax. Rationale, `$schema` and `description` never change a plan's binding hash. Causes spindle generates are stored in their own fields, never written into a user's reason. Links between artifacts (an undo plan's `undoes`) are data. |
| P10 | **Invocation grammar** is part of the contract (next section). |

## Invocation grammar

```
spindle <command path> [positional arguments and flags, in any order]
```

- The full command path comes first. A flag before the end of the command
  path is a `usage` error (exit 2): agent permission rules match commands by
  prefix, so `spindle plan apply` must be the first three words.
- `--` ends flags. `-` stands for stdin wherever an argument names an input
  file or list.
- Boolean flags take no value, or `=` plus any value Go's
  `strconv.ParseBool` accepts (`1`, `t`, `T`, `TRUE`, `true`, `True`, `0`,
  `f`, `F`, `FALSE`, `false`, `False`). `--json` follows the same rule, and
  the chosen output mode applies to every error, including ones raised
  before flags are parsed.
- `--json` switches stdout and stderr to the documents below. Every other
  flag means the same with or without `--json`; in particular `--quiet`
  only silences human-readable text and never changes the exit code or a
  document.
- `--limit N`: N >= 1 caps a list, 0 means no cap, a negative N is a
  `usage` error. `--offset N` (N >= 0) skips N items of the ordered list.

The grammar is printed by `spindle --help` and published as `invocation`
in the manifest.

## Documents

### One document per invocation

With `--json`, an invocation writes exactly one JSON document followed by a
newline:

- exit 0: a **result document** on stdout; stderr carries no JSON.
- any other exit: an **error document** on stderr; stdout is empty.

A command that did part of its work before failing (`sync`, `resolve`,
`plan apply`) puts that work in `error.partial`, which names and validates
against the command's own result schema. A consumer therefore reads one
stream, chosen by the exit code.

`spindle completion <shell>` is the only exemption (it prints a shell
script); the manifest declares it. Help topics, help on a command, and the
version have JSON forms.

### Result document

```json
{
  "schema": "urn:spindle:show.track:2",
  "contract": "2.0.0",
  "meta": {
    "as_of": "2026-12-03T15:20:08.000Z",
    "generated_at": "2026-12-03T15:20:08.412Z",
    "freshness": { "kinds": { "saved_tracks": { "read_at": "2026-12-03T15:10:06.000Z", "due_at": "2026-12-04T03:10:06.000Z", "blocked_until": null, "last_error": null } } }
  },
  "data": { }
}
```

- `schema` is the `$id` of the schema that validates the whole document. It
  is also the type discriminator: `show` emits `show.track`, `show.artist`,
  `show.album` or `show.playlist` depending on the subject.
- `contract` is the contract version the binary implements (semver).
- `meta` is evaluation context: `as_of` (the evaluation time, `--as-of` or
  now), `generated_at` (the wall clock; volatile), and `freshness` (the data
  kinds the result draws on, see [guarantees.md](guarantees.md); null when
  the command reads no synced data).
- `data` is the result. The determinism guarantee covers `data`.

### Error document

```json
{ "schema": "urn:spindle:error:2", "contract": "2.0.0", "error": { } }
```

The error object is defined in [errors.md](errors.md) and
`schemas/common.v2.json#/$defs/Error`.

## Versioning

### Identifiers

- **Contract version.** One semver for the whole machine interface: every
  output schema, the error codes, the exit-code table, the match-key
  algorithm, the plan-hash algorithm, the manifest. 2.0.0 is the first
  published contract; "1" retroactively names today's unversioned output.
- **Output schemas** have `$id` `urn:spindle:<name>:<contract major>`, for
  example `urn:spindle:plan.check:2`, and live in
  `schemas/out/<name>.v<major>.json`. Shared definitions are
  `urn:spindle:common:2` in `schemas/common.v2.json`.
- **Input formats** are files and streams that outlive a binary, so each has
  its own major: `urn:spindle:plan:1`, `urn:spindle:tag-apply-line:1`,
  `urn:spindle:subject-line:1`, `urn:spindle:resolve-line:1`, in `schemas/in/`. A plan carries `"version": 1`
  and may carry `"$schema"`; a JSON Lines object may carry `"version"`.
- **Match key** has its own integer `match_key_version` (2), echoed in every
  match result; changing it is a contract major change.

### What is breaking

A breaking change bumps the contract major, and with it every output
schema's `$id`:

- removing or renaming a key, or changing its type or nullability;
- removing an enum value, or changing what a value means;
- changing a declared ordering or tie-break;
- changing which exit code a code maps to;
- making an optional input key required, or refusing input that was
  accepted;
- changing the match-key algorithm or the plan-hash normalization;
- changing what a command reads or writes (its declared effects) in a way
  that removes a guarantee.

An input format's major bumps when a document valid under the old major is
refused or means something else; the binary keeps accepting the previous
input major for at least one contract major and says so in the manifest.

### What is additive

An additive change bumps the contract minor:

- a new key in an output (consumers must ignore keys they do not know);
- a new value in an enum marked `"x-open-enum": true` (error codes, problem
  codes, warning codes, skip reasons, gap codes, action kinds); consumers
  handle an unknown error code by its exit code;
- a new optional input key; a new command or flag.

Patch versions fix behavior to match the contract without changing it.

### Exactness of the schemas

The schemas a binary embeds describe that binary exactly: objects are
closed (`unevaluatedProperties: false`) and enums are complete, so the
contract tests catch any drift. A consumer validating against an *older
minor* of the same major must tolerate unknown keys and unknown values of
open enums; `spindle contract schema` always returns the running binary's
exact schemas.

### Deprecation

From 2.0 on, a key or value being replaced is marked `"deprecated": true`
in its schema and kept for the rest of the major; it is removed at the next
major. 2.0 itself is a clean cutover from the unversioned interface and
keeps no deprecated aliases (see [migration-2.0.md](migration-2.0.md)).

## Shared shapes

All are `$defs` in `schemas/common.v2.json`.

### Values

- **Every documented key is always present.** An absent scalar or object is
  `null`; an empty list is `[]`; `""` means an actual empty string (a
  playlist with an empty description), never "missing".
- **Timestamps** are RFC 3339 UTC with exactly three fractional digits and
  `Z`: `2026-12-03T15:20:08.000Z` (`$defs/Timestamp`). They sort correctly as
  strings. Text output may show local time; JSON never does.
- **Dates with variable precision** (album releases) are
  `{"date": "2010-04", "precision": "month"}` (`$defs/Release`).
- **Positions** are 0-based everywhere, the same base as a plan's
  `position`. Tables show them 1-based. **Ranks** (Spotify's top rank,
  match `rank`) and disc and track numbers are 1-based; they are not
  positions.
- **Counts** are named `*_count`. **Durations** are integer `*_ms` or
  `*_seconds`.
- **Closed sets** are enums, never prose.
- **Scores** declare range and precision in the schema. `affinity` is always
  the affinity object; match relevance is always `score` in [0, 1].
- **Names** are the entity's own name. A track's `name` is its title;
  artists are a separate `artists` array in credit order; no field ever
  holds a comma-joined or "Artist - Title" string.
- `message`, `description` and other prose fields are for people and carry
  no contract beyond their type.

### Entities

| `$def` | Fields |
| --- | --- |
| `ArtistRef` | `type: "artist"`, `id`, `uri`, `name` |
| `AlbumBrief` | `type: "album"`, `id`, `uri`, `name`, `year` (int or null) |
| `AlbumRef` | `AlbumBrief` plus `artists: [ArtistRef]` |
| `TrackRef` | `type: "track"`, `id`, `uri`, `name`, `artists: [ArtistRef]`, `album: AlbumBrief|null`, `duration_ms` (int or null) |
| `PlaylistRef` | `type: "playlist"`, `id`, `uri`, `name`, `managed`, `track_count`, `public` (bool or null) |
| `Subject` | one of the four refs, discriminated by `type` |
| `TagRef` | `tag`, `kind` (`mood`, `energy`, `context`, `genre`) |
| `Affinity` | `score` (0 to `max`, 3 decimals), `max` (24), `components` (`saved`, `playlists`, `saved_album`, `followed_artist`, `top_short`, `top_medium`, `top_long`, `plays`) |

IDs are bare Spotify IDs; `uri` is the reference to pass back to spindle
wherever a subject, track or playlist is accepted.

### List

Every list, whether it is the whole of `data` or nested inside it, is a
List object:

```json
{"items": [], "total": 2000, "limit": 100, "offset": 200, "next_offset": 300, "order": ["-affinity", "name_key", "id"]}
```

- `total` counts every item matching the query, before `limit` and
  `offset`, using the same query as `items`.
- `limit` echoes the effective cap (`0` = none; `null` only for `sql`
  when the query's own `LIMIT` governs).
- `next_offset` is the offset of the next page, or null when this page
  reaches the end. A list was cut exactly when `next_offset` is not null.
- `order` echoes the effective sort keys, most significant first; a leading
  `-` means descending. Every `order` ends in a unique key, so paging with
  `--offset` neither skips nor repeats an item over an unchanged database.
  The one exception is `sql`, whose `order` is `[]`: the query's own
  `ORDER BY` governs.
- `--limit` and `--offset` govern a command's main list: the entries of
  `show`, each result's candidates in `resolve`, and each section of
  `profile` and `audit` independently.

Two kinds of collection are not paged Lists, and each schema says which
it uses:

- **Complete Lists**: data sets that are always returned whole (a
  subject's notes, `profile`'s decades and gaps, `schema`'s tables,
  `export`): the List shape with `limit` 0, `offset` 0 and `next_offset`
  null.
- **Plain arrays**: small fixed collections (an entity's artists, a
  subject's current tags, back-offs, sync steps) and arrays bounded by the
  input, which are always complete. The latter are the per-item results
of `resolve` and of writes (`tag`, `note`, `playlist manage`, `vocab` changes), the
per-playlist arrays of `plan check`, `plan apply` and `undo`, and the
`plan check` diff arrays (`added`, `removed`, `result`). A write's record
cannot be paged, and a diff that can be cut cannot be approved. `--limit`
on those commands affects only the text view.
