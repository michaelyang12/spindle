# Matching

One engine turns every name into an entity: `find`, `resolve` (library
pass), the subjects of `show`, `tag`, `note` and `undo`, `playlist manage`
and `unmanage`, playlist references in plans, and tag names in `tag` and
`vocab` commands. Every one of them returns, or fails with, the same match
result. Schemas: `MatchResult`, `Query`, `Candidate` in
`schemas/common.v2.json`.

## Match result

```json
{
  "query": {"raw": "Bonobo - Kerala", "type": "track", "key": "bonobo kerala", "match_key_version": 2,
            "interpretations": [{"artists": [], "title": "Bonobo - Kerala"}, {"artists": ["Bonobo"], "title": "Kerala"}]},
  "status": "ambiguous",
  "top": null,
  "tie_break": null,
  "candidates": {
    "items": [
      {"rank": 1, "score": 1.0, "match_type": "exact", "matched_fields": ["name", "artists/0"], "source": "library",
       "source_rank": null, "retrieved_at": null,
       "entity": {"type": "track", "id": "1ZFQgnSr4abu0fHJLOMLHj", "uri": "spotify:track:1ZFQgnSr4abu0fHJLOMLHj", "name": "Kerala",
                  "artists": [{"type": "artist", "id": "0cmWgDlu9CwTgxPhf403hb", "uri": "spotify:artist:0cmWgDlu9CwTgxPhf403hb", "name": "Bonobo"}],
                  "album": {"type": "album", "id": "7tWn7Qv1Fr1JYM5qTdljOs", "uri": "spotify:album:7tWn7Qv1Fr1JYM5qTdljOs", "name": "Migration", "year": 2017},
                  "duration_ms": 250000, "saved": true, "affinity": 7.94}}
    ],
    "total": 2, "limit": 10, "offset": 0, "next_offset": null,
    "order": ["match_rank", "-score", "source", "-saved", "-affinity", "name_key", "source_rank", "id"]
  }
}
```

| Field | Meaning |
| --- | --- |
| `query` | what was asked, as parsed: `raw`, `type` (null when any type), `key` (the match key of `raw`), `match_key_version`, and for track and album name queries the `interpretations` tried (null for ID, URI and URL queries and other types). |
| `status` | `unique`, `ambiguous` or `none` (the acceptance rule below). This is the ambiguity flag. |
| `top` | the accepted candidate when `status` is `unique`, else null. |
| `tie_break` | the declared preference that decided `status`, when one did (`managed`), else null. |
| `candidates` | a List of `Candidate`, ranked by the total order below. `status` and `top` are computed over all `total` candidates, before `limit` and `offset`. |

A `Candidate` is `{rank, score, match_type, matched_fields, source,
source_rank, retrieved_at, entity}`:

- `rank` is the 1-based position in the total order.
- `matched_fields` are JSON-Pointer-like paths into the entity that
  matched: `name`, `artists/0`, `album/name`, `id`, `alias`, `description`.
- `source` is `library` (the local database), `plan` (a name an earlier op
  of the same plan introduced), `vocab` (the tag vocabulary) or `spotify`
  (a live Spotify search).
- `source_rank` is Spotify's 0-based result position and `retrieved_at` the
  time of that search, for `spotify` candidates; null otherwise.
- `entity` is the entity with its ranking signals: tracks add `saved` and
  `affinity` (null when unknown); artists add `followed` and
  `saved_track_count`; albums add `saved`; playlists are `PlaylistRef`;
  tags are `{tag, kind, description}`.

## Queries

### Strings

A query string is read, in this order, as:

1. a **Spotify URI** (`spotify:track:<id>`) or **open.spotify.com URL**: a
   reference. It matches only the entity with that ID (`match_type: id`).
   A URI of another type than the lookup expects is `kind_mismatch`
   (exit 2), never a name search.
2. a **bare 22-character base62 token**: tried as an ID; if no stored
   entity has that ID it is matched as a name too, so a playlist named
   `ChillVibesForStudying1` stays reachable. A plan `restore` names a
   deleted playlist by ID and keeps working.
3. a **name**, matched by the rules below.

Subject arguments (`tag`, `note`) add a `type:` prefix: `track:Kerala`,
`artist:"Tyler, The Creator"`, `playlist:6aWdjOr3Bf3yLeNhHnXmV1`. The prefix
is recognised only when it is one of `track`, `artist`, `album`,
`playlist`; the reference after it follows the rules above.

### Track and album names: interpretations

A track or album query is matched under every interpretation of the string:

