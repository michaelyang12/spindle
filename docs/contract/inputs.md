# Inputs

spindle reads four kinds of machine input. Each has a JSON Schema in
`schemas/in/`, its own format major, and the same validation and problem
rules ([errors.md](errors.md#problems)).

| Input | Schema | Read by |
| --- | --- | --- |
| Plan file (one JSON document) | `urn:spindle:plan:1` | `plan check`, `plan apply`; written by `undo` |
| Tag apply line (JSON Lines) | `urn:spindle:tag-apply-line:1` | `tag apply` |
| Subject line (JSON Lines) | `urn:spindle:subject-line:1` | `tag add -`, `tag rm -`, `note -` |
| Resolve line (JSON Lines) | `urn:spindle:resolve-line:1` | `resolve -` |

Arguments on the command line follow the [invocation
grammar](README.md#invocation-grammar); a problem with one is located by
`arg`.

## Rules for every input

- UTF-8. A byte-order mark is refused.
- Parsing is by key, not by value: a key that is present is validated even
  when its value is `false`, `""` or `[]`, and `null` is a value of type
  null (refused wherever the schema does not allow it). Every object is
  closed: an unknown key is an `unknown_field` problem.
- No input has a comment syntax. Rationale goes in data: `why` in plans and
  resolve lines, `reason` in tag apply lines.
- Every problem is reported in one pass, located as in
  [errors.md](errors.md#locations).

### JSON Lines

- Each line holds one JSON value. Lines end in LF or CRLF; the last line
  may lack one.
- A line holding only whitespace is skipped. It still counts for line
  numbers.
- A line whose first non-whitespace character is `#` is a
  `comment_not_allowed` problem. It is never skipped and never sent to
  Spotify.
- A line longer than 1 MiB (1,048,576 bytes, terminator excluded) is a
  `line_too_long` problem.
- An object line may carry `"version": 1`. Lines of one batch must not
  declare different versions (`version_mixed`); an unknown version is
  `version_unsupported`.

## Plan files (`plan:1`)

```json
{
  "$schema": "urn:spindle:plan:1",
  "version": 1,
  "description": "Thursday dinner: warm, unhurried, a lift near the end",
  "ops": [
    {"op": "create", "name": "Thursday Dinner", "description": "warm and unhurried",
     "why": "the user asked for a dinner playlist",
     "tracks": [
       "spotify:track:2V5VQIpKLaIAuuKfWcl9Sq",
       {"uri": "spotify:track:6Ga9n1uOhK1T1F1oTeNFMw", "why": "downtempo opener; sits in the user's Sunday Slow"}
     ]},
    {"op": "add", "playlist": "Sunday Slow", "position": 0, "tracks": ["spotify:track:1ZFQgnSr4abu0fHJLOMLHj"]}
  ]
}
```

Top level:

| Key | Type | Notes |
| --- | --- | --- |
| `$schema` | string | optional; any string; ignored |
| `version` | integer, `1` | expected; writers always include it. A plan without it is read as version 1 with a `plan_version_missing` warning; another value is `version_unsupported`. |
| `description` | string | optional; shown in `plan log` |
| `undoes` | object | optional; written by `undo`: `{"apply_id": N, "playlists": [ID, ...], "later_applies": [N, ...]}` |
| `ops` | array of ops | required, at least one |

Every op is an object discriminated by `op`, takes an optional `why`
(string), and accepts exactly the keys below:

| `op` | Keys | Rules |
| --- | --- | --- |
| `create` | `name` (required, not blank), `description`, `public` (default false), `tracks` (default `[]`) | the name must not equal (by match key) another playlist of the user's or another create in the plan |
| `add` | `playlist` (required), `tracks` (required, 1+), `position` (integer ≥ 0; default: the end), `allow_duplicates` (default false) | refuses tracks already in the playlist unless `allow_duplicates` |
| `remove` | `playlist` (required), `tracks` (required, 1+), `all_copies` (default false) | a track the playlist holds more than once needs `all_copies` |
| `reorder` | `playlist` (required), `tracks` (required) | lists every entry exactly once (a duplicated track once per copy), as the playlist stands after the earlier ops |
| `set` | `playlist` (required), `tracks` (required, may be `[]`) | the playlist becomes exactly these entries, in this order |
| `rename` | `playlist` (required), `name`, `description` (at least one) | `description: ""` clears the description |
| `delete` | `playlist` or `playlists` (exactly one; `playlists` 1+, no duplicates) | the playlists leave the user's library |
| `restore` | `playlist` or `playlists` (exactly one), `public` (default false) | the playlists must currently be deleted; referenced by ID |

**Track items** are a string or `{"uri": "...", "why": "..."}`. The string
or `uri` is a `spotify:track:<id>`, `spotify:episode:<id>` or
`spotify:local:...` URI, or an `https://open.spotify.com/track/<id>` or
`/episode/<id>` URL with any query string. Local files are refused
wherever tracks are added (`local_track_not_allowed`).

**Playlist references** are an ID, URI or URL, a name introduced by an
earlier `create` or `rename` op of the plan (`plan_ref`), or the name of
one of the user's playlists. Names follow the [match
model](matching.md) with the `managed` tie-break; ops may name only managed
playlists and playlists the plan creates.

### Rationale

`why` on an op or a track is stored with the plan in the plan log and
shown by `plan check` on every diff entry the op or track produced. Each
entry carries `source`, the pointer of the plan element that produced it,
and `why`: the track's own `why`, else its op's, else null. Entries for
tracks the playlist already held have both null. Rationale never affects what is applied or the plan hash.

### The plan hash

A check and an apply are bound by the **plan hash**:

```
plan_hash = lowercase hex SHA-256 of JCS(normalize(plan))
```

JCS is the JSON Canonicalization Scheme, RFC 8785. `normalize` produces the
plan's effect and nothing else:

1. Drop `$schema`, `description`, `undoes` and every `why`.
2. Set `version` to 1 when it is missing.
3. Replace each track item by its canonical URI string
   (`spotify:track:<id>`, `spotify:episode:<id>`, or the local URI as
   given); URLs become URIs.
4. Replace each playlist reference that is a URI or URL by the bare ID;
   trim whitespace around names. Names are not resolved.
5. Rewrite `delete` and `restore` with `playlist` as `playlists: [ref]`.
6. Remove keys equal to their default: `allow_duplicates: false`,
   `all_copies: false`, `public: false`, `tracks: []` on `create`,
   `description: ""` on `create`.

So rewording a description or a `why`, reformatting the file, or writing a
URL instead of a URI keeps the hash and the check. `plan check` echoes
`normalized_plan`, `plan_hash`, and `document_hash` (SHA-256 of the file's
bytes, for audit). Test vectors are in `schemas/plan-hash.vectors.json`.

### Plans written by `undo`

`undo` writes version 1 with `undoes` filled in, and reports the written
file's `plan_hash`.

## Tag apply lines (`tag-apply-line:1`)

One JSON object per line:

```json
{"subject": "spotify:track:2V5VQIpKLaIAuuKfWcl9Sq", "add": ["warm", "low", "dinner"], "remove": ["party"], "reason": "downtempo from Con Todo El Mundo; slow tempo, sits in the user's Sunday Slow"}
```

| Key | Type | Notes |
| --- | --- | --- |
| `version` | integer, `1` | optional |
| `subject` | string, `{"uri"}` or `{"type", "id"}` | required. A string follows the subject grammar (URI, URL or `type:ref`). |
| `add` | array of tag names | optional |
| `remove` | array of tag names | optional |
| `reason` | string, not blank | required |

At least one of `add` and `remove` must be non-empty (`no_changes`); a line
may add at most one energy tag (`multiple_energy`); a tag may not be both
added and removed (`add_remove_overlap`). After resolution, a subject may
appear on only one line of a batch (`duplicate_subject`).

`spindle export` writes each judgment's `subject` as a full entity whose `uri` these lines accept as `{"uri": ...}`.

## Subject lines (`subject-line:1`)

`tag add -`, `tag rm -` and `note -` read subjects from stdin, one JSON
value per line: a string in the subject grammar
(`"artist:Khruangbin"`, `"spotify:track:..."`), `{"uri": "..."}` or
`{"type": "track", "id": "..."}`. A plain unquoted word is a
`json_syntax` problem. To pipe from `jq`, print JSON strings
(`jq '.data.candidates.items[].entity.uri'`, without `-r`).

## Resolve lines (`resolve-line:1`)

`resolve -` reads one query per line:

- a string: `"Khruangbin - Maria También"`, matched as in
  [matching.md](matching.md#queries);
- `{"query": "...", "why": "..."}`;
- `{"artists": ["Khruangbin", "Leon Bridges"], "title": "Texas Sun", "why": "..."}`,
  matched as that one interpretation.

`why` is optional and is echoed on the query's result.