- the whole string as the title, with no artist;
- for each occurrence of ` - ` (space, hyphen, space), left to right: the
  text before it as the artist part, the text after it as the title.

So `Bonobo - Cirrus - Live` is tried as the title `Bonobo - Cirrus - Live`,
as Bonobo's `Cirrus - Live`, and as `Bonobo - Cirrus`'s `Live`. An artist
part names one artist, or several separated by `,`, `&`, `feat.`, `feat`,
`ft.`, `ft`, `featuring` or `with` (case-insensitive); the part is tried
both whole and split, so `Simon & Garfunkel` still matches that artist. A
candidate keeps the best match it reaches under any interpretation.

### Structured queries

JSON inputs that accept a reference (tag apply lines, subject lines,
resolve lines) accept `{"uri": "..."}` or `{"type": "track", "id": "..."}`
as exact references. Resolve lines also accept
`{"artists": ["..."], "title": "..."}`, which is matched as that single
interpretation. Results echo the parsed query.

## The match key (version 2)

Names and queries are compared by their **match key**:

1. Unicode NFKC.
2. Unicode full case folding (`ß` becomes `ss`).
3. NFD, then remove every nonspacing mark (category Mn).
4. Transliterate: `ø`→`o`, `æ`→`ae`, `œ`→`oe`, `ł`→`l`, `đ`→`d`, `ð`→`d`,
   `þ`→`th`, `ı`→`i`.
5. Remove apostrophes and quotation marks: U+0027 `'`, U+2019 `’`, U+2018
   `‘`, U+02BC `ʼ`, U+0060 `` ` ``, U+00B4 `´`, U+0022 `"`, U+201C `“`,
   U+201D `”`, U+201E `„`, U+00AB `«`, U+00BB `»`, U+2039 `‹`, U+203A `›`.
6. Replace `&` with ` and `.
7. Replace every character that is not a letter or a number with a space.
8. Collapse runs of spaces to one and trim.

The **tokens** of a key are its space-separated words. The **artist key**
is the match key with one leading `the ` removed when something follows
it, so `Beatles` and `The Beatles` compare equal as artists.

Test vectors (also in `schemas/match-key.vectors.json`, run by the tests):

| Input | Key |
| --- | --- |
| `Die Straße` | `die strasse` |
| `Røyksopp` | `royksopp` |
| `Don’t Know Why` | `dont know why` |
| `Don't Know Why` | `dont know why` |
| `AC/DC` | `ac dc` |
| `Simon & Garfunkel` | `simon and garfunkel` |
| `Beyoncé` | `beyonce` |
| `ＡＢＣ` (fullwidth) | `abc` |
| `Sigur Rós` | `sigur ros` |
| `Mø` | `mo` |
| `Tyler, The Creator` | `tyler the creator` |
| `  Kerala (Live) ` | `kerala live` |

The key is stored per entity (tracks, artists, albums, playlists) by a
migration, alongside the existing `name_key`, and recomputed by a new
migration whenever `match_key_version` changes. The SQL function `fold()`
that `spindle sql` users may call is unchanged; the new key is the SQL
function `match_key()`.

### Title forms

For a track or album name `n` the engine derives three keys:

- `key(n)`, the match key;
- `edition_key(n)`: the key after removing **edition segments**;
- `root_key(n)`: the key after removing every bracketed part and everything
  from the first ` - `.

A segment is a bracketed part (`(...)` or `[...]`) or a part after a ` - `
other than the first. It is an **edition segment** when, after match-key
normalization, its first word is a featured-artist word (`feat`, `ft`,
`featuring`, `with`), or every word is an edition word or an ordinal or
year (`^\d+(st|nd|rd|th|s)?$`). The edition words are: `remaster`,
`remastered`, `remasters`, `remastering`, `deluxe`, `edition`, `expanded`,
`anniversary`, `bonus`, `track`, `version`, `single`, `album`, `mono`,
`stereo`, `original`, `digital`, `reissue`, `special`, `year`, `the`, `and`.

So `Something - Remastered 2009`, `Texas Sun (feat. Leon Bridges)` and
`Song (Single Version)` are editions of their base titles, while
`Kerala - Live`, `Cirrus (Remix)`, `Song (Taylor's Version)` and
`Song - Radio Edit` are other versions: they differ only in `root_key`.

## Match types

| Rank | `match_type` | When | Score |
| --- | --- | --- | --- |
| 1 | `id` | the query is that entity's ID, URI or URL | 1.0 |
| 1 | `plan_ref` | a playlist name an earlier `create` or `rename` op of the same plan introduced (equal match keys) | 1.0 |
| 2 | `exact` | equal match keys: for tracks and albums `key(title) == key(name)`, and every artist named by the interpretation equals (by artist key) a credited artist; for artists, equal artist keys; for playlists, equal keys; for tags, equal normalized names | 1.0 |
| 3 | `alias` | tags: reached through an alias | 0.95 |
| 3 | `renamed` | tags: reached through a rename chain (at most 8 hops) | 0.95 |
| 4 | `edition` | tracks and albums: equal `edition_key`, artists as for exact | 0.9 |
| 5 | `version` | tracks and albums: equal `root_key`, artists as for exact (or no artist named) | 0.7 |
| 6 | `prefix` | every token of the query's key is a prefix of a token of the candidate's searchable text (name, credited artists, album name for tracks; name and artists for albums; name otherwise) | 0.4 + 0.2 × min(1, query tokens / name tokens) |
| 7 | `word`, `stem`, `typo`, `description` | tag suggestions: a whole word of the tag or an alias; a stem (`funky`/`funk`); a likely misspelling; a phrase of the tag's description | 0.4 − 0.05 × distance (distance 0 to 3) |
| 8 | `fuzzy` | Spotify search results that share some but not all tokens | 0.2 × (shared tokens / union of tokens) |

Scores are rounded to 3 decimals and are monotone in rank: a better rank
never has a lower score. Tokens match on word boundaries only, so `art`
matches `Artist` but not `Heart`. A substring inside a word never matches,
and there is no `substring` match type.

## The acceptance rule

`status` is:

- `unique` when exactly one candidate holds the best rank, and its
  `match_type` is one of `id`, `plan_ref`, `exact`, `alias`, `renamed`,
  `edition`;
- `ambiguous` when two or more candidates hold the best rank and it is one
  of those types;
- `none` otherwise. Weaker candidates are still listed.

A command may declare one **preference tie-break**, used only to choose
among candidates tied at the best rank. The only one in 2.0 is `managed`
for plan playlist references: among same-named playlists, the single
managed one wins over unmanaged ones. When a tie-break decides, it is
echoed in `tie_break`.

Commands that act on a lookup (`show`, `tag`, `note`, `undo`, `playlist
manage`, `playlist unmanage`, plan playlist references, tag names) act only
on `unique`. `ambiguous` fails with code `ambiguous` and `none` with
`not_found` (both exit 3), carrying the match result. Writes echo the match
of every subject they wrote to, and add an `edition_match` warning when an
`edition` match decided, so a stricter consumer can refuse it.

## Total order

Every candidate list is ordered by, most significant first:

1. match rank, ascending;
2. `score`, descending;
3. `source`: `library`, `plan`, `vocab`, then `spotify`;
4. `saved` descending (tracks, albums), `followed` descending (artists),
   `managed` descending (playlists);
5. `affinity` descending, nulls last (tracks);
6. `name_key` (the entity's match key), ascending by byte order;
7. `source_rank` ascending (`spotify` candidates);
8. `id` ascending by byte order.

`(source, id)` is unique, so the order is total. It is published as the
List's `order`.

## Per command

| Command | Query | Candidates | Cap (default `--limit`) | On `ambiguous` or `none` |
| --- | --- | --- | --- | --- |
| `find` | words, or a URI | library entities of the `--type`s asked (default all four) | 20 | exit 0: the status is the answer |
| `resolve` | each input line or argument, type track | library tracks; if the library status is `none`, also Spotify search results (catalog quota) | 5 per query | exit 0: each query's status is the answer |
| `show` | the argument | library entities of that type | 10 | exit 3, `error.match` |
| `tag`, `note` | each subject | library entities of the subject's type | 10 | exit 3, `problems[].match` |
| `undo <playlist>` | the argument | library playlists | 10 | exit 3, `error.match` |
| `playlist manage`, `unmanage` | each argument | the user's own playlists | 10 | exit 3, `problems[].match` |
| plan playlist refs | each reference | plan names, then library playlists; tie-break `managed` | 10 | refused plan, `problems[].match` |
| tag names | each tag | vocabulary tags and aliases | 3 | exit 3, `problems[].match` with suggestions |

`find` and `resolve` are lookups: they exit 0 whenever every lookup ran,
whatever the statuses, and the consumer reads `status` and `top`. `resolve`
differs from `find` only in its Spotify fallback, visible as
`source: "spotify"` candidates with `source_rank` and `retrieved_at`.
Spotify is searched only for a query whose library status is `none`, so a
title the library already holds never spends quota. When a fallback search
cannot run (a back-off, no login), that query's status is `deferred` with
the reason, and the command exits as described in
[guarantees.md](guarantees.md#resolve).
